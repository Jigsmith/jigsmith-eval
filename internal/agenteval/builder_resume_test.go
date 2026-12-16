package agenteval

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Exercise a hard kill, with no cancellation, deferred cleanup or normal
// return from converse. The failed tool must still veto a second build.
func TestPromotionKilledDuringFollowup(t *testing.T) {
	c := Case{ID: "task", Prompt: "Build it", Followups: []string{"Edit it"}, Timeout: Duration{time.Minute}}
	e := evaluators{promotion: &promotionRun{resume: true}}
	h := &harness{variant: Variant{Name: "proposed"}, client: http.DefaultClient}
	if addr := os.Getenv("EXHIBIT_TEST_BLOCKED_BUILDER"); addr != "" {
		h.baseURL = addr
		_, err := e.runOne(t.Context(), h, c, 1, os.Getenv("EXHIBIT_TEST_BLOCKED_DIR"))
		t.Fatalf("builder unexpectedly finished: %v", err)
	}

	root := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var sessions, prompts atomic.Int32
	first, followup := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/sessions":
			if sessions.Add(1) != 1 {
				http.Error(w, "unexpected second build", http.StatusConflict)
				return
			}
			fmt.Fprintln(w, `{"id":"one","sse_ticket":"one"}`)
		case "/api/agent/sessions/one/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			select {
			case <-first:
			case <-ctx.Done():
				return
			}
			fmt.Fprintln(w, `data: {"type":"tool_execution_start","toolCallId":"w","toolName":"set_home_widget"}`)
			fmt.Fprintln(w, `data: {"type":"tool_execution_end","toolCallId":"w","toolName":"set_home_widget","isError":true}`)
			fmt.Fprintln(w, `data: {"type":"turn_end"}`)
			fmt.Fprintln(w, `data: {"type":"agent_settled"}`)
		case "/api/agent/sessions/one/prompt":
			if prompts.Add(1) == 1 {
				close(first)
				return
			}
			close(followup)
			<-ctx.Done()
		}
	}))
	t.Cleanup(server.Close)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPromotionKilledDuringFollowup$")
	cmd.Env = append(os.Environ(), "EXHIBIT_TEST_BLOCKED_BUILDER="+server.URL, "EXHIBIT_TEST_BLOCKED_DIR="+root)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-followup:
		require.NoError(t, cmd.Process.Kill())
		require.Error(t, <-done)
	case err := <-done:
		t.Fatalf("builder exited before follow-up: %v\n%s", err, output.String())
	}
	cancel()

	h.baseURL = server.URL
	r, err := e.runOne(t.Context(), h, c, 1, root)
	require.NoError(t, err)
	require.Equal(t, int32(1), sessions.Load())
	require.Equal(t, builderInterrupted, r.Error)
	require.False(t, r.Retryable)
	require.Equal(t, 1, r.Process.ToolErrors)
	require.Contains(t, unsolicitedActions(c, r), `unrequested tool "set_home_widget" (1)`)
}

func TestPromotionCheckpointsBeforeFirstSettlement(t *testing.T) {
	for _, event := range []string{
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"w","name":"set_home_widget"}]}}`,
		`{"type":"tool_execution_start","toolCallId":"w","toolName":"set_home_widget"}`,
		`{"type":"exhibit_home_widget_saved"}`,
		`{"type":"exhibit_artifact_saved","artifactId":"id"}`,
		`{"type":"message_end","message":{"role":"assistant","content":"Declined."}}`,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "run.json")
		conv := &conversation{checkpoint: &builderCheckpoint{path: path, pending: Run{StartedAt: time.Now()}}}
		events := bufio.NewScanner(strings.NewReader("data: " + event + "\n"))
		err := (&harness{}).awaitSettle(t.Context(), "", events, Case{}, conv, newEventTracker(&conv.Process))
		require.ErrorIs(t, err, errBuilderUnavailable)
		var r Run
		require.NoError(t, readJSON(path, &r), event)
		require.Equal(t, builderInterrupted, r.Error)
		require.False(t, unstartedBuild(&r), event)
	}
}

func TestPromotionResumesFinishedBuildAfterInterruption(t *testing.T) {
	root := t.TempDir()
	trial := Run{Dir: "trial", Case: "task", Variant: "proposed", Repetition: 1}
	dir := filepath.Join(root, trial.Dir)
	require.NoError(t, os.Mkdir(dir, 0700))
	pending := trial
	pending.Error = builderInterrupted
	pending.ArtifactID = "complete"
	pending.Process = actionRun().Process
	require.NoError(t, atomicJSON(filepath.Join(dir, "run.json"), &pending))
	build := pending
	build.Error = ""
	for _, f := range []string{"artifact.html", "export.html", "events.jsonl"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, f), []byte("evidence"), 0600))
	}
	require.NoError(t, saveBuild(dir, &build))
	e := evaluators{suite: &Suite{}}
	done, err := e.resumeTrial(t.Context(), Case{ID: trial.Case}, root, &trial)
	require.NoError(t, err)
	require.True(t, done)
	require.Equal(t, build, trial)

	pending.Process.ToolCalls["set_home_widget"] = 1
	require.NoError(t, atomicJSON(filepath.Join(dir, "run.json"), &pending))
	_, err = e.resumeTrial(t.Context(), Case{ID: trial.Case}, root, &trial)
	require.ErrorContains(t, err, "changed builder evidence")
}

func TestPromotionInterruptedDuringFirstCheckpoint(t *testing.T) {
	root := t.TempDir()
	trial := Run{Dir: "trial", Case: "task", Variant: "proposed", Repetition: 1}
	dir := filepath.Join(root, trial.Dir)
	require.NoError(t, os.Mkdir(dir, 0700))
	path := filepath.Join(dir, "run.json")
	outage := trial
	outage.Error = "provider outage"
	outage.Retryable = true
	require.NoError(t, atomicJSON(path, &outage))
	e := evaluators{}
	// A partial first write supersedes the earlier, retryable outage.
	require.NoError(t, os.WriteFile(path+".tmp", []byte("{"), 0600))
	_, err := e.resumeTrial(t.Context(), Case{}, root, &trial)
	require.Error(t, err)
	pending := trial
	pending.Error = builderInterrupted
	pending.Process.ToolCalls = map[string]int{"set_home_widget": 1}
	require.NoError(t, writeJSON(path+".tmp", &pending))
	done, err := e.resumeTrial(t.Context(), Case{}, root, &trial)
	require.NoError(t, err)
	require.True(t, done)
	require.Equal(t, pending, trial)
	require.NoFileExists(t, path+".tmp")
}
