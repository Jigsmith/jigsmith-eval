package agenteval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const grades = `"prompt_adherence":{"score":5},"functionality":{"score":5},"ui_consistency":{"score":5},"visual_quality":{"score":5}`

func TestWorkflowJudgeUsesInteractionEvidence(t *testing.T) {
	j := Journey{Total: 2, Initial: "start.png", Failure: "blocked", Errors: []string{"failed to submit"}, Attempts: []attempt{
		{Step: 1, Label: "Save", Shot: "one.png", Text: "Saving", Action: action{Op: "click", ID: 1}},
	}}
	in := judgeInput{Case: Case{Prompt: "Make a list", Workflow: []Step{{Goal: "Add pears"}, {Reload: true}}}, Journey: &j, Screenshots: j.evidence("/run")}
	msg := judgeMessage(in)
	for _, s := range []string{"Add pears", "Reload", "start, one", "failed to submit", "Save", "Saving", "blocked"} {
		require.Contains(t, msg, s)
	}
	var out Judgement
	require.ErrorContains(t, parseScores("{"+grades+"}", nil, workflowDimensions, &Judgement{}), "interaction_quality")
	require.NoError(t, parseScores("{"+grades+`,"interaction_quality":{"score":1,"reason":"could not save"}}`, nil, workflowDimensions, &out))
	require.InDelta(t, 0.8, out.Overall, 1e-6)
	require.Len(t, out.Dimensions, 5)
	require.Equal(t, statusFail, j.check().Status)
}

func TestWorkflowSummaryMergesEvidenceAndEscapesLabels(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "combined")
	require.NoError(t, os.Mkdir(out, 0700))
	j := &Journey{Player: &Player{Provider: "demo", Model: "player"}, Total: 2, Completed: 1, Calls: 2, CostUSD: 0.04, Initial: "start.png", Ineffective: 1, Failure: "no change", Attempts: []attempt{
		{Step: 1, Label: "<script>bad()</script>", Shot: "one.png", Text: "Saving", Action: action{Op: "click", ID: 1}},
	}}
	res := &Results{Suite: "x", Variants: []VariantRecord{{Variant: Variant{Name: "v"}}}, Cases: []Case{{ID: "task", Workflow: []Step{{Goal: "Add pear"}, {Reload: true}}}}, Runs: []*Run{
		{Case: "task", Variant: "v", Repetition: 1, SourceSize: 1, Dir: "runs/v/task/r1", Journey: j, Checks: []Check{j.check()}, Judgement: &Judgement{Dimensions: []Dimension{{Name: "interaction_quality", Score: 2}}}},
		{Case: "task", Variant: "v", Repetition: 2, Error: "no artifact", Journey: &Journey{Total: 2, Failure: "no artifact"}},
		{Case: "task", Variant: "v", Repetition: 3, SourceSize: 1, Journey: &Journey{Total: 2, Error: "incomplete browser capture"}},
	}}
	require.NoError(t, WriteResults(dir, res))
	merged, err := LoadResults(out, dir)
	require.NoError(t, err)
	require.NoError(t, WriteResults(out, merged))
	s := Summarize(merged)
	row := s.Rows[0]
	require.True(t, s.HasWorkflows)
	require.Equal(t, 2, row.Workflows)
	require.Equal(t, 1, row.IncompleteWorkflows)
	require.Zero(t, row.PassedWorkflows)
	require.Equal(t, 4, row.Steps)
	require.Equal(t, 1, row.CompletedSteps)
	require.Equal(t, 2, row.PlayerCalls)
	require.Equal(t, 1, row.Ineffective)
	require.Equal(t, 0.04, row.PlayerCostUSD)
	require.Equal(t, 2.0, row.JudgeDims["interaction_quality"])
	require.Contains(t, s.Markdown(), "| v | 0/2 | 1/4 | 1 | 1 | 2 | $0.0400 | 1 |")
	require.Contains(t, s.Markdown(), "incomplete — incomplete browser capture")
	page, err := os.ReadFile(filepath.Join(out, "report.html"))
	require.NoError(t, err)
	require.Contains(t, string(page), "../runs/v/task/r1/one.png")
	require.Contains(t, string(page), "../runs/v/task/r1/start.png")
	require.Contains(t, string(page), "demo/player")
	require.Contains(t, string(page), "workflow incomplete")
	require.NotContains(t, string(page), "<script>bad()")
}

