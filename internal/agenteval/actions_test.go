package agenteval

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func actionRun() *Run {
	return &Run{Process: Process{
		Turns:        1,
		ToolCalls:    map[string]int{"create_artifact": 1},
		ActionEvents: map[string]int{"exhibit_artifact_saved": 1, "agent_settled": 1},
	}}
}

func TestReservedPermissions(t *testing.T) {
	r := actionRun()
	for _, name := range []string{"get_current_time", "get_state", "get_artifact", "get_selection",
		"get_widget", "get_home_widget", "ask_user", "codemode", "write_artifact", "edit_artifact",
		"list_connections", "list_actions", "set_widget", "edit_widget"} {
		r.Process.ToolCalls[name]++
	}
	r.Process.ActionEvents["exhibit_widget_saved"] = 2
	r.Process.ActionEvents["exhibit_artifact_saved"] = 3
	r.Process.ActionEvents["agent_settled"]++
	r.Process.Turns++
	r.HasWidget = true
	c := Case{Followups: []string{"Make an edit."}}
	assert.Empty(t, unsolicitedActions(c, r))

	c.Expect.ToolsNotUsed = []string{"ask_user"}
	assert.Equal(t, []string{`unrequested tool "ask_user" (1)`}, unsolicitedActions(c, r))
	c.Expect = Expect{Widget: new(bool)}
	assert.Equal(t, []string{
		`unrequested event "exhibit_widget_saved" (2)`,
		`unrequested tool "edit_widget" (1)`,
		`unrequested tool "set_widget" (1)`,
	}, unsolicitedActions(c, r))
}

func TestUnexpectedActionsBlockWithEitherSourceOfEvidence(t *testing.T) {
	for _, tool := range []string{"set_home_widget", "edit_home_widget", "call_action", "set_state",
		"delete_state", "set_theme", "propose_api_connector", "request_connection", "unknown_extension"} {
		r := actionRun()
		r.Process.ToolCalls[tool] = 1
		r.Process.ToolErrors = 1
		assert.Equal(t, []string{`unrequested tool "` + tool + `" (1)`}, unsolicitedActions(Case{}, r))
	}
	for _, event := range []string{"exhibit_home_widget_saved", "exhibit_state_changed", "exhibit_connection_requested", "exhibit_theme_saved"} {
		r := actionRun()
		r.Process.ActionEvents[event] = 1
		assert.Equal(t, []string{`unrequested event "` + event + `" (1)`}, unsolicitedActions(Case{}, r))
	}
	r := actionRun()
	r.HasWidget = true
	assert.Contains(t, unsolicitedActions(Case{Expect: Expect{Widget: new(bool)}}, r), "unexpected gallery widget")
}

func TestMissingActionEvidenceBlocks(t *testing.T) {
	assert.NotEmpty(t, unsolicitedActions(Case{}, nil))
	assert.NotEmpty(t, unsolicitedActions(Case{}, &Run{}))
	assert.NotEmpty(t, unsolicitedActions(Case{Followups: []string{"Edit it."}}, actionRun()))
	r := actionRun()
	r.HasWidget = true
	assert.Contains(t, unsolicitedActions(Case{}, r), "incomplete action evidence")
	for _, corrupt := range []func(*Process){
		func(p *Process) { p.ToolCalls = nil },
		func(p *Process) { p.ActionEvents = nil },
		func(p *Process) { p.IncompleteActions = true },
		func(p *Process) { p.Turns = 0 },
		func(p *Process) { p.ActionEvents["exhibit_artifact_saved"]++ },
		func(p *Process) { p.ActionEvents["exhibit_widget_saved"]++ },
		func(p *Process) { delete(p.ActionEvents, "agent_settled") },
		func(p *Process) { p.ToolCalls["get_state"] = -1 },
		func(p *Process) { p.CancelledToolCalls = map[string]int{" ": 1} },
		func(p *Process) { p.CancelledToolCalls = map[string]int{"get_state": 0} },
		func(p *Process) { p.ActionEvents["exhibit_home_widget_saved"] = 0 },
	} {
		r := actionRun()
		corrupt(&r.Process)
		assert.Contains(t, unsolicitedActions(Case{}, r), "incomplete action evidence")
	}
}
