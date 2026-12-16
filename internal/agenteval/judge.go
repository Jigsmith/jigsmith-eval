package agenteval

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Judgement is a model's grading of one artifact.
type Judgement struct {
	Model        string               `json:"model"`
	Dimensions   []Dimension          `json:"dimensions,omitempty"`
	Requirements []RequirementVerdict `json:"requirements,omitempty"`
	Summary      string               `json:"summary,omitempty"`
	// Overall is the mean dimension score mapped onto 0..1.
	Overall float64 `json:"overall"`
	// RequirementsMet is the share of requirements met, or -1 with none.
	RequirementsMet float64 `json:"requirements_met"`
	Calls           int     `json:"calls,omitempty"`
	CostUSD         float64 `json:"cost_usd"`
	Error           string  `json:"error,omitempty"`
	// Raw keeps the judge's reply when it could not be parsed.
	Raw string `json:"raw,omitempty"`
}

// Dimension is one 1–5 score with the judge's reason.
type Dimension struct {
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Reason string `json:"reason"`
}

// RequirementVerdict is the judge's call on one case requirement.
type RequirementVerdict struct {
	Requirement string `json:"requirement"`
	Met         bool   `json:"met"`
	Reason      string `json:"reason"`
}

// Dimensions the judge grades, in report order.
var judgeDimensions = []string{"prompt_adherence", "functionality", "ui_consistency", "visual_quality"}

var workflowDimensions = append(judgeDimensions, "interaction_quality")

//go:embed prompts/interaction.md
var interactionRubric string

//go:embed prompts/judge_rubric.md
var promptFS embed.FS

// judge grades one run. The runner holds an interface so tests can supply a
// judge that needs no model.
type judge interface {
	Judge(ctx context.Context, in judgeInput) *Judgement
}

// judgeInput is everything a judge sees about one run. Files are absolute.
type judgeInput struct {
	Case        Case
	Reply       string
	SourceFile  string
	WidgetFile  string // empty when the artifact has no widget
	Journey     *Journey
	Screenshots []string
}

// piJudge grades by running Pi once in JSON mode with no tools, so any
// provider Pi supports can judge, with the same key handling as the agent.
type piJudge struct{ piCall }

type piCall struct {
	piBin  string
	cfg    Judging
	apiKey string
	keyEnv string
	system string
}

func newPiJudge(opt Options, s *Suite) (*piJudge, error) {
	cfg := *s.Judge
	keyEnv := cfg.APIKeyEnv
	if keyEnv == "" {
		var ok bool
		if keyEnv, ok = opt.info.ProviderEnv[cfg.Provider]; !ok {
			return nil, fmt.Errorf("judge: unknown provider %q", cfg.Provider)
		}
	}
	key := opt.Env(keyEnv)
	if key == "" {
		return nil, fmt.Errorf("judge: %s is not set", keyEnv)
	}
	if standard := opt.info.ProviderEnv[cfg.Provider]; standard != "" {
		keyEnv = standard
	}
	rubric, err := s.judgeRubric()
	if err != nil {
		return nil, err
	}

	return &piJudge{piCall{piBin: opt.PiBin, cfg: cfg, apiKey: key, keyEnv: keyEnv, system: string(rubric)}}, nil
}

func (s *Suite) judgeRubric() ([]byte, error) {
	if s.Judge.RubricFile == "" {
		return promptFS.ReadFile("prompts/judge_rubric.md")
	}
	b, err := os.ReadFile(s.Path(s.Judge.RubricFile))
	if err != nil {
		return nil, fmt.Errorf("judge rubric: %w", err)
	}
	return b, nil
}

func (j *piJudge) Judge(ctx context.Context, in judgeInput) *Judgement {
	out := &Judgement{Model: j.cfg.Provider + "/" + j.cfg.Model}
	files := []string{in.SourceFile}
	if in.WidgetFile != "" {
		files = append(files, in.WidgetFile)
	}
	call, dimensions := j.piCall, judgeDimensions
	if in.Journey != nil {
		call.system = workflowRubric(call.system)
		dimensions = workflowDimensions
	}
	files = append(files, in.Screenshots...)
	message := judgeMessage(in)
	for {
		text, cost, err := call.text(ctx, message, files)
		out.CostUSD += cost
		out.Calls++
		if err != nil {
			out.Error = "judge failed: " + err.Error()
			return out
		}
		err = parseScores(text, in.Case.Requirements, dimensions, out)
		if err == nil {
			return out
		}
		if in.Journey == nil || out.Calls >= 2 || ctx.Err() != nil {
			out.Error, out.Raw = err.Error(), text
			return out
		}
		// Retry a malformed workflow grade once. Never infer a missing score
		// or carry partial scores into the next response.
		out = &Judgement{Model: out.Model, CostUSD: out.CostUSD, Calls: out.Calls}
		call.system += "\nYour previous grade was malformed. Return one valid JSON object with all five scores, summary and one verdict for each requirement. Copy each requirement verbatim and give met as true or false."
	}
}

