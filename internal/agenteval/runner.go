package agenteval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Options controls one run of a suite.
type Options struct {
	// Adapter is the executable for the Exhibit revision under test.
	Adapter string
	info    *adapterInfo
	// OutDir receives results.json, summary.md, report.html and runs/.
	OutDir string
	PiBin  string
	// Parallel is how many conversations run at once, across all variants.
	Parallel int
	// Repetitions, when positive, overrides the suite's.
	Repetitions int
	// Chromium is the browser to render with: a path, "" to find one, or
	// "off" to skip rendering.
	Chromium string
	// NoJudge skips the model judge even when the suite configures one.
	NoJudge bool
	// KeepWork keeps each variant's instance (database, blobs, agent scratch)
	// under OutDir/.work for debugging; otherwise it is removed.
	KeepWork bool
	// Env looks up API keys; nil means os.Getenv.
	Env func(string) string
	Log io.Writer

	// Tests can supply offline substitutes for the model calls.
	judge     judge
	player    navigator
	promotion *promotionRun
}

// RunSuite executes every (variant, case, repetition) of the suite and writes the
// results. Setup and storage errors fail the suite. A conversation failure
// is recorded in its Run so other conversations can continue.
func RunSuite(ctx context.Context, s *Suite, opt Options) (*Results, error) {
	if err := rejectReserved(s.Cases, s.Defaults.QuestionReply); err != nil {
		return nil, err
	}
	return runSuite(ctx, s, opt)
}

func runSuite(ctx context.Context, s *Suite, opt Options) (*Results, error) {
	if opt.Env == nil {
		opt.Env = os.Getenv
	}
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	if opt.Parallel <= 0 {
		opt.Parallel = 2
	}
	required := s.hasWorkflows()
	if required && opt.Chromium == "off" {
		return nil, errors.New("workflow cases require Chromium")
	}
	reps := s.Defaults.Repetitions
	if opt.Repetitions > 0 {
		reps = opt.Repetitions
	}
	pi, err := exec.LookPath(opt.PiBin)
	if err != nil {
		return nil, fmt.Errorf("pi binary %q not found: %w", opt.PiBin, err)
	}
	// Every model runs Pi from a fresh working directory.
	opt.PiBin, err = filepath.Abs(pi)
	if err != nil {
		return nil, err
	}
	outDir, err := filepath.Abs(opt.OutDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, err
	}
	if err := opt.prepare(ctx); err != nil {
		return nil, err
	}
	player, err := s.workflowPlayer(opt)
	if err != nil {
		return nil, err
	}
	serverLog, err := os.OpenFile(filepath.Join(outDir, "server.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = serverLog.Close() }()
	workDir := filepath.Join(outDir, ".work")
	if opt.promotion != nil {
		// A killed comparison may leave its private server directories.
		// Resume from the recorded files without opening those databases.
		workDir, err = os.MkdirTemp(outDir, ".work-")
	} else {
		err = os.Mkdir(workDir, 0700)
	}
	if err != nil {
		return nil, err
	}
	if !opt.KeepWork {
		defer func() {
			if err := os.RemoveAll(workDir); err != nil {
				_, _ = fmt.Fprintf(opt.Log, "could not remove private workspace: %v\n", err)
			}
		}()
	}

	res := &Results{Suite: s.Name, StartedAt: time.Now().UTC(), GitCommit: opt.info.Revision, Cases: s.Cases, Judge: s.Judge}

	harnesses := map[string]*harness{}
	defer func() {
		for _, h := range harnesses {
			h.close()
		}
	}()
	for i, v := range s.Variants {
		h, err := newHarness(ctx, opt, workDir, serverLog, s, v)
		if err != nil {
			return nil, err
		}
		harnesses[v.Name] = h
		if opt.promotion != nil && h.systemPrompt != opt.promotion.prompts[i] {
			return nil, fmt.Errorf("adapter changed the frozen %s system prompt", v.Name)
		}
		res.Variants = append(res.Variants, VariantRecord{Variant: v, SystemPrompt: h.systemPrompt})
	}

	j := opt.judge
	if j == nil && s.Judge != nil && !opt.NoJudge {
		pj, err := newPiJudge(opt, s)
		if err != nil {
			return nil, err
		}
		j = pj
	}
	if opt.NoJudge {
		j, res.Judge = nil, nil
	}

	var br *browser
	if opt.Chromium != "off" {
		if bin := FindChromium(opt.Chromium); bin == "" {
			if required {
				return nil, errors.New("workflow cases require Chromium (set -chromium or CHROMIUM_BIN)")
			}
			_, _ = fmt.Fprintln(opt.Log, "no Chromium found: skipping the browser pass (set -chromium or CHROMIUM_BIN)")
		} else if br, err = newBrowser(bin); err != nil {
			if required {
				return nil, fmt.Errorf("workflow browser unavailable: %w", err)
			}
			if opt.Chromium != "" {
				return nil, fmt.Errorf("browser unavailable (use -chromium off to disable rendering): %w", err)
			}
			_, _ = fmt.Fprintf(opt.Log, "skipping the browser pass: %v\n", err)
			br = nil
		} else {
			defer br.Close()
		}
	}

	grading := evaluators{br, player, j, s, opt.promotion}
	type job struct {
		v   Variant
		c   Case
		rep int
	}
	var jobs []job
	// Interleave variants so a run stopped early still compares them evenly.
	for rep := 1; rep <= reps; rep++ {
		for i, c := range s.Cases {
			variants := s.Variants
			if opt.promotion != nil && (i+rep)%2 == 0 {
				// Balance which role starts first over the reserved tasks.
				variants = []Variant{s.Variants[1], s.Variants[0]}
			}
			for _, v := range variants {
				jobs = append(jobs, job{v, c, rep})
			}
		}
	}
	_, _ = fmt.Fprintf(opt.Log, "%s: %d conversation(s) — %d variant(s) × %d case(s) × %d repetition(s)\n",
		s.Name, len(jobs), len(s.Variants), len(s.Cases), reps)

	runs := make([]*Run, len(jobs))
	writeErrors := make([]error, len(jobs))
	queue := make(chan int)
	scheduling, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	var logMu sync.Mutex
	done := 0
	for w := 0; w < opt.Parallel; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				if scheduling.Err() != nil {
					return
				}
				jb := jobs[i]
				r, err := grading.runOne(ctx, harnesses[jb.v.Name], jb.c, jb.rep, outDir)
				if err != nil {
					r.Error = err.Error()
					writeErrors[i] = err
				} else if opt.promotion != nil && r.Error != "" {
					if r.Retryable {
						writeErrors[i] = fmt.Errorf("%s: builder unavailable before first action. Retry with -resume: %s", r.Dir, r.Error)
					} else {
						writeErrors[i] = &failedBuild{r.Dir}
					}
				} else if r.Browser != nil && len(r.Browser.CaptureErrors) > 0 {
					writeErrors[i] = fmt.Errorf("%s/%s: incomplete browser evidence: %s", r.Variant, r.Case, strings.Join(r.Browser.CaptureErrors, " | "))
				} else if r.Journey != nil && r.Journey.Error != "" {
					writeErrors[i] = fmt.Errorf("%s/%s: workflow evaluation failed: %s", r.Variant, r.Case, r.Journey.Error)
				}
				if opt.promotion != nil && writeErrors[i] != nil {
					// Finish in-flight trials but avoid paying for more builds
					// while a required measurement is unavailable.
					stop()
				}
				runs[i] = r
				logMu.Lock()
				done++
				_, _ = fmt.Fprintf(opt.Log, "[%d/%d] %s\n", done, len(jobs), runLine(r))
				logMu.Unlock()
			}
		}()
	}
