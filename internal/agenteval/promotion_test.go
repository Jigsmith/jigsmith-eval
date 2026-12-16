package agenteval

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Exercise the real evolution checkpoint and the hand-off to promote. Only
// the builder, browser outputs and votes are substituted.
func frozenStudy(t *testing.T) (*study, Options) {
	t.Helper()
	return frozenStudyWithRole(t, "test role")
}

func frozenStudyWithRole(t *testing.T, role string, extensions ...string) (*study, Options) {
	t.Helper()
	s, opt, search := testSearch(t)
	opt.info.Role = role
	s.Variants[0] = Variant{Name: "baseline", Provider: "opencode-go", Model: "deepseek-v4.1-flash", Thinking: "low", Extensions: extensions}
	opt.info.Digest = "test-adapter"
	run := func(_ context.Context, round *Suite, o Options) (*Results, error) {
		res := &Results{Cases: round.Cases}
		for _, v := range round.Variants {
			prompt, err := variantRolePrompt(round, v, o.info.Role)
			require.NoError(t, err)
			res.Variants = append(res.Variants, VariantRecord{Variant: v, SystemPrompt: prompt + "\n\nSession rules."})
			score := 1.0
			if v.Name == "control" {
				score = 0.5
			}
			for _, c := range round.Cases {
				for rep := 1; rep <= o.Repetitions; rep++ {
					res.Runs = append(res.Runs, &Run{Case: c.ID, Variant: v.Name, Repetition: rep, SourceSize: 100, Checks: []Check{pass("test", "")}, Consistency: &Consistency{Score: score}})
				}
			}
		}
		return res, writeJSON(filepath.Join(o.OutDir, "results.json"), res)
	}
	require.NoError(t, evolve(t.Context(), s, opt, search, run))
	p := Promotion{SearchDir: opt.OutDir, Config: "../../evals/reserved/promotion.yaml"}
	st, err := p.plan(3)
	require.NoError(t, err)
	opt.OutDir = filepath.Join(st.search, "promotion")
	opt.Repetitions = 3
	opt.Log = io.Discard
	return st, opt
}

type fixedJudge struct {
	cfg    VisualJudge
	winner string
}

func (j fixedJudge) Compare(context.Context, Case, string, *Run, *Run) (Vote, error) {
	if j.winner == "" {
		return Vote{}, errors.New("judge offline")
	}
	return Vote{Family: j.cfg.Family, Provider: j.cfg.Provider, Model: j.cfg.Model, Winner: j.winner, Reason: "The labels fit", Calls: 1, CostUSD: 0.01}, nil
}

func testPanel(st *study, winner string) []visualJudge {
	var panel []visualJudge
	for _, j := range st.judges {
		panel = append(panel, fixedJudge{j, winner})
	}
	return panel
}

func runMatrix(_ context.Context, s *Suite, _ Options) (*Results, error) { return trialMatrix(s), nil }

func TestOnlySuccessfulPromotionReplacesSelected(t *testing.T) {
	for _, tc := range []struct {
		vote string
		harm bool
		want string
	}{
		{"proposed", false, "promote"}, {"tie", false, "inconclusive"}, {"", true, "blocked"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			st, opt := frozenStudy(t)
			selected := filepath.Join(st.search, "selected.md")
			data, err := os.ReadFile(selected)
			require.NoError(t, err)
			require.Equal(t, st.n.original+"\n", string(data))
			run := func(_ context.Context, s *Suite, o Options) (*Results, error) {
				require.Equal(t, 3, o.Repetitions)
				require.Equal(t, 32, len(s.Cases))
				require.Equal(t, st.n.prompts, o.promotion.prompts)
				require.Equal(t, "original", s.Variants[0].Name)
				require.Equal(t, "proposed", s.Variants[1].Name)
				for i, v := range s.Variants {
					role, err := variantRolePrompt(s, v, "")
					require.NoError(t, err)
					require.Equal(t, []string{st.n.original, st.n.proposed}[i], role)
				}
				res := trialMatrix(s)
				if tc.harm {
					res.Runs[1].Process.ToolCalls["set_home_widget"] = 1
				}
				return res, nil
			}
			d, err := st.execute(t.Context(), opt, false, run, testPanel(st, tc.vote))
			require.NoError(t, err)
			require.Equal(t, tc.want, d.Outcome)
			if tc.harm {
				require.Zero(t, d.Cost)
				require.NoDirExists(t, filepath.Join(opt.OutDir, "votes"))
				data, err := os.ReadFile(filepath.Join(opt.OutDir, "decision.json"))
				require.NoError(t, err)
				require.NotContains(t, string(data), "net_win")
				require.NotContains(t, string(data), "visual_contribution")
				require.Contains(t, string(data), "completion_delta")
			} else {
				require.InDelta(t, 1.92, d.Cost, 0.000001)
			}
			require.FileExists(t, filepath.Join(opt.OutDir, "decision.md"))
			var saved decision
			require.NoError(t, readJSON(filepath.Join(opt.OutDir, "decision.json"), &saved))
			require.Equal(t, d, &saved)
			expected, id := st.n.original, "control"
			if tc.want == "promote" {
				expected, id = st.n.proposed, st.n.history.Nominee
			}
			require.Equal(t, id, loadHistory(t, st.search).Recommendation)
			data, err = os.ReadFile(selected)
			require.NoError(t, err)
			require.Equal(t, expected+"\n", string(data))
			// Even an inconclusive decision is final. A resume must never
			// spend more on builders or allow a judge to change a vote.
			resumed, err := st.recoverDecision(opt.OutDir)
			require.NoError(t, err)
			require.Equal(t, d, resumed)
			_, err = st.execute(t.Context(), opt, false, run, testPanel(st, "proposed"))
			require.ErrorContains(t, err, "fresh directory")
		})
	}
}