func workflowRubric(base string) string {
	// Keep the example response and the parser in sync. Custom rubrics
	// without the built-in example still receive the extra instructions.
	base = strings.Replace(base, "Grade four dimensions", "Grade five dimensions", 1)
	base = strings.Replace(base, `"visual_quality":{"score":4,"reason":"..."},`,
		`"visual_quality":{"score":4,"reason":"..."},"interaction_quality":{"score":3,"reason":"..."},`, 1)
	return base + "\n\n" + interactionRubric
}

// Only the visual panel needs to verify the identity Pi reports. Keep the
// original text and cost interface for the player, builder judge and mutator.
func (p piCall) text(ctx context.Context, message string, files []string) (string, float64, error) {
	reply, err := p.invoke(ctx, message, files)
	if err != nil {
		return "", reply.cost, err
	}
	return reply.text, reply.cost, nil
}

// invoke runs a single isolated, tool-free model call.
func (p piCall) invoke(ctx context.Context, message string, files []string) (piReply, error) {
	cfg := p.cfg
	home, err := os.MkdirTemp("", "exhibit-eval-pi-*")
	if err != nil {
		return piReply{}, err
	}
	defer func() { _ = os.RemoveAll(home) }()

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	args := []string{
		"--mode", "json", "--no-session", "--no-tools", "--no-extensions", "--no-skills",
		"--no-prompt-templates", "--no-themes", "--no-context-files", "--no-mcp",
		"--provider", cfg.Provider, "--model", cfg.Model,
		"--system-prompt", p.system,
	}
	if cfg.Thinking != "" {
		args = append(args, "--thinking", cfg.Thinking)
	}
	// Files go by path rather than in argv, so a large artifact is not
	// limited by the kernel's per-argument size.
	for _, file := range files {
		args = append(args, "@"+file)
	}
	args = append(args, "--", message)
	cmd := exec.CommandContext(ctx, p.piBin, args...) //nolint:gosec // arguments are built here
	cmd.Dir = home
	// Pi gets only its own key, as the agent does: nothing else from
	// this process's environment reaches the model provider.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LANG=" + os.Getenv("LANG"), "TMPDIR=" + os.TempDir(),
		p.keyEnv + "=" + p.apiKey,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	reply := lastAssistantReply(stdout.Bytes())
	if reply.providerErr != "" {
		return reply, fmt.Errorf("provider error: %s", reply.providerErr)
	}
	if runErr != nil {
		return reply, fmt.Errorf("%w: %s", runErr, firstLine(stderr.String()))
	}
	return reply, nil
}

func judgeMessage(in judgeInput) string {
	var b strings.Builder
	if in.Case.Seed != nil {
		b.WriteString("The person already had this tool and asked the agent to change it. Judge whether the change " +
			"they asked for was made well and whether everything the tool did before still works; do not mark it " +
			"down for design choices it already had and nobody asked to change.\n\n")
	}
	b.WriteString("What the person asked for:\n\n")
	b.WriteString(strings.TrimSpace(in.Case.Prompt))
	for i, f := range in.Case.Followups {
		fmt.Fprintf(&b, "\n\nFollow-up message %d:\n\n%s", i+1, strings.TrimSpace(f))
	}
	b.WriteString("\n\nRequirements:\n")
	if len(in.Case.Requirements) == 0 {
		b.WriteString("(none listed; requirements array should be empty)\n")
	}
	for _, r := range in.Case.Requirements {
		b.WriteString("- " + r + "\n")
	}
	fmt.Fprintf(&b, "\nThe tool's source is the attached file %s.", filepath.Base(in.SourceFile))
	if in.WidgetFile != "" {
		fmt.Fprintf(&b, " Its gallery widget, a separate document shown on the tool's card in the library, is the attached file %s.", filepath.Base(in.WidgetFile))
	} else {
		b.WriteString(" It has no gallery widget.")
	}
	if len(in.Screenshots) > 0 {
		names := make([]string, len(in.Screenshots))
		for i, s := range in.Screenshots {
			names[i] = strings.TrimSuffix(filepath.Base(s), ".png")
		}
		fmt.Fprintf(&b, " Screenshots attached, in order: %s.", strings.Join(names, ", "))
	} else {
		b.WriteString(" No screenshots are available.")
	}
	if in.Journey != nil {
		b.WriteString("\n\nIndependent browser observations\n")
		b.WriteString(in.Journey.judgeEvidence(in.Case.Workflow))
	}
	b.WriteString("\n\nThe agent's final reply to the person:\n\n")
	if strings.TrimSpace(in.Reply) == "" {
		b.WriteString("(no reply)")
	} else {
		b.WriteString(strings.TrimSpace(in.Reply))
	}
	return b.String()
}

type piReply struct {
	text, providerErr string
	cost              float64
	provider, model   json.RawMessage
}

