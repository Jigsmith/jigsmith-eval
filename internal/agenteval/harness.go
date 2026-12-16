package agenteval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// The adapter receives the file contents without terminal newlines.
func fileRole(contents string) string { return strings.TrimRight(contents, "\n") }

// variantRolePrompt is the role prompt override a variant asks for, or "" for
// Exhibit's default.
func variantRolePrompt(s *Suite, v Variant, defaultRole string) (string, error) {
	role := ""
	if v.SystemPromptFile != "" {
		b, err := os.ReadFile(s.Path(v.SystemPromptFile))
		if err != nil {
			return "", fmt.Errorf("variant %q: %w", v.Name, err)
		}
		role = fileRole(string(b))
	}
	if extra := v.SystemPromptAppend; extra != "" {
		if path, ok := strings.CutPrefix(extra, "@"); ok {
			b, err := os.ReadFile(s.Path(path))
			if err != nil {
				return "", fmt.Errorf("variant %q: %w", v.Name, err)
			}
			extra = string(b)
		}
		if role == "" {
			role = defaultRole
		}
		role += "\n\n" + strings.TrimSpace(extra)
	}
	return role, nil
}

// conversation is what one case's session produced, before any scoring.
type conversation struct {
	ArtifactID string
	Title      string
	Source     string
	Widget     string
	Export     []byte
	Reply      string
	Process    Process
	Events     [][]byte
	checkpoint *builderCheckpoint
}

const builderInterrupted = "builder interrupted after activity"

// Persist the latest promotion evidence before waiting for another event,
// asking a question, sending a follow-up, or reading the artifact back.
// A provider outage before any work remains eligible for a retry.
type builderCheckpoint struct {
	path    string
	pending Run
}

func (b *builderCheckpoint) observe(conv *conversation, tracker *eventTracker, event string) error {
	if b == nil || event == "message_update" || event == "tool_execution_update" {
		return nil
	}
	r := &b.pending
	r.Process, r.Reply, r.ArtifactID = conv.Process, tracker.lastReply, conv.ArtifactID
	settled := event == "agent_settled" && tracker.providerError == ""
	if !settled && unstartedBuild(r) {
		return nil
	}
	r.Duration = time.Since(r.StartedAt).Seconds()
	r.Error = builderInterrupted
	return atomicJSON(b.path, r)
}

// A failed request or provider error can be retried during promotion only
// when there is no observed builder activity to discard.
var errBuilderUnavailable = errors.New("builder unavailable")

// converse runs one case: a session in create mode (or on the seeded
// artifact), the prompt, each follow-up after the previous turn settles, then
// the saved artifact read back through the API.
func (h *harness) converse(ctx context.Context, c Case, checkpoint *builderCheckpoint) (*conversation, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout.Duration)
	defer cancel()

	sessionReq := map[string]any{}
	if c.Seed != nil {
		id, err := h.seedArtifact(ctx, c.Seed)
		if err != nil {
			return nil, fmt.Errorf("seed artifact: %w", err)
		}
		sessionReq["artifact_id"] = id
	}
	var created struct {
		ID         string `json:"id"`
		Ticket     string `json:"sse_ticket"`
		ArtifactID string `json:"artifact_id"`
	}
	if err := h.call(ctx, "POST", "/api/agent/sessions", sessionReq, &created); err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	path := "/api/agent/sessions/" + created.ID
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = h.call(closeCtx, "DELETE", path, nil, nil)
	}()
	// Open the stream before sending the prompt, using the same single-use
	// ticket the gallery receives. The case context bounds the entire stream.
	req, err := http.NewRequestWithContext(ctx, "GET", h.baseURL+path+"/events?ticket="+url.QueryEscape(created.Ticket), nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("open event stream: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("open event stream: %s", resp.Status)
	}
	events := bufio.NewScanner(resp.Body)
	events.Buffer(make([]byte, 64<<10), 64<<20)
	conv := &conversation{ArtifactID: created.ArtifactID, checkpoint: checkpoint}
	tracker := newEventTracker(&conv.Process)
	var convErr error
	for i, message := range append([]string{c.Prompt}, c.Followups...) {
		if err := h.call(ctx, "POST", "/api/agent/sessions/"+created.ID+"/prompt",
			map[string]any{"message": message}, nil); err != nil {
			convErr = fmt.Errorf("%w: send message %d: %w", errBuilderUnavailable, i+1, err)
			break
		}
		if err := h.awaitSettle(ctx, path, events, c, conv, tracker); err != nil {
			convErr = fmt.Errorf("message %d: %w", i+1, err)
			break
		}
	}
	conv.Reply = tracker.lastReply

	if conv.ArtifactID == "" {
		if convErr == nil {
			convErr = errors.New("the agent never saved an artifact")
		}
		return conv, convErr
	}
	// Whatever was saved is read back even when the conversation failed part
	// way, so a timed-out run still shows what it got to; its error stays on
	// the record. The read gets its own deadline, since ctx may be spent.
	readCtx, cancelRead := context.WithTimeout(context.Background(), time.Minute)
	defer cancelRead()
	if err := h.readArtifact(readCtx, conv); err != nil && convErr == nil {
		convErr = err
	}
	return conv, convErr
}

