package agenteval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const workflowSuite = `name: work
variants: [{name: base, provider: demo}]
player: {provider: demo, model: player}
`

func TestLoadCaseFiles(t *testing.T) {
	path := writeSuite(t, workflowSuite+`cases: [{id: old, prompt: Old style}]
case_files: [new.yaml]
`)
	file := filepath.Join(filepath.Dir(path), "new.yaml")
	const body = `- id: new
  prompt: Build a list
  workflow:
    - goal: Add a fruit
      see: ['(?i)\bpear\b']
      absent: ['empty']
    - reload: true
      see: ['pear']
`
	require.NoError(t, os.WriteFile(file, []byte(body), 0600))
	s, err := LoadSuite(path)
	require.NoError(t, err)
	require.Len(t, s.Cases, 2)
	require.Equal(t, "old", s.Cases[0].ID)
	step := s.Cases[1].Workflow[0]
	require.Equal(t, 6, step.MaxActions)
	require.Empty(t, step.unmet("Pear added"))
	require.Len(t, step.unmet("empty pearlescent"), 2)
	require.True(t, s.hasWorkflows())
	require.NoError(t, s.Filter(nil, []string{"old"}))
	require.False(t, s.hasWorkflows())
	p, err := s.workflowPlayer(Options{})
	require.NoError(t, err)
	require.Nil(t, p)
	for _, tc := range []struct{ body, want string }{
		{body + "---\n[]", "one YAML document"},
		{body + body, "defined twice"},
		{strings.Replace(body, "goal:", "typo:", 1), "typo"},
		{"[]", "empty case file"},
		{"cases: []", "cannot unmarshal"},
	} {
		require.NoError(t, os.WriteFile(file, []byte(tc.body), 0600))
		_, err := LoadSuite(path)
		require.ErrorContains(t, err, tc.want)
	}
	require.NoError(t, os.Remove(file))
	_, err = LoadSuite(path)
	require.ErrorContains(t, err, "new.yaml")
}

func TestInvalidWorkflow(t *testing.T) {
	for _, tc := range []struct{ step, want string }{
		{"goal: add", "need at least one"},
		{"see: [ok]", "exactly one"},
		{"goal: add, reload: true, see: [ok]", "exactly one"},
		{"goal: add, see: ['[']", "error parsing regexp"},
		{"goal: add, absent: ['.*']", "empty-matching"},
		{"goal: add, see: [' ']", "empty-matching"},
		{"goal: add, see: [yes], absent: [yes]", "repeated"},
		{"goal: add, see: [yes], max_actions: -1", "1..16"},
		{"goal: add, see: [yes], max_actions: 17", "1..16"},
		{"reload: true, see: [yes], max_actions: 1", "cannot have"},
		{"goal: add, sees: [yes]", "sees"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			_, err := LoadSuite(writeSuite(t, workflowSuite+"cases:\n- id: a\n  prompt: Something\n  workflow: [{"+tc.step+"}]\n"))
			require.ErrorContains(t, err, tc.want)
		})
	}
	cases := "cases:\n- id: a\n  prompt: Something\n  workflow:\n"
	goal := "    - {goal: add, see: [pear]}\n"
	_, err := LoadSuite(writeSuite(t, workflowSuite+cases+strings.Repeat(goal, 17)))
	require.ErrorContains(t, err, "16 workflow steps")
	_, err = LoadSuite(writeSuite(t, strings.Split(workflowSuite, "player:")[0]+cases+goal))
	require.ErrorContains(t, err, "requires a suite player")
	_, err = LoadSuite(writeSuite(t, strings.Replace(workflowSuite, "model: player", "model: ''", 1)+cases+goal))
	require.ErrorContains(t, err, "needs a provider and model")
}

func TestWorkflowRequiresBrowser(t *testing.T) {
	s := &Suite{Cases: []Case{{Workflow: []Step{{Reload: true, See: []string{"x"}}}}}}
	_, err := RunSuite(t.Context(), s, Options{Chromium: "off"})
	require.ErrorContains(t, err, "require Chromium")
	p, err := s.workflowPlayer(Options{})
	require.NoError(t, err)
	require.Nil(t, p)
}

