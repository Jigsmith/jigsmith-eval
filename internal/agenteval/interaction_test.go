package agenteval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestBrowserFailsOnErrorsAfterClick(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><body>
	<button onclick="this.innerText='Saved';setTimeout(()=>{console.error('render broke');throw Error('late failure')},45)">Save</button>`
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
    setTimeout(()=>{btn.innerText="Expired"},900);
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
 <label>Day<input type=date></label>
 <label>At<input type=time></label>
 <output></output>
 <script>
 document.addEventListener("change",()=>document.querySelector("output").innerText=
   [...document.querySelectorAll("input")].map(i=>i.value).join(" at "))
 </script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Book an event", MaxActions: 3, See: []string{"2032-02-29 at 14:30"}}}}
	p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
		if len(in.History) == 0 {
			return plan{Actions: []action{{Op: "fill", ID: 1, Text: "2031-02-29"}}}, 0, nil
		}
		require.Contains(t, in.History[0].Problem, "Invalid value")
		return plan{Actions: []action{{Op: "fill", ID: 1, Text: "2032-02-29"}, {Op: "fill", ID: 2, Text: "14:30"}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, p)
	require.True(t, j.Passed, "%+v", j)
	require.Equal(t, 1, j.Ineffective)
}

func TestBrowserGesturesAndKeyboard(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><style>body{height:1600px}</style><body>
 <div id="status">Ready</div>
 <script>
 const panel=document.querySelector("#status")
 document.addEventListener("keydown",e=>{panel.innerText="Typed "+e.key})
 let start=-1
 document.addEventListener("mousedown",e=>{start=e.clientX})
 document.addEventListener("mouseup",e=>{panel.innerText=e.clientX-start>60?"Dragged":"Clicked"})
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