func TestRankDisqualifiesBrokenWorkflows(t *testing.T) {
	cases := []Case{{ID: "a", Workflow: []Step{{Reload: true}}}}
	for _, tc := range []struct {
		name    string
		modify  func(*Run)
		invalid bool
	}{
		{"blocked", func(r *Run) { r.Journey.Passed = false }, false},
		{"runtime", func(r *Run) { r.Journey.Errors = []string{"error"} }, false},
		{"desktop crash", func(r *Run) { r.Browser.Errors = []string{"error"} }, false},
		{"incomplete capture", func(r *Run) { r.Browser.CaptureErrors = []string{"screenshot write failed"} }, true},
		{"partial", func(r *Run) { r.Journey.Completed = 0 }, false},
		{"generation failure", func(r *Run) { r.Error = "model failed" }, false},
		{"missing", func(r *Run) { r.Journey = nil }, true},
		{"player failure", func(r *Run) { r.Journey.Error = "down" }, true},
		{"wrong task count", func(r *Run) { r.Journey.Total = 2 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trial := func(id string) *Run {
				return &Run{Variant: id, Case: "a", Repetition: 1, SourceSize: 1, Checks: []Check{pass("ok", "")}, Consistency: &Consistency{Score: 1}, Judgement: &Judgement{Overall: 1, RequirementsMet: 1}, Browser: &BrowserPass{}, Journey: &Journey{Passed: true, Total: 1, Completed: 1}}
			}
			control, bad := trial("control"), trial("bad")
			control.Consistency.Score = 0
			tc.modify(bad)
			pop := []candidate{{ID: "control"}, {ID: "bad", Clauses: []string{"Pretty"}}}
			err := rank(pop, &Results{Runs: []*Run{bad, control}}, cases, 1, true, true)
			if tc.invalid {
				require.ErrorContains(t, err, "evidence")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "control", pop[0].ID)
			require.Zero(t, pop[1].Fitness)
			require.Equal(t, 1, pop[1].FailedWorkflows)
			require.False(t, improved(pop, 1))
			next, err := breed(1, 2, 4, []string{"a", "b", "c", "d"}, pop, nil)
			require.NoError(t, err)
			for _, c := range next {
				require.Empty(t, c.Parents)
			}
		})
	}
}

func TestWorkflowSelectionProtectsHoldout(t *testing.T) {
	for _, fail := range []string{"training", "holdout", "neither"} {
		t.Run(fail, func(t *testing.T) {
			s, opt, search := testSearch(t)
			opt.Chromium = "test"
			for i := range s.Cases {
				s.Cases[i].Workflow = []Step{{Reload: true, See: []string{"List"}}}
			}
			calls := 0
			run := func(_ context.Context, s *Suite, o Options) (*Results, error) {
				calls++
				stage := "training"
				if strings.Contains(filepath.Base(o.OutDir), "holdout") {
					stage = "holdout"
				}
				res := &Results{}
				for _, v := range s.Variants {
					for _, c := range s.Cases {
						for rep := 1; rep <= o.Repetitions; rep++ {
							w := &Journey{Total: 1, Completed: 1, Passed: true, CostUSD: 0.01}
							score := 1.0
							if v.Name == "control" {
								score = 0.5
							} else if stage == fail && rep == 2 {
								w.Passed = false
								w.Failure = "blocked"
							}
							res.Runs = append(res.Runs, &Run{Variant: v.Name, Case: c.ID, Repetition: rep, SourceSize: 1, Checks: []Check{w.check()}, Consistency: &Consistency{Score: score}, Browser: &BrowserPass{}, Journey: w})
						}
					}
				}
				return res, nil
			}
			err := evolve(t.Context(), s, opt, search, run)
			h := loadHistory(t, opt.OutDir)
			require.InDelta(t, 0.2, h.Training[0].Cost, 1e-6)
			if fail == "training" {
				require.ErrorContains(t, err, "no challenger")
				require.False(t, h.Frozen)
				require.Nil(t, h.Validation)
				require.Equal(t, 1, calls)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 2, calls)
			require.Equal(t, fail == "holdout", h.Nominee == "control")
			require.Equal(t, "control", h.Recommendation)
		})
	}
}

