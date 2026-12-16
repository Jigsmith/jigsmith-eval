package agenteval

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// Promotion compares a single frozen nominee with its incumbent. All cases,
// thresholds and panel members are fixed before the first billable call.
type Promotion struct {
	SearchDir string
	Config    string
	DryRun    bool
	Resume    bool
}

type promotionConfig struct {
	Player *Player       `yaml:"player" json:"player"`
	Judges []VisualJudge `yaml:"judges" json:"judges"`
}

type study struct {
	search string
	n      *nomination
	suite  *Suite
	judges []VisualJudge
}

func (p Promotion) plan(reps int) (*study, error) {
	if reps < minRepetitions {
		return nil, fmt.Errorf("promotion requires at least %d repetitions", minRepetitions)
	}
	path, err := filepath.Abs(p.SearchDir)
	if err != nil {
		return nil, err
	}
	n, err := loadNomination(path)
	if err != nil {
		return nil, err
	}
	var cfg promotionConfig
	if err := loadYAML(p.Config, &cfg); err != nil {
		return nil, err
	}
	if cfg.Player == nil || cfg.Player.Provider == "exhibit-mock" {
		return nil, fmt.Errorf("configure a real workflow player")
	}
	if err := validatePanel(cfg.Judges); err != nil {
		return nil, err
	}
	for _, judge := range cfg.Judges {
		if judge.Family == knownFamily(n.builder.Model) || strings.EqualFold(judge.Model, n.builder.Model) {
			return nil, fmt.Errorf("visual judge %s shares the builder's model family", judge.Family)
		}
	}
	cases, err := reservedCases()
	if err != nil {
		return nil, err
	}
	s := &Suite{Name: "promotion", Cases: cases, Player: cfg.Player, Defaults: Defaults{Repetitions: reps}}
	for _, name := range []string{"original", "proposed"} {
		v := n.builder
		v.Name = name
		v.SystemPromptFile = filepath.Join(path, "promotion", name+".md")
		s.Variants = append(s.Variants, v)
	}
	if err := s.normalize(); err != nil {
		return nil, err
	}
	return &study{path, n, s, cfg.Judges}, nil
}

func Promote(ctx context.Context, opt Options, p Promotion) error {
	st, err := p.plan(opt.Repetitions)
	if err != nil {
		return err
	}
	opt.OutDir = filepath.Join(st.search, "promotion")
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	if opt.Env == nil {
		opt.Env = os.Getenv
	}
	count := opt.Repetitions * len(st.suite.Cases)
	fmt.Fprintf(opt.Log, "%s vs incumbent on %s/%s\n%d reserved workflows × %d repetitions × 2 roles = %d builds with browser players\n", st.n.history.Nominee, st.n.builder.Provider, st.n.builder.Model, len(st.suite.Cases), opt.Repetitions, 2*count)
	for _, j := range st.judges {
		fmt.Fprintf(opt.Log, "visual judge %s: %s/%s\n", j.Family, j.Provider, j.Model)
	}
	fmt.Fprintf(opt.Log, "up to %d panel votes plus one format retry per vote. Player calls vary by task.\n", count*len(st.judges))
	if p.DryRun {
		if p.Resume {
			return st.checkSavedPlan(opt.OutDir)
		}
		return st.n.hashExtensions(io.Discard)
	}
	if p.Resume {
		// A finished comparison only needs local files. Do not require
		// credentials, a browser or a working model service to restore it.
		done, err := st.recoverDecision(opt.OutDir)
		if err != nil {
			return err
		}
		if done != nil {
			fmt.Fprintln(opt.Log, "Reused the committed decision. No model calls.")
			return done.report(opt)
		}
	}
	if opt.Chromium == "off" {
		return fmt.Errorf("promotion requires Chromium")
	}
	opt.Chromium = FindChromium(opt.Chromium)
	if opt.Chromium == "" {
		return fmt.Errorf("promotion requires Chromium")
	}
	if err := opt.prepare(ctx); err != nil {
		return err
	}
	if digest := st.n.history.AdapterDigest; digest != "" && digest != opt.info.Digest {
		return fmt.Errorf("adapter differs from the search")
	}
	if _, err := variantKey(opt, st.n.builder); err != nil {
		return err
	}
	if _, err := st.suite.workflowPlayer(opt); err != nil {
		return err
	}
	panel, err := newPanel(opt, st.judges)
	if err != nil {
		return err
	}
	d, err := st.execute(ctx, opt, p.Resume, runSuite, panel)
	if err != nil {
		return err
	}
	return d.report(opt)
}

func (d *decision) report(opt Options) error {
	fmt.Fprint(opt.Log, d.markdown())
	fmt.Fprintln(opt.Log, "Evidence in", opt.OutDir)
	if d.Outcome != "promote" {
		return fmt.Errorf("incumbent retained (%s)", d.Outcome)
	}
	return nil
}

type studyPlan struct {
	Nominee  string        `json:"nominee"`
	Search   string        `json:"search_fingerprint"`
	Suite    *Suite        `json:"suite"`
	Judges   []VisualJudge `json:"judges"`
	Adapter  string        `json:"adapter_sha256"`
	Pi       string        `json:"pi"`
	Chromium string        `json:"chromium"`
	Inputs   string        `json:"inputs_sha256"`
	Margin   float64       `json:"minimum_net_advantage"`
}