enqueue:
	for i := range jobs {
		select {
		case <-scheduling.Done():
			break enqueue
		case queue <- i:
		}
	}
	close(queue)
	wg.Wait()
	for _, r := range runs {
		if r != nil {
			res.Runs = append(res.Runs, r)
		}
	}
	res.Duration = time.Since(res.StartedAt).Seconds()
	return res, errors.Join(ctx.Err(), errors.Join(writeErrors...), WriteResults(outDir, res))
}

type evaluators struct {
	br        *browser
	player    navigator
	judge     judge
	suite     *Suite
	promotion *promotionRun
}

// runOne runs and scores one conversation, writing its files as it goes.
func (e evaluators) runOne(ctx context.Context, h *harness, c Case, rep int, outDir string) (*Run, error) {
	rel := filepath.Join("runs", h.variant.Name, c.ID, fmt.Sprintf("r%d", rep))
	dir := filepath.Join(outDir, rel)
	r := &Run{Variant: h.variant.Name, Case: c.ID, Repetition: rep, Dir: filepath.ToSlash(rel), StartedAt: time.Now().UTC()}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return r, err
	}
	if e.promotion != nil && e.promotion.resume {
		done, err := e.resumeTrial(ctx, c, outDir, r)
		if done || err != nil {
			return r, err
		}
	}
	runPath := filepath.Join(dir, "run.json")
	if len(c.Workflow) > 0 {
		r.Journey = &Journey{Player: e.suite.Player, Total: len(c.Workflow), Failure: "no artifact to exercise"}
	}
	var checkpoint *builderCheckpoint
	if e.promotion != nil {
		checkpoint = &builderCheckpoint{path: runPath, pending: *r}
	}
	conv, err := h.converse(ctx, c, checkpoint)
	r.Duration = time.Since(r.StartedAt).Seconds()
	if conv != nil {
		r.Process, r.Reply = conv.Process, conv.Reply
		r.ArtifactID, r.Title, r.SourceSize, r.HasWidget = conv.ArtifactID, conv.Title, len(conv.Source), conv.Widget != ""
	}
	if err != nil {
		r.Error = err.Error()
		if e.promotion != nil {
			r.Retryable = checkpoint.pending.Error == "" && unstartedBuild(r) &&
				(conv == nil || errors.Is(err, errBuilderUnavailable) || errors.Is(err, context.Canceled))
			// Even a failed follow-up may leave a working app. Commit the
			// failure first. Never assess or reroll that partial result.
			if err := atomicJSON(runPath, r); err != nil || conv == nil {
				return r, err
			}
			return r, writeConversation(dir, conv)
		}
	}
	if conv != nil {
		if err := writeConversation(dir, conv); err != nil {
			return r, err
		}
	}
	if conv == nil || conv.Source == "" {
		return r, atomicJSON(runPath, r)
	}

	r.Checks = runChecks(c, conv)
	r.Consistency = measureConsistency(parseDocument(conv.Source))
	if e.promotion != nil {
		if err := saveBuild(dir, r); err != nil {
			return r, err
		}
	}
	if err := e.assess(ctx, c, outDir, r); err != nil {
		return r, err
	}
	return r, atomicJSON(runPath, r)
}

