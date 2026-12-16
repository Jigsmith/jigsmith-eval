package agenteval

import (
	"context"
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

func TestBrowserExercisesApp(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><meta name="viewport" content="width=device-width"><body>
	<input id="hidden-value" type="hidden" value="private-input">
	<button hidden>private-hidden</button>
	<input type="password" value="private-password">
	<button style="display:none">private-button</button>
	<div style="opacity:0">private-invisible</div>
	<span style="position:absolute;left:-9000px">private-clipped</span>
	<label>New item<input id="item" value="old"></label>
	<select aria-label="Colour"><option>Green</option><option>Red</option></select>
	<button id="add">Add</button>
	<p id="result"></p>
	<script>
	// private-script
	const out=document.querySelector('#result'), item=document.querySelector('#item'), colour=document.querySelector('select')
	out.innerText=localStorage.getItem("saved")||"Empty"
	document.querySelector('#add').onclick=e=>{
	  if (e.isTrusted && confirm("Store this item?")) {
	    out.innerText=colour.value+" "+item.value
	    localStorage.setItem("saved",out.innerText)
	  }
	}
	item.addEventListener('keydown',e=>{if (e.key==="Enter") {out.innerText="Cleared";localStorage.clear()}})
	</script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Prompt: "Make me a list", Seed: &Seed{state: map[string]string{"saved": "Seeded item", "unused": "private-storage"}}, Requirements: []string{"private-requirement"}, Workflow: []Step{
		{Goal: "Save an apple in red", MaxActions: 4, See: []string{`Red\s+apple`}, Absent: []string{"private-check", "Seeded item"}},
		{Reload: true, See: []string{`Red\s+apple`}},
		{Goal: "Clear", MaxActions: 2, See: []string{"Cleared"}},
		{Reload: true, See: []string{"Empty"}, Absent: []string{"apple", "Seeded item"}},
	}}
	p := playFunc(func(_ context.Context, in observation, shot string) (plan, float64, error) {
		data, err := os.ReadFile(shot)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(string(data), "\x89PNG"))
		raw, err := json.Marshal(in)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "private-")
		require.Len(t, in.Screen.Controls, 3)
		require.Equal(t, "New item", in.Screen.Controls[0].Label)
		require.Equal(t, []string{"Green", "Red"}, in.Screen.Controls[1].Options)
		if in.Goal == "Clear" {
			require.Contains(t, in.Screen.Text, "Red apple")
			return plan{Actions: []action{{Op: "click", ID: 1}, {Op: "press", Text: "Enter"}}}, 0, nil
		}
		require.Contains(t, in.Screen.Text, "Seeded item")
		require.NotContains(t, in.Screen.Text, "Red", "dropdown choices cannot satisfy a result")
		return plan{Actions: []action{{Op: "fill", ID: 1, Text: "apple"}, {Op: "select", ID: 2, Text: "Red"}, {Op: "click", ID: 3}}}, 0, nil
	})
	w := b.play(t.Context(), c, dir, p)
	require.True(t, w.Passed, "%+v", w)
	require.Equal(t, 4, w.Completed)
	require.Len(t, w.Attempts, 7)
	require.Equal(t, 2, w.Calls)
	require.Len(t, w.evidence(dir), 5)
	for _, a := range w.Attempts {
		require.FileExists(t, filepath.Join(dir, a.Shot))
	}
}