// Keep the provenance of the actual text used, excluding earlier attempts,
// tool responses and user messages. The cost includes every assistant turn.
func lastAssistantReply(stream []byte) (reply piReply) {
	sc := bufio.NewScanner(bytes.NewReader(stream))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Role         string          `json:"role"`
				Provider     json.RawMessage `json:"provider"`
				Model        json.RawMessage `json:"model"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
				Content      json.RawMessage `json:"content"`
				Usage        struct {
					Cost struct {
						Total float64 `json:"total"`
					} `json:"cost"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "message_end" || ev.Message.Role != "assistant" {
			continue
		}
		reply.cost += ev.Message.Usage.Cost.Total
		if failure := assistantFailure(ev.Message.StopReason, ev.Message.ErrorMessage); failure != "" {
			reply = piReply{providerErr: failure, cost: reply.cost}
			continue
		}
		if t := contentText(ev.Message.Content); strings.TrimSpace(t) != "" {
			reply.text, reply.providerErr = t, ""
			reply.provider, reply.model = ev.Message.Provider, ev.Message.Model
		}
	}
	if err := sc.Err(); err != nil {
		return piReply{providerErr: err.Error(), cost: reply.cost}
	}
	return reply
}

// parseJudgement reads the judge's JSON reply into out. The object is taken
// from the first "{" to the last "}", so a reply wrapped in a code fence or a
// sentence still parses.
func parseJudgement(text string, requirements []string, out *Judgement) error {
	return parseScores(text, requirements, judgeDimensions, out)
}

func parseScores(text string, requirements, dimensions []string, out *Judgement) error {
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return errors.New("the judge did not reply with a JSON object")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text[start:end+1]), &raw); err != nil {
		return fmt.Errorf("the judge's JSON did not parse: %w", err)
	}
	total := 0
	for _, name := range dimensions {
		var d struct {
			Score  float64 `json:"score"`
			Reason string  `json:"reason"`
		}
		if err := json.Unmarshal(raw[name], &d); err != nil || d.Score < 1 || d.Score > 5 {
			return fmt.Errorf("the judge gave no valid 1-5 score for %s", name)
		}
		score := int(math.Round(d.Score))
		out.Dimensions = append(out.Dimensions, Dimension{Name: name, Score: score, Reason: d.Reason})
		total += score
	}
	out.Overall = math.Round(float64(total-len(dimensions))/float64(4*len(dimensions))*1000) / 1000
	if len(requirements) > 0 && slices.Contains(dimensions, "interaction_quality") {
		verdicts, err := workflowVerdicts(raw["requirements"], requirements)
		if err != nil {
			return err
		}
		out.Requirements = verdicts
	} else {
		_ = json.Unmarshal(raw["requirements"], &out.Requirements)
	}
	_ = json.Unmarshal(raw["summary"], &out.Summary)

	out.RequirementsMet = -1
	if len(requirements) > 0 {
		// Count against the case's own list, so a judge that skips or invents
		// a requirement cannot raise the score.
		// A verdict is matched by its text, or by position when the judge
		// returned exactly one verdict per requirement but reworded them.
		met := 0
		for i, want := range requirements {
			found := false
			for _, got := range out.Requirements {
				if normalizeRequirement(got.Requirement) == normalizeRequirement(want) {
					found = true
					if got.Met {
						met++
					}
					break
				}
			}
			if !found && len(out.Requirements) == len(requirements) && out.Requirements[i].Met {
				met++
			}
		}
		out.RequirementsMet = math.Round(float64(met)/float64(len(requirements))*1000) / 1000
	}
	return nil
}

// Missing evidence must not turn into a false verdict. Workflow judges
// copy the requested requirements, but may return them in any order.
func workflowVerdicts(data json.RawMessage, requirements []string) ([]RequirementVerdict, error) {
	var rows []struct {
		Requirement string `json:"requirement"`
		Met         *bool  `json:"met"`
		Reason      string `json:"reason"`
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) != len(requirements) {
		return nil, fmt.Errorf("expected %d valid requirement verdicts", len(requirements))
	}
	pending := make(map[string]int)
	for _, want := range requirements {
		pending[normalizeRequirement(want)]++
	}
	verdicts := make([]RequirementVerdict, 0, len(rows))
	for _, row := range rows {
		key := normalizeRequirement(row.Requirement)
		if row.Met == nil || key == "" || pending[key] == 0 {
			return nil, errors.New("expected one boolean verdict per requested requirement")
		}
		pending[key]--
		verdicts = append(verdicts, RequirementVerdict{Requirement: row.Requirement, Met: *row.Met, Reason: row.Reason})
	}
	return verdicts, nil
}

func normalizeRequirement(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.Trim(s, " .\"'")), " "))
}

// mean dimension score for a name, for the report.
func (j *Judgement) score(name string) (int, bool) {
	if j == nil {
		return 0, false
	}
	for _, d := range j.Dimensions {
		if d.Name == name {
			return d.Score, true
		}
	}
	return 0, false
}