// seedArtifact stores a case's starting artifact through the same API a
// person's upload, widget save and storage writes go through, and returns its
// id. Each run gets a fresh copy, so one run's edits never reach another's.
func (h *harness) seedArtifact(ctx context.Context, sd *Seed) (string, error) {
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := h.call(ctx, "POST", "/api/artifacts", map[string]any{"body": sd.source}, &created); err != nil {
		return "", fmt.Errorf("create: %w", err)
	}
	id := created.Artifact.ID
	if id == "" {
		return "", errors.New("create returned no id")
	}
	if sd.widget != "" {
		if err := h.call(ctx, "PUT", "/api/artifacts/"+id+"/widget", map[string]any{"body": sd.widget}, nil); err != nil {
			return "", fmt.Errorf("widget: %w", err)
		}
	}
	for key, value := range sd.state {
		if err := h.call(ctx, "PUT", "/api/artifacts/"+id+"/state", map[string]any{"key": key, "value": value}, nil); err != nil {
			return "", fmt.Errorf("state %q: %w", key, err)
		}
	}
	return id, nil
}

// awaitSettle consumes events until the turn settles, answering any questions
// the agent asks along the way.
func (h *harness) awaitSettle(ctx context.Context, path string, events *bufio.Scanner, c Case, conv *conversation, tracker *eventTracker) error {
	for events.Scan() {
		data, ok := bytes.CutPrefix(events.Bytes(), []byte("data: "))
		if !ok {
			continue
		}
		if keepEvent(data) {
			conv.Events = append(conv.Events, bytes.Clone(data))
		}
		ev := tracker.observe(data)
		if ev.Type == "exhibit_artifact_saved" {
			conv.ArtifactID = ev.ArtifactID
		}
		if err := conv.checkpoint.observe(conv, tracker, ev.Type); err != nil {
			return fmt.Errorf("checkpoint builder activity: %w", err)
		}
		switch ev.Type {
		case "agent_settled":
			if tracker.providerError != "" {
				return fmt.Errorf("%w: provider error: %s", errBuilderUnavailable, tracker.providerError)
			}
			return nil
		case "exhibit_stream_gap", "exhibit_session_closed":
			return fmt.Errorf("incomplete event stream: %s", ev.Type)
		case "exhibit_interaction", "exhibit_questions":
			if !ev.Pending {
				continue
			}
			if ev.Type == "exhibit_interaction" && ev.Kind != "questions" {
				if ev.Blocking {
					return fmt.Errorf("unhandled interaction %q", ev.Kind)
				}
				continue
			}
			answer := map[string]string{"message": c.QuestionReply}
			if err := h.call(ctx, "POST", path+"/questions/"+url.PathEscape(ev.RequestID), answer, nil); err != nil {
				return fmt.Errorf("answer questions: %w", err)
			}
			conv.Process.Questions++
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := events.Err(); err != nil {
		return fmt.Errorf("%w: %w", errBuilderUnavailable, err)
	}
	return fmt.Errorf("%w: the event stream closed before the turn settled", errBuilderUnavailable)
}

// readArtifact reads what was saved through the same API a browser uses.
func (h *harness) readArtifact(ctx context.Context, conv *conversation) error {
	var art struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := h.call(ctx, "GET", "/api/artifacts/"+conv.ArtifactID+"?body=true", nil, &art); err != nil {
		return fmt.Errorf("read artifact: %w", err)
	}
	conv.Title, conv.Source = art.Title, art.Body

	var widget struct {
		Body string `json:"body"`
	}
	if err := h.call(ctx, "GET", "/api/artifacts/"+conv.ArtifactID+"/widget", nil, &widget); err != nil &&
		!strings.Contains(err.Error(), "404") {
		return fmt.Errorf("read widget: %w", err)
	}
	conv.Widget = widget.Body

	export, err := h.raw(ctx, "GET", "/api/artifacts/"+conv.ArtifactID+"/export")
	if err != nil {
		return fmt.Errorf("export artifact: %w", err)
	}
	conv.Export = export
	return nil
}

func (h *harness) call(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.baseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (h *harness) raw(ctx context.Context, method, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, h.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s: %d", method, path, resp.StatusCode)
	}
	return data, err
}
