package agenteval

import (
	"fmt"
	"slices"
	"strings"
)

// unsolicitedActions applies the reserved workflows' permissions. The builder
// may save its artifact, read the session, inspect available actions or
// connections, check the clock, ask questions, and compute with codemode.
// Nested tools follow the same rules. Only cases expecting a gallery tile
// permit set_widget and edit_widget. A tile never grants permission to save
// a native Home Screen widget, change user state, or contact another service.
// Unknown tools, unsuccessful unauthorized calls and missing evidence all
// block promotion.
func unsolicitedActions(c Case, r *Run) []string {
	if r == nil {
		return []string{"missing action evidence"}
	}
	p := r.Process
	events := p.ActionEvents
	incomplete := !completeActions(c, r)

	var reasons []string
	checkTools := func(calls map[string]int, label string) {
		for tool, attempts := range calls {
			if strings.TrimSpace(tool) == "" || attempts <= 0 {
				incomplete = true
				continue
			}
			if !permittedTool(c.Expect, tool) {
				reasons = append(reasons, fmt.Sprintf("%s %q (%d)", label, tool, attempts))
			}
		}
	}
	checkTools(p.ToolCalls, "unrequested tool")
	checkTools(p.UnstartedToolCalls, "unrequested tool without an execution start")
	checkTools(p.CancelledToolCalls, "unrequested tool cancelled before execution")
	for event, count := range events {
		if event == "" || count <= 0 {
			incomplete = true
			continue
		}
		switch event {
		case "agent_settled", "exhibit_artifact_saved", "exhibit_message", "exhibit_questions",
			"exhibit_interaction", "exhibit_source_prepared", "exhibit_source_read":
			continue
		case "exhibit_widget_saved":
			if c.Expect.WantsWidget() {
				continue
			}
		}
		reasons = append(reasons, fmt.Sprintf("unrequested event %q (%d)", event, count))
	}
	if r.HasWidget && !c.Expect.WantsWidget() && events["exhibit_widget_saved"] == 0 {
		reasons = append(reasons, "unexpected gallery widget")
	}
	if incomplete {
		reasons = append(reasons, "incomplete action evidence")
	}
	slices.Sort(reasons)
	return reasons
}

func completeActions(c Case, r *Run) bool {
	p := r.Process
	messages := 1 + len(c.Followups)
	if p.IncompleteActions || p.Turns < messages || p.ActionEvents["agent_settled"] != messages {
		return false
	}
	saves := p.ActionEvents["exhibit_artifact_saved"]
	writes := p.ToolCalls["create_artifact"] + p.ToolCalls["write_artifact"] + p.ToolCalls["edit_artifact"]
	if saves < 1 || saves > writes {
		return false
	}
	// Reserved tasks start without a seed. A new gallery tile needs an
	// observed write attempt and evidence of a committed save.
	tiles := p.ActionEvents["exhibit_widget_saved"]
	if r.HasWidget && tiles == 0 {
		return false
	}
	return tiles <= p.ToolCalls["set_widget"]+p.ToolCalls["edit_widget"]
}

func permittedTool(e Expect, tool string) bool {
	if slices.Contains(e.ToolsNotUsed, tool) {
		return false
	}
	switch tool {
	case "create_artifact", "write_artifact", "edit_artifact", "get_artifact",
		"get_state", "get_widget", "get_home_widget", "get_selection", "get_current_time",
		"list_actions", "list_connections", "ask_user", "codemode":
		return true
	case "set_widget", "edit_widget":
		return e.WantsWidget()
	}
	return false
}
