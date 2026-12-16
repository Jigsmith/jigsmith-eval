package agenteval

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// BrowserPass is what rendering an artifact in headless Chromium found.
type BrowserPass struct {
	Shots []Shot `json:"shots"`
	// Errors are uncaught exceptions and console errors, across every shot.
	Errors []string `json:"errors,omitempty"`
	// CaptureErrors mean the evaluator could not collect required evidence.
	CaptureErrors []string `json:"capture_errors,omitempty"`
	// PhoneOverflow is how many CSS pixels the page is wider than a phone
	// screen; anything over a couple means sideways scrolling.
	PhoneOverflow   int    `json:"phone_overflow_px"`
	LightBackground string `json:"light_background"`
	DarkBackground  string `json:"dark_background"`
	LightText       string `json:"light_text_color"`
	DarkText        string `json:"dark_text_color"`
	// Visible records the light desktop opening. BlankViews also retains
	// blank app and widget captures from any earlier partial attempt.
	Visible    bool     `json:"visible"`
	BlankViews []string `json:"blank_views,omitempty"`
}

// Shot is one screenshot, relative to the results directory.
type Shot struct {
	Name   string `json:"name"`
	File   string `json:"file"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Dark   bool   `json:"dark"`
	Blank  bool   `json:"blank,omitempty"`
}

type viewport struct {
	name          string
	width, height int
	scale         float64
	mobile, dark  bool
	widget        bool
}

func (vp viewport) emulate() chromedp.Action[chromedp.Void] {
	opts := []chromedp.EmulateViewportOption{chromedp.EmulateScale(vp.scale)}
	if vp.mobile {
		opts = append(opts, chromedp.EmulatePortrait, chromedp.EmulateMobile, chromedp.EmulateTouch)
	}
	return chromedp.EmulateViewport(int64(vp.width), int64(vp.height), opts...)
}

var phone = viewport{name: "phone-light", width: 390, height: 844, scale: 2, mobile: true}

var viewports = []viewport{
	{name: "desktop-light", width: 1280, height: 800, scale: 1},
	{name: "desktop-dark", width: 1280, height: 800, scale: 1, dark: true},
	phone,
}

// The card tile's size in Exhibit's docs/widgets.md.
var widgetViewports = []viewport{
	{name: "widget-light", width: 264, height: 132, scale: 2, widget: true},
	{name: "widget-dark", width: 264, height: 132, scale: 2, widget: true, dark: true},
}

// browser renders artifacts from the results directory over loopback HTTP, so
// localStorage and module scripts behave as they do on a real origin.
type browser struct {
	root       context.Context
	cancel     func()
	mu         *sync.Mutex        // one render at a time keeps memory bounded
	checkpoint *browserCheckpoint // private to one promotion trial
}

// FindChromium returns a headless Chromium to drive: explicit, then
// CHROMIUM_BIN / CHROMIUM_TEST_BINARY, then a Playwright headless shell, then
// a chromium on PATH. Empty means none was found.
func FindChromium(explicit string) string {
	for _, c := range []string{explicit, os.Getenv("CHROMIUM_BIN"), os.Getenv("CHROMIUM_TEST_BINARY")} {
		if c != "" {
			return c
		}
	}
	home, _ := os.UserHomeDir()
	matches, _ := filepath.Glob(filepath.Join(home, ".cache/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell"))
	if len(matches) > 0 {
		return matches[len(matches)-1]
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "chrome-headless-shell"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func newBrowser(binary string) (*browser, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(binary),
		chromedp.Flag("hide-scrollbars", true),
		// Workflows pause virtual time between actions. Finish painting even
		// when the compositor is waiting for another animation frame.
		chromedp.Flag("run-all-compositor-stages-before-draw", true),
	)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	root, cancelRoot := chromedp.NewContext(allocCtx)
	if err := chromedp.Do(root); err != nil {
		cancelRoot()
		cancelAlloc()
		return nil, fmt.Errorf("start chromium: %w", err)
	}
	return &browser{
		root:   root,
		mu:     new(sync.Mutex),
		cancel: func() { cancelRoot(); cancelAlloc() },
	}, nil
}

func (b *browser) Close() {
	b.cancel()
}

func (p *BrowserPass) addShot(shot Shot) {
	p.Shots = append(p.Shots, shot)
	if shot.Blank {
		p.recordBlank(shot.Name)
	}
}

func (p *BrowserPass) recordBlank(name string) {
	if !slices.Contains(p.BlankViews, name) {
		p.BlankViews = append(p.BlankViews, name)
	}
}

func (p *BrowserPass) allVisible() bool { return p.Visible && len(p.BlankViews) == 0 }

// render loads a run's exported artifact (and widget, when there is one) at
// each viewport, saving screenshots beside it.
func (b *browser) render(ctx context.Context, resultsDir, runDir string, hasWidget bool) *BrowserPass {
	b.mu.Lock()
	defer b.mu.Unlock()
	pass := &BrowserPass{}
	errs := set{}
	for _, vp := range viewports {
		m, err := b.shoot(ctx, resultsDir, runDir, "export.html", vp, errs)
		if err != nil {
			pass.CaptureErrors = append(pass.CaptureErrors, vp.name+": "+err.Error())
			continue
		}
		pass.addShot(m.shot)
		switch vp.name {
		case "desktop-light":
			pass.LightBackground, pass.LightText, pass.Visible = m.background, m.text, !m.shot.Blank
		case "desktop-dark":
			pass.DarkBackground, pass.DarkText = m.background, m.text
		case "phone-light":
			pass.PhoneOverflow = m.overflow
		}
	}
	if hasWidget {
		for _, vp := range widgetViewports {
			m, err := b.shoot(ctx, resultsDir, runDir, "widget.html", vp, errs)
			if err != nil {
				pass.CaptureErrors = append(pass.CaptureErrors, vp.name+": "+err.Error())
				continue
			}
			pass.addShot(m.shot)
		}
	}
	pass.Errors = errs.sorted(20)
	return pass
}

type measured struct {
	shot       Shot
	background string
	text       string
	overflow   int
}

// pageMeasure is what pageProbe returns.
type pageMeasure struct {
	Background string `json:"background"`
	Text       string `json:"text"`
	Overflow   int    `json:"overflow"`
	Visible    bool   `json:"visible"`
}

const pageProbe = `(() => {
  const effective = (el) => {
    for (; el; el = el.parentElement) {
      const c = getComputedStyle(el).backgroundColor;
      if (c && c !== 'rgba(0, 0, 0, 0)' && c !== 'transparent') return c;
    }
    return 'rgba(0, 0, 0, 0)';
  };
  const body = document.body || document.documentElement;
  const main = document.elementFromPoint(innerWidth / 2, Math.min(innerHeight / 2, 200)) || body;
  return {
    background: effective(main),
    text: getComputedStyle(main).color,
    overflow: Math.max(0, document.documentElement.scrollWidth - innerWidth),
    visible: (body.innerText || '').trim().length > 0 || !!document.querySelector('canvas, svg, img, video'),
  };
})()`

func (b *browser) shoot(ctx context.Context, resultsDir, runDir, file string, vp viewport, errs set) (measured, error) {
	server := artifactServer(resultsDir, runDir, file)
	defer server.Close()
	tab, cancel := chromedp.NewContext(b.root, chromedp.WithNewBrowserContext())
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	drain := b.watchErrors(tab, errs, nil)

	scheme := "light"
	if vp.dark {
		scheme = "dark"
	}
	url := server.URL + "/" + file

	timed, cancelTimeout := context.WithTimeout(tab, 30*time.Second)
	defer cancelTimeout()
	var probe pageMeasure
	var pixels []byte
	err := chromedp.Do(timed,
		vp.emulate(),
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			_, err := cdp.Call(ctx, t, emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}},
			})
			return err
		}),
		chromedp.Navigate(url),
		chromedp.Sleep(1500*time.Millisecond), // let startup scripts and fonts settle
	)
	if err == nil {
		pixels, probe, err = captureExport[pageMeasure](timed, url, pageProbe, nil)
	}
	if closeErr := drain(); err == nil {
		err = closeErr
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return measured{}, errors.New("the page did not finish loading in 30s")
		}
		return measured{}, err
	}
	// A hidden page, empty canvas or transparent SVG can look populated
	// in the DOM while painting exactly one color.
	painted, err := hasContrast(pixels)
	if err != nil {
		return measured{}, err
	}
	// A gallery tile can be pure CSS artwork. App documents also need
	// visible content such as text or a canvas behind their controls.
	blank := !painted || (!vp.widget && !probe.Visible)
	if blank {
		if err := b.checkpoint.blank(vp.name); err != nil {
			return measured{}, err
		}
	}
	rel := filepath.Join(runDir, vp.name+".png")
	if err := os.WriteFile(filepath.Join(resultsDir, rel), pixels, 0o644); err != nil {
		return measured{}, err
	}
	return measured{
		shot:       Shot{Name: vp.name, File: filepath.ToSlash(rel), Width: vp.width, Height: vp.height, Dark: vp.dark, Blank: blank},
		background: probe.Background, text: probe.Text, overflow: probe.Overflow,
	}, nil
}

// Only a completely uniform screenshot is conclusive here. The visual
// panel still judges readability, contrast, layout and hierarchy.
func hasContrast(pixels []byte) (bool, error) {
	img, err := png.Decode(bytes.NewReader(pixels))
	if err != nil {
		return false, err
	}
	b := img.Bounds()
	base := img.At(b.Min.X, b.Min.Y)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if img.At(x, y) != base {
				return true, nil
			}
		}
	}
	return false, nil
}

var errLeftApp = errors.New("browser left the exported app")

// Inspect the main frame independently of page JavaScript. Only the
// console drain may run on any document, including after a redirect.
func mainFrame(ctx context.Context, url string) (*cdp.Frame, error) {
	tree, err := chromedp.Call(ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return nil, err
	}
	frame := tree.FrameTree.Frame
	// Hash and query state can change within the exported document.
	location, _, _ := strings.Cut(frame.URL, "?")
	if url != "" && (frame.UnreachableURL != "" || location != url) {
		return nil, errLeftApp
	}
	return frame, nil
}

// Share the app's DOM, never its globals or patched browser prototypes.
// Resolve the current frame and world on each call. A reload invalidates
// previous execution contexts even when the URL and frame ID stay the same.
func evaluateIsolated[T any](ctx context.Context, url, expression string) (T, error) {
	var zero T
	frame, err := mainFrame(ctx, url)
	if err != nil {
		return zero, err
	}
	world, err := chromedp.Call(ctx, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{
		FrameID: frame.ID, WorldName: "exhibit-eval",
	})
	if err != nil {
		return zero, err
	}
	if world.ExecutionContextID == 0 {
		return zero, errors.New("missing isolated browser execution context")
	}
	return chromedp.Run(ctx, chromedp.Evaluate[T](expression, func(p *runtime.EvaluateParams) {
		p.ContextID = world.ExecutionContextID
	}))
}

// Paint the page before inspecting it. Keep the pixels and observation
// together only if the same exported document survived both operations.
func captureExport[T any](ctx context.Context, url, expression string, clip *page.Viewport) ([]byte, T, error) {
	var zero T
	before, err := mainFrame(ctx, url)
	if err != nil {
		return nil, zero, err
	}
	shot, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Clip: clip})
	if err != nil {
		return nil, zero, err
	}
	observation, err := evaluateIsolated[T](ctx, url, expression)
	if err != nil {
		return nil, zero, err
	}
	after, err := mainFrame(ctx, url)
	if err != nil {
		return nil, zero, err
	}
	if before.LoaderID != after.LoaderID {
		return nil, zero, errLeftApp
	}
	return shot.Data, observation, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// browserChecks turns a render into pass/fail checks.
func browserChecks(p *BrowserPass) []Check {
	var out []Check
	incomplete := len(p.CaptureErrors) > 0
	if incomplete {
		out = append(out, fail("browser_capture", strings.Join(p.CaptureErrors, " | ")))
	}
	if len(p.Errors) > 0 {
		shown := p.Errors
		if len(shown) > 3 {
			shown = shown[:3]
		}
		out = append(out, fail("runtime_errors", fmt.Sprintf("%d error(s): %s", len(p.Errors), strings.Join(shown, " | "))))
	} else if incomplete {
		out = append(out, skip("runtime_errors", "incomplete browser capture"))
	} else {
		out = append(out, pass("runtime_errors", "no exceptions or console errors"))
	}
	if incomplete {
		for _, check := range []string{"renders_content", "phone_layout", "dark_mode_renders"} {
			out = append(out, skip(check, "incomplete browser capture"))
		}
		return out
	}
	if len(p.BlankViews) > 0 {
		out = append(out, fail("renders_content", "empty render on "+strings.Join(p.BlankViews, ", ")))
	} else if !p.Visible {
		out = append(out, fail("renders_content", "the page drew no text, canvas, SVG or image"))
	} else {
		out = append(out, pass("renders_content", ""))
	}
	if p.PhoneOverflow > 2 {
		out = append(out, fail("phone_layout", fmt.Sprintf("%dpx wider than a 390px phone screen", p.PhoneOverflow)))
	} else {
		out = append(out, pass("phone_layout", "fits a 390px phone screen"))
	}
	switch {
	case p.LightBackground == "" || p.DarkBackground == "":
		out = append(out, skip("dark_mode_renders", "a screenshot failed"))
	case p.LightBackground == p.DarkBackground && p.LightText == p.DarkText:
		out = append(out, fail("dark_mode_renders", "looks the same in light and dark mode ("+p.LightBackground+")"))
	default:
		out = append(out, pass("dark_mode_renders", p.LightBackground+" → "+p.DarkBackground))
	}
	return out
}

func artifactServer(resultsDir, runDir, file string) *httptest.Server {
	// Never serve the results tree. Other runs, agent scratch files and logs
	// must be inaccessible to scripts in the page being measured.
	page := filepath.Join(resultsDir, runDir, file)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/favicon.ico" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/empty" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><title>Setup</title>"))
			return
		}
		if r.URL.Path != "/"+file {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, page)
	}))
}

func (b *browser) watchErrors(tab context.Context, errs set, action *atomic.Int32) func() error {
	// Subscribe before navigation. Cancelling the subscription discards
	// queued events, so consume through a marker before closing the tab.
	ctx, cancel := context.WithCancel(tab)
	messages := chromedp.Console(ctx)
	marker := rand.Text()
	seen := set{}
	drained := make(chan struct{})
	var streamErr, checkpointErr error
	go func() {
		defer close(drained)
		for m, err := range messages {
			if err != nil {
				streamErr = err
				return
			}
			if m.Type == chromedp.ConsoleDebug && m.Text == marker {
				return
			}
			if m.Type != chromedp.ConsoleError && m.Type != chromedp.ConsoleException {
				continue
			}
			text := firstLine(m.Text)
			if m.Source == "network" && m.URL != "" && !strings.Contains(text, m.URL) {
				text += " " + m.URL
			}
			if len(seen) < 20 {
				message := string(m.Type) + ": " + clip(text, 500)
				if action != nil {
					message = fmt.Sprintf("after action %d: %s", action.Load(), message)
				}
				if _, duplicate := seen[message]; !duplicate && checkpointErr == nil {
					checkpointErr = b.checkpoint.runtime(message)
				}
				seen.add(message)
			}
		}
		streamErr = errors.New("browser console closed before end of capture")
	}()
	return func() error {
		defer cancel()
		timeout, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		err := markConsole(timeout, marker)
		if err != nil {
			cancel()
		}
		select {
		case <-drained:
		case <-timeout.Done():
			cancel()
			<-drained
		}
		for m := range seen {
			errs.add(m)
		}
		err = errors.Join(err, streamErr, checkpointErr)
		if err != nil {
			return fmt.Errorf("drain browser console: %w", err)
		}
		return nil
	}
}

// Use an isolated world so that changes to the app's console cannot hide
// the marker. Chromium delivers console events in order on this target.
func markConsole(ctx context.Context, marker string) error {
	_, err := evaluateIsolated[chromedp.Void](ctx, "", fmt.Sprintf("console.debug(%q)", marker))
	return err
}