// assess grades the saved export in the browser before asking the judge.
func (e evaluators) assess(ctx context.Context, c Case, outDir string, r *Run) error {
	br, j, judging := e.br, e.judge, e.suite.Judge
	dir := filepath.Join(outDir, r.Dir)
	var shots []string
	if br != nil {
		if e.promotion != nil {
			br = br.checkpointTrial(dir, c, r)
		}
		if r.Browser == nil || len(r.Browser.CaptureErrors) != 0 {
			before := r.Browser
			r.Browser = br.render(ctx, outDir, r.Dir, r.HasWidget)
			retainFailures(r.Browser, before)
		}
		if len(r.Browser.CaptureErrors) > 0 {
			r.Checks = append(r.Checks, browserChecks(r.Browser)...)
			if len(c.Workflow) > 0 {
				r.Journey = &Journey{Player: e.suite.Player, Total: len(c.Workflow), Error: "incomplete browser capture"}
				r.Checks = append(r.Checks, r.Journey.check())
			}
			return nil
		}
		if len(c.Workflow) > 0 {
			if err := br.checkpoint.opening(r.Browser); err != nil {
				return err
			}
			r.Journey = br.play(ctx, c, dir, e.player)
			r.Journey.Player = e.suite.Player
			if r.Journey.BlankFinal {
				r.Browser.recordBlank("final workflow screen")
			}
			r.Browser.Errors = append(r.Browser.Errors, r.Journey.Errors...)
			r.Checks = append(r.Checks, r.Journey.check())
		}
		r.Checks = append(r.Checks, browserChecks(r.Browser)...)
		for _, s := range r.Browser.Shots {
			if !strings.HasPrefix(s.Name, "widget") {
				shots = append(shots, filepath.Join(outDir, s.File))
			}
		}
	}
	if j != nil && (r.Journey == nil || r.Journey.Error == "") {
		if r.Journey != nil {
			shots = append(shots, r.Journey.evidence(dir)...)
		}
		if judging != nil && judging.Screenshots != nil && !*judging.Screenshots {
			shots = nil
		}
		in := judgeInput{Case: c, Reply: r.Reply, Journey: r.Journey, SourceFile: filepath.Join(dir, "artifact.html"), Screenshots: shots}
		if r.HasWidget {
			in.WidgetFile = filepath.Join(dir, "widget.html")
		}
		r.Judgement = j.Judge(ctx, in)
	}
	return nil
}

func runLine(r *Run) string {
	head := fmt.Sprintf("%s / %s #%d", r.Variant, r.Case, r.Repetition)
	if r.Error != "" && r.SourceSize == 0 {
		return head + " — failed: " + r.Error
	}
	line := fmt.Sprintf("%s — %.0fs, %d tool call(s), $%.4f", head, r.Duration, r.Process.TotalToolCalls(), r.Process.CostUSD)
	if rate := r.CheckRate(); rate >= 0 {
		line += fmt.Sprintf(", checks %.0f%%", rate*100)
	}
	if w := r.Journey; w != nil {
		line += fmt.Sprintf(", workflow %d/%d (%d actions, $%.4f)", w.Completed, w.Total, len(w.Attempts), w.CostUSD)
		if !w.Passed {
			line += " " + w.Outcome() + ": " + w.check().Detail
		}
	}
	if r.Judgement != nil {
		if r.Judgement.Error != "" {
			line += ", judge failed: " + r.Judgement.Error
		} else {
			line += fmt.Sprintf(", judge %.2f", r.Judgement.Overall)
		}
	}
	if r.Error != "" {
		line += " (" + r.Error + ")"
	}
	return line
}

// Only grade a conversation after all inputs have been saved successfully.
func writeConversation(dir string, conv *conversation) error {
	var b bytes.Buffer
	for _, ev := range conv.Events {
		b.Write(bytes.TrimSpace(ev))
		b.WriteByte('\n')
	}
	files := map[string][]byte{"events.jsonl": b.Bytes()}
	if conv.Reply != "" {
		files["reply.md"] = []byte(conv.Reply + "\n")
	}
	if conv.Source != "" {
		files["artifact.html"] = []byte(conv.Source)
		files["export.html"] = conv.Export
	}
	if conv.Widget != "" {
		files["widget.html"] = []byte(conv.Widget)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
