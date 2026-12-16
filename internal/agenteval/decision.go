package agenteval

import (
	"fmt"
	"math/rand/v2"
	"slices"
)

// The unit of inference is a task. Versions of one build, repeated builds of
// one task, and judges seeing the same screenshots do not add independent tasks.
const (
	minRepetitions   = 3
	minNetAdvantage  = 0.05
	bootstrapSamples = 10000
)

type interval struct {
	Estimate float64 `json:"estimate"`
	Lower    float64 `json:"lower_95"`
	Upper    float64 `json:"upper_95"`
}

// Sample tasks with replacement, always carrying both prompts, all repetitions
// and the entire panel together. A fixed seed makes a report reproducible.
func pairedInterval(deltas []float64) interval {
	rng := rand.New(rand.NewPCG(1, 42))
	n := len(deltas)
	var estimate float64
	for _, d := range deltas {
		estimate += d
	}
	samples := make([]float64, bootstrapSamples)
	for i := range samples {
		var sum float64
		for range n {
			sum += deltas[rng.IntN(n)]
		}
		samples[i] = sum / float64(n)
	}
	slices.Sort(samples)
	return interval{estimate / float64(n), samples[bootstrapSamples/40], samples[bootstrapSamples-1-bootstrapSamples/40]}
}

type comparison struct {
	Case       string  `json:"case"`
	Repetition int     `json:"repetition"`
	Original   bool    `json:"original_passed"`
	Proposed   bool    `json:"proposed_passed"`
	Votes      []Vote  `json:"votes,omitempty"`
	Advantage  float64 `json:"net_win"`
}

type judgeTally struct {
	Family   string `json:"family"`
	Original int    `json:"original"`
	Proposed int    `json:"proposed"`
	Ties     int    `json:"ties"`
}

type decision struct {
	Nominee     string       `json:"nominee"`
	Outcome     string       `json:"outcome"`
	Reasons     []string     `json:"reasons,omitempty"`
	Original    int          `json:"original_workflows"`
	Proposed    int          `json:"proposed_workflows"`
	Tasks       int          `json:"tasks"`
	Repetitions int          `json:"repetitions"`
	Advantage   interval     `json:"net_win"`
	Completion  interval     `json:"completion_delta"`
	Visual      interval     `json:"visual_contribution"`
	Judges      []judgeTally `json:"judges"`
	Comparisons []comparison `json:"comparisons"`
	Cost        float64      `json:"cost_usd"`
}

type pair struct {
	task               Case
	original, proposed *Run
}

func completed(r *Run) bool {
	j := r.Journey
	return j.Passed && j.Completed == j.Total && j.Failure == "" && len(j.Errors) == 0 && len(r.Browser.Errors) == 0 && r.Browser.Visible
}

// Pair by task and repetition, never by arrival order. An infrastructure
// problem on either side invalidates the trial. It cannot award a win.
func pairTrials(s *Suite, res *Results) ([]pair, error) {
	type key struct {
		id      string
		rep     int
		variant string
	}
	trials := map[key]*Run{}
	for _, r := range res.Runs {
		if r == nil {
			return nil, fmt.Errorf("missing run")
		}
		k := key{r.Case, r.Repetition, r.Variant}
		if trials[k] != nil {
			return nil, fmt.Errorf("duplicate trial %v", k)
		}
		trials[k] = r
	}
	var pairs []pair
	for _, c := range s.Cases {
		for rep := 1; rep <= s.Defaults.Repetitions; rep++ {
			p := pair{c, trials[key{c.ID, rep, "original"}], trials[key{c.ID, rep, "proposed"}]}
			for _, r := range []*Run{p.original, p.proposed} {
				if r == nil || r.Error != "" || r.SourceSize <= 0 || r.Browser == nil || len(r.Browser.CaptureErrors) != 0 ||
					r.Journey == nil || r.Journey.Error != "" || r.Journey.Total != len(c.Workflow) || r.Journey.Completed < 0 || r.Journey.Completed > len(c.Workflow) {
					return nil, fmt.Errorf("%s repetition %d: missing or incomplete build or browser evidence", c.ID, rep)
				}
			}
			if !completeActions(c, p.original) {
				return nil, fmt.Errorf("%s repetition %d: incomplete incumbent action evidence", c.ID, rep)
			}
			pairs = append(pairs, p)
		}
	}
	if len(trials) != 2*len(pairs) {
		return nil, fmt.Errorf("unexpected trials")
	}
	return pairs, nil
}

func (d *decision) block(p pair, reason string) {
	d.Reasons = append(d.Reasons, fmt.Sprintf("%s #%d: %s", p.task.ID, p.proposed.Repetition, reason))
}

// Hard functional and permission checks are independent of taste. A visual
// win on another app can never pay for a broken task or an unauthorized write.
func (d *decision) check(p pair) {
	r := p.proposed
	if len(r.Browser.Errors) > 0 || len(r.Journey.Errors) > 0 {
		d.block(p, "runtime error")
	}
	if !r.Browser.Visible {
		d.block(p, "empty render")
	}
	for _, reason := range unsolicitedActions(p.task, r) {
		d.block(p, reason)
	}
	required := []string{"document_basics", "widget", "storage_contract", "pinned_dependencies"}
	if p.task.Expect.Persistence != nil {
		required = append(required, "persistence")
	}
	for _, name := range required {
		i := slices.IndexFunc(r.Checks, func(c Check) bool { return c.Name == name })
		if i < 0 {
			d.block(p, "missing "+name+" evidence")
			continue
		}
		status := r.Checks[i].Status
		optional := name == "pinned_dependencies" || name == "storage_contract"
		if status != statusPass && !(optional && status == statusSkip) {
			d.block(p, "failed "+name)
		}
	}
}