func TestBrowserIsolatesControlsAcrossReload(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	// This is the app's own lookup table, shadowing the built-in constructor.
	const html = `<!doctype html><body>
	<input aria-label="Name">
	<select aria-label="Colour"><option>Red</option><option>Blue</option></select>
	<button>Save</button><p>Ready</p>
	<script>
	const Map = {Red: 'red', Blue: 'blue'}
	const field = document.querySelector('input'), menu = document.querySelector('select')
	const submit = document.querySelector('button'), out = document.querySelector('p')
	let typed = false, colour
	field.oninput = e => typed = e.isTrusted
	menu.onchange = () => colour = Map[menu.value]
	if (localStorage.name) {
	  out.textContent = 'Restored ' + localStorage.name
	  submit.textContent = 'Clear'
	}
	submit.onclick = e => {
	  if (!e.isTrusted) return
	  if (localStorage.name) {
	    localStorage.removeItem('name')
	    out.textContent = 'Cleared'
	  } else if (typed && colour) {
	    localStorage.name = colour + ' ' + field.value
	    out.textContent = 'Saved ' + localStorage.name
	  }
	}
	document.elementFromPoint = () => null
	document.querySelectorAll = () => []
	</script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{
		{Goal: "Save", MaxActions: 3, See: []string{"Saved blue apple"}},
		{Reload: true, See: []string{"Restored blue apple"}},
		{Goal: "Clear", MaxActions: 1, See: []string{"Cleared"}},
	}}
	player := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		require.Len(t, in.Screen.Controls, 3)
		require.Equal(t, in.Goal, in.Screen.Controls[2].Label)
		if in.Goal == "Clear" {
			return plan{Actions: []action{{Op: "click", ID: 3}}}, 0, nil
		}
		return plan{Actions: []action{
			{Op: "fill", ID: 1, Text: "apple"}, {Op: "select", ID: 2, Text: "Blue"}, {Op: "click", ID: 3},
		}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, player)
	require.True(t, j.Passed, "%+v", j)
	require.Equal(t, 2, j.Calls)
	require.Equal(t, 3, j.Completed)
}

func TestBrowserIgnoresAppTextAndHitTestOverrides(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<button>Save</button><p>Ready</p>
	<div hidden style="position:relative">Accepted<span style="position:absolute;inset:0;background:white">Rejected</span></div>
	<script>
	document.querySelector('button').onclick = () => {
	  document.querySelector('p').textContent = 'Failed'
	  document.querySelector('div').hidden = false
	  const get = Object.getOwnPropertyDescriptor(CharacterData.prototype, 'data').get
	  Object.defineProperty(CharacterData.prototype, 'data', {get() {
	    const value = get.call(this)
	    return value === 'Failed' ? 'Saved!' : value
	  }})
	  document.elementsFromPoint = () => []
	}
	</script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Save", MaxActions: 1, See: []string{"Saved", "Accepted"}}}}
	player := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, player)
	require.Empty(t, j.Error)
	require.Empty(t, j.Errors)
	require.False(t, j.Passed, "%+v", j)
	require.Len(t, j.Attempts, 1)
	require.Contains(t, j.Attempts[0].Text, "Failed")
	require.Contains(t, j.Attempts[0].Text, "Rejected")
	require.NotContains(t, j.Attempts[0].Text, "Saved")
	require.NotContains(t, j.Attempts[0].Text, "Accepted")
}

func TestBrowserIgnoresAppOpeningProbeOverrides(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><html style="background:rgb(20,30,40)">
	<body><div style="width:10px;height:10px;background:white"></div>
	<script>
	Object.defineProperty(document.body, 'innerText', {get: () => 'Pretend this app has text'})
	document.elementFromPoint = () => document.querySelector('div')
	</script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	errs := set{}
	m, err := b.shoot(t.Context(), dir, "", "export.html", viewports[0], errs)
	require.NoError(t, err)
	require.Empty(t, errs)
	require.True(t, m.shot.Blank, "no real text, images or canvas")
	require.Equal(t, "rgb(20, 30, 40)", m.background)
}

func TestBrowserFailsOnErrorsAfterClick(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<script>console.debug = () => { throw Error('page console was touched') }</script>
	<button onclick="this.innerText='Saved';setTimeout(()=>{console.error('render broke');throw Error('late failure')},850)">Save</button>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Save", MaxActions: 1, See: []string{"Saved"}}}}
	p := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.Equal(t, 1, j.Completed, "%+v", j)
	require.False(t, j.Passed)
	require.Empty(t, j.Error)
	require.Equal(t, statusFail, j.check().Status)
	errs := strings.Join(j.Errors, " ")
	require.Contains(t, errs, "after action 1")
	require.Contains(t, errs, "render broke")
	require.Contains(t, errs, "late failure")
}

func TestBrowserRejectsStaleOrHiddenControls(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<button onclick="this.innerText='Cancel'">Start</button>
	<button onclick="this.innerText='Saved'" disabled>Save</button>
	<button onclick="this.innerText='Saved'">Finish</button>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Save", MaxActions: 5, See: []string{"Saved"}}}}
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		switch len(in.History) {
		case 0:
			return plan{Actions: []action{{Op: "click", ID: 1}, {Op: "click", ID: 1}}}, 0, nil
		case 2:
			require.Contains(t, in.History[1].Problem, "changed")
			return plan{Actions: []action{{Op: "click", ID: 2}}}, 0, nil
		default:
			require.Contains(t, in.History[2].Problem, "disabled")
			return plan{Actions: []action{{Op: "click", ID: 3}}}, 0, nil
		}
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
	require.Equal(t, 2, j.Ineffective)
	require.Equal(t, 3, j.Calls)
}

func TestBrowserPausesTimeoutsDuringPlayerCalls(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><style>button { transition: color .2s }button:focus{ color:red }</style><body><button id="reset">Reset</button><script>
 const btn=document.getElementById("reset");
 btn.onclick=()=>{
  if (btn.innerText==="Reset") {
    btn.innerText="Confirm";
    setTimeout(()=>{if (btn.innerText==="Confirm") btn.innerText="Expired"},900);
  } else if (btn.innerText==="Confirm") {
    btn.innerText="Cleared";
  }
 }
 </script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Reset", MaxActions: 2, See: []string{"Cleared"}}}}
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		if len(in.History) > 0 {
			require.Equal(t, "Confirm", in.Screen.Text)
			time.Sleep(1100 * time.Millisecond)
		}
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
}

func TestBrowserFillsDateAndTime(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
 <label>Day<input type=date min=2032-02-01 max=2032-02-29></label>
 <label>At<input type=time step=900></label>
 <output></output>
 <script>
 document.addEventListener("change",()=>document.querySelector("output").innerText=
   [...document.querySelectorAll("input")].map(i=>i.value).join(" at "))
 </script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	invalid := []action{
		{Op: "fill", ID: 1, Text: "2031-02-29"},
		{Op: "fill", ID: 1, Text: "2032-01-31"},
		{Op: "fill", ID: 1, Text: "2032-03-01"},
		{Op: "fill", ID: 2, Text: "14:31"},
	}
	c := Case{Workflow: []Step{{Goal: "Book an event", MaxActions: 6, See: []string{"2032-02-29 at 14:30"}}}}
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		for _, attempt := range in.History {
			require.Contains(t, attempt.Problem, "Invalid value")
		}
		require.Empty(t, in.Screen.Controls[0].Value)
		require.Empty(t, in.Screen.Controls[1].Value)
		if n := len(in.History); n < len(invalid) {
			return plan{Actions: []action{invalid[n]}}, 0, nil
		}
		return plan{Actions: []action{{Op: "fill", ID: 1, Text: "2032-02-29"}, {Op: "fill", ID: 2, Text: "14:30"}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
	require.Equal(t, len(invalid), j.Ineffective)
}

func TestBrowserGesturesAndKeyboard(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><meta name="viewport" content="width=device-width">
 <style>body{height:1600px} #status{position:sticky;top:0} #pad{height:210px;touch-action:none}</style>
 <body><div id="status">Ready</div><div id="pad"></div>
 <script>
 const panel=document.querySelector("#status")
 document.addEventListener("keydown",e=>{panel.innerText="Typed "+e.key})
 let start=-1
 const pad=document.querySelector("#pad")
 pad.addEventListener("pointerdown",e=>{if(e.isTrusted && e.pointerType==="touch") start=e.clientX})
 pad.addEventListener("pointerup",e=>{if(start>=0 && e.isTrusted && e.pointerType==="touch") panel.innerText=e.clientX-start>60?"Dragged":"Clicked"})
 document.addEventListener("scroll",()=>{if(window.scrollY>50) panel.innerText="Scrolled"})
 </script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{
		{Goal: "Click", MaxActions: 2, See: []string{"Clicked"}},
		{Goal: "Drag", MaxActions: 1, See: []string{"Dragged"}},
		{Goal: "Type", MaxActions: 1, See: []string{"Typed a"}},
		{Goal: "Scroll", MaxActions: 3, See: []string{"Scrolled"}},
	}}
	x, y, end, invalid := 50, 180, 160, 600
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		a := action{Op: "click", X: &x, Y: &y}
		switch in.Goal {
		case "Click":
			if len(in.History) == 0 {
				a.X = &invalid
			}
		case "Drag":
			a = action{Op: "drag", X: &x, Y: &y, EndX: &end, EndY: &y}
		case "Type":
			a = action{Op: "press", Text: "a"}
		case "Scroll":
			a = action{Op: "scroll", Y: &y}
		}
		return plan{Actions: []action{a}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
	require.Contains(t, j.Attempts[0].Problem, "outside viewport")
}

func TestBrowserWillNotSendAnotherPageToPlayer(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(`<!doctype html><button onclick="location.href='/empty'">Go</button>`), 0600))
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		require.Equal(t, "Go", in.Screen.Text)
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), Case{Workflow: []Step{{Goal: "Next", MaxActions: 3, See: []string{"done"}}}}, dir, p)
	require.False(t, j.Passed)
	require.Empty(t, j.Error)
	require.Contains(t, j.Failure, "left the exported app")
	require.Equal(t, 1, j.Calls)
}

// Exercise the runner boundary as well as the browser in isolation. A
// runtime error after a successful state change fails both checks and
// remains visible to a judge that was configured without images.
func TestBrowserFeedsWorkflowFailureToJudge(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "run")
	require.NoError(t, os.Mkdir(dir, 0700))
	html := []byte(`<!doctype html><body><button onclick="this.innerText='Saved';console.error('write failed')">Save</button>`)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), html, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "artifact.html"), html, 0600))
	c := Case{Prompt: "Build a list", Workflow: []Step{{Goal: "Save", MaxActions: 1, See: []string{"Saved"}}}}
	p := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := &fakeJudge{}
	images := false
	e := evaluators{br: testBrowser(t), judge: j, player: p, suite: &Suite{Player: &Player{Model: "test"}, Judge: &Judging{Screenshots: &images}}}
	r := &Run{Dir: "run", SourceSize: len(html)}
	e.assess(t.Context(), c, root, r)
	require.Len(t, j.seen, 1)
	require.Empty(t, j.seen[0].Screenshots)
	require.Same(t, r.Journey, j.seen[0].Journey)
	require.Contains(t, judgeMessage(j.seen[0]), "write failed")
	require.Equal(t, "test", r.Journey.Player.Model)
	require.Equal(t, statusFail, checkByName(t, r.Checks, "runtime_errors").Status)
	require.Equal(t, statusFail, checkByName(t, r.Checks, "workflow").Status)
	require.Equal(t, statusPass, checkByName(t, r.Checks, "renders_content").Status)
}

func TestBrowserHidesClippedAndEditableAnswers(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
 <div style="position:fixed;top:110vh">Solved<button>Invisible</button></div>
 <div style="position:fixed;left:115vw">Solved</div>
 <div style="clip-path:inset(100%)">Solved<button>Invisible</button></div>
 <div style="position:absolute;clip:rect(0 0 0 0)">Solved</div>
 <div style="clip-path:inset(0 40% 0 0);font:14px monospace;white-space:pre;width:24ch">Shown           Solved</div>
 <div style="height:0;overflow:hidden"><p>Solved</p><button>Invisible</button></div>
 <div style="overflow:clip;width:20px"><div style="margin-left:30px">Solved</div></div>
 <div contenteditable aria-label="Guess one">Guess</div>
 <div contenteditable="plaintext-only" aria-label="Guess two">Guess</div>
 <div contenteditable="true" aria-label="Guess three"><span>Solved</span></div>
 <div style="white-space:pre;overflow:hidden;width:7ch;font-family:monospace">Ready                Solved</div>
 <div style="height:20px;overflow:auto"><div style="margin-top:50px">Reachable</div></div>
 <button style="white-space:pre;overflow:hidden;width:12ch;font-family:monospace" onclick="this.textContent='Solved'">Check                Secret</button>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Solve", MaxActions: 3, See: []string{"Solved"}}}}
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		require.NotContains(t, in.Screen.Text, "Solved")
		require.NotContains(t, in.Screen.Text, "Invisible")
		require.Contains(t, in.Screen.Text, "Reachable")
		require.Contains(t, in.Screen.Text, "Ready")
		require.Contains(t, in.Screen.Text, "Shown")
		require.NotContains(t, in.Screen.Text, "Secret")
		require.Len(t, in.Screen.Controls, 4)
		require.Equal(t, "Check", in.Screen.Controls[3].Label)
		for i := range 3 {
			require.Equal(t, "editable", in.Screen.Controls[i].Kind)
		}
		if n := len(in.History); n < 2 {
			return plan{Actions: []action{{Op: "fill", ID: n + 1, Text: "Solved"}}}, 0, nil
		}
		require.Equal(t, "Solved", in.Screen.Controls[0].Value)
		require.Equal(t, "Solved", in.Screen.Controls[1].Value)
		return plan{Actions: []action{{Op: "click", ID: 4}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
	require.Len(t, j.Attempts, 3)
}

func TestBrowserCaptureFailureInvalidatesEvidence(t *testing.T) {
	dir := t.TempDir()
	html := []byte("<!doctype html><body><button>Save</button>")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), html, 0600))
	// Block one screenshot write even when the tests run as root.
	require.NoError(t, os.Mkdir(filepath.Join(dir, "desktop-light.png"), 0700))
	c := Case{Workflow: []Step{{Goal: "Save", MaxActions: 1, See: []string{"Saved"}}}}
	j := &fakeJudge{}
	e := evaluators{br: testBrowser(t), judge: j, suite: &Suite{}}
	r := &Run{SourceSize: len(html), Journey: &Journey{Failure: "no artifact to exercise"}}
	e.assess(t.Context(), c, dir, r)
	require.Len(t, r.Browser.CaptureErrors, 1)
	require.Contains(t, r.Browser.CaptureErrors[0], "desktop-light")
	require.Empty(t, r.Browser.Errors)
	require.Empty(t, j.seen)
	require.Nil(t, r.Judgement)
	require.Empty(t, r.Journey.Failure)
	require.Contains(t, r.Journey.Error, "capture")
	require.Equal(t, statusFail, checkByName(t, r.Checks, "browser_capture").Status)
	for _, name := range []string{"runtime_errors", "renders_content", "phone_layout", "dark_mode_renders", "workflow"} {
		require.Equal(t, statusSkip, checkByName(t, r.Checks, name).Status)
	}
}

func TestBrowserRejectsHiddenOptions(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<select aria-label="Color" onchange="document.querySelector('p').innerText=this.selectedOptions[0].label">
	  <option selected hidden>Hidden</option>
	  <option style="display:none" value="ok">CSS</option>
	  <optgroup hidden><option>Hidden group</option></optgroup>
	  <optgroup style="visibility:hidden"><option>Invisible</option></optgroup>
	  <optgroup disabled><option>Disabled</option></optgroup>
	  <option value="ok">Green</option>
	</select><p>Pick a color</p>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	choices := []string{"Hidden", "CSS", "Hidden group", "Invisible", "Disabled", "Green"}
	c := Case{Workflow: []Step{{Goal: "Choose a color", MaxActions: len(choices), See: []string{"Green"}}}}
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		require.Equal(t, "Pick a color", in.Screen.Text)
		require.Len(t, in.Screen.Controls, 1)
		require.Empty(t, in.Screen.Controls[0].Value)
		require.Equal(t, []string{"Green"}, in.Screen.Controls[0].Options)
		return plan{Actions: []action{{Op: "select", ID: 1, Text: choices[len(in.History)]}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
	require.Len(t, j.Attempts, len(choices))
	for _, a := range j.Attempts[:len(choices)-1] {
		require.Contains(t, a.Problem, "unavailable")
	}
}

func TestBrowserCannotProveDeletionFromTruncatedText(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<button onclick="document.querySelector('p').textContent='Item '.repeat(14000)">Remove</button>
	<p>List</p><div>Entry to remove</div>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Remove the entry", MaxActions: 1, Absent: []string{"Entry to remove"}}}}
	p := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.False(t, j.Passed)
	require.Zero(t, j.Completed)
	require.Empty(t, j.Failure)
	require.Len(t, j.Attempts, 1)
	require.Contains(t, j.Error, "truncated")
	require.Equal(t, statusSkip, j.check().Status)
}

func TestBrowserRechecksSettledResult(t *testing.T) {
	b := testBrowser(t)
	for _, tc := range []struct {
		name, change, text, failure string
	}{
		{"persists", `this.textContent='Saved for later'`, "Saved for later", ""},
		{"reverts", `this.textContent='Try again'`, "Try again", "missing Saved"},
		{"reappears", `this.textContent='Saved Retry'`, "Saved Retry", "still visible Retry"},
		{"hidden", `this.hidden=true`, "", "blank screen"},
		{"covered", `document.body.appendChild(document.createElement('div')).style.cssText='position:fixed;inset:0;z-index:9;background:lime'`, "", "blank screen"},
		{"covered by error", `const error=document.body.appendChild(document.createElement('div'))
                  error.style.cssText='position:fixed;inset:0;z-index:9;background:lime'
                  error.textContent='Save failed'`, "Save failed", "missing Saved"},
		{"click-through error", `const error=document.body.appendChild(document.createElement('div'))
                  error.style.cssText='position:fixed;inset:0;z-index:9;background:lime;pointer-events:none'
                  error.textContent='Save failed'`, "Save failed", "missing Saved"},
		{"transparent color", `this.style.color='transparent';document.body.append('Save failed')`, "Save failed", "missing Saved"},
		{"transparent fill", `this.style.webkitTextFillColor='transparent';document.body.append('Save failed')`, "Save failed", "missing Saved"},
		{"inherited opacity", `this.innerHTML='<span style=opacity:0><span>Saved</span></span>Save failed'`, "Save failed", "missing Saved"},
		{"visible through glass", `this.textContent='Saved for later'
                  this.style.pointerEvents='none'
                  document.body.appendChild(document.createElement('div')).style.cssText='position:fixed;inset:0;z-index:9;background:rgba(0,255,0,.4)'`, "Saved for later", ""},
		{"truncated", `this.textContent='Saved '.repeat(14000)`, "Saved", "truncated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			html := `<!doctype html><body style="background:red">
                <button onclick="this.remove();document.querySelector('button').hidden=false">Start</button>
                <button hidden onclick="this.textContent='Saved pending';setTimeout(()=>{
                  document.body.style.background='lime'
                  ` + tc.change + `
                },750)">Ready</button>`
			require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
			c := Case{Workflow: []Step{
				{Goal: "Start", MaxActions: 1, See: []string{"Ready"}},
				{Goal: "Save", MaxActions: 1, See: []string{"Saved"}, Absent: []string{"Retry"}},
			}}
			player := playFunc(func(context.Context, observation, string) (plan, float64, error) {
				return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
			})
			j := b.play(t.Context(), c, dir, player)
			require.Len(t, j.Attempts, 2, "%+v", j)
			require.Equal(t, 2, j.Calls)
			require.True(t, j.Attempts[0].Completed)
			last := j.Attempts[1]
			require.False(t, j.Attempts[0].Settled)
			require.True(t, last.Settled)
			success := tc.failure == ""
			require.Equal(t, success, j.Passed, "%+v", j)
			require.Equal(t, success, last.Completed)
			if success {
				require.Equal(t, 2, j.Completed)
			} else {
				require.Equal(t, 1, j.Completed)
			}
			if tc.failure == "truncated" {
				require.Contains(t, j.Error, "truncated")
				require.Empty(t, j.Failure)
			} else {
				require.Empty(t, j.Error)
				require.Contains(t, j.Failure, tc.failure)
			}
			require.Contains(t, last.Text, tc.text)
			require.NotContains(t, j.judgeEvidence(c.Workflow), "pending")
			require.Equal(t, "interaction-002.png", last.Shot)
			f, err := os.Open(filepath.Join(dir, last.Shot))
			require.NoError(t, err)
			defer f.Close()
			img, err := png.Decode(f)
			require.NoError(t, err)
			red, green, _, _ := img.At(0, 0).RGBA()
			require.Greater(t, green, red, "the final image must show the settled page")
		})
	}
}

