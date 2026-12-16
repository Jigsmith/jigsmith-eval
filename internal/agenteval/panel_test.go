package agenteval

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPanelRequiresDistinctModelFamilies(t *testing.T) {
	gpt := VisualJudge{Family: "gpt", Provider: "openai", Model: "gpt-4.1"}
	claude := VisualJudge{Family: "claude", Provider: "anthropic", Model: "claude-sonnet-4-5"}
	require.NoError(t, validatePanel([]VisualJudge{gpt, claude}))
	for _, configs := range [][]VisualJudge{
		nil, {gpt}, {gpt, gpt},
		{gpt, {Family: "gpt", Provider: "other", Model: "openai/gpt-5"}},
		{gpt, {Family: "foo", Provider: "other", Model: "OpenAI/GPT-4.1:latest"}},
		{gpt, {Family: "foo", Provider: "other", Model: "OpenAI/GPT-5-flash"}},
		{claude, {Family: "foo", Provider: "other", Model: "us.anthropic.claude-opus-4-5"}},
		{{Family: "a", Provider: "one", Model: "Other"}, {Family: "b", Provider: "two", Model: "vendor/other:latest"}},
		{claude, {Provider: "test", Model: "missing-family"}},
		{claude, {Family: "mock", Provider: "exhibit-mock", Model: "script"}},
	} {
		require.Error(t, validatePanel(configs), "%+v", configs)
	}
}

func TestPanelVoteRequiresClearChoiceAndCorrectImageCode(t *testing.T) {
	for _, choice := range []string{"A", "B", "tie"} {
		winner, reason, err := parseVote(fmt.Sprintf(`{"winner":"%s","reason":" Clear labels ","code":"0169"}`, choice), "0169")
		require.NoError(t, err)
		require.Equal(t, choice, winner)
		require.Equal(t, "Clear labels", reason)
	}
	for _, raw := range []string{
		"unavailable", "null", "", `{"winner":"A","reason":"ok"}`,
		`{"winner":"B","reason":"ok","code":"0168"}`,
		`{"winner":"A","reason":" ","code":"0169"}`,
		`{"winner":"proposed","reason":"ok","code":"0169"}`,
		`{"winner":"A","winner":"B","reason":"ok","code":"0169"}`,
		`{"winner":"A","reason":"ok","code":"0169"}{}`,
		`{"winner":"A","reason":"ok","code":"0169","extra":"more"}`,
		`{"winner":"A","reason":"ok","code":169}`,
	} {
		winner, _, err := parseVote(raw, "0169")
		require.Error(t, err, raw)
		require.Empty(t, winner)
	}
}

func panelRuns(t *testing.T) (string, Case, *Run, *Run) {
	t.Helper()
	dir := t.TempDir()
	c := Case{ID: "secret-case", Prompt: "Make a clock", Followups: []string{"Add seconds"}, Requirements: []string{"hidden-check"}, Workflow: []Step{{Goal: "hidden-goal"}}}
	run := func(variant string, value byte) *Run {
		r := &Run{Variant: variant, Case: c.ID, Dir: "runs/" + variant, Repetition: 1, Reply: "hidden-reply", Browser: &BrowserPass{}}
		r.Journey = &Journey{Passed: true, Completed: 1, Total: 1, Attempts: []attempt{{Step: 1, Completed: true, Settled: true, Shot: "interaction-001.png", Text: "hidden-trace"}}}
		require.NoError(t, os.MkdirAll(filepath.Join(dir, r.Dir), 0700))
		for i, name := range []string{"desktop-light", "phone-light", "interaction-001"} {
			file := r.Dir + "/" + name + ".png"
			view := []image.Point{image.Pt(1280, 800), image.Pt(780, 1688), image.Pt(390, 844)}[i]
			img := image.NewGray(image.Rectangle{Max: view})
			img.Pix[0] = value
			var buf bytes.Buffer
			require.NoError(t, png.Encode(&buf, img))
			require.NoError(t, os.WriteFile(filepath.Join(dir, file), buf.Bytes(), 0600))
			if i < 2 {
				r.Browser.Shots = append(r.Browser.Shots, Shot{Name: name, File: file})
			}
		}
		return r
	}
	return dir, c, run("hidden-baseline", 1), run("hidden-proposed", 2)
}