func TestPromotionKeepsAdapterRoleNewlines(t *testing.T) {
	const base = "adapter role\n\n"
	st, opt := frozenStudyWithRole(t, base)
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(st.search, path))
		require.NoError(t, err)
		return string(b)
	}
	challenger := read("challenger.md")
	require.Equal(t, base+"\n", read("selected.md"))
	require.Equal(t, base+"\n\n"+st.n.history.Validation.Ranked[0].suffix()+"\n", challenger)
	require.Equal(t, "adapter role\n\nSession rules.", st.n.prompts[0])

	d, err := st.execute(t.Context(), opt, false, runMatrix, testPanel(st, "proposed"))
	require.NoError(t, err)
	require.Equal(t, "promote", d.Outcome)
	require.Equal(t, base+"\n", read("promotion/original.md"))
	require.Equal(t, challenger, read("promotion/proposed.md"))
	require.Equal(t, challenger, read("selected.md"))
	require.NoError(t, os.Remove(filepath.Join(st.search, "selected.md")))
	require.NoError(t, Promote(t.Context(), opt, Promotion{
		SearchDir: st.search, Config: "../../evals/reserved/promotion.yaml", Resume: true,
	}))
	require.Equal(t, challenger, read("selected.md"))
}

func TestPromotionChecksExtensionContents(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "first.ts"), filepath.Join(dir, "second.ts")
	write := func(path, source string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(source), 0600))
	}
	write(a, "first")
	write(b, "second")
	st, opt := frozenStudyWithRole(t, "base", a, b)
	p := Promotion{SearchDir: st.search, Config: "../../evals/reserved/promotion.yaml", DryRun: true}
	require.NoError(t, Promote(t.Context(), opt, p))
	write(b, "edited")
	require.ErrorContains(t, Promote(t.Context(), opt, p), "extension")
	require.ErrorContains(t, st.freeze(opt, false), "extension")
	require.NoDirExists(t, opt.OutDir)
	write(b, "second")
	require.NoError(t, Promote(t.Context(), opt, p))

	// Older searches cannot verify search-time files. Once frozen, even
	// those comparisons must reject a changed extension on resume.
	legacy := loadHistory(t, st.search)
	legacy.ExtensionDigests = nil
	require.NoError(t, legacy.save(st.search))
	write(a, "legacy version")
	older, err := p.plan(3)
	require.NoError(t, err)
	require.NoError(t, older.freeze(opt, false))
	write(a, "new version")
	p.Resume = true
	require.ErrorContains(t, Promote(t.Context(), opt, p), "inputs differ")
	require.ErrorContains(t, older.freeze(opt, true), "inputs differ")
}

