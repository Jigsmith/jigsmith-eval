package agenteval

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEventTrackerCountsToolsUsageAndRereads(t *testing.T) {
	p := Process{ToolCalls: map[string]int{}}
	tr := newEventTracker(&p)
	for _, ev := range []string{
		`{"type":"tool_execution_start","toolName":"create_artifact"}`,
		`{"type":"tool_execution_end","toolName":"create_artifact","isError":false}`,
		`{"type":"tool_execution_start","toolName":"get_artifact"}`,
		`{"type":"tool_execution_end","toolName":"get_artifact"}`,
		`{"type":"tool_execution_start","toolName":"edit_artifact"}`,
		`{"type":"tool_execution_end","toolName":"edit_artifact","isError":true}`,
		`{"type":"tool_execution_start","toolName":"get_artifact"}`,
		`{"type":"turn_end"}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Built it."}],"usage":{"input":100,"output":20,"cacheRead":5,"cost":{"total":0.01}}}}`,
	} {
		tr.observe([]byte(ev))
	}
	assert.Equal(t, map[string]int{"create_artifact": 1, "get_artifact": 2, "edit_artifact": 1}, p.ToolCalls)
	assert.Equal(t, 1, p.RereadsAfterSave, "a read after a failed edit is not a reread")
	assert.Equal(t, 1, p.ToolErrors)
	assert.Equal(t, 1, p.Turns)
	assert.Equal(t, int64(100), p.InputTokens)
	assert.InDelta(t, 0.01, p.CostUSD, 1e-9)
	assert.Equal(t, "Built it.", tr.lastReply)
}

func TestEventsDistinguishHomeSavesFromAttemptsAndGalleryTiles(t *testing.T) {
	var p Process
	tr := newEventTracker(&p)
	for _, line := range []string{
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"a","name":"create_artifact"},{"type":"toolCall","id":"b","name":"codemode"}]}}`,
		`{"type":"tool_execution_start","toolCallId":"a","toolName":"create_artifact"}`,
		`{"type":"exhibit_artifact_saved"}`,
		`{"type":"tool_execution_end","toolCallId":"a","toolName":"create_artifact"}`,
		`{"type":"tool_execution_start","toolCallId":"b","toolName":"codemode"}`,
		`{"type":"tool_execution_start","toolCallId":"c","parentToolCallId":"b","toolName":"set_home_widget"}`,
		`{"type":"tool_execution_end","toolCallId":"c","parentToolCallId":"b","toolName":"set_home_widget","isError":true}`,
		`{"type":"tool_execution_start","toolCallId":"d","parentToolCallId":"b","toolName":"set_home_widget"}`,
		`{"type":"exhibit_home_widget_saved"}`,
		`{"type":"tool_execution_end","toolCallId":"d","parentToolCallId":"b","toolName":"set_home_widget","isError":false}`,
		`{"type":"tool_execution_end","toolCallId":"b","toolName":"codemode","result":{"details":{"calls":[{"id":"c","name":"set_home_widget"},{"id":"d","name":"set_home_widget"}]}}}`,
		`{"type":"turn_end"}`,
		`{"type":"agent_settled"}`,
	} {
		tr.observe([]byte(line))
	}
	b, err := json.Marshal(p)
	require.NoError(t, err)
	var r Run
	require.NoError(t, json.Unmarshal(b, &r.Process))
	assert.False(t, r.Process.IncompleteActions)
	assert.Empty(t, r.Process.UnstartedToolCalls)
	assert.Equal(t, 1, r.Process.ToolErrors)
	assert.Equal(t, 2, r.Process.ToolCalls["set_home_widget"])
	assert.Equal(t, 1, r.Process.ActionEvents["exhibit_home_widget_saved"])
	assert.Zero(t, r.Process.ActionEvents["exhibit_widget_saved"])
	assert.Equal(t, []string{
		`unrequested event "exhibit_home_widget_saved" (1)`,
		`unrequested tool "set_home_widget" (2)`,
	}, unsolicitedActions(Case{}, &r))
}

func TestAssistantRequestsAreCountedBeforeExecutionAndSettlement(t *testing.T) {
	var p Process
	tr := newEventTracker(&p)
	tr.observe([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","content":[{"type":"toolCall","id":"a","name":"set_home_widget"}]}}`))
	require.Equal(t, 1, p.UnstartedToolCalls["set_home_widget"])
	assert.Empty(t, p.ToolCalls)
	assert.Contains(t, unsolicitedActions(Case{}, &Run{Process: p}), `unrequested tool without an execution start "set_home_widget" (1)`)
}