func TestPlayerAcceptsOnlyBoundedPlans(t *testing.T) {
	p, err := parsePlan(`{"actions":[{"op":"wait"}],"blocked":" "}`)
	require.NoError(t, err)
	require.Empty(t, p.Blocked)
	for _, reply := range []string{
		`{"actions":[{"op":"fill","id":1,"text":"pear"},{"op":"click","id":2},{"op":"select","id":4,"text":"blue"}]}`,
		`{"actions":[{"op":"click","x":0,"y":120},{"op":"drag","x":5,"y":0,"end_x":50,"end_y":100},{"op":"press","text":"Enter"},{"op":"scroll","y":-100},{"op":"wait"}]}`,
		"```json\n{\"blocked\":\"Button disabled\"}\n```",
	} {
		_, err := parsePlan(reply)
		require.NoError(t, err, reply)
	}
	for _, reply := range []string{
		"", "ok", "{}", "null", "[]", `{"blocked":" "}`, `{"actions":[]}`,
		`{"actions":[{"op":"wait"}],"blocked":"No"}`,
		`{"actions":[{"op":"click","selector":"#save"}]}`,
		`{"actions":[{"op":"navigate","url":"https://example.org"}]}`,
		`{"actions":[{"op":"eval","text":"document.cookie"}]}`,
		`{"actions":[{"op":"reload"}]}`, `{"actions":[{"op":"fill"}]}`,
		`{"actions":[{"op":"click","id":1,"x":0,"y":5}]}`,
		`{"actions":[{"op":"click","id":1,"x":5}]}`, `{"actions":[{"op":"click","id":-1}]}`,
		`{"actions":[{"op":"drag","x":0,"y":4}]}`, `{"actions":[{"op":"scroll","y":999999}]}`,
		`{"actions":[{"op":"press","text":"Control+L"}]}`,
		`{"actions":[{"op":"wait"}]}{}`,
		`{"actions":[` + strings.Repeat(`{"op":"wait"},`, 5) + `{"op":"wait"}]}`,
		`{"actions":[{"op":"fill","id":1,"text":"` + strings.Repeat("a", 513) + `"}]}`,
	} {
		_, err := parsePlan(reply)
		require.Error(t, err, reply)
	}
}

type playFunc func(context.Context, observation, string) (plan, float64, error)

func (f playFunc) next(ctx context.Context, in observation, shot string) (plan, float64, error) {
	return f(ctx, in, shot)
}

type exampleApp struct {
	states  []string
	problem string
	actions []action
}

func (app *exampleApp) capture(index int) (screen, string, error) {
	if index >= len(app.states) {
		return screen{}, "", errors.New("missing observation")
	}
	return screen{Text: app.states[index], Controls: []Control{{ID: 1, Kind: "button", Label: "Save"}}}, fmt.Sprintf("step-%d.png", index), nil
}
func (app *exampleApp) act(a action, _ screen) (string, error) {
	app.actions = append(app.actions, a)
	p := app.problem
	app.problem = ""
	return p, nil
}

func TestPlayerRetriesOnlyMalformedReplies(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second error
		calls         int
	}{
		{"recovered", errMalformedPlan, nil, 2},
		{"malformed twice", errMalformedPlan, errMalformedPlan, 2},
		{"provider unavailable", errors.New("offline"), nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := &Journey{}
			app := &exampleApp{states: []string{"Empty", "Saved"}}
			p := playFunc(func(_ context.Context, in observation, _ string) (plan, float64, error) {
				require.Equal(t, 1, in.Remaining)
				require.Equal(t, "Empty", in.Screen.Text)
				require.Empty(t, app.actions)
				if j.Calls == 0 {
					require.Empty(t, in.Reminder)
					return plan{}, 0.01, tc.first
				}
				require.Contains(t, in.Reminder, "JSON")
				return plan{Actions: []action{{Op: "click", ID: 1}}}, 0.01, tc.second
			})
			c := Case{Workflow: []Step{{Goal: "Save", See: []string{"Saved"}, MaxActions: 1}}}
			err := j.walk(t.Context(), app, p, c, t.TempDir())
			require.Equal(t, tc.calls, j.Calls)
			require.InDelta(t, float64(tc.calls)*0.01, j.CostUSD, 1e-8)
			if tc.name == "recovered" {
				require.NoError(t, err)
				require.Len(t, app.actions, 1)
				require.Equal(t, 1, j.Completed)
			} else {
				require.Error(t, err)
				require.Empty(t, app.actions)
			}
		})
	}
}

