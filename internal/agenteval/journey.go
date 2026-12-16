package agenteval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
)

// Journey records activity in a fresh tab, separate from the initial renders.
// Error means the evaluation itself failed. Failure is an observed UX failure.
type Journey struct {
	Player      *Player   `json:"player,omitempty"`
	Passed      bool      `json:"passed"`
	Completed   int       `json:"completed"`
	Total       int       `json:"total"`
	Calls       int       `json:"player_calls"`
	CostUSD     float64   `json:"cost_usd"`
	Ineffective int       `json:"ineffective"`
	Initial     string    `json:"initial"`
	BlankFinal  bool      `json:"blank_final,omitempty"`
	BlankShot   string    `json:"blank_shot,omitempty"`
	Attempts    []attempt `json:"attempts"`
	Errors      []string  `json:"runtime_errors,omitempty"`
	Failure     string    `json:"failure,omitempty"`
	Error       string    `json:"error,omitempty"`
}

type attempt struct {
	Step      int    `json:"step"`
	Action    action `json:"action"`
	Label     string `json:"label,omitempty"`
	Problem   string `json:"problem,omitempty"`
	Unchanged bool   `json:"unchanged,omitempty"`
	Completed bool   `json:"completed,omitempty"`
	Settled   bool   `json:"settled,omitempty"`
	Shot      string `json:"shot"`
	Text      string `json:"text,omitempty"`
}

type app interface {
	capture(int) (screen, string, error)
	act(action, screen) (string, error)
}

// A malformed reply hasn't changed the page or consumed a user action.
// Retry it once with the same observation and account for both Pi calls.
func (j *Journey) requestPlan(ctx context.Context, player navigator, in observation, shot string) (plan, error) {
	for {
		batch, cost, err := player.next(ctx, in, shot)
		j.Calls++
		j.CostUSD += cost
		if !errors.Is(err, errMalformedPlan) || in.Reminder != "" || ctx.Err() != nil {
			return batch, err
		}
		in.Reminder = `Return only JSON with 1 to 5 actions, or {"blocked":"reason"} if no further action is possible.`
	}
}

// Check after each action, even for a batch. A successful assertion ends
// the step immediately. No further planned actions can undo it.
func (j *Journey) walk(ctx context.Context, app app, player navigator, c Case, dir string) error {
	view, file, err := app.capture(0)
	if err != nil {
		return err
	}
	j.Initial = file
	if view.TextTruncated {
		return fmt.Errorf("initial screen text truncated, cannot verify workflow")
	}
	for index, step := range c.Workflow {
		interacted := false
		remaining := step.MaxActions
		if step.Reload {
			remaining = 1
		}
		if !step.Reload && len(step.unmet(view.Text)) == 0 {
			j.Failure = fmt.Sprintf("step %d already matched before any action", index+1)
			return nil
		}
		for remaining > 0 {
			batch := plan{Actions: []action{{Op: "reload"}}}
			if !step.Reload {
				history := j.Attempts[max(0, len(j.Attempts)-8):]
				in := observation{Request: c.Prompt, Followups: c.Followups, Goal: step.Goal, Remaining: remaining, Screen: view, History: history}
				batch, err = j.requestPlan(ctx, player, in, filepath.Join(dir, file))
				if err != nil {
					return fmt.Errorf("player: %w", err)
				}
				if batch.Blocked != "" {
					j.Failure = fmt.Sprintf("step %d blocked: %s", index+1, clip(batch.Blocked, 500))
					return nil
				}
				if len(batch.Actions) == 0 {
					return fmt.Errorf("player returned no actions")
				}
			}
			initial := view
			for _, a := range batch.Actions {
				if remaining == 0 {
					break
				}
				remaining--
				entry := attempt{Step: index + 1, Action: a}
				if a.ID > 0 && a.ID <= len(initial.Controls) {
					entry.Label = initial.Controls[a.ID-1].Label
				}
				entry.Problem, err = app.act(a, initial)
				if err != nil {
					return fmt.Errorf("step %d %s: %w", index+1, a.Op, err)
				}
				previous := view
				view, file, err = app.capture(len(j.Attempts) + 1)
				if err != nil {
					return err
				}
				entry.Text = clip(view.Text, 1000)
				entry.Shot = file
				if view.TextTruncated {
					j.Attempts = append(j.Attempts, entry)
					return fmt.Errorf("step %d screen text truncated, cannot verify workflow", index+1)
				}
				entry.Unchanged = reflect.DeepEqual(previous, view)
				if !step.Reload && (entry.Unchanged || entry.Problem != "") {
					j.Ineffective++
				}
				if entry.Problem == "" && a.Op != "wait" {
					interacted = true
				}
				entry.Completed = interacted && entry.Problem == "" && strings.TrimSpace(view.Text) != "" && len(step.unmet(view.Text)) == 0
				j.Attempts = append(j.Attempts, entry)
				if entry.Completed {
					j.Completed++
					break
				}
				if entry.Problem != "" {
					break
				}
			}
			if j.Completed == index+1 {
				break
			}
		}
		if j.Completed != index+1 {
			reason := strings.Join(step.unmet(view.Text), ", ")
			if !interacted {
				reason = "no successful interaction"
			} else if strings.TrimSpace(view.Text) == "" {
				reason = "blank screen"
			}
			j.Failure = fmt.Sprintf("step %d did not reach the expected state: %s", index+1, reason)
			return nil
		}
	}
	return nil
}

