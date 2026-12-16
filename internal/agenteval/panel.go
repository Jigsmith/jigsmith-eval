package agenteval

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// VisualJudge votes once per pair. Family is the model family even when a
// different provider hosts the model. APIKeyEnv names a variable, never a key.
type VisualJudge struct {
	Family    string `yaml:"family" json:"family"`
	Provider  string `yaml:"provider" json:"provider"`
	Model     string `yaml:"model" json:"model"`
	Thinking  string `yaml:"thinking" json:"thinking,omitempty"`
	APIKeyEnv string `yaml:"api_key_env" json:"api_key_env,omitempty"`
}

// JudgeSource records the identity Pi supplied for a response. Missing
// fields stay empty so a configured name never passes for reported metadata.
type JudgeSource struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// Vote maps a blind preference back to the roles. The explanation still
// refers to A and B, so record their order and the exact captures reviewed.
type Vote struct {
	Family       string         `json:"family"`
	Provider     string         `json:"provider"`
	Model        string         `json:"model"`
	Winner       string         `json:"winner"`
	Reason       string         `json:"reason"`
	CostUSD      float64        `json:"cost_usd"`
	Calls        int            `json:"calls"`
	Choice       string         `json:"choice"`
	Thinking     string         `json:"thinking,omitempty"`
	OriginalSide string         `json:"original_side"`
	Evidence     []PanelCapture `json:"evidence"`
	Reported     []JudgeSource  `json:"reported,omitempty"`
}

type visualJudge interface {
	Compare(ctx context.Context, c Case, dir string, original, proposed *Run) (Vote, error)
}

//go:embed prompts/panel.md
var panelPrompt string

type piVisualJudge struct {
	family string
	call   piCall
}

// Recognize common names even behind a provider namespace, regional
// deployment prefix or version alias. Custom models still need a family.
func knownFamily(model string) string {
	for _, word := range strings.FieldsFunc(strings.ToLower(path.Base(model)), func(c rune) bool {
		return c < 'a' || c > 'z'
	}) {
		switch word {
		case "claude", "sonnet", "opus", "haiku":
			return "claude"
		case "gpt", "chatgpt", "codex":
			return "gpt"
		case "pixtral", "mixtral", "ministral":
			return "mistral"
		case "gemini", "gemma", "deepseek", "qwen", "llama", "mistral", "grok", "glm", "kimi", "minimax":
			return word
		}
	}
	return ""
}

func validatePanel(configs []VisualJudge) error {
	if len(configs) < 2 {
		return errors.New("visual panel needs at least two model families")
	}
	families, models := map[string]bool{}, map[string]bool{}
	for _, c := range configs {
		if !caseIDPattern.MatchString(c.Family) || c.Provider == "" || c.Provider == "exhibit-mock" ||
			c.Model == "" || strings.ContainsAny(c.Provider+c.Model, " \t\n\r") {
			return errors.New("each visual judge needs a family, provider and model")
		}
		model, _, _ := strings.Cut(strings.ToLower(path.Base(c.Model)), ":")
		model, _, _ = strings.Cut(model, "@")
		if model == "" || model == "." || model == "/" || models[model] || families[c.Family] {
			return fmt.Errorf("visual judges must use distinct models and families, got %q (%s)", c.Model, c.Family)
		}
		if known := knownFamily(model); known != "" && known != c.Family {
			return fmt.Errorf("visual judge %q must use family %q", c.Model, known)
		}
		families[c.Family], models[model] = true, true
	}
	return nil
}

func newPanel(opt Options, configs []VisualJudge) ([]visualJudge, error) {
	if err := validatePanel(configs); err != nil {
		return nil, err
	}
	if opt.info == nil {
		return nil, errors.New("visual panel needs an adapter description")
	}
	if opt.Env == nil {
		opt.Env = os.Getenv
	}
	bin, err := exec.LookPath(opt.PiBin)
	if err != nil {
		return nil, fmt.Errorf("visual panel: %w", err)
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		return nil, err
	}
	var judges []visualJudge
	for _, v := range configs {
		key, err := variantKey(opt, Variant{Name: "visual judge " + v.Family, Provider: v.Provider, Model: v.Model, APIKeyEnv: v.APIKeyEnv})
		if err != nil {
			return nil, err
		}
		cfg := Judging{Provider: v.Provider, Model: v.Model, Thinking: v.Thinking}
		call := piCall{piBin: bin, cfg: cfg, apiKey: key, keyEnv: opt.info.ProviderEnv[v.Provider], system: panelPrompt}
		judges = append(judges, piVisualJudge{family: v.Family, call: call})
	}
	return judges, nil
}

