package agenteval

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

//go:embed prompts/controls.js
var controlsJS string

var keys = map[string]string{
	"Tab": kb.Tab, "Enter": kb.Enter, "Escape": kb.Escape, "Space": " ", "Backspace": kb.Backspace,
	"ArrowLeft": kb.ArrowLeft, "ArrowRight": kb.ArrowRight, "ArrowUp": kb.ArrowUp, "ArrowDown": kb.ArrowDown,
}

func keyValue(k string) string {
	if len(k) == 1 && k[0] >= ' ' && k[0] <= '~' {
		return k
	}
	return keys[k]
}

type browserSession struct {
	action   *atomic.Int32
	ctx      context.Context
	url, dir string
}

func (b *browser) play(ctx context.Context, c Case, dir string, player navigator) *Journey {
	server := artifactServer(dir, "", "export.html")
	defer server.Close()
	tab, cancel := chromedp.NewContext(b.root, chromedp.WithNewBrowserContext())
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	timed, end := context.WithTimeout(tab, 10*time.Minute)
	defer end()
	errs := set{}
	var index atomic.Int32
	drain := b.watchErrors(tab, errs, &index)
	// A native alert or confirmation would otherwise stall CDP indefinitely.
	dialogs := chromedp.Events(tab, page.JavascriptDialogOpening)
	go func() {
		for _, err := range dialogs {
			if err != nil {
				return
			}
			_, _ = chromedp.Call(tab, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true})
		}
	}()
	session := browserSession{action: &index, ctx: timed, url: server.URL + "/export.html", dir: dir}
	result := &Journey{Total: len(c.Workflow)}
	err := session.open(server.URL, c.Seed)
	if err == nil {
		err = result.walk(timed, session, player, c, dir)
	}
	// A success message can appear before an asynchronous save fails.
	// Verify the final state after one extra second of page time.
	if err == nil && result.Initial != "" {
		settle, stop := context.WithTimeout(timed, 15*time.Second)
		err = session.settle(settle, c, result)
		stop()
		if err != nil {
			err = fmt.Errorf("settle after last action: %w", err)
		}
	}
	if closeErr := drain(); err == nil {
		err = closeErr
	}
	if result.BlankFinal {
		if saveErr := b.checkpoint.blank("final workflow screen"); saveErr != nil {
			err = saveErr
		}
	}
	result.Errors = errs.sorted(20)
	if errors.Is(err, errLeftApp) {
		if result.Failure == "" {
			result.Failure = err.Error()
		}
	} else if err != nil {
		result.Error = err.Error()
	}
	if len(result.Errors) > 0 && result.Failure == "" {
		result.Failure = "runtime error during interaction"
	}
	result.Passed = result.Completed == result.Total && result.Error == "" && result.Failure == ""
	return result
}

func (b browserSession) open(origin string, seed *Seed) error {
	ctx, cancel := context.WithTimeout(b.ctx, 30*time.Second)
	defer cancel()
	if err := chromedp.Do(ctx, phone.emulate()); err != nil {
		return err
	}
	if seed != nil && len(seed.state) > 0 {
		if err := chromedp.Do(ctx, chromedp.Navigate(origin+"/empty")); err != nil {
			return err
		}
		state, _ := json.Marshal(seed.state)
		_, err := evaluateIsolated[chromedp.Void](ctx, origin+"/empty", "Object.entries("+string(state)+").forEach(([k,v])=>localStorage.setItem(k,v))")
		if err != nil {
			return err
		}
	}
	if err := chromedp.Do(ctx, chromedp.Navigate(b.url), chromedp.Sleep(500*time.Millisecond)); err != nil {
		return err
	}
	_, err := chromedp.Call(ctx, emulation.SetVirtualTimePolicy, emulation.SetVirtualTimePolicyParams{Policy: emulation.VirtualTimePolicyPause})
	return err
}

// A provider can take seconds to respond. Leave timers paused during that
// wait so a short-lived Undo button is still there on the player's next turn.
func advance(ctx context.Context, ms float64) error {
	ticks := chromedp.Events(ctx, emulation.VirtualTimeBudgetExpired)
	_, err := chromedp.Call(ctx, emulation.SetVirtualTimePolicy, emulation.SetVirtualTimePolicyParams{
		Policy: emulation.VirtualTimePolicyPauseIfNetworkFetchesPending, Budget: &ms, MaxVirtualTimeTaskStarvationCount: 100,
	})
	if err != nil {
		return err
	}
	for _, err := range ticks {
		return err
	}
	return errors.New("browser clock stopped")
}