// A transient match is provisional. Reuse the last real attempt's slot
// for the settled screen and revoke just that step if it stopped matching.
func (j *Journey) recheckFinal(step Step, view screen, err error) error {
	last := &j.Attempts[len(j.Attempts)-1]
	if err == nil {
		last.Settled = true
		last.Text = clip(view.Text, 1000)
		switch {
		case view.TextTruncated:
			err = fmt.Errorf("step %d screen text truncated after settling", last.Step)
		case strings.TrimSpace(view.Text) == "":
			j.BlankFinal, j.BlankShot = true, last.Shot
			j.Failure = fmt.Sprintf("step %d reached a blank screen after settling", last.Step)
		default:
			if unmet := step.unmet(view.Text); len(unmet) > 0 {
				j.Failure = fmt.Sprintf("step %d no longer matched after settling: %s", last.Step, strings.Join(unmet, ", "))
			}
		}
	}
	if err != nil || j.Failure != "" {
		last.Completed = false
		j.Completed--
	}
	return err
}

// Limit judge attachments while retaining complete, local evidence.
func (j *Journey) evidence(dir string) []string {
	if j.Initial == "" {
		return nil
	}
	files := []string{filepath.Join(dir, j.Initial)}
	for i, a := range j.Attempts {
		if (a.Completed && len(files) < 4) || i == len(j.Attempts)-1 {
			files = append(files, filepath.Join(dir, a.Shot))
		}
	}
	return files
}

// Keep the trace bounded for Pi's command-line argument. The JSON report
// preserves every attempt and the corresponding screenshot.
func (j *Journey) judgeEvidence(steps []Step) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Passed %t, steps %d/%d, actions %d, unchanged or invalid %d.\n", j.Passed, j.Completed, j.Total, len(j.Attempts), j.Ineffective)
	if !j.Passed {
		fmt.Fprintf(&b, "Outcome: %s\n", clip(j.check().Detail, 600))
	}
	for _, msg := range j.Errors {
		fmt.Fprintf(&b, "Runtime error: %s\n", clip(msg, 200))
	}
	for i, step := range steps {
		goal := step.Goal
		if step.Reload {
			goal = "Reload and verify saved state"
		}
		fmt.Fprintf(&b, "Step %d: %s\n", i+1, clip(goal, 400))
	}
	for i, a := range j.Attempts {
		if i == 20 && len(j.Attempts) > 40 {
			b.WriteString("Intermediate actions omitted.\n")
		}
		if i >= 20 && i < len(j.Attempts)-20 {
			continue
		}
		a.Text = clip(a.Text, 240)
		a.Action.Text = clip(a.Action.Text, 120)
		record, _ := json.Marshal(a)
		b.Write(record)
		b.WriteByte('\n')
	}
	return b.String()
}

// Outcome distinguishes a broken app from an interrupted evaluation.
func (j *Journey) Outcome() string {
	if j.Error != "" {
		return "incomplete"
	}
	if j.Passed {
		return "passed"
	}
	return "failed"
}

func (j *Journey) check() Check {
	if j.Error != "" {
		return skip("workflow", j.Error)
	}
	if !j.Passed {
		return Check{Name: "workflow", Status: statusFail, Detail: j.Failure}
	}
	return Check{Name: "workflow", Status: statusPass, Detail: fmt.Sprintf("%d goals and reloads in %d actions", j.Total, len(j.Attempts))}
}