func TestPanelRejectsMissingCorruptAndMismatchedEvidence(t *testing.T) {
	dir, c, a, b := panelRuns(t)
	tmp := t.TempDir()
	check := func() {
		t.Helper()
		_, _, err := panelImages(dir, tmp, c, a, b, "A")
		require.Error(t, err)
	}
	b.Journey.Passed = false
	files, _, err := panelImages(dir, tmp, c, a, b, "A")
	require.NoError(t, err)
	require.Len(t, files, 4, "don't compare different workflow states")
	b.Journey.Passed = true
	b.Journey.Attempts[0].Settled = false
	_, _, err = panelImages(dir, tmp, c, a, b, "A")
	require.ErrorContains(t, err, "missing settled final workflow evidence")
	b.Journey.Attempts[0].Settled = true
	b.Journey.Attempts[0].Shot = "../escaped.png"
	check()
	b.Journey.Attempts[0].Shot = "interaction-001.png"
	b.Browser.Shots[0].File = a.Browser.Shots[0].File
	check()
	b.Browser.Shots[0].File = b.Dir + "/desktop-light.png"
	name := filepath.Join(dir, b.Dir, "interaction-001.png")
	require.NoError(t, os.Remove(name))
	check()
	require.NoError(t, os.WriteFile(name, []byte("not a screenshot"), 0600))
	check()
	require.NoError(t, os.Remove(name))
	require.NoError(t, os.Symlink(filepath.Join(tmp, "A-3.png"), name))
	check()
}