func TestWalkChecksEachActionAndKeepsAssertionsPrivate(t *testing.T) {
	c := Case{Prompt: "Make a notebook", Followups: []string{"Include search"}, Requirements: []string{"private requirement"}, Workflow: []Step{
		{Goal: "Add Pear", MaxActions: 3, See: []string{"(?i)PEAR"}, Absent: []string{"private absence"}},
		{Reload: true, See: []string{"Pear"}},
		{Goal: "Remove it", MaxActions: 2, See: []string{"Empty"}, Absent: []string{"Pear"}},
	}}
	dir := t.TempDir()
	app := &exampleApp{states: []string{"Empty", "Empty", "Pear", "Pear", "Empty"}, problem: "Control changed"}
	j := &Journey{Total: len(c.Workflow)}
	p := playFunc(func(_ context.Context, in observation, shot string) (plan, float64, error) {
		raw, err := json.Marshal(in)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "private")
		require.NotContains(t, string(raw), "(?i)")
		require.Equal(t, c.Prompt, in.Request)
		require.Equal(t, c.Followups, in.Followups)
		require.Equal(t, filepath.Join(dir, fmt.Sprintf("step-%d.png", len(app.actions))), shot)
		switch len(app.actions) {
		case 0:
			require.Equal(t, 3, in.Remaining)
			require.Equal(t, "Add Pear", in.Goal)
		case 1:
			require.Equal(t, 2, in.Remaining)
			require.Equal(t, "Control changed", in.History[0].Problem)
		case 3:
			require.Equal(t, "Remove it", in.Goal)
			require.Equal(t, "reload", in.History[2].Action.Op)
		default:
			t.Fatalf("unnecessary player call after %d actions", len(app.actions))
		}
		return plan{Actions: []action{{Op: "click", ID: 1}, {Op: "wait"}}}, 0.01, nil
	})
	require.NoError(t, j.walk(t.Context(), app, p, c, dir))
	require.Empty(t, j.Failure)
	require.Equal(t, 3, j.Completed)
	require.Equal(t, 1, j.Ineffective)
	require.Equal(t, 3, j.Calls)
	require.InDelta(t, 0.03, j.CostUSD, 1e-6)
	require.Len(t, app.actions, 4)
	require.Equal(t, "reload", app.actions[2].Op)
	require.Equal(t, "Save", j.Attempts[0].Label)
	require.Len(t, j.evidence(dir), 4)
}

func TestWalkFailureModes(t *testing.T) {
	wait := action{Op: "wait"}
	for _, tc := range []struct {
		name           string
		states         []string
		plan           plan
		providerErr    error
		failure, infra string
		actions        int
	}{
		{"static text", []string{"Done"}, plan{}, nil, "already matched", "", 0},
		{"blocked", []string{"Ready"}, plan{Blocked: "Button missing"}, nil, "Button missing", "", 0},
		{"waiting alone", []string{"Ready", "Done", "Done"}, plan{Actions: []action{wait, wait}}, nil, "no successful interaction", "", 2},
		{"budget", []string{"Ready", "Ready", "Ready"}, plan{Actions: []action{wait, wait, wait}}, nil, "step 1 did not", "", 2},
		{"blank", []string{"Ready", "", ""}, plan{Actions: []action{wait, wait}}, nil, "did not", "", 2},
		{"provider error", []string{"Ready"}, plan{}, errors.New("timeout"), "", "player: timeout", 0},
		{"capture error", []string{"Ready"}, plan{Actions: []action{wait}}, nil, "", "missing observation", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Case{Workflow: []Step{{Goal: "Act", MaxActions: 2, See: []string{"Done"}}}}
			app := &exampleApp{states: tc.states}
			j := &Journey{Total: 1}
			p := playFunc(func(context.Context, observation, string) (plan, float64, error) {
				return tc.plan, 0.01, tc.providerErr
			})
			err := j.walk(t.Context(), app, p, c, t.TempDir())
			if tc.infra != "" {
				require.ErrorContains(t, err, tc.infra)
			} else {
				require.NoError(t, err)
				require.Contains(t, j.Failure, tc.failure)
			}
			require.Len(t, app.actions, tc.actions)
			require.Zero(t, j.Completed)
		})
	}
}

// Check every shipped oracle against a representative correct state and
// the previous state, so a static screen can't pass a task by doing nothing.
func TestWorkflowLibrary(t *testing.T) {
	s, err := LoadSuite("../../evals/workflows/suite.yaml")
	require.NoError(t, err)
	var examples map[string][]string
	require.NoError(t, loadYAML("testdata/workflow-screens.yaml", &examples))
	require.Len(t, examples, len(s.Cases))
	require.GreaterOrEqual(t, len(s.Cases), 49)
	for _, c := range s.Cases {
		t.Run(c.ID, func(t *testing.T) {
			require.NotEmpty(t, c.Workflow)
			states := examples[c.ID]
			require.Len(t, states, len(c.Workflow))
			for i, step := range c.Workflow {
				require.Empty(t, step.unmet(states[i]), "step %d rejects the expected state", i+1)
				if !step.Reload && i > 0 {
					require.NotEmpty(t, step.unmet(states[i-1]), "step %d already matches the previous state", i+1)
				}
				if step.Reload {
					require.NotEmpty(t, step.unmet("Fresh start"), "step %d should require saved data", i+1)
				}
			}
		})
	}
}

