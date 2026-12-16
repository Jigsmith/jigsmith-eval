package agenteval

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A rate limit before the first tool call can be retried. If the agent
// later settles without saving an app, a third invocation must not reroll it.
func TestPromotionOnlyRetriesUnstartedBuilds(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/sessions":
			fmt.Fprintln(w, `{"id":"one","sse_ticket":"one"}`)
		case "/api/agent/sessions/one/events":
			if attempts.Add(1) == 1 {
				fmt.Fprintln(w, `data: {"type":"exhibit_message"}`)
				fmt.Fprintln(w, `data: {"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"HTTP 429"}}`)
			} else {
				fmt.Fprintln(w, `data: {"type":"message_end","message":{"role":"assistant","content":"I cannot do that."}}`)
			}
			fmt.Fprintln(w, `data: {"type":"turn_end"}`)
			fmt.Fprintln(w, `data: {"type":"agent_settled"}`)
		}
	}))
	defer server.Close()
	h := &harness{variant: Variant{Name: "proposed"}, baseURL: server.URL, client: server.Client()}
	e := evaluators{promotion: &promotionRun{resume: true}}
	c := Case{ID: "task", Prompt: "Build it", Timeout: Duration{time.Minute}}
	root := t.TempDir()
	run := func() *Run {
		r, err := e.runOne(t.Context(), h, c, 1, root)
		require.NoError(t, err)
		return r
	}
	unavailable := run()
	require.Contains(t, unavailable.Error, "HTTP 429")
	require.True(t, unavailable.Retryable)
	noApp := run()
	require.Contains(t, noApp.Error, "never saved")
	require.False(t, noApp.Retryable)
	require.Equal(t, noApp, run())
	require.Equal(t, int32(2), attempts.Load())
	for _, proc := range []Process{
		{ToolCalls: map[string]int{"set_home_widget": 1}},
		{CancelledToolCalls: map[string]int{"set_state": 1}},
		{UnstartedToolCalls: map[string]int{"set_home_widget": 1}},
		{ActionEvents: map[string]int{"exhibit_home_widget_saved": 1}},
		{IncompleteActions: true},
	} {
		require.False(t, unstartedBuild(&Run{Process: proc}))
	}
}

func TestRetainPartialCaptureFailures(t *testing.T) {
	for _, desktop := range []bool{true, false} {
		before := &BrowserPass{Errors: []string{"intermittent crash"}, CaptureErrors: []string{"capture failed"}}
		if desktop {
			before.Shots = []Shot{{Name: "desktop-light"}}
		}
		partial := &BrowserPass{CaptureErrors: []string{"desktop failed"}}
		retainFailures(partial, before)
		require.Empty(t, partial.Shots)
		current := &BrowserPass{Visible: true}
		retainFailures(current, partial)
		require.Equal(t, !desktop, current.allVisible())
		require.Equal(t, before.Errors, current.Errors)
		require.Empty(t, current.CaptureErrors)
	}
}

func TestBrowserPromotionKeepsRuntimeFailureAfterPlayerRecovery(t *testing.T) {
	br := testBrowser(t)
	s, pairs, _, _ := sample(t)
	p := pairs[0]
	root := t.TempDir()
	dir := filepath.Join(root, p.proposed.Dir)
	require.NoError(t, os.MkdirAll(dir, 0700))
	p.task.Workflow = []Step{{Goal: "Increment", MaxActions: 1, See: []string{"Count 1"}}}
	for _, file := range []string{"artifact.html", "export.html", "events.jsonl"} {
		body := `<!doctype html><button onclick="this.textContent='Count 1'">Count 0</button>`
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(body), 0600))
	}
	build := *p.proposed
	build.Browser, build.Journey, build.HasWidget = nil, nil, false
	require.NoError(t, saveBuild(dir, &build))
	// The opening render crashed once before the player went offline. The
	// same build has a working button when the player returns.
	first := build
	first.Browser = &BrowserPass{Visible: true, Errors: []string{"intermittent crash"}}
	first.Journey = &Journey{Error: "player unavailable"}
	require.NoError(t, atomicJSON(filepath.Join(dir, "run.json"), first))
	e := evaluators{suite: s, br: br, player: playFunc(func(context.Context, observation, string) (plan, float64, error) {
		return plan{Actions: []action{{Op: "click", ID: 1}}}, 0, nil
	})}
	done, err := e.resumeTrial(t.Context(), p.task, root, p.proposed)
	require.NoError(t, err)
	require.True(t, done)
	require.True(t, p.proposed.Journey.Passed)
	require.Equal(t, first.Browser.Errors, p.proposed.Browser.Errors)
	require.False(t, completed(p.proposed))
	var d decision
	d.check(p)
	require.Contains(t, strings.Join(d.Reasons, " "), "runtime error")
}

func TestFailedFollowupCannotBeRebuilt(t *testing.T) {
	var sessions atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/agent/sessions":
			sessions.Add(1)
			fmt.Fprintln(w, `{"id":"one","sse_ticket":"one"}`)
		case "/api/agent/sessions/one/events":
			fmt.Fprintln(w, `data: {"type":"exhibit_artifact_saved","artifactId":"saved"}`)
			fmt.Fprintln(w, `data: {"type":"agent_settled"}`)
			fmt.Fprintln(w, `data: {"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"service unavailable"}}`)
			fmt.Fprintln(w, `data: {"type":"agent_settled"}`)
		case "/api/artifacts/saved":
			fmt.Fprintln(w, `{"title":"Partial","body":"<p>saved before failure</p>"}`)
		case "/api/artifacts/saved/export":
			fmt.Fprintln(w, `<p>saved before failure</p>`)
		}
	}))
	defer server.Close()
	h := &harness{variant: Variant{Name: "proposed"}, baseURL: server.URL, client: server.Client()}
	e := evaluators{promotion: &promotionRun{}}
	c := Case{ID: "task", Prompt: "Build it", Followups: []string{"Change the counter"}, Timeout: Duration{time.Minute}}
	root := t.TempDir()
	r, err := e.runOne(t.Context(), h, c, 1, root)
	require.NoError(t, err)
	require.Contains(t, r.Error, "service unavailable")
	require.Positive(t, r.SourceSize)
	require.False(t, r.Retryable)
	require.Nil(t, r.Browser)
	require.Empty(t, r.Checks, "a failed builder must stop before any assessments")
	require.FileExists(t, filepath.Join(root, r.Dir, "artifact.html"))
	e.promotion.resume = true
	recovered, err := e.runOne(t.Context(), h, c, 1, root)
	require.NoError(t, err)
	require.Equal(t, r, recovered)
	require.Equal(t, int32(1), sessions.Load())
}
