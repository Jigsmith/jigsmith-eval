package agenteval

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func trialMatrix(s *Suite) *Results {
	results := &Results{}
	for _, c := range s.Cases {
		for rep := 1; rep <= s.Defaults.Repetitions; rep++ {
			for _, variant := range []string{"original", "proposed"} {
				count := 1 + len(c.Followups)
				r := &Run{
					Case: c.ID, Repetition: rep, Variant: variant, Dir: fmt.Sprintf("runs/%s/%s/r%d", variant, c.ID, rep),
					SourceSize: 100, HasWidget: true,
					Browser: &BrowserPass{Visible: true},
					Journey: &Journey{Total: len(c.Workflow), Completed: len(c.Workflow), Passed: true},
					Process: Process{
						Turns: count, ToolCalls: map[string]int{"create_artifact": 1, "set_widget": 1},
						ActionEvents: map[string]int{"exhibit_artifact_saved": 1, "exhibit_widget_saved": 1, "agent_settled": count},
					},
				}
				for i := range c.Workflow {
					r.Journey.Attempts = append(r.Journey.Attempts, attempt{Step: i + 1, Completed: true, Settled: i+1 == len(c.Workflow), Shot: fmt.Sprintf("interaction-%03d.png", i+1)})
				}
				r.Checks = []Check{pass("document_basics", ""), pass("widget", ""), skip("storage_contract", ""), skip("pinned_dependencies", ""), r.Journey.check()}
				if c.Expect.Persistence != nil {
					r.Checks = append(r.Checks, pass("persistence", ""))
				}
				results.Runs = append(results.Runs, r)
			}
		}
	}
	return results
}

func sample(t *testing.T) (*Suite, []pair, []VisualJudge, [][]Vote) {
	t.Helper()
	tasks, err := reservedCases()
	require.NoError(t, err)
	s := &Suite{Cases: tasks, Defaults: Defaults{Repetitions: 3}}
	var cfg promotionConfig
	require.NoError(t, loadYAML("../../evals/reserved/promotion.yaml", &cfg))
	res := trialMatrix(s)
	slices.Reverse(res.Runs)
	pairs, err := pairTrials(s, res)
	require.NoError(t, err)
	votes := make([][]Vote, len(pairs))
	for i := range pairs {
		for _, j := range cfg.Judges {
			votes[i] = append(votes[i], Vote{Family: j.Family, Provider: j.Provider, Model: j.Model, Winner: "proposed", Reason: "Clearer results"})
		}
	}
	return s, pairs, cfg.Judges, votes
}

func fixedVotes(votes [][]Vote) func() ([][]Vote, error) {
	return func() ([][]Vote, error) { return votes, nil }
}

func TestPairedDecision(t *testing.T) {
	s, pairs, panel, votes := sample(t)
	evaluate := func() *decision {
		t.Helper()
		d, err := decide(s, "nominee", pairs, panel, fixedVotes(votes))
		require.NoError(t, err)
		return d
	}
	win := evaluate()
	require.Equal(t, "promote", win.Outcome)
	require.Equal(t, interval{1, 1, 1}, *win.Advantage)
	require.Equal(t, interval{}, *win.Completion)
	require.Equal(t, 96, win.Original)
	require.Equal(t, 96, win.Proposed)
	// Every build gets the same vote within a task. Counting 192 votes
	// as independent observations would greatly overstate certainty.
	for i := range votes {
		if i/3 >= 19 {
			for j := range votes[i] {
				votes[i][j].Winner = "original"
			}
		}
	}
	close := evaluate()
	require.Equal(t, "inconclusive", close.Outcome)
	require.Equal(t, 0.1875, close.Advantage.Estimate)
	require.Less(t, close.Advantage.Lower, 0.0)
	require.Equal(t, close.Advantage, evaluate().Advantage)
	// A dissenting family cannot be drowned out by the other.
	for i := range votes {
		votes[i][0].Winner = "proposed"
		votes[i][1].Winner = "tie"
	}
	split := evaluate()
	require.Equal(t, 0.5, split.Advantage.Lower)
	require.Equal(t, "inconclusive", split.Outcome)
	for i := range votes {
		votes[i][0].Winner = "tie"
	}
	require.Equal(t, "inconclusive", evaluate().Outcome)
	for i := range votes {
		for j := range votes[i] {
			votes[i][j].Winner = "original"
		}
	}
	require.Equal(t, "inconclusive", evaluate().Outcome)
}