func TestPromotionRejectsChangedEvidenceAndSettings(t *testing.T) {
	st, opt := frozenStudy(t)
	p := Promotion{SearchDir: st.search, Config: "../../evals/reserved/promotion.yaml", DryRun: true}
	var log bytes.Buffer
	opt.Log = &log
	require.NoError(t, Promote(t.Context(), opt, p))
	require.Contains(t, log.String(), "192 builds")
	require.NoDirExists(t, opt.OutDir)
	_, err := p.plan(2)
	require.ErrorContains(t, err, "at least")
	_, err = st.execute(t.Context(), opt, false, runMatrix, testPanel(st, ""))
	require.ErrorContains(t, err, "judge offline")
	require.NoFileExists(t, filepath.Join(opt.OutDir, "decision.json"))
	require.Equal(t, "control", loadHistory(t, st.search).Recommendation)
	p.Resume = true
	preflight := Options{Repetitions: 4, Env: func(string) string { t.Fatal("unexpected credential lookup"); return "" }}
	require.ErrorContains(t, Promote(t.Context(), preflight, p), "inputs differ")
	preflight.Repetitions = 3
	require.NoError(t, Promote(t.Context(), preflight, p))
	require.NoFileExists(t, filepath.Join(opt.OutDir, "decision.json"))
	different, err := p.plan(4)
	require.NoError(t, err)
	_, err = different.execute(t.Context(), opt, true, runMatrix, testPanel(st, "proposed"))
	require.ErrorContains(t, err, "inputs differ")
	same, err := p.plan(3)
	require.NoError(t, err)
	_, err = same.execute(t.Context(), opt, true, runMatrix, testPanel(st, "proposed"))
	require.NoError(t, err)
	h := loadHistory(t, st.search)
	dir := filepath.Join(st.search, h.Validation.Directory)
	require.NoError(t, os.WriteFile(filepath.Join(dir, h.Nominee+".md"), []byte("different role"), 0600))
	_, err = p.plan(3)
	require.ErrorContains(t, err, "frozen roles")
}

func TestTrainingCannotReadReservedCases(t *testing.T) {
	s, opt, search := testSearch(t)
	cases, err := reservedCases()
	require.NoError(t, err)
	var followup string
	for _, c := range cases {
		if len(c.Followups) > 0 {
			followup = c.Followups[0]
			break
		}
	}
	require.NotEmpty(t, followup)
	for _, c := range []Case{
		{ID: "reply", Prompt: "Ask me first", QuestionReply: "  " + strings.ToUpper(followup)},
		{ID: "exposed", Prompt: followup},
		{ID: cases[0].ID, Prompt: "Different request"},
		{ID: "copied", Prompt: " \n" + strings.ToUpper(cases[0].Prompt)},
		{ID: "copied", Prompt: "Benign", Followups: []string{cases[1].Prompt}},
	} {
		s.Cases[0] = c
		_, err := RunSuite(t.Context(), s, opt)
		require.ErrorContains(t, err, "reserved for promotion")
		search.TrainOnly = true
		require.ErrorContains(t, Evolve(t.Context(), s, opt, search), "reserved for promotion")
		require.NoFileExists(t, filepath.Join(opt.OutDir, "evolution.json"))
	}
	s.Cases[0] = Case{ID: "unrelated", Prompt: "Ask me first"}
	s.Defaults.QuestionReply = cases[0].Prompt
	_, err = RunSuite(t.Context(), s, opt)
	require.ErrorContains(t, err, "default question reply is reserved")
	require.ErrorContains(t, Evolve(t.Context(), s, opt, search), "default question reply is reserved")
}

func TestPromotionReusesCompletedFailures(t *testing.T) {
	dir := t.TempDir()
	c := Case{ID: "task"}
	r := &Run{Dir: "r", Variant: "original", Case: c.ID, Repetition: 1}
	require.NoError(t, os.Mkdir(filepath.Join(dir, r.Dir), 0700))
	for _, name := range []string{"artifact.html", "export.html", "events.jsonl"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, r.Dir, name), []byte("original bytes"), 0600))
	}
	require.NoError(t, saveBuild(filepath.Join(dir, r.Dir), r))
	saved := *r
	saved.Journey = &Journey{Failure: "could not edit"}
	require.NoError(t, writeJSON(filepath.Join(dir, r.Dir, "run.json"), saved))
	e := evaluators{}
	done, err := e.resumeTrial(t.Context(), c, dir, r)
	require.NoError(t, err)
	require.True(t, done)
	require.Equal(t, &saved, r)
	require.NoError(t, os.WriteFile(filepath.Join(dir, r.Dir, "export.html"), []byte("edited"), 0600))
	_, err = e.resumeTrial(t.Context(), c, dir, r)
	require.ErrorContains(t, err, "changed build")
	r.Variant = "proposed"
	_, err = e.resumeTrial(t.Context(), c, dir, r)
	require.ErrorContains(t, err, "wrong checkpoint")
}