func (j piVisualJudge) Compare(ctx context.Context, c Case, dir string, original, proposed *Run) (Vote, error) {
	cfg := j.call.cfg
	v := Vote{Family: j.family, Provider: cfg.Provider, Model: cfg.Model, Thinking: cfg.Thinking, OriginalSide: "A"}
	if rand.IntN(2) == 1 {
		v.OriginalSide = "B"
	}
	tmp, err := os.MkdirTemp("", "exhibit-eval-panel-*")
	if err != nil {
		return v, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	// Pi may silently drop unsupported image inputs. Include a visual-only
	// receipt that a text-only answer cannot reliably reproduce.
	code := fmt.Sprintf("%04d", rand.IntN(10000))
	files, evidence, err := panelImages(dir, tmp, c, original, proposed, v.OriginalSide)
	if err != nil {
		return v, err
	}
	v.Evidence = evidence
	card := filepath.Join(tmp, "card.png")
	if err := writeCard(card, code); err != nil {
		return v, err
	}
	files = append(files, card)
	request, err := json.Marshal(struct {
		Request     string   `json:"request"`
		Followups   []string `json:"followups,omitempty"`
		ViewsPerApp int      `json:"views_per_app"`
	}{c.Prompt, c.Followups, len(evidence) / 2})
	if err != nil {
		return v, err
	}
	for {
		reply, err := j.call.invoke(ctx, string(request), files)
		v.Calls++
		v.CostUSD += reply.cost
		if err != nil {
			return v, err
		}
		if err := ctx.Err(); err != nil {
			return v, err
		}
		if err := v.recordSource(reply); err != nil {
			return v, err
		}
		choice, reason, err := parseVote(reply.text, code)
		if err == nil {
			v.Choice, v.Reason = choice, reason
			v.Winner = voteWinner(choice, v.OriginalSide)
			return v, nil
		}
		if v.Calls == 2 {
			return v, err
		}
		// Retry formatting once, keeping the card, images and order fixed.
		// The call is a value copy, so the next comparison starts fresh.
		j.call.system += "\nThe last response could not be verified. Check all four digits and return only the required JSON object."
	}
}

func (v *Vote) recordSource(reply piReply) error {
	var src JudgeSource
	if reply.provider != nil && (json.Unmarshal(reply.provider, &src.Provider) != nil || src.Provider == "") {
		return errors.New("Pi reported an invalid visual judge provider")
	}
	if reply.model != nil && (json.Unmarshal(reply.model, &src.Model) != nil || src.Model == "") {
		return errors.New("Pi reported an invalid visual judge model")
	}
	v.Reported = append(v.Reported, src)
	return v.verifySources()
}

// A provider fallback must never count as an independent vote, including
// after a format retry or when reloading a checkpoint.
func (v Vote) verifySources() error {
	if len(v.Reported) > 0 && len(v.Reported) != v.Calls {
		return errors.New("incomplete visual judge provenance")
	}
	for _, src := range v.Reported {
		if src.Provider != "" && src.Provider != v.Provider {
			return fmt.Errorf("Pi reported visual judge provider %q, expected %q", src.Provider, v.Provider)
		}
		if src.Model != "" && src.Model != v.Model {
			return fmt.Errorf("Pi reported visual judge model %q, expected %q", src.Model, v.Model)
		}
	}
	return nil
}

func voteWinner(choice, originalSide string) string {
	if choice == "tie" {
		return "tie"
	}
	if choice == originalSide {
		return "original"
	}
	return "proposed"
}

// validateSavedVote checks a checkpoint against both the configured judge
// and the actual screenshots, in the order the judge saw them.
func validateSavedVote(v Vote, cfg VisualJudge, c Case, dir string, original, proposed *Run) error {
	if v.Family != cfg.Family || v.Provider != cfg.Provider || v.Model != cfg.Model || v.Thinking != cfg.Thinking {
		return errors.New("saved vote belongs to a different visual judge")
	}
	if (v.Choice != "A" && v.Choice != "B" && v.Choice != "tie") || v.Winner != voteWinner(v.Choice, v.OriginalSide) ||
		strings.TrimSpace(v.Reason) == "" || v.Calls < 1 || v.Calls > 2 || v.CostUSD < 0 || math.IsNaN(v.CostUSD) || math.IsInf(v.CostUSD, 0) {
		return errors.New("invalid saved visual vote")
	}
	if err := v.verifySources(); err != nil {
		return err
	}
	_, evidence, err := panelImages(dir, "", c, original, proposed, v.OriginalSide)
	if err != nil {
		return err
	}
	if !slices.Equal(evidence, v.Evidence) {
		return errors.New("visual evidence changed since the saved vote")
	}
	return nil
}

// Reject ambiguous replies (including duplicate keys) rather than guessing
// which verdict the judge intended.
func parseVote(raw, code string) (winner, reason string, err error) {
	invalid := errors.New("expected one visual vote with winner A, B or tie, a reason and the image code")
	dec := json.NewDecoder(strings.NewReader(raw))
	if tok, e := dec.Token(); e != nil || tok != json.Delim('{') || !json.Valid([]byte(raw)) {
		return "", "", invalid
	}
	fields := map[string]string{}
	for dec.More() {
		token, e := dec.Token()
		key, ok := token.(string)
		var value string
		if e != nil || !ok || fields[key] != "" || dec.Decode(&value) != nil || strings.TrimSpace(value) == "" {
			return "", "", invalid
		}
		fields[key] = value
	}
	if fields["code"] != code {
		return "", "", errors.New("visual judge did not read the image code")
	}
	winner, reason = fields["winner"], strings.TrimSpace(fields["reason"])
	if len(fields) != 3 || reason == "" || (winner != "A" && winner != "B" && winner != "tie") {
		return "", "", invalid
	}
	return winner, reason, nil
}