// Settle at the existing clock deadline, without another action, player
// call or 350 ms delay. Keep a failed workflow's original trace intact.
func (b browserSession) settle(ctx context.Context, c Case, j *Journey) error {
	err := advance(ctx, 1000)
	if j.Failure != "" || j.Completed != j.Total {
		if err != nil {
			return err
		}
		// Preserve the failed action trace. An immediately blank result
		// still needs the same independent veto as a delayed blank.
		pixels, probe, err := capturePhone[pageMeasure](ctx, b.url, pageProbe)
		if err != nil {
			return err
		}
		painted, err := hasContrast(pixels)
		if err != nil {
			return err
		}
		j.BlankFinal = !painted || !probe.Visible
		if j.BlankFinal {
			j.BlankShot = "interaction-blank.png"
			return os.WriteFile(filepath.Join(b.dir, j.BlankShot), pixels, 0600)
		}
		return nil
	}
	var view screen
	if err == nil {
		view, _, err = b.capturePaused(ctx, len(j.Attempts), true)
	}
	return j.recheckFinal(c.Workflow[len(c.Workflow)-1], view, err)
}

func (b browserSession) capture(index int) (screen, string, error) {
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Second)
	defer cancel()
	if index > 0 {
		if err := advance(ctx, 350); err != nil {
			return screen{}, "", fmt.Errorf("advance after action %d: %w", index, err)
		}
	}
	return b.capturePaused(ctx, index, false)
}

// A page without a viewport meta tag may lay out at 980 CSS pixels and
// zoom out to fit the phone. Use the visible area for pictures and gestures.
func visualViewport(ctx context.Context) (*page.VisualViewport, error) {
	metrics, err := chromedp.Call(ctx, page.GetLayoutMetrics, cdp.Empty{})
	if err != nil {
		return nil, err
	}
	v := metrics.CSSVisualViewport
	if v == nil || v.Scale <= 0 {
		return nil, errors.New("missing phone viewport")
	}
	return v, nil
}

// Match the opening phone's device pixel ratio. Scale only the screenshot
// so the player's coordinate grid and stored evidence stay 390 by 844.
func capturePhone[T any](ctx context.Context, url, expression string) ([]byte, T, error) {
	v, err := visualViewport(ctx)
	if err != nil {
		var zero T
		return nil, zero, err
	}
	return captureExport[T](ctx, url, expression, &page.Viewport{
		X: v.PageX, Y: v.PageY, Width: v.ClientWidth, Height: v.ClientHeight, Scale: v.Scale / phone.scale,
	})
}

func (b browserSession) capturePaused(ctx context.Context, index int, settled bool) (screen, string, error) {
	png, view, err := capturePhone[screen](ctx, b.url, controlsJS+"(null)")
	if err != nil {
		return screen{}, "", fmt.Errorf("capture screen after action %d: %w", index, err)
	}
	view.Width, view.Height = phone.width, phone.height
	if settled {
		// Reject DOM text hidden behind a uniformly blank painted view.
		painted, err := hasContrast(png)
		if err != nil {
			return screen{}, "", err
		}
		if !painted {
			view.Text = ""
		}
	}
	name := fmt.Sprintf("interaction-%03d.png", index)
	return view, name, os.WriteFile(filepath.Join(b.dir, name), png, 0600)
}

func inside(view screen, x, y int) bool {
	return x >= 0 && x < view.Width && y >= 0 && y < view.Height
}

// A scroll of up to 2,000 screenshot pixels can take four swipes.
// Give each gesture its usual budget within the overall workflow deadline.
func scrollSwipes(delta int) int {
	limit := phone.height * 3 / 4
	return (max(delta, -delta) + limit - 1) / limit
}

func (a action) timeout() time.Duration {
	const perGesture = 15 * time.Second
	if a.Op == "scroll" {
		return time.Duration(scrollSwipes(*a.Y)) * perGesture
	}
	return perGesture
}