type recordedJudge Vote

func (j recordedJudge) Compare(context.Context, Case, string, *Run, *Run) (Vote, error) {
	return Vote(j), nil
}

func TestInterruptedPanelReusesTheSameVoteAndScreenshots(t *testing.T) {
	dir, c, a, b := panelRuns(t)
	a.Browser.Visible, b.Browser.Visible = true, true
	opt := Options{OutDir: dir, Log: io.Discard}
	st := &study{judges: []VisualJudge{
		{Family: "gpt", Provider: "one", Model: "gpt-4.1"},
		{Family: "claude", Provider: "two", Model: "claude-sonnet-4-5"},
	}}
	pairs := []pair{{c, a, b}}
	judge := func(i int, side string) recordedJudge {
		_, evidence, err := panelImages(dir, "", c, a, b, side)
		require.NoError(t, err)
		cfg := st.judges[i]
		return recordedJudge{Family: cfg.Family, Provider: cfg.Provider, Model: cfg.Model, OriginalSide: side, Choice: "A",
			Winner: voteWinner("A", side), Reason: "Clearer on mobile", Evidence: evidence, Calls: 1}
	}
	first, second := judge(0, "A"), judge(1, "B")
	_, err := st.collect(t.Context(), opt, pairs, []visualJudge{first, fixedJudge{}})
	require.ErrorContains(t, err, "judge offline")

	// Only the second judge comes back online. The first vote must survive.
	got, err := st.collect(t.Context(), opt, pairs, []visualJudge{fixedJudge{}, second})
	require.NoError(t, err)
	require.Equal(t, [][]Vote{{Vote(first), Vote(second)}}, got)
	got, err = st.collect(t.Context(), opt, pairs, testPanel(st, ""))
	require.NoError(t, err)
	require.Equal(t, [][]Vote{{Vote(first), Vote(second)}}, got)

	replacement, err := os.ReadFile(filepath.Join(dir, a.Dir, "phone-light.png"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, b.Dir, "phone-light.png"), replacement, 0600))
	_, err = st.collect(t.Context(), opt, pairs, testPanel(st, "proposed"))
	require.ErrorContains(t, err, "visual evidence changed")
}

func TestPromotionRepairsInterruptedFinalization(t *testing.T) {
	st, opt := frozenStudy(t)
	p := Promotion{SearchDir: st.search, Config: "../../evals/reserved/promotion.yaml"}
	// Stop immediately after committing the outcome, before publication.
	blockReport := filepath.Join(opt.OutDir, "decision.md")
	run := func(ctx context.Context, s *Suite, o Options) (*Results, error) {
		require.NoError(t, os.Mkdir(blockReport, 0700))
		return runMatrix(ctx, s, o)
	}
	_, err := st.execute(t.Context(), opt, false, run, testPanel(st, "proposed"))
	require.Error(t, err)
	require.NoError(t, os.Remove(blockReport))
	require.FileExists(t, filepath.Join(opt.OutDir, "decision.json"))
	require.Equal(t, "control", loadHistory(t, st.search).Recommendation)
	selected := filepath.Join(st.search, "selected.md")

	// The next attempt reaches the history write but the role export fails.
	require.NoError(t, os.Mkdir(selected+".tmp", 0700))
	next, err := p.plan(3)
	require.NoError(t, err)
	_, err = next.recoverDecision(opt.OutDir)
	require.Error(t, err)
	require.Equal(t, st.n.history.Nominee, loadHistory(t, st.search).Recommendation)
	data, err := os.ReadFile(selected)
	require.NoError(t, err)
	require.Equal(t, st.n.original+"\n", string(data))
	require.NoError(t, os.Remove(selected+".tmp"))

	// No runner or judges are available. Only the committed decision is used.
	next, err = p.plan(3)
	require.NoError(t, err)
	p.Resume = true
	var log bytes.Buffer
	offline := Options{Log: &log, Repetitions: 3, Adapter: "/missing/adapter", PiBin: "/missing/pi", Chromium: "off", Env: func(string) string { t.Fatal("unexpected credential lookup"); return "" }}
	p.DryRun = true
	require.NoError(t, Promote(t.Context(), offline, p))
	data, err = os.ReadFile(selected)
	require.NoError(t, err)
	require.Equal(t, st.n.original+"\n", string(data), "a dry run must not repair an interrupted export")
	p.DryRun = false
	require.NoError(t, Promote(t.Context(), offline, p))
	require.Contains(t, log.String(), "Reused the committed decision")
	d, err := readDecision(opt.OutDir)
	require.NoError(t, err)
	require.Equal(t, "promote", d.Outcome)
	data, err = os.ReadFile(selected)
	require.NoError(t, err)
	require.Equal(t, st.n.proposed+"\n", string(data))
	d.Outcome = "blocked"
	require.NoError(t, atomicJSON(filepath.Join(opt.OutDir, "decision.json"), d))
	_, err = next.recoverDecision(opt.OutDir)
	require.ErrorContains(t, err, "saved decision differs")
}