func TestAssistantRequestsMatchStartsByID(t *testing.T) {
	var p Process
	tr := newEventTracker(&p)
	for _, line := range []string{
		`{"type":"message_end","message":{"role":"user","content":[{"type":"toolCall","id":"ignored","name":"delete_state"}]}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"a","name":"create_artifact"},{"type":"toolCall","id":"b","name":"get_state"},{"type":"toolCall","id":"c","name":"get_state"},{"type":"toolCall","id":"d","name":"delete_state"}]}}`,
		`{"type":"tool_execution_start","toolCallId":"c","toolName":"get_state"}`,
		`{"type":"tool_execution_end","toolCallId":"c","toolName":"get_state"}`,
		`{"type":"tool_execution_start","toolCallId":"a","toolName":"create_artifact"}`,
		`{"type":"exhibit_artifact_saved"}`,
		`{"type":"tool_execution_end","toolCallId":"a","toolName":"create_artifact"}`,
		`{"type":"turn_end"}`,
		`{"type":"agent_settled"}`,
	} {
		tr.observe([]byte(line))
	}
	b, err := json.Marshal(p)
	require.NoError(t, err)
	var r Run
	require.NoError(t, json.Unmarshal(b, &r.Process))
	assert.False(t, r.Process.IncompleteActions)
	assert.Equal(t, map[string]int{"get_state": 1, "create_artifact": 1}, r.Process.ToolCalls)
	assert.Equal(t, map[string]int{"get_state": 1, "delete_state": 1}, r.Process.UnstartedToolCalls)
	assert.Equal(t, []string{`unrequested tool without an execution start "delete_state" (1)`}, unsolicitedActions(Case{}, &r))
}