// Only typed, bounded inputs cross into Chromium. An invalid choice is
// feedback for the next turn, distinct from an infrastructure error.
func (b browserSession) act(a action, view screen) (string, error) {
	ctx, cancel := context.WithTimeout(b.ctx, a.timeout())
	defer cancel()
	b.action.Add(1)
	if a.Op == "reload" {
		// The page is paused. Request the navigation first, then let
		// Chromium run the load handlers before checking restored state.
		loaded := chromedp.Events(ctx, page.LoadEventFired)
		if _, err := chromedp.Call(ctx, page.Reload, page.ReloadParams{}); err != nil {
			return "", err
		}
		if err := advance(ctx, 500); err != nil {
			return "", err
		}
		for _, err := range loaded {
			return "", err
		}
		return "", errors.New("browser closed during reload")
	}
	if a.Op == "wait" {
		return "", advance(ctx, 600)
	}
	if a.Op == "press" {
		return "", chromedp.Do(ctx, chromedp.KeyEvent(keyValue(a.Text)))
	}
	if a.ID == 0 {
		v, err := visualViewport(ctx)
		if err != nil {
			return "", err
		}
		if a.Op == "scroll" {
			return "", scrollPhone(ctx, *a.Y, v.Scale)
		}
		if a.Op == "drag" {
			if !inside(view, *a.X, *a.Y) || !inside(view, *a.EndX, *a.EndY) {
				return "Drag outside viewport", nil
			}
			return "", swipe(ctx, v.Scale, *a.X, *a.Y, *a.EndX, *a.EndY, input.DispatchTouchEventTypeTouchEnd)
		}
		if !inside(view, *a.X, *a.Y) {
			return "Click outside viewport", nil
		}
		return "", chromedp.Do(ctx, chromedp.TapXY(float64(*a.X)/v.Scale, float64(*a.Y)/v.Scale))
	}
	if a.ID > len(view.Controls) {
		return "Unknown control", nil
	}
	control := view.Controls[a.ID-1]
	arg, _ := json.Marshal(map[string]any{"id": a.ID, "op": a.Op, "text": a.Text, "kind": control.Kind, "label": control.Label})
	type target struct {
		X, Y    float64
		Problem string
		Handled bool
	}
	t, err := evaluateIsolated[target](ctx, b.url, controlsJS+"("+string(arg)+")")
	if err != nil || t.Problem != "" || t.Handled {
		return t.Problem, err
	}
	v, err := visualViewport(ctx)
	if err != nil {
		return "", err
	}
	if err = chromedp.Do(ctx, chromedp.TapXY(t.X-v.OffsetX, t.Y-v.OffsetY)); err != nil || a.Op == "click" {
		return "", err
	}
	if err = chromedp.Do(ctx, chromedp.KeyEvent("a", chromedp.KeyModifiers(chromedp.ModifierCtrl))); err != nil {
		return "", err
	}
	if a.Text == "" {
		return "", chromedp.Do(ctx, chromedp.KeyEvent(kb.Backspace))
	}
	_, err = chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: a.Text})
	return "", err
}

func scrollPhone(ctx context.Context, delta int, scale float64) error {
	// Tiny movements may start a tap rather than a scroll. Keep the
	// wheel-equivalent input for those corrections, with no contact.
	if delta > -16 && delta < 16 {
		// The generated parameters omit the mandatory zero horizontal delta.
		wheel := cdp.Command[map[string]any, cdp.Empty]{Method: input.CommandDispatchMouseEvent}
		_, err := chromedp.Call(ctx, wheel, map[string]any{
			"type": chromedp.MouseWheel, "x": float64(phone.width/2) / scale, "y": float64(phone.height/2) / scale,
			"deltaX": 0, "deltaY": float64(delta) / scale,
		})
		return err
	}
	// Split long distances evenly so no finger starts or ends offscreen.
	// Cancel each contact after its last move to suppress inertia and taps.
	count := scrollSwipes(delta)
	for i := range count {
		step := delta / (count - i)
		x, y := phone.width/2, (phone.height+step)/2
		if err := swipe(ctx, scale, x, y, x, y-step, input.DispatchTouchEventTypeTouchCancel); err != nil {
			return fmt.Errorf("scroll swipe %d of %d: %w", i+1, count, err)
		}
		delta -= step
	}
	return nil
}

func swipe(ctx context.Context, scale float64, x, y, endX, endY int, finish input.DispatchTouchEventType) error {
	for i := 0; i <= 10; i++ {
		kind := input.DispatchTouchEventTypeTouchMove
		if i == 0 {
			kind = input.DispatchTouchEventTypeTouchStart
		}
		_, err := chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{
			Type: kind,
			TouchPoints: []*input.TouchPoint{{
				X: float64(x+(endX-x)*i/10) / scale,
				Y: float64(y+(endY-y)*i/10) / scale,
			}},
		})
		if err != nil {
			return fmt.Errorf("%s at point %d of 11: %w", kind, i+1, err)
		}
	}
	_, err := chromedp.Call(ctx, input.DispatchTouchEvent, input.DispatchTouchEventParams{
		Type: finish, TouchPoints: []*input.TouchPoint{},
	})
	if err != nil {
		return fmt.Errorf("%s: %w", finish, err)
	}
	return nil
}