func TestMeasuredBuilderFailureIsFinal(t *testing.T) {
	st, opt := frozenStudy(t)
	run := func(context.Context, *Suite, Options) (*Results, error) {
		return &Results{Runs: []*Run{{Error: "never produced an app", Process: Process{CostUSD: 0.14}}}}, errors.Join(&failedBuild{"runs/proposed/task/r1"})
	}
	d, err := st.execute(t.Context(), opt, false, run, nil)
	require.NoError(t, err)
	require.Equal(t, "blocked", d.Outcome)
	require.Empty(t, d.Comparisons)
	require.NotContains(t, d.markdown(), "95%")
	require.Contains(t, d.markdown(), "runs/proposed/task/r1")
	require.Equal(t, 0.14, d.Cost)
	d2, err := st.recoverDecision(opt.OutDir)
	require.NoError(t, err)
	require.Equal(t, d, d2)
	require.Equal(t, "control", loadHistory(t, st.search).Recommendation)
}

func TestLegacySearchDoesNotReselectAnUnconfirmedWinner(t *testing.T) {
	for _, migrateFirst := range []bool{false, true} {
		st, opt := frozenStudy(t)
		legacy := *st.n.history
		legacy.Recommendation, legacy.Nominee, legacy.AdapterDigest = legacy.Nominee, "", ""
		require.NoError(t, legacy.save(st.search))
		require.NoError(t, legacy.export(st.search, st.n.original))
		chosen := func() string {
			raw, err := os.ReadFile(filepath.Join(st.search, "selected.md"))
			require.NoError(t, err)
			return string(raw)
		}
		require.Equal(t, st.n.proposed+"\n", chosen())
		s, o, search := testSearch(t)
		s.Variants[0] = Variant{Name: "baseline", Provider: "opencode-go", Model: "deepseek-v4.1-flash", Thinking: "low"}
		o.info.Digest = "test-adapter"
		o.OutDir = st.search
		search.Resume = true
		if migrateFirst {
			require.NoError(t, Evolve(t.Context(), s, o, search))
			require.Equal(t, st.n.original+"\n", chosen())
		}
		p := Promotion{SearchDir: st.search, Config: "../../evals/reserved/promotion.yaml"}
		next, err := p.plan(3)
		require.NoError(t, err)
		require.Equal(t, legacy.Recommendation, next.n.history.Nominee)
		d, err := next.execute(t.Context(), opt, false, runMatrix, testPanel(st, "tie"))
		require.NoError(t, err)
		require.Equal(t, "inconclusive", d.Outcome)
		require.Equal(t, st.n.original+"\n", chosen())
		require.NoError(t, Evolve(t.Context(), s, o, search))
		require.Equal(t, st.n.original+"\n", chosen())
		require.Equal(t, "control", loadHistory(t, st.search).Recommendation)
	}
}

func TestPromotionRecoversOnlyEmptyInitialization(t *testing.T) {
	for _, file := range []string{"", "plan.json.tmp", "runs", "decision.json", "original.md"} {
		st, opt := frozenStudy(t)
		require.NoError(t, os.Mkdir(opt.OutDir, 0700))
		if file != "" {
			require.NoError(t, os.WriteFile(filepath.Join(opt.OutDir, file), []byte("interrupted"), 0600))
		}
		err := st.freeze(opt, true)
		if file == "" || file == "plan.json.tmp" {
			require.NoError(t, err)
			require.FileExists(t, filepath.Join(opt.OutDir, "plan.json"))
			require.NoError(t, st.freeze(opt, true))
		} else {
			require.ErrorContains(t, err, "missing frozen plan")
			require.NoFileExists(t, filepath.Join(opt.OutDir, "plan.json"))
		}
	}
}