func TestWorkflowRejectsChangingTheWrongRecord(t *testing.T) {
	s, err := LoadSuite("../../evals/workflows/suite.yaml")
	require.NoError(t, err)
	for _, tc := range []struct {
		id    string
		step  int
		wrong string
	}{
		{"task-status-undo", 3, "Restock honey jars\nStatus Open\nMarket\nRepair folding table\nStatus Done\nWorkshop"},
		{"task-status-undo", 3, "Restock honey jars\nStatus Done\nMarket\nRepair folding table\nStatus Done\nWorkshop"},
		{"task-status-undo", 4, "Restock honey jars\nStatus Done\nMarket\nRepair folding table\nStatus Open\nWorkshop"},
		{"workshop-board-move", 3, "Tune the band saw\nStatus Backlog\nMill Room\nPaint shelf brackets\nStatus Active\nFinishing"},
		{"workshop-board-move", 4, "Paint shelf brackets\nStatus Active\nFinishing\nTune the band saw\nStatus Finished\nMill Room"},
		{"tool-loans-return", 4, "Tile nippers\nStatus Lent\nMarisol Quintero\nDigital caliper\nStatus Returned\nDevon Ashby"},
		{"bookshelf-unread-toggle", 4, "The Salt Orchard\nUnread\nNell Arden\nSignals in Amber\nRead\nPiotr Vale"},
		{"supplies-quantity-undo", 3, "AA rechargeable batteries\nQuantity 4\nUtility closet\nGarden twine spools\nQuantity 3"},
	} {
		t.Run(fmt.Sprintf("%s/step%d", tc.id, tc.step), func(t *testing.T) {
			suite := *s
			require.NoError(t, suite.Filter(nil, []string{"organize-" + tc.id}))
			step := suite.Cases[0].Workflow[tc.step-1]
			require.NotEmpty(t, step.unmet(tc.wrong))
		})
	}
}

func TestWorkflowVerifiesLabeledValues(t *testing.T) {
	s, err := LoadSuite("../../evals/workflows/suite.yaml")
	require.NoError(t, err)
	cases := make(map[string][]Step)
	for _, c := range s.Cases {
		cases[c.ID] = c.Workflow
	}
	require.NotEmpty(t, cases["play-spelling-trainer"][2].unmet("Incorrect: 2 of 3\nPractice again"))
	packing := cases["plan-packing-list"]
	for _, step := range packing[2:4] {
		require.NotEmpty(t, step.unmet("Merino socks · 240 g\nPower bank · 420 g\nTotal 660 g\nPacked 420 g · 1 of 2 items"))
	}
	require.NotEmpty(t, packing[4].unmet("Power bank · 420 g\nPacked 240 g · 0 of 1 items"))
	base := cases["math-base-convert"]
	require.Empty(t, base[1].unmet("Binary: 0B111111111111\nOctal: 0o7777\nHexadecimal: 0xFFF"))
	require.NotEmpty(t, base[1].unmet("Binary 1111111111111\nOctal 17777\nHex 1FFF"))
	require.NotEmpty(t, base[0].unmet("Binary 11111101001\nOctal 7E9\nHex 3751"))
	require.NotEmpty(t, base[2].unmet("Invalid decimal\nBinary 0b111111111111"))
	stats := cases["math-csv-stats"]
	require.Empty(t, stats[0].unmet("Rows 4 / Sum 80.00 / Mean 20 / Min 9 / Max 31"))
	for _, wrong := range []string{
		"Rows 4 / Sum 20 / Mean 80 / Min 9 / Max 31",
		"Rows 4 / Sum 80 / Mean 20 / Min 31 / Max 9",
		"Rows 4 / Sum 80.46 / Mean 20 / Min 9 / Max 31",
		"Rows 4 / Sum 80 / Mean −20 / Min 9 / Max 31",
	} {
		require.NotEmpty(t, stats[0].unmet(wrong))
	}
	require.NotEmpty(t, stats[1].unmet("Rows 5 / Sum 121 / Mean 24.20 / Min 10 / Max 41"))
	require.NotEmpty(t, cases["math-word-stats"][0].unmet("3 words\n10 sentences\n62 characters\nTop word copper"))
	require.NotEmpty(t, cases["math-line-dedupe"][0].unmet("apple\nbanana\ndate\nfig\npear\n2 unique · 5 duplicates"))
	wrong := "Venue booked · Open · 111 days before\nDemo ready · Done · 10 days before\nFinal invites · Open · 5 days after\n1 of 3 done"
	for _, step := range cases["plan-event-milestones"][3:] {
		require.NotEmpty(t, step.unmet(wrong))
	}
}