func TestWorkflowAndVisualContributionsShareADenominator(t *testing.T) {
	s, pairs, panel, votes := sample(t)
	// In the first task the two builds each fail once. Both fail one
	// repetition in the second task. The proposal gains one in the third.
	for _, r := range []*Run{pairs[0].original, pairs[1].proposed, pairs[3].original, pairs[3].proposed, pairs[6].original} {
		r.Journey.Passed = false
		r.Journey.Completed--
	}
	for _, i := range []int{0, 1, 3, 6} {
		votes[i] = nil
	}
	d, err := decide(s, "nominee", pairs, panel, fixedVotes(votes))
	require.NoError(t, err)
	require.Equal(t, "promote", d.Outcome)
	require.Equal(t, 1.0/96, d.Completion.Estimate)
	require.Equal(t, 92.0/96, d.Visual.Estimate)
	require.Equal(t, 93.0/96, d.Advantage.Estimate)
	require.Equal(t, 1.0, *d.Comparisons[0].Advantage)
	require.Equal(t, -1.0, *d.Comparisons[1].Advantage)
	require.Zero(t, *d.Comparisons[3].Advantage)
	require.Equal(t, 92, d.Judges[0].Proposed)
	votes[0] = votes[2]
	_, err = decide(s, "nominee", pairs, panel, fixedVotes(votes))
	require.ErrorContains(t, err, "incomparable")
}

func TestPromotionVetoesSkipJudging(t *testing.T) {
	for _, tt := range []struct {
		name string
		harm func(*Run)
		want string
	}{
		{"failed goal", func(r *Run) { r.Journey.Passed = false; r.Journey.Completed--; r.Journey.Failure = "could not save" }, "workflow regression"},
		{"runtime", func(r *Run) { r.Browser.Errors = []string{"uncaught"} }, "runtime error"},
		{"blank", func(r *Run) { r.Browser.Visible = false }, "empty render"},
		{"storage", func(r *Run) { r.Checks[2] = fail("storage_contract", "") }, "storage_contract"},
		{"unsolicited", func(r *Run) {
			r.Process.ToolCalls["set_home_widget"] = 13
			r.Process.ActionEvents["exhibit_home_widget_saved"] = 8
		}, "set_home_widget"},
		{"missing trace", func(r *Run) { r.Process.ActionEvents = nil }, "incomplete action evidence"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, pairs, panel, _ := sample(t)
			tt.harm(pairs[0].proposed)
			pairs[0].original.Process.CostUSD = 0.25
			pairs[len(pairs)-1].proposed.Journey.CostUSD = 0.125
			// An improved completion on a different task cannot cancel a regression.
			pairs[3].original.Journey.Passed = false
			pairs[3].original.Journey.Completed--
			d, err := decide(s, "nominee", pairs, panel, func() ([][]Vote, error) {
				t.Fatal("requested votes after a hard veto")
				return nil, nil
			})
			require.NoError(t, err)
			require.NotNil(t, d.Completion)
			require.Equal(t, 0.375, d.Cost)
			require.Nil(t, d.Advantage)
			require.Nil(t, d.Visual)
			require.Empty(t, d.Judges)
			require.Contains(t, d.markdown(), "No votes were requested")
			require.NotContains(t, d.markdown(), "Visual contribution")
			require.Equal(t, "blocked", d.Outcome)
			require.Contains(t, strings.Join(d.Reasons, " "), tt.want)
			require.Contains(t, d.markdown(), tt.want)
		})
	}
}