func TestBrowserSeesOnlyUncoveredText(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<div style="position:relative;font:16px monospace;white-space:pre;width:24ch">Shown           Secret<b style="position:absolute;inset:0 0 0 12ch;background:white;pointer-events:none">Error</b></div>
	<div style="position:relative;pointer-events:none;clip-path:inset(0)">Readable</div>
	<div style="position:relative"><span style="position:absolute;inset:0;opacity:.2"><i style="display:block;height:100%;background:white"></i></span>Dimmed</div>
	<div style="width:6ch;font:16px monospace">Words wrap</div>
	<div style="position:relative;font:16px monospace">SavHIDEed<span style="position:absolute;inset:0 auto 0 3ch;width:4ch;background:white"></span></div>
	<div style="color:transparent">Invisible<span style="-webkit-text-fill-color:black">Filled</span></div>
	<button onclick="this.textContent=getComputedStyle(document.querySelector('b')).pointerEvents==='none'?'Done':'Changed'">Finish</button>
	<div style="margin-top:120vh">Scrollable</div>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Finish", MaxActions: 1, See: []string{"Done"}, Absent: []string{"Secret", "Invisible"}}}}
	player := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		for _, word := range []string{"Shown", "Error", "Readable", "Dimmed", "Words wrap", "Filled", "Scrollable"} {
			require.Contains(t, in.Screen.Text, word)
		}
		require.NotContains(t, in.Screen.Text, "Secret")
		require.NotContains(t, in.Screen.Text, "Invisible")
		require.NotContains(t, in.Screen.Text, "HIDE")
		require.NotContains(t, in.Screen.Text, "Saved", "occlusion must not concatenate unrelated fragments")
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, player)
	require.True(t, j.Passed, "%+v", j)
}