// Check the files that Pi will load against the search when possible.
// Even for older searches, include their current hashes in the plan.
func (n *nomination) hashExtensions(dst io.Writer) error {
	want := n.history.ExtensionDigests
	if want != nil && len(want) != len(n.builder.Extensions) {
		return fmt.Errorf("extension list differs from the search")
	}
	for i, path := range n.builder.Extensions {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(b))
		if want != nil && want[i] != digest {
			return fmt.Errorf("extension %s differs from the search", path)
		}
		if _, err := io.WriteString(dst, digest); err != nil {
			return err
		}
	}
	return nil
}

func (st *study) design(adapter, pi, chromium string) (studyPlan, error) {
	h := st.n.history
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode([]any{st.n.prompts, workflowEvidenceVersion, playerPrompt, pageProbe, controlsJS, panelPrompt, bootstrapSamples}); err != nil {
		return studyPlan{}, err
	}
	if err := st.n.hashExtensions(hash); err != nil {
		return studyPlan{}, err
	}
	return studyPlan{h.Nominee, h.Fingerprint, st.suite, st.judges, adapter, pi, chromium, fmt.Sprintf("%x", hash.Sum(nil)), minNetAdvantage}, nil
}

// Persist the exact design and roles before running the first reserved task.
func (st *study) freeze(opt Options, resume bool) error {
	dir := opt.OutDir
	plan, err := st.design(opt.info.Digest, opt.PiBin, opt.Chromium)
	if err != nil {
		return err
	}
	if err := plan.initialize(dir, resume); err != nil {
		return err
	}
	for i, role := range []string{st.n.original, st.n.proposed} {
		if err := os.WriteFile(st.suite.Variants[i].SystemPromptFile, []byte(role+"\n"), 0600); err != nil {
			return err
		}
	}
	return nil
}

func (plan studyPlan) initialize(dir string, resume bool) error {
	spec := filepath.Join(dir, "plan.json")
	if !resume {
		if err := os.Mkdir(dir, 0700); err != nil {
			return fmt.Errorf("promotion requires a fresh directory or -resume: %w", err)
		}
		return atomicJSON(spec, plan)
	}
	var saved studyPlan
	if err := readJSON(spec, &saved); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(saved, plan) {
			return fmt.Errorf("promotion inputs differ from the frozen plan")
		}
		if _, err := os.Stat(filepath.Join(dir, "decision.json")); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("promotion already finalized, see %s", dir)
		}
		return nil
	}
	// An interruption before the first atomic rename can only leave an
	// empty directory or the temporary plan. Never adopt unbound trials.
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range files {
		if entry.Name() != "plan.json.tmp" || !entry.Type().IsRegular() {
			return fmt.Errorf("missing frozen plan in a nonempty comparison")
		}
	}
	return atomicJSON(spec, plan)
}

func (st *study) execute(ctx context.Context, opt Options, resume bool, run evaluateSuite, panel []visualJudge) (*decision, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := st.freeze(opt, resume); err != nil {
		return nil, err
	}
	// Also return legacy searches to the incumbent until the gate clears.
	if err := st.selectRole("control"); err != nil {
		return nil, err
	}
	opt.promotion = &promotionRun{prompts: st.n.prompts, resume: resume}
	res, err := run(ctx, st.suite, opt)
	if err != nil {
		var failure *failedBuild
		if !errors.As(err, &failure) || ctx.Err() != nil {
			return nil, err
		}
		// A measured builder failure is terminal. State why the study
		// stopped instead of printing confidence intervals for a subset.
		d := &decision{Nominee: st.n.history.Nominee, Outcome: "blocked", Reasons: []string{failure.Error()},
			Tasks: len(st.suite.Cases), Repetitions: st.suite.Defaults.Repetitions}
		for _, r := range res.Runs {
			d.Cost += r.Process.CostUSD
			if r.Journey != nil {
				d.Cost += r.Journey.CostUSD
			}
		}
		return d, st.commit(opt.OutDir, d)
	}
	pairs, err := pairTrials(st.suite, res)
	if err != nil {
		return nil, err
	}
	d, err := decide(st.suite, st.n.history.Nominee, pairs, st.judges, func() ([][]Vote, error) {
		return st.collect(ctx, opt, pairs, panel)
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d, st.commit(opt.OutDir, d)
}

// Save a valid vote before calling the next judge. Resume must verify the
// model, A/B mapping and capture hashes, never roll again for a better answer.
func (st *study) collect(ctx context.Context, opt Options, pairs []pair, panel []visualJudge) ([][]Vote, error) {
	if len(panel) != len(st.judges) {
		return nil, fmt.Errorf("incomplete panel")
	}
	dir := filepath.Join(opt.OutDir, "votes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	votes := make([][]Vote, len(pairs))
	for i, p := range pairs {
		if !completed(p.original) || !completed(p.proposed) {
			continue
		}
		for j, judge := range panel {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			cfg := st.judges[j]
			file := filepath.Join(dir, fmt.Sprintf("%s-%d-%s.json", p.task.ID, p.original.Repetition, cfg.Family))
			var v Vote
			err := readJSON(file, &v)
			if errors.Is(err, os.ErrNotExist) {
				v, err = judge.Compare(ctx, p.task, opt.OutDir, p.original, p.proposed)
				if err == nil {
					err = atomicJSON(file, v)
				}
			} else if err == nil {
				err = validateSavedVote(v, cfg, p.task, opt.OutDir, p.original, p.proposed)
			}
			if err != nil {
				return nil, fmt.Errorf("vote %s: %w", filepath.Base(file), err)
			}
			votes[i] = append(votes[i], v)
		}
		fmt.Fprintf(opt.Log, "[%d/%d] panel complete for %s #%d\n", i+1, len(pairs), p.task.ID, p.original.Repetition)
	}
	return votes, nil
}

func atomicJSON(path string, v any) error {
	if err := writeJSON(path+".tmp", v); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