func TestIncompleteSamplesCannotWin(t *testing.T) {
	s, pairs, panel, votes := sample(t)
	for _, change := range []func(*Results){
		func(res *Results) { res.Runs = res.Runs[1:] },
		func(res *Results) { res.Runs[1] = res.Runs[0] },
		func(res *Results) { res.Runs[7].Repetition = 4 },
		func(res *Results) { res.Runs[0].SourceSize = 0 },
		func(res *Results) { res.Runs[0].Journey.Passed = false; res.Runs[1].Journey.Attempts = nil },
		func(res *Results) { res.Runs[0].Journey.Error = "provider unavailable" },
		func(res *Results) { res.Runs[0].Browser.CaptureErrors = []string{"timeout"} },
	} {
		res := trialMatrix(s)
		change(res)
		_, err := pairTrials(s, res)
		require.Error(t, err)
	}
	for _, change := range []func(*Vote){
		func(v *Vote) { v.Winner = "" },
		func(v *Vote) { v.Family = panel[1].Family },
		func(v *Vote) { v.Reason = "" },
	} {
		v := votes[0][0]
		change(&votes[0][0])
		_, err := decide(s, "nominee", pairs, panel, fixedVotes(votes))
		require.Error(t, err)
		votes[0][0] = v
	}
	votes[0] = votes[0][:1]
	_, err := decide(s, "nominee", pairs, panel, fixedVotes(votes))
	require.Error(t, err)
	_, err = decide(s, "nominee", pairs[:2], panel, fixedVotes(votes[:2]))
	require.Error(t, err)
}

func TestNoPromotionWithBothFailingOrCosmeticSourceWins(t *testing.T) {
	s, pairs, panel, votes := sample(t)
	for i, p := range pairs {
		p.original.Checks = append(p.original.Checks, fail("colors_in_custom_properties", ""), fail("dark_mode", ""))
		p.proposed.Checks = append(p.proposed.Checks, pass("colors_in_custom_properties", ""), pass("dark_mode", ""))
		for j := range votes[i] {
			votes[i][j].Winner = "tie"
		}
	}
	d, err := decide(s, "nominee", pairs, panel, fixedVotes(votes))
	require.NoError(t, err)
	require.Equal(t, "inconclusive", d.Outcome)
	for i := 0; i < 2; i++ {
		pairs[i].original.Journey.Passed = false
		pairs[i].proposed.Journey.Passed = false
		votes[i] = nil
	}
	d, err = decide(s, "nominee", pairs, panel, fixedVotes(votes))
	require.NoError(t, err)
	require.Equal(t, "blocked", d.Outcome)
	require.Nil(t, d.Comparisons[0].Advantage)
}

// One net vote in twenty is exactly the minimum, even when every task
// shows the same small advantage and each independent judge favors it.
func TestExactFivePointMarginIsInconclusive(t *testing.T) {
	s, _, panel, sampleVotes := sample(t)
	s.Defaults.Repetitions = 10
	pairs, err := pairTrials(s, trialMatrix(s))
	require.NoError(t, err)
	votes := make([][]Vote, len(pairs))
	for i := range pairs {
		votes[i] = slices.Clone(sampleVotes[0])
		for j := range votes[i] {
			if i%10 != 0 || i/10%2 != j {
				votes[i][j].Winner = "tie"
			}
		}
	}
	d, err := decide(s, "nominee", pairs, panel, fixedVotes(votes))
	require.NoError(t, err)
	require.Equal(t, interval{0.05, 0.05, 0.05}, *d.Advantage)
	require.Equal(t, "inconclusive", d.Outcome)
	require.Len(t, d.Reasons, 1)
	require.Contains(t, d.Reasons[0], "lower bound")
	for i := 1; i < len(pairs); i += 10 {
		votes[i][0].Winner = "proposed"
	}
	d, err = decide(s, "nominee", pairs, panel, fixedVotes(votes))
	require.NoError(t, err)
	require.Equal(t, "promote", d.Outcome)
}