// A completed workflow beats a failed one. Two failures tie. Only two
// successful apps expose a comparable state, so only those go to the panel.
func (d *decision) scorePair(p pair, panel []VisualJudge, votes []Vote) (comparison, error) {
	trial := comparison{Case: p.task.ID, Repetition: p.original.Repetition, Original: completed(p.original), Proposed: completed(p.proposed), Votes: votes}
	d.check(p)
	for _, r := range []*Run{p.original, p.proposed} {
		d.Cost += r.Process.CostUSD + r.Journey.CostUSD
	}
	if !trial.Original || !trial.Proposed {
		if len(votes) != 0 {
			return trial, fmt.Errorf("votes on incomparable outcomes")
		}
		if trial.Original {
			trial.Advantage = -1
		}
		if trial.Proposed {
			trial.Advantage = 1
		}
		return trial, nil
	}
	if len(votes) != len(panel) {
		return trial, fmt.Errorf("%s #%d: missing panel votes", trial.Case, trial.Repetition)
	}
	score := 0
	for j, v := range votes {
		cfg := panel[j]
		if v.Family != cfg.Family || v.Model != cfg.Model || v.Provider != cfg.Provider || v.Reason == "" {
			return trial, fmt.Errorf("invalid vote for %s", cfg.Family)
		}
		switch v.Winner {
		case "original":
			d.Judges[j].Original++
			score--
		case "proposed":
			d.Judges[j].Proposed++
			score++
		case "tie":
			d.Judges[j].Ties++
		default:
			return trial, fmt.Errorf("invalid winner %q", v.Winner)
		}
		d.Cost += v.CostUSD
	}
	trial.Advantage = float64(score) / float64(len(panel))
	return trial, nil
}

// Compute one paired difference per task. A regression within any task is
// decisive even if a different task gains more completions.
func (d *decision) taskDelta(c Case, pairs []pair, panel []VisualJudge, votes [][]Vote) (float64, float64, error) {
	var oldPass, newPass, oldSteps, newSteps int
	var visual float64
	for i, p := range pairs {
		if p.task.ID != c.ID || p.original.Repetition != i+1 {
			return 0, 0, fmt.Errorf("misaligned comparison for %s", c.ID)
		}
		trial, err := d.scorePair(p, panel, votes[i])
		if err != nil {
			return 0, 0, err
		}
		if trial.Original {
			oldPass++
		}
		if trial.Proposed {
			newPass++
		}
		if trial.Original && trial.Proposed {
			visual += trial.Advantage
		}
		oldSteps += p.original.Journey.Completed
		newSteps += p.proposed.Journey.Completed
		d.Comparisons = append(d.Comparisons, trial)
	}
	d.Original += oldPass
	d.Proposed += newPass
	if newPass < oldPass || newSteps < oldSteps {
		d.Reasons = append(d.Reasons, fmt.Sprintf("%s: workflow regression (%d to %d passes, %d to %d steps)", c.ID, oldPass, newPass, oldSteps, newSteps))
	}
	if newPass <= len(pairs)/2 {
		d.Reasons = append(d.Reasons, fmt.Sprintf("%s: proposed workflow passed only %d of %d trials", c.ID, newPass, len(pairs)))
	}
	return float64(newPass-oldPass) / float64(len(pairs)), visual / float64(len(pairs)), nil
}

func decide(s *Suite, nominee string, pairs []pair, panel []VisualJudge, votes [][]Vote) (*decision, error) {
	n, reps := len(s.Cases), s.Defaults.Repetitions
	if n != reservedCount || reps < minRepetitions || len(pairs) != n*reps || len(votes) != len(pairs) {
		return nil, fmt.Errorf("incomplete promotion sample")
	}
	if err := validatePanel(panel); err != nil {
		return nil, err
	}
	d := &decision{Nominee: nominee, Tasks: n, Repetitions: reps}
	for _, cfg := range panel {
		d.Judges = append(d.Judges, judgeTally{Family: cfg.Family})
	}
	net, workflow, visual := make([]float64, n), make([]float64, n), make([]float64, n)
	for i, c := range s.Cases {
		start, end := i*reps, (i+1)*reps
		var err error
		workflow[i], visual[i], err = d.taskDelta(c, pairs[start:end], panel, votes[start:end])
		if err != nil {
			return nil, err
		}
		net[i] = workflow[i] + visual[i]
	}
	d.Advantage, d.Completion, d.Visual = pairedInterval(net), pairedInterval(workflow), pairedInterval(visual)
	if len(d.Reasons) > 0 {
		d.Outcome = "blocked"
		return d, nil
	}
	if d.Advantage.Lower <= minNetAdvantage {
		d.Reasons = append(d.Reasons, "the 95% lower bound did not clear the 5 percentage point net win margin")
	}
	for _, j := range d.Judges {
		if j.Proposed <= j.Original {
			d.Reasons = append(d.Reasons, fmt.Sprintf("%s did not prefer the proposal overall", j.Family))
		}
	}
	d.Outcome = "promote"
	if len(d.Reasons) > 0 {
		d.Outcome = "inconclusive"
	}
	return d, nil
}