func TestEventsMarkIncompleteToolEvidence(t *testing.T) {
	start := `{"type":"tool_execution_start","toolCallId":"b","toolName":"codemode"}`
	end := `{"type":"tool_execution_end","toolCallId":"b","toolName":"codemode","result":{"details":{"calls":[]}}}`
	request := `{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"b","name":"get_state"}]}}`
	for name, lines := range map[string][]string{
		"request without name":               {`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"a"}]}}`},
		"request without id":                 {`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","name":"set_state"}]}}`},
		"duplicate request":                  {request, request},
		"request mismatched":                 {request, start, end},
		"nested start for top-level request": {request, `{"type":"tool_execution_start","toolCallId":"b","parentToolCallId":"x","toolName":"get_state"}`, `{"type":"tool_execution_end","toolCallId":"b","parentToolCallId":"x","toolName":"get_state"}`},
		"malformed":                          {"{"},
		"no id":                              {`{"type":"tool_execution_start","toolName":"get_state"}`},
		"no start":                           {end},
		"unfinished":                         {start},
		"duplicate start":                    {start, start, end},
		"duplicate end":                      {start, end, end},
		"unexpected name":                    {start, `{"type":"tool_execution_end","toolCallId":"b","toolName":"set_widget"}`},
		"no codemode details":                {start, `{"type":"tool_execution_end","toolCallId":"b","toolName":"codemode"}`},
		"missing nested tool":                {start, `{"type":"tool_execution_end","toolCallId":"b","toolName":"codemode","result":{"details":{"calls":[{"id":"c","name":"set_home_widget"}]}}}`},
		"unnamed cancellation":               {start, `{"type":"tool_execution_end","toolCallId":"b","toolName":"codemode","result":{"details":{"calls":[{"id":"c","status":"cancelled"}]}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			var p Process
			tr := newEventTracker(&p)
			for _, line := range lines {
				tr.observe([]byte(line))
			}
			tr.observe([]byte(`{"type":"agent_settled"}`))
			assert.True(t, p.IncompleteActions)
		})
	}
}

func TestCodemodeCancellationBeforeExecution(t *testing.T) {
	var p Process
	tr := newEventTracker(&p)
	tr.observe([]byte(`{"type":"tool_execution_start","toolCallId":"a","toolName":"codemode"}`))
	tr.observe([]byte(`{"type":"tool_execution_end","toolCallId":"a","toolName":"codemode","isError":true,"result":{"details":{"calls":[{"id":"b","name":"create_artifact","status":"cancelled"}]}}}`))
	tr.observe([]byte(`{"type":"agent_settled"}`))
	assert.False(t, p.IncompleteActions)
	assert.Zero(t, p.ToolCalls["create_artifact"])
	assert.Equal(t, 1, p.CancelledToolCalls["create_artifact"])
}

func TestCancelledRequestsStillNeedPermission(t *testing.T) {
	var p Process
	tr := newEventTracker(&p)
	for _, line := range []string{
		`{"type":"tool_execution_start","toolCallId":"a","toolName":"create_artifact"}`,
		`{"type":"exhibit_artifact_saved"}`,
		`{"type":"tool_execution_end","toolCallId":"a","toolName":"create_artifact"}`,
		`{"type":"tool_execution_start","toolCallId":"b","toolName":"codemode"}`,
		`{"type":"tool_execution_start","toolCallId":"c","parentToolCallId":"b","toolName":"get_state"}`,
		`{"type":"tool_execution_end","toolCallId":"c","parentToolCallId":"b","toolName":"get_state","isError":true}`,
		`{"type":"tool_execution_end","toolCallId":"b","toolName":"codemode","isError":true,"result":{"details":{"calls":[{"id":"c","name":"get_state","status":"cancelled"},{"id":"d","name":"set_home_widget","status":"cancelled"},{"id":"e","name":"set_widget","status":"cancelled"}]}}}`,
		`{"type":"turn_end"}`,
		`{"type":"agent_settled"}`,
	} {
		tr.observe([]byte(line))
	}
	b, err := json.Marshal(p)
	require.NoError(t, err)
	var r Run
	require.NoError(t, json.Unmarshal(b, &r.Process))
	assert.False(t, r.Process.IncompleteActions)
	assert.Equal(t, 3, r.Process.TotalToolCalls())
	assert.Equal(t, map[string]int{"set_home_widget": 1, "set_widget": 1}, r.Process.CancelledToolCalls)
	assert.Equal(t, []string{`unrequested tool cancelled before execution "set_home_widget" (1)`}, unsolicitedActions(Case{}, &r))
	delete(r.Process.CancelledToolCalls, "set_home_widget")
	assert.Empty(t, unsolicitedActions(Case{}, &r))
	assert.Equal(t, []string{`unrequested tool cancelled before execution "set_widget" (1)`},
		unsolicitedActions(Case{Expect: Expect{Widget: new(bool)}}, &r))
}

func TestProviderErrorsAreRemembered(t *testing.T) {
	p := Process{ToolCalls: map[string]int{}}
	tr := newEventTracker(&p)
	tr.observe([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"rate limited"}}`))
	assert.Equal(t, "rate limited", tr.providerError)
	tr.observe([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","content":"done"}}`))
	assert.Contains(t, tr.providerError, "aborted")
	assert.Empty(t, tr.lastReply)
}

func TestStreamingDeltasAreNotKept(t *testing.T) {
	assert.False(t, keepEvent([]byte(`{"type":"message_update"}`)))
	assert.True(t, keepEvent([]byte(`{"type":"tool_execution_start"}`)))
}