func TestMatrixVerifierChecksSignsAndOrder(t *testing.T) {
	s, err := LoadSuite("../../evals/workflows/suite.yaml")
	require.NoError(t, err)
	require.NoError(t, s.Filter(nil, []string{"math-matrix-inverse"}))
	steps := s.Cases[0].Workflow
	require.Empty(t, steps[0].unmet("Determinant\ndet = ad − bc\n10.00\n(5)(4) − (2)(5) = 10\nInverse\n0.40\n-0.20\n-0.50\n0.50"))
	require.Empty(t, steps[0].unmet("det(A) = 10\nInverse: [[0.40, -0.20], [-0.50, +0.50]]"))
	require.Empty(t, steps[1].unmet("Determinant 14\n0.29 −0.14 / −0.21 0.36"))
	for _, tc := range []struct {
		step int
		text string
	}{
		{0, "Determinant 10\n0.40 −0.20 / −0.50 −0.50"},
		{0, "Determinant 10\n0.40 −0.20 / −0.50"},
		{0, "Determinant 10\n−0.40 −0.20 / −0.50 0.50"},
		{0, "Determinant −10\n0.40 −0.20 / −0.50 0.50"},
		{0, "Determinant 10.4\n0.40 −0.20 / −0.50 0.50"},
		{0, "Determinant 10\n0.40 −0.50 / −0.20 0.50"},
		{1, "Determinant 14\n0.29 −0.21 / −0.14 0.36"},
		{1, "Determinant 14\n0.29 −0.14 / −0.21 −0.36"},
		{2, "Determinant 0"},
		{2, "Determinant 0.32\nSingular matrix"},
	} {
		require.NotEmpty(t, steps[tc.step].unmet(tc.text), "incorrect result accepted: %s", tc.text)
	}
}

func TestPlayerPiCallIsIsolated(t *testing.T) {
	dir := t.TempDir()
	pi := filepath.Join(dir, "pi")
	img := filepath.Join(dir, "phone.png")
	require.NoError(t, os.WriteFile(img, []byte("image"), 0600))
	require.NoError(t, os.WriteFile(pi, []byte(`#!/bin/sh
set -eu
test -z "${BUILDER_KEY:-}" && test "$PLAYER_KEY" = "test-only" || exit 9
test "$PWD" = "$HOME" || exit 10
for arg in "$@"; do printf '%s\n' "$arg"; done >"${0%/*}/args"
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":"{\"actions\":[{\"op\":\"click\",\"id\":2}]}","usage":{"cost":{"total":0.003}}}}'
`), 0700))
	t.Setenv("BUILDER_KEY", "unrelated")
	info := &adapterInfo{ProviderEnv: map[string]string{"demo": "PLAYER_KEY"}}
	opt := Options{PiBin: pi, info: info, Env: func(k string) string {
		if k == "PLAYER_OVERRIDE" {
			return "test-only"
		}
		return ""
	}}
	cfg := Player{Provider: "demo", Model: "cheap"}
	_, err := newPlayer(opt, &cfg)
	require.ErrorContains(t, err, "PLAYER_KEY")
	cfg.APIKeyEnv = "PLAYER_OVERRIDE"
	for _, images := range []bool{true, false} {
		cfg.Screenshots = &images
		p, err := newPlayer(opt, &cfg)
		require.NoError(t, err)
		plan, cost, err := p.next(t.Context(), observation{Request: "Count things", Goal: "Add a pear", Screen: screen{Text: "Empty"}}, img)
		require.NoError(t, err)
		require.Equal(t, 0.003, cost)
		require.Equal(t, 2, plan.Actions[0].ID)
		raw, err := os.ReadFile(filepath.Join(dir, "args"))
		require.NoError(t, err)
		args := string(raw)
		for _, flag := range []string{"--no-tools", "--no-session", "--no-context-files", "--no-extensions", "--no-mcp", "Add a pear", "Count things", "Empty"} {
			require.Contains(t, args, flag)
		}
		require.NotContains(t, args, "test-only")
		require.Equal(t, images, strings.Contains(args, "@"+img))
	}
}