func TestPanelPiComparison(t *testing.T) {
	dir, c, a, b := panelRuns(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	pi := filepath.Join(dir, "pi")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
test "$PWD" = "$HOME"
test -z "${BUILDER_KEY:-}"
test "$VISION_KEY" = "test-vision-credential"
for arg in "$@"; do printf '%%s\n' "$arg"; done >"${0%%/*}/args"
exec %q -test.run '^TestPanelPiDouble$' -- --panel-double "$@"
`, exe)
	require.NoError(t, os.WriteFile(pi, []byte(script), 0700))
	t.Setenv("BUILDER_KEY", "hidden-builder-key")
	opt := Options{PiBin: pi, info: &adapterInfo{ProviderEnv: map[string]string{"one": "VISION_KEY", "two": "OTHER_KEY"}}}
	configs := []VisualJudge{
		{Family: "gpt", Provider: "one", Model: "gpt-4.1", APIKeyEnv: "TEST_OVERRIDE", Thinking: "low"},
		{Family: "claude", Provider: "two", Model: "claude-sonnet-4-5"},
	}
	opt.Env = panelKeyLookup(map[string]string{"TEST_OVERRIDE": "test-vision-credential"})
	_, err = newPanel(opt, configs)
	require.ErrorContains(t, err, "OTHER_KEY")
	opt.Env = panelKeyLookup(map[string]string{"TEST_OVERRIDE": "test-vision-credential", "OTHER_KEY": "hidden-other-key"})
	panel, err := newPanel(opt, configs)
	require.NoError(t, err)
	require.Len(t, panel, 2)
	v, err := panel[0].Compare(t.Context(), c, dir, a, b)
	require.NoError(t, err)
	require.Equal(t, "gpt", v.Family)
	require.Equal(t, "one", v.Provider)
	require.Equal(t, "gpt-4.1", v.Model)
	require.Equal(t, "A is clearer", v.Reason)
	require.Equal(t, 0.002, v.CostUSD)
	require.Equal(t, 1, v.Calls)
	require.Equal(t, []JudgeSource{{Provider: "one", Model: "gpt-4.1"}}, v.Reported)
	require.NoError(t, validateSavedVote(v, configs[0], c, dir, a, b))
	require.Error(t, validateSavedVote(v, configs[1], c, dir, a, b))
	altered := v
	altered.Reported = []JudgeSource{{Provider: "two", Model: "gpt-4.1"}}
	require.ErrorContains(t, validateSavedVote(altered, configs[0], c, dir, a, b), "provider")
	altered.Reported = []JudgeSource{{Provider: "one", Model: "fallback"}}
	require.ErrorContains(t, validateSavedVote(altered, configs[0], c, dir, a, b), "model")
	altered = v
	altered.Winner = "tie"
	require.Error(t, validateSavedVote(altered, configs[0], c, dir, a, b))
	altered = v
	altered.OriginalSide = "unknown"
	require.Error(t, validateSavedVote(altered, configs[0], c, dir, a, b))
	require.Equal(t, map[string]string{"A": "original", "B": "proposed"}[v.OriginalSide], v.Winner)
	require.Len(t, v.Evidence, 6)
	require.Equal(t, v.OriginalSide == "A", strings.HasPrefix(v.Evidence[0].File, a.Dir+"/"))
	for _, item := range v.Evidence {
		img, err := os.ReadFile(filepath.Join(dir, item.File))
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(img)), item.SHA256)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "args"))
	require.NoError(t, err)
	for _, s := range []string{"--no-tools", "--no-context-files", "Make a clock", "Add seconds", "gpt-4.1", "--thinking", "low", "A-1.png", "A-3.png", "B-3.png", "card.png"} {
		require.Contains(t, string(raw), s)
	}
	for _, s := range []string{"hidden-", "secret-case", "interaction-001", "desktop-light", "test-vision-credential"} {
		require.NotContains(t, string(raw), s)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if file, ok := strings.CutPrefix(line, "@"); ok {
			require.NoFileExists(t, file)
		}
	}
	// A fallback can return a fully valid comparison and read the code.
	// Reject it before the format retry, retaining its reported cost.
	fallback := strings.Replace(script, "--panel-double", "--panel-double --fallback", 1)
	require.NoError(t, os.WriteFile(pi, []byte(fallback), 0700))
	rejected, err := panel[0].Compare(t.Context(), c, dir, a, b)
	require.ErrorContains(t, err, "Pi reported visual judge model")
	require.Equal(t, 1, rejected.Calls)
	require.Equal(t, 0.002, rejected.CostUSD)
	require.Empty(t, rejected.Winner)
	require.Equal(t, []JudgeSource{{Provider: "one", Model: "fallback"}}, rejected.Reported)

	// Neither an aborted completion nor a failing subprocess can cast a
	// vote, even if stdout contains a valid choice, identity and image code.
	for _, tc := range []struct{ script, want string }{
		{strings.Replace(script, "--panel-double", "--panel-double --aborted", 1), "aborted"},
		{strings.Replace(script, "exec ", "", 1) + "exit 1\n", "exit status 1"},
	} {
		require.NoError(t, os.WriteFile(pi, []byte(tc.script), 0700))
		vote, err := panel[0].Compare(t.Context(), c, dir, a, b)
		require.ErrorContains(t, err, tc.want)
		require.Equal(t, 1, vote.Calls)
		require.InDelta(t, 0.002, vote.CostUSD, 1e-10)
		require.Empty(t, vote.Winner)
	}

	// Make the first response malformed. Check that Pi receives the same
	// attachments both times, including the same card.
	retry := `#!/bin/sh
set -eu
for arg in "$@"; do
    case "$arg" in @*) cat "${arg#@}";; esac
done >"${0%/*}/current"
if [ ! -f "${0%/*}/first" ]; then
    cp "${0%/*}/current" "${0%/*}/first"
    echo '{"type":"message_end","message":{"role":"assistant","content":"unavailable","usage":{"cost":{"total":0.001}}}}'
    exit 0
fi
cmp "${0%/*}/first" "${0%/*}/current"
` + script
	require.NoError(t, os.WriteFile(pi, []byte(retry), 0700))
	retried, err := panel[0].Compare(t.Context(), c, dir, a, b)
	require.NoError(t, err)
	require.Equal(t, 2, retried.Calls)
	require.Equal(t, []JudgeSource{{}, {Provider: "one", Model: "gpt-4.1"}}, retried.Reported)
	require.InDelta(t, 0.003, retried.CostUSD, 1e-10)
	require.NoError(t, validateSavedVote(retried, configs[0], c, dir, a, b))

	for _, failure := range []struct {
		reply string
		calls int
	}{
		{`{"role":"assistant","content":"unclear"}`, 2},
		{`{"role":"assistant","provider":"fallback","content":"unclear"}`, 1},
		{`{"role":"assistant","model":"fallback","content":"unclear"}`, 1},
		{`{"role":"assistant","provider":false,"content":"unclear"}`, 1},
		{`{"role":"assistant","model":null,"content":"unclear"}`, 1},
		{`{"role":"assistant","stopReason":"error","errorMessage":"offline"}`, 1},
	} {
		script := "#!/bin/sh\necho '{\"type\":\"message_end\",\"message\":" + failure.reply + "}'\n"
		require.NoError(t, os.WriteFile(pi, []byte(script), 0700))
		bad, err := panel[0].Compare(t.Context(), c, dir, a, b)
		require.Error(t, err)
		require.Empty(t, bad.Winner)
		require.Equal(t, failure.calls, bad.Calls)
	}

	// A valid PNG from the wrong run must invalidate the saved result.
	replacement, err := os.ReadFile(filepath.Join(dir, a.Dir, "phone-light.png"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, b.Dir, "phone-light.png"), replacement, 0600))
	require.ErrorContains(t, validateSavedVote(v, configs[0], c, dir, a, b), "changed")

}

func panelKeyLookup(values map[string]string) func(string) string {
	return func(k string) string { return values[k] }
}

// The fake Pi child reads the visual check from the attached PNG. Its only
// inputs are the same arguments and environment seen by the real process.
func TestPanelPiDouble(t *testing.T) {
	if !slices.Contains(os.Args, "--panel-double") {
		return
	}
	var files []string
	for _, arg := range os.Args {
		if file, ok := strings.CutPrefix(arg, "@"); ok {
			require.FileExists(t, file)
			files = append(files, file)
		}
	}
	require.Len(t, files, 7)
	raw, err := os.ReadFile(files[6])
	require.NoError(t, err)
	img, err := png.Decode(bytes.NewReader(raw))
	require.NoError(t, err)
	var code string
	for i := range 4 {
		var glyph [7]string
		for y := range glyph {
			for x := range 5 {
				p, _, _, _ := img.At((2+7*i+x)*cardScale+1, (2+y)*cardScale+1).RGBA()
				if p == 0 {
					glyph[y] += "1"
				} else {
					glyph[y] += "0"
				}
			}
		}
		index := slices.Index(cardDigits[:], glyph)
		require.GreaterOrEqual(t, index, 0)
		code += fmt.Sprint(index)
	}
	model := "gpt-4.1"
	if slices.Contains(os.Args, "--fallback") {
		model = "fallback"
	}
	reason := "stop"
	if slices.Contains(os.Args, "--aborted") {
		reason = "aborted"
	}
	fmt.Printf(`{"type":"message_end","message":{"role":"assistant","stopReason":"%s","provider":"one","model":"%s","content":"{\"winner\":\"A\",\"reason\":\"A is clearer\",\"code\":\"%s\"}","usage":{"cost":{"total":0.002}}}}`+"\n", reason, model, code)
}