func TestWorkflowJudgeRequiresValidVerdicts(t *testing.T) {
	wants := []string{"Saves input", "Can reset"}
	parse := func(verdicts string, grade *Judgement) error {
		return parseScores("{"+grades+`,"interaction_quality":{"score":4},"requirements":`+verdicts+"}", wants, workflowDimensions, grade)
	}
	for _, verdicts := range []string{
		`null`, `"wrong type"`, `[]`,
		`[{"requirement":"Saves input","met":true}]`,
		`[{"requirement":"Saves input","met":true},{"requirement":"Saves input","met":false}]`,
		`[{"requirement":"Saves input","met":true},{"requirement":"Can reset","met":"false"}]`,
		`[{"requirement":"Saves input","met":true},{"requirement":"Can reset","met":null}]`,
		`[{"requirement":"Saves input","met":true},{"requirement":"Can reset"}]`,
		`[{"requirement":"Saves input","met":true},{"requirement":"Loads input","met":true}]`,
	} {
		require.ErrorContains(t, parse(verdicts, &Judgement{}), "requirement")
	}
	grade := &Judgement{}
	require.NoError(t, parse(`[{"requirement":"Can reset.","met":false},{"requirement":"Saves input","met":true}]`, grade))
	require.Equal(t, 0.5, grade.RequirementsMet)
}

func TestWorkflowJudgeRetriesMalformedGradeOnce(t *testing.T) {
	rubric, err := promptFS.ReadFile("prompts/judge_rubric.md")
	require.NoError(t, err)
	system := workflowRubric(string(rubric))
	require.NotContains(t, system, "Grade four")
	require.Contains(t, system, "Grade five")
	example := strings.Split(strings.Split(system, "exactly this shape:\n\n")[1], "\n")[0]
	require.NoError(t, parseScores(example, nil, workflowDimensions, &Judgement{}))
	dir := t.TempDir()
	pi := filepath.Join(dir, "pi")
	// A partial first score must not leak into the second grade.
	first, _ := json.Marshal(`{"prompt_adherence":{"score":1}}`)
	second, _ := json.Marshal("{" + grades + `,"interaction_quality":{"score":4}}`)
	script := `#!/bin/sh
set -eu
log="${0%/*}/attempts"
echo called >> "$log"
if test "$(wc -l < "$log")" -eq 2; then
 reply='` + string(second) + `'
else
 reply='` + string(first) + `'
fi
printf '{"type":"message_end","message":{"role":"assistant","content":%s,"usage":{"cost":{"total":0.01}}}}\n' "$reply"
`
	require.NoError(t, os.WriteFile(pi, []byte(script), 0700))
	j := &piJudge{piCall{piBin: pi, system: string(rubric), keyEnv: "DEMO_KEY", apiKey: "mock"}}
	in := judgeInput{Case: Case{Prompt: "Build it"}, Journey: &Journey{Total: 1}}
	got := j.Judge(t.Context(), in)
	require.Empty(t, got.Error, got.Raw)
	require.Equal(t, 2, got.Calls)
	require.InDelta(t, 0.02, got.CostUSD, 1e-8)
	require.Len(t, got.Dimensions, 5)
	require.Equal(t, 5, got.Dimensions[0].Score)
	got = j.Judge(t.Context(), in)
	require.NotEmpty(t, got.Error)
	require.Equal(t, 2, got.Calls)
	in.Journey = nil
	got = j.Judge(t.Context(), in)
	require.NotEmpty(t, got.Error)
	require.Equal(t, 1, got.Calls)
}
