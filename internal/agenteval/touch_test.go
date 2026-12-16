package agenteval

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestScrollDeadlineCoversEverySwipe(t *testing.T) {
	require.Equal(t, 15*time.Second, (action{Op: "click", ID: 1}).timeout())
	for delta, seconds := range map[int]int{1: 15, -15: 15, 633: 15, -634: 30, 1500: 45, 2000: 60, -2000: 60} {
		a := action{Op: "scroll", Y: &delta}
		require.NoError(t, a.validate())
		require.Equal(t, time.Duration(seconds)*time.Second, a.timeout())
	}
}

func TestBrowserPhoneTouch(t *testing.T) {
	b := testBrowser(t)
	for _, tc := range []struct{ name, meta, layout string }{
		{"responsive", `<meta name="viewport" content="width=device-width">`, "Narrow"},
		{"without viewport tag", "", "Wide"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			html := "<!doctype html>" + tc.meta + `<style>
 body{margin:0}
 button,input {position:fixed;left:60vw;top:30vh;width:30vw;height:10vh;font-size:18px}
 input{top:50vh}
 #pad{position:fixed;inset:85vh 0 0 85vw;background:lime;touch-action:none}
 </style>
 <p>Loading</p><button>Start</button><input aria-label="Name"><div id="pad"></div>
 <script>
 const label=document.querySelector('p'), start=document.querySelector('button')
 const field=document.querySelector('input'), pad=document.querySelector('#pad')
 const mobile=navigator.maxTouchPoints>0 && screen.width===390 && screen.height===844 &&
  devicePixelRatio===2 && screen.orientation.type==='portrait-primary' && matchMedia('(pointer:coarse)').matches
 label.textContent=(mobile?'Phone ':'Desktop ')+(innerWidth===390?'Narrow':'Wide')
 let touched=false
 start.addEventListener('touchstart',event=>{
   if(event.isTrusted) label.textContent='Started'
   event.preventDefault()
 }, {passive:false})
 field.addEventListener('pointerdown',e=>{touched=e.isTrusted && e.pointerType==='touch'})
 field.addEventListener('input',e=>{if(touched && e.isTrusted)label.textContent='Typed '+field.value})
 pad.addEventListener('touchend',e=>{
   if(e.isTrusted) {label.textContent='Finished';pad.style.background='blue'}
 })
 </script>`
			require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
			c := Case{Workflow: []Step{
				{Goal: "Start", MaxActions: 1, See: []string{"Started"}},
				{Goal: "Type", MaxActions: 1, See: []string{"Typed Finch"}},
				{Goal: "Finish", MaxActions: 1, See: []string{"Finished"}},
			}}
			player := playFunc(func(_ context.Context, in observation, shot string) (plan, float64, error) {
				require.Equal(t, 390, in.Screen.Width)
				require.Equal(t, 844, in.Screen.Height)
				switch in.Goal {
				case "Start":
					require.Contains(t, in.Screen.Text, "Phone "+tc.layout)
					assertPhoneCorner(t, shot, false)
					return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
				case "Type":
					return plan{Actions: []action{{Op: "fill", ID: 2, Text: "Finch"}}}, 0, nil
				default:
					x, y := 370, 810
					return plan{Actions: []action{{Op: "click", X: &x, Y: &y}}}, 0, nil
				}
			})
			j := b.play(t.Context(), c, dir, player)
			require.True(t, j.Passed, "%+v", j)
			require.Len(t, j.Attempts, 3)
			assertPhoneCorner(t, filepath.Join(dir, j.Attempts[2].Shot), true)
		})
	}
}

// A fixed pad in the lower right distinguishes the whole visual viewport
// from a 390px crop of a wider layout.
func assertPhoneCorner(t *testing.T, file string, blue bool) {
	t.Helper()
	f, err := os.Open(file)
	require.NoError(t, err)
	defer f.Close()
	img, err := png.Decode(f)
	require.NoError(t, err)
	require.Equal(t, 390, img.Bounds().Dx())
	require.Equal(t, 844, img.Bounds().Dy())
	_, g, b, _ := img.At(385, 840).RGBA()
	if blue {
		require.Greater(t, b, g)
	} else {
		require.Greater(t, g, b)
	}
}

func TestBrowserPhoneScroll(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><meta name="viewport" content="width=device-width">
	<style>body{margin:0;height:5000px}p{position:fixed;inset:0 auto auto 0}#pad{position:fixed;inset:85vh 0 0 85vw;background:lime}</style>
	<p>Top</p><div id="pad"></div>
	<script>
	let touched=false, valid=true, reachedBottom=false
	document.addEventListener('touchmove',e=>{
	  const t=e.touches[0]
	  if(!e.isTrusted || t.clientY<0 || t.clientY>=innerHeight) valid=false
	  touched=true
	},{passive:true})
	document.addEventListener('scroll',()=>{
	  if(!touched || !valid) return
	  if(scrollY>1800) reachedBottom=true
	  const state = scrollY>1800 ? 'Down' : reachedBottom && scrollY<100 ? 'Back' : 'Moving'
	  document.querySelector('p').textContent=state+' '+scrollY
	})
	</script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{
		{Goal: "Down", MaxActions: 1, See: []string{"Down"}},
		{Goal: "Back", MaxActions: 1, See: []string{"Back"}},
	}}
	player := playFunc(func(_ context.Context, in observation, shot string) (plan, float64, error) {
		y := 2000
		if in.Goal == "Back" {
			assertPhoneCorner(t, shot, false)
			y = -2000
		}
		return plan{Actions: []action{{Op: "scroll", Y: &y}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, player)
	require.True(t, j.Passed, "%+v", j)
}

func TestBrowserTinyScrollDoesNotTap(t *testing.T) {
	b := testBrowser(t)
	dir := t.TempDir()
	const html = `<!doctype html><meta name="viewport" content="width=device-width">
	<style>body{height:2000px}button{position:fixed;inset:40%}</style>
	<button>Ready</button>
	<script>
	const button=document.querySelector('button')
	let hit=false
	for(const event of ['touchstart','touchend','pointerdown','click']) button.addEventListener(event,()=>{hit=true;button.textContent='Tapped'})
	document.addEventListener('scroll',()=>{if(!hit) button.textContent='Moved'})
	</script>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
	c := Case{Workflow: []Step{{Goal: "Nudge", MaxActions: 1, See: []string{"Moved"}, Absent: []string{"Tapped"}}}}
	player := playFunc(func(context.Context, observation, string) (plan, float64, error) {
		y := 1
		return plan{Actions: []action{{Op: "scroll", Y: &y}}}, 0, nil
	})
	j := b.play(t.Context(), c, dir, player)
	require.True(t, j.Passed, "%+v", j)
}
