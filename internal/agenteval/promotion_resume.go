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
	if haveRun && saved.Error != "" {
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
	if errors.Is(err, os.ErrNotExist) && !haveRun {
		return false, nil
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
	e.assess(ctx, c, outDir, r)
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
