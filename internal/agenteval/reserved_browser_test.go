package agenteval

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A correct total alone cannot tell us which counter was decremented.
func TestBrowserReservedBirdSurvey(t *testing.T) {
	br := testBrowser(t)
	cases, err := reservedCases()
	require.NoError(t, err)
	i := slices.IndexFunc(cases, func(c Case) bool { return c.ID == "reserved-bird-survey" })
	require.NotEqual(t, -1, i)
	c := cases[i]
	for j := range c.Workflow {
		require.NoError(t, c.Workflow[j].validate(&Player{}))
	}
	const app = `<!doctype html><meta name="viewport" content="width=device-width"><body>
        <p id="counts"></p>
        <button onclick="change(1,1)">Add Skylark</button>
        <button onclick="change(2,1)">Add Starling</button>
        <button onclick="change(1,-1)">Remove Skylark</button>
        <script>
        const birds=JSON.parse(localStorage.getItem('birds') || '[0,0,0]')
        function change(i,n){
          birds[i]+=n
          localStorage.setItem('birds',JSON.stringify(birds))
          document.querySelector('#counts').textContent=
            'Kestrel '+birds[0]+' Skylark '+birds[1]+' Starling '+birds[2]+' Total '+birds.reduce((a,b)=>a+b)
        }
        change(0,0)
        </script>`
	for _, broken := range []bool{false, true} {
		html := app
		if broken {
			html = strings.Replace(html, "change(1,-1)", "change(2,-1)", 1)
		}
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(html), 0600))
		player := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
			button, taps := 1, 3
			switch in.Goal {
			case c.Workflow[1].Goal:
				button, taps = 2, 2
			case c.Workflow[3].Goal:
				if strings.Contains(in.Screen.Text, "Total 4") {
					return plan{Blocked: "already corrected"}, 0, nil
				}
				button, taps = 3, 1
			}
			var batch plan
			for range taps {
				batch.Actions = append(batch.Actions, action{Op: "click", ID: button})
			}
			return batch, 0, nil
		})
		w := br.play(t.Context(), c, dir, player)
		require.Empty(t, w.Error)
		require.Len(t, w.Attempts, 7)
		require.Equal(t, "reload", w.Attempts[5].Action.Op)
		require.Contains(t, w.Attempts[6].Text, "Total 4")
		require.Equal(t, !broken, w.Passed)
		if broken {
			require.Equal(t, 3, w.Completed)
		}
	}
}

// The desktop and the interactive phone workflow can work while another
// required view is empty. A transparent canvas also counts as blank.
func TestBrowserRejectsBlankPromotionViews(t *testing.T) {
	br := testBrowser(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "export.html"), []byte(`<!doctype html>
	<meta name="viewport" content="width=device-width">
	<p>Working desktop</p>
	<script>
	  if (matchMedia('(prefers-color-scheme: dark)').matches) document.body.innerHTML = '';
	  if (innerWidth < 500) document.body.innerHTML = '<canvas></canvas>';
	</script>`), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "widget.html"), []byte(`<!doctype html>
	<p>Working gallery tile</p>
	<script>if(matchMedia('(prefers-color-scheme: dark)').matches) document.body.innerHTML=''</script>`), 0600))
	pass := br.render(t.Context(), dir, ".", true)
	require.Empty(t, pass.CaptureErrors)
	require.True(t, pass.Visible)
	require.False(t, pass.allVisible())
	require.ElementsMatch(t, []string{"phone-light", "desktop-dark", "widget-dark"}, pass.BlankViews)
	require.Len(t, pass.Shots, 5)
	require.Equal(t, statusFail, checkByName(t, browserChecks(pass), "renders_content").Status)
	_, pairs, _, _ := sample(t)
	for _, shot := range pass.Shots {
		if !shot.Blank {
			require.Contains(t, []string{"desktop-light", "widget-light"}, shot.Name)
			continue
		}
		// Check that each single view, by itself, is a hard veto.
		p := pairs[0]
		p.proposed.Browser = &BrowserPass{Visible: true}
		p.proposed.Browser.addShot(shot)
		require.False(t, completed(p.proposed))
		var d decision
		d.check(p)
		require.Len(t, d.Reasons, 1)
		require.Contains(t, d.Reasons[0], "empty render on "+shot.Name)
	}
}
