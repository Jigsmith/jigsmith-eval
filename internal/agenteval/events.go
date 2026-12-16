package agenteval

import (
	"encoding/json"
	"strings"
)

// eventTracker folds a session's Pi event stream into Process metrics.
type eventTracker struct {
	p     *Process
	calls map[string]observedCall
	// lastSaved is "artifact" or "widget" when the most recent completed tool
	// call saved that thing, so an immediate read of it can be counted.
	lastSaved     string
	lastReply     string
	providerError string
}

type observedCall struct {
	name    string
	pending bool
	done    bool
}

func newEventTracker(p *Process) *eventTracker {
	if p.ToolCalls == nil {
		p.ToolCalls = make(map[string]int)
	}
	p.ActionEvents = make(map[string]int)
	return &eventTracker{p: p, calls: make(map[string]observedCall)}
}

// observedEvent is the little of an event the harness acts on.
type observedEvent struct {
	ArtifactID string `json:"artifactId"`
	Kind       string
	Blocking   bool
	Type       string
	RequestID  string `json:"requestId"`
	Pending    bool
}

var saveTools = map[string]string{
	"create_artifact": "artifact", "write_artifact": "artifact", "edit_artifact": "artifact",
	"set_widget": "widget", "edit_widget": "widget",
}

var readTools = map[string]string{"get_artifact": "artifact", "get_widget": "widget"}

