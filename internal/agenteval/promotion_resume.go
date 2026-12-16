package agenteval

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
)

type promotionRun struct {
	prompts [2]string
	resume  bool
}

type buildCheckpoint struct {
	Run  Run    `json:"run"`
	Hash string `json:"sha256"`
}

// Bind the saved build to the actual browser inputs and action evidence.
// Never retry a player against a changed app or silently mix two builds.
func buildHash(dir string, r *Run) (string, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(r); err != nil {
		return "", err
	}
	files := []string{"artifact.html", "export.html", "events.jsonl"}
	if r.HasWidget {
		files = append(files, "widget.html")
	}
	for _, file := range files {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%x", sha256.Sum256(b))
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func saveBuild(dir string, r *Run) error {
	digest, err := buildHash(dir, r)
	if err != nil {
		return err
	}
	return atomicJSON(filepath.Join(dir, "build.json"), buildCheckpoint{*r, digest})
}

func sameTrial(a, b *Run) bool {
	return a.Dir == b.Dir && a.Case == b.Case && a.Variant == b.Variant && a.Repetition == b.Repetition
}

// A settled agent that declined to build or returned broken work has been
// measured. A failed connection or a provider error before the first action
// has not. Never discard a reply, attempted tool or side effect on retry.
func unstartedBuild(r *Run) bool {
	p := r.Process
	if r.ArtifactID != "" || r.SourceSize != 0 || r.HasWidget || r.Reply != "" || r.Browser != nil ||
		p.IncompleteActions || len(p.ToolCalls) != 0 || len(p.CancelledToolCalls) != 0 || len(p.UnstartedToolCalls) != 0 || p.Questions != 0 {
		return false
	}
	for event := range p.ActionEvents {
		if event != "agent_settled" && event != "exhibit_message" {
			return false
		}
	}
	return true
}

type failedBuild struct{ trial string }

func (e *failedBuild) Error() string {
	return e.trial + ": builder did not complete the request. Promotion is blocked. See the trial in report.html."
}

// A failed workflow is a completed measurement. A browser or player error
// can only retry the measurement against the original, unchanged build.
func (e evaluators) resumeTrial(ctx context.Context, c Case, outDir string, r *Run) (bool, error) {
	dir := filepath.Join(outDir, r.Dir)
	var saved Run
	err := readJSON(filepath.Join(dir, "run.json"), &saved)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	haveRun := err == nil
	if haveRun && !sameTrial(&saved, r) {
		return false, fmt.Errorf("wrong checkpoint for %s", r.Dir)
	}
	if haveRun && saved.Error != "" && saved.Error != builderInterrupted {
		if !saved.Retryable || !unstartedBuild(&saved) {
			*r = saved
			return true, nil
		}
		// A prior retry may already have checkpointed a valid build.
		haveRun = false
		saved = Run{}
	}
	var checkpoint buildCheckpoint
	err = readJSON(filepath.Join(dir, "build.json"), &checkpoint)
	if haveRun && saved.Error == builderInterrupted {
		if errors.Is(err, os.ErrNotExist) {
			*r = saved
			return true, nil
		}
		// The builder may have committed its complete build just before
		// interruption. It must carry the same evidence as the last event.
		build := &checkpoint.Run
		if err == nil && (saved.ArtifactID != build.ArtifactID || saved.Reply != build.Reply || !reflect.DeepEqual(saved.Process, build.Process)) {
			return false, fmt.Errorf("changed builder evidence for %s", r.Dir)
		}
		haveRun = false
		saved = Run{}
	}
	if errors.Is(err, os.ErrNotExist) && !haveRun {
		// A kill during the first atomic write can leave only a temporary
		// file. Preserve any observed action and reject truncated evidence.
		path := filepath.Join(dir, "run.json")
		if err := readJSON(path+".tmp", &saved); errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if !sameTrial(&saved, r) || saved.Error == "" {
			return false, fmt.Errorf("incomplete builder checkpoint for %s", r.Dir)
		}
		if saved.Retryable && unstartedBuild(&saved) {
			return false, nil
		}
		*r = saved
		return true, os.Rename(path+".tmp", path)
	}
	if err != nil {
		return false, err
	}
	build := &checkpoint.Run
	hash, err := buildHash(dir, build)
	if err != nil {
		return false, err
	}
	if !sameTrial(build, r) || hash != checkpoint.Hash {
		return false, fmt.Errorf("changed build for %s", r.Dir)
	}
	if haveRun && saved.Journey != nil && saved.Journey.Error == "" {
		if !reflect.DeepEqual(saved.Process, build.Process) || saved.SourceSize != build.SourceSize || saved.HasWidget != build.HasWidget || len(saved.Checks) < len(build.Checks) || !reflect.DeepEqual(saved.Checks[:len(build.Checks)], build.Checks) {
			return false, fmt.Errorf("changed build evidence for %s", r.Dir)
		}
		*r = saved
		return true, nil
	}
	*r = *build
	// A player outage doesn't invalidate the opening renders or any
	// runtime errors observed before it. Keep this evidence across retries.
	r.Browser = saved.Browser
	if err := e.assess(ctx, c, outDir, r); err != nil {
		return false, err
	}
	return true, atomicJSON(filepath.Join(dir, "run.json"), r)
}

// Errors from a partial capture remain evidence even when a later capture
// succeeds. A missing desktop image alone does not prove the app was blank.
func retainFailures(current, before *BrowserPass) {
	if before == nil {
		return
	}
	current.Errors = append(current.Errors, before.Errors...)
	for _, name := range before.BlankViews {
		current.recordBlank(name)
	}
	for _, shot := range before.Shots {
		if shot.Blank || shot.Name == "desktop-light" && !before.Visible {
			current.recordBlank(shot.Name)
		}
	}
}

// A render and a player may each last minutes. Persist observed faults as
// they arrive and the full opening before the first potentially slow player
// call. An interrupted checkpoint is never a completed workflow.
type browserCheckpoint struct {
	path    string
	pending Run
}

// A trial has its own observer but shares Chromium and the render lock.
// Console observations for a tab are drained before the next tab or a
// synchronous checkpoint, so only one writer touches this trial's file.
func (b *browser) checkpointTrial(dir string, c Case, r *Run) *browser {
	scoped := *b
	pending := *r
	pending.Journey = &Journey{Total: len(c.Workflow), Error: "workflow assessment interrupted"}
	pending.Browser = &BrowserPass{CaptureErrors: []string{"opening capture interrupted"}}
	retainFailures(pending.Browser, r.Browser)
	scoped.checkpoint = &browserCheckpoint{filepath.Join(dir, "run.json"), pending}
	return &scoped
}

func (p *browserCheckpoint) opening(pass *BrowserPass) error {
	if p == nil {
		return nil
	}
	// The live render can continue to collect errors during the workflow.
	snapshot := *pass
	snapshot.Errors = slices.Clone(pass.Errors)
	snapshot.BlankViews = slices.Clone(pass.BlankViews)
	p.pending.Browser = &snapshot
	return atomicJSON(p.path, &p.pending)
}

func (p *browserCheckpoint) runtime(message string) error {
	if p == nil {
		return nil
	}
	b := p.pending.Browser
	b.Errors = append(b.Errors, message)
	return atomicJSON(p.path, &p.pending)
}

func (p *browserCheckpoint) blank(name string) error {
	if p == nil {
		return nil
	}
	p.pending.Browser.recordBlank(name)
	return atomicJSON(p.path, &p.pending)
}
