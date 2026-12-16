package agenteval

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

//go:embed prompts/player.md
var playerPrompt string

// Control is the visible, actionable part of a form element. Its ID is local
// to a single observation, never a generated selector or a source identifier.
type Control struct {
	ID       int      `json:"id"`
	Kind     string   `json:"kind"`
	Label    string   `json:"label,omitempty"`
	Value    string   `json:"value,omitempty"`
	Options  []string `json:"options,omitempty"`
	Checked  *bool    `json:"checked,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
}

type screen struct {
	Text          string    `json:"text"`
	TextTruncated bool      `json:"text_truncated,omitempty"`
	Controls      []Control `json:"controls"`
	Width         int       `json:"width"`
	Height        int       `json:"height"`
	Scroll        int       `json:"scroll"`
}

type action struct {
	Op   string `json:"op"`
	ID   int    `json:"id,omitempty"`
	Text string `json:"text,omitempty"`
	X    *int   `json:"x,omitempty"`
	Y    *int   `json:"y,omitempty"`
	EndX *int   `json:"end_x,omitempty"`
	EndY *int   `json:"end_y,omitempty"`
}

type plan struct {
	Actions []action `json:"actions,omitempty"`
	Blocked string   `json:"blocked,omitempty"`
}

// Only this allowlist reaches the player. In particular, no builder reply,
// artifact source, requirements, storage or outcome expressions are shared.
type observation struct {
	Request   string    `json:"request"`
	Followups []string  `json:"followups,omitempty"`
	Goal      string    `json:"goal"`
	Remaining int       `json:"actions_left"`
	Screen    screen    `json:"screen"`
	History   []attempt `json:"history,omitempty"`
	Reminder  string    `json:"format_reminder,omitempty"`
}

type navigator interface {
	next(context.Context, observation, string) (plan, float64, error)
}

var errMalformedPlan = errors.New("malformed player response")

type piPlayer struct {
	call   piCall
	images bool
}

func newPlayer(opt Options, p *Player) (navigator, error) {
	key, err := variantKey(opt, Variant{Name: "player", Provider: p.Provider, Model: p.Model, APIKeyEnv: p.APIKeyEnv})
	if err != nil {
		return nil, err
	}
	cfg := Judging{Provider: p.Provider, Model: p.Model, Thinking: p.Thinking}
	return piPlayer{piCall{opt.PiBin, cfg, key, opt.info.ProviderEnv[p.Provider], playerPrompt}, p.Screenshots == nil || *p.Screenshots}, nil
}

func (p piPlayer) next(ctx context.Context, in observation, shot string) (plan, float64, error) {
	// Bound the prompt independently of the page size. Keep the full text for
	// local assertions in the caller.
	if len(in.Screen.Text) > 6000 {
		in.Screen.Text = clip(in.Screen.Text, 6000)
		in.Screen.TextTruncated = true
	}
	message, err := json.Marshal(in)
	if err != nil {
		return plan{}, 0, err
	}
	if len(message) > 100000 {
		return plan{}, 0, errors.New("player observation too large")
	}
	var files []string
	if p.images {
		files = []string{shot}
	}
	reply, cost, err := p.call.text(ctx, string(message), files)
	if err != nil {
		return plan{}, cost, err
	}
	result, err := parsePlan(reply)
	if err != nil {
		return plan{}, cost, fmt.Errorf("%w: %v", errMalformedPlan, err)
	}
	return result, cost, nil
}

func clip(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}

func parsePlan(reply string) (plan, error) {
	var p plan
	reply = strings.TrimSpace(reply)
	if strings.HasPrefix(reply, "```") {
		reply = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(reply, "```"), "json"), "```"))
	}
	dec := json.NewDecoder(strings.NewReader(reply))
	dec.DisallowUnknownFields()
	if !json.Valid([]byte(reply)) {
		return p, errors.New("player did not return JSON")
	}
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("invalid player response: %w", err)
	}
	p.Blocked = strings.TrimSpace(p.Blocked)
	if len(p.Actions) > 5 || (len(p.Actions) > 0) == (p.Blocked != "") {
		return p, errors.New("expected 1–5 actions or a blocked reason")
	}
	for _, a := range p.Actions {
		if err := a.validate(); err != nil {
			return p, err
		}
	}
	return p, nil
}

func (a action) validate() error {
	if len(a.Text) > 512 || a.ID < 0 {
		return errors.New("invalid player text or control ID")
	}
	point := a.X != nil && a.Y != nil
	noPoint := a.X == nil && a.Y == nil
	if a.Op != "drag" && (a.EndX != nil || a.EndY != nil) {
		return errors.New("end coordinates are for drag only")
	}
	switch a.Op {
	case "click":
		if a.Text == "" && ((a.ID > 0 && noPoint) || (a.ID == 0 && point)) {
			return nil
		}
	case "fill", "select":
		if a.ID > 0 && noPoint {
			return nil
		}
	case "press":
		if keyValue(a.Text) != "" && a.ID == 0 && noPoint {
			return nil
		}
	case "scroll":
		if a.Text == "" && a.ID == 0 && a.X == nil && a.Y != nil && *a.Y != 0 && *a.Y >= -2000 && *a.Y <= 2000 {
			return nil
		}
	case "drag":
		if a.ID == 0 && a.Text == "" && point && a.EndX != nil && a.EndY != nil {
			return nil
		}
	case "wait":
		if noPoint && a.ID == 0 && a.Text == "" {
			return nil
		}
	}
	return fmt.Errorf("invalid browser action %q", a.Op)
}