func TestBrowserSettlingKeepsFailedTrace(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	html := `<!doctype html><button onclick="this.textContent='Still waiting';setTimeout(()=>this.textContent='Saved',750)">Save</button>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Save", MaxActions: 1, See: []string{"Saved"}}}}
	player := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, player)
	require.False(t, j.Passed)
	require.Zero(t, j.Completed)
	require.Len(t, j.Attempts, 1)
	require.Equal(t, "Still waiting", j.Attempts[0].Text)
	require.False(t, j.Attempts[0].Settled)
	require.Contains(t, j.Failure, "did not reach")
}

func TestBrowserRejectsDelayedNavigation(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><button onclick="this.innerText='Saved';setTimeout(()=>location.href='/empty',750)">Save</button>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Save", MaxActions: 1, See: []string{"Saved"}}}}
	p := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.False(t, j.Passed)
	require.Empty(t, j.Error)
	require.Zero(t, j.Completed)
	require.Len(t, j.Attempts, 1)
	require.False(t, j.Attempts[0].Completed)
	require.Contains(t, j.Failure, "left the exported app")
}

func TestBrowserChecksPaintedAnimation(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><style>
	  @keyframes appear {from{opacity:0;transform:scale(.94)} to{opacity:1;transform:none}}
	  p{animation:appear .28s ease-out}
	</style><body>
	<button onclick="document.querySelector('p').hidden=false">Finish</button>
	<p hidden>Solved</p>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Finish", MaxActions: 1, See: []string{"Solved"}}}}
	p := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
	require.Contains(t, j.Attempts[0].Text, "Solved")
}

func TestBrowserUnchangedNativeFieldsDoNotEmitEvents(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<select><option>Only choice</option></select>
	<input type="date" value="2030-03-14">
	<p>Waiting</p>
	<script>
	for (const event of ["input","change"]) {
		document.addEventListener(event, () => { document.querySelector("p").textContent = "Saved"; });
	}
	</script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Save", MaxActions: 2, See: []string{"Saved"}}}}
	p := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "select", ID: 1, Text: "Only choice"}, {Op: "fill", ID: 2, Text: "2030-03-14"}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.Empty(t, j.Error)
	require.False(t, j.Passed, "%+v", j)
	require.Equal(t, 2, j.Ineffective)
	for _, a := range j.Attempts {
		require.Empty(t, a.Problem)
		require.Equal(t, "Waiting", a.Text)
	}
}

func TestBrowserDiscardsEvidenceIfLocationChangesDuringProbe(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte("<body>My tool</body>"), 0600))
	site := artifactServer(dir, "", "export.html")
	defer site.Close()
	tab, cancel := chromedp.NewContext(b.root, chromedp.WithNewBrowserContext())
	defer cancel()
	ctx, stop := context.WithTimeout(tab, 15*time.Second)
	defer stop()
	url := site.URL + "/export.html"
	require.NoError(t, chromedp.Do(ctx, chromedp.Navigate(url)))
	// Force navigation between the screenshot and the final location check
	// without relying on the app being able to intercept the evaluator.
	pixels, text, err := captureExport[string](ctx, url, `(history.replaceState({}, "", "/empty"), "wrong document")`, nil)
	require.ErrorIs(t, err, errLeftApp)
	require.Nil(t, pixels)
	require.Empty(t, text)
}

func TestBrowserRejectsRedirectedOpeningAndWidgetCaptures(t *testing.T) {
	dir := t.TempDir()
	// The opening phone and dark widget navigate away while other views
	// legitimately use query and fragment state in the exported document.
	for file, condition := range map[string]string{
		"export.html": "(max-width: 600px)",
		"widget.html": "(prefers-color-scheme: dark)",
	} {
		html := `<!doctype html><meta name="viewport" content="width=device-width"><body>My tool<script>
        history.replaceState({}, "", "?tab=1#details")
        if (matchMedia("` + condition + `").matches) {
          setTimeout(() => location.replace("/empty"), 100)
        }
        </script>`
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(html), 0600))
	}
	j := &fakeJudge{}
	e := evaluators{br: testBrowser(t), judge: j, suite: &Suite{Judge: &Judging{}}}
	r := &Run{HasWidget: true}
	e.assess(t.Context(), Case{}, dir, r)
	require.Empty(t, j.seen, "never forward redirected content")
	require.Nil(t, r.Judgement)
	require.Len(t, r.Browser.CaptureErrors, 2)
	require.Contains(t, r.Browser.CaptureErrors[0], "phone-light")
	require.Contains(t, r.Browser.CaptureErrors[1], "widget-dark")
	for _, msg := range r.Browser.CaptureErrors {
		require.Contains(t, msg, "left the exported app")
	}
	require.Len(t, r.Browser.Shots, 3)
	for _, shot := range r.Browser.Shots {
		require.FileExists(t, filepath.Join(dir, shot.File))
	}
	for _, file := range []string{"phone-light.png", "widget-dark.png"} {
		require.NoFileExists(t, filepath.Join(dir, file))
	}
	require.Equal(t, statusFail, checkByName(t, r.Checks, "browser_capture").Status)
}