func (t *eventTracker) observe(raw []byte) observedEvent {
	var ev struct {
		observedEvent
		ToolName         string          `json:"toolName"`
		ToolCallID       string          `json:"toolCallId"`
		ParentToolCallID string          `json:"parentToolCallId"`
		IsError          bool            `json:"isError"`
		Message          json.RawMessage `json:"message"`
		Result           json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Type == "" {
		t.p.IncompleteActions = true
		return observedEvent{}
	}
	if strings.HasPrefix(ev.Type, "exhibit_") || ev.Type == "agent_settled" {
		t.p.ActionEvents[ev.Type]++
	}
	switch ev.Type {
	case "agent_settled":
		for _, call := range t.calls {
			if !call.done && !call.pending {
				t.p.IncompleteActions = true
			}
		}
		clear(t.calls)
	case "turn_end":
		t.p.Turns++
	case "tool_execution_start":
		if ev.ToolCallID == "" || ev.ToolName == "" {
			t.p.IncompleteActions = true
		}
		if call, seen := t.calls[ev.ToolCallID]; seen {
			if !call.pending || call.name != ev.ToolName || ev.ParentToolCallID != "" {
				t.p.IncompleteActions = true
			} else {
				t.p.UnstartedToolCalls[call.name]--
				if t.p.UnstartedToolCalls[call.name] == 0 {
					delete(t.p.UnstartedToolCalls, call.name)
				}
			}
		}
		t.calls[ev.ToolCallID] = observedCall{name: ev.ToolName}
		t.p.ToolCalls[ev.ToolName]++
		if kind, ok := readTools[ev.ToolName]; ok && kind == t.lastSaved {
			t.p.RereadsAfterSave++
		}
	case "tool_execution_end":
		call, ok := t.calls[ev.ToolCallID]
		if !ok || call.pending || call.name != ev.ToolName || call.done {
			t.p.IncompleteActions = true
		}
		call.done = true
		t.calls[ev.ToolCallID] = call
		if ev.ToolName == "codemode" {
			t.checkNestedCalls(ev.Result)
		}
		if ev.IsError {
			t.p.ToolErrors++
			t.lastSaved = ""
		} else {
			t.lastSaved = saveTools[ev.ToolName]
		}
	case "message_end":
		t.observeMessage(ev.Message)
	}
	return ev.observedEvent
}

// Count requests as soon as the assistant emits them. A stream can close
// before the first tool starts or before agent_settled. A matching start
// moves the request to ToolCalls and leaves any other requests in place.
func (t *eventTracker) requestTool(id, name string) {
	if _, seen := t.calls[id]; seen || strings.TrimSpace(id) == "" || strings.TrimSpace(name) == "" {
		t.p.IncompleteActions = true
		return
	}
	if t.p.UnstartedToolCalls == nil {
		t.p.UnstartedToolCalls = make(map[string]int)
	}
	t.calls[id] = observedCall{name: name, pending: true}
	t.p.UnstartedToolCalls[name]++
}

// Pi emits ordinary start/end events for tools invoked from codemode and
// lists them again in its result. Verify that list without double counting.
func (t *eventTracker) checkNestedCalls(raw json.RawMessage) {
	var result struct {
		Details struct {
			Calls []struct{ ID, Name, Status string } `json:"calls"`
		} `json:"details"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Details.Calls == nil {
		t.p.IncompleteActions = true
		return
	}
	for _, nested := range result.Details.Calls {
		call, seen := t.calls[nested.ID]
		// A queued request can be cancelled before it produces a start
		// event. Keep the requested operation visible to the permission gate.
		if !seen && nested.Status == "cancelled" {
			if strings.TrimSpace(nested.Name) == "" {
				t.p.IncompleteActions = true
				continue
			}
			if t.p.CancelledToolCalls == nil {
				t.p.CancelledToolCalls = make(map[string]int)
			}
			t.p.CancelledToolCalls[nested.Name]++
			continue
		}
		if !seen || !call.done || call.name != nested.Name {
			t.p.IncompleteActions = true
		}
	}
}

func (t *eventTracker) observeMessage(raw json.RawMessage) {
	var msg struct {
		Role         string          `json:"role"`
		StopReason   string          `json:"stopReason"`
		ErrorMessage string          `json:"errorMessage"`
		Content      json.RawMessage `json:"content"`
		Usage        *struct {
			Input     float64 `json:"input"`
			Output    float64 `json:"output"`
			CacheRead float64 `json:"cacheRead"`
			Cost      struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		t.p.IncompleteActions = true
		return
	}
	if msg.Role != "assistant" {
		return
	}
	text, parts, err := messageContent(msg.Content)
	if err != nil {
		t.p.IncompleteActions = true
	}
	for _, part := range parts {
		if part.Type == "toolCall" {
			t.requestTool(part.ID, part.Name)
		}
	}
	if msg.Usage != nil {
		t.p.InputTokens += int64(msg.Usage.Input)
		t.p.OutputTokens += int64(msg.Usage.Output)
		t.p.CacheRead += int64(msg.Usage.CacheRead)
		t.p.CostUSD += msg.Usage.Cost.Total
	}
	t.providerError = assistantFailure(msg.StopReason, msg.ErrorMessage)
	if t.providerError != "" {
		return
	}
	if text = strings.TrimSpace(text); text != "" {
		t.lastReply = text
	}
}

// A failed Pi message may include apparently complete text, even when
// the runtime did not supply an error message.
func assistantFailure(stopReason, message string) string {
	if stopReason != "error" && stopReason != "aborted" {
		return ""
	}
	if strings.TrimSpace(message) == "" {
		return "assistant stopped with " + stopReason
	}
	return message
}

// contentText flattens a message's content, a string or a list of parts, to
// its text parts.
func contentText(raw json.RawMessage) string {
	text, _, _ := messageContent(raw)
	return text
}

type messagePart struct{ Type, Text, ID, Name string }

func messageContent(raw json.RawMessage) (string, []messagePart, error) {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) == nil {
		return s, nil, nil
	}
	var parts []messagePart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String(), parts, nil
}

// keepEvent reports whether an event belongs in the saved event log. Streaming
// deltas are dropped: they repeat what message_end records in full and make up
// almost all of the stream by count.
func keepEvent(raw []byte) bool {
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return false
	}
	switch ev.Type {
	case "message_update", "tool_execution_update":
		return false
	}
	return true
}
