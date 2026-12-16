package agenteval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Resolve both roles from the frozen comparison. No option on the promotion
// command can substitute a different builder, candidate, tool set or task.
type nomination struct {
	history            *history
	builder            Variant
	original, proposed string
	prompts            [2]string
}

func readJSON(path string, dst any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func loadNomination(dir string) (*nomination, error) {
	var h history
	if err := readJSON(filepath.Join(dir, "evolution.json"), &h); err != nil {
		return nil, err
	}
	if !h.Frozen || len(h.Training) == 0 || h.Validation == nil || len(h.Validation.Ranked) != 2 || h.Fingerprint == "" {
		return nil, fmt.Errorf("promotion needs a completed frozen search")
	}
	// Old searches recorded the preliminary winner as a recommendation.
	if h.Nominee == "" {
		h.Nominee = h.Recommendation
	}
	if h.Nominee == "" || h.Nominee == "control" {
		return nil, fmt.Errorf("no eligible nominee, the search retained the incumbent")
	}
	n := &nomination{history: &h}
	for i, g := range append(slices.Clone(h.Training), *h.Validation) {
		if len(g.Ranked) < 2 || !validPopulation(g.Ranked) || !filepath.IsLocal(g.Directory) || filepath.Base(g.Directory) != g.Directory || g.Directory == "." {
			return nil, fmt.Errorf("invalid frozen round %d", i+1)
		}
		path := filepath.Join(dir, g.Directory)
		var result Results
		if err := readJSON(filepath.Join(path, "results.json"), &result); err != nil {
			return nil, err
		}
		if err := rejectReserved(result.Cases, ""); err != nil {
			return nil, err
		}
		if i < len(h.Training)-1 {
			continue
		}
		// Re-score the last generation and validation. Renaming a losing
		// challenger or editing the recommendation alone cannot nominate it.
		if err := verifyWin(&result, g, h.Nominee); err != nil {
			return nil, fmt.Errorf("%s: %w", g.Directory, err)
		}
		if i < len(h.Training) {
			continue
		}
		if len(result.Cases) != len(h.Holdout) || len(result.Variants) != 2 {
			return nil, fmt.Errorf("incomplete validation")
		}
		for _, c := range result.Cases {
			if !slices.Contains(h.Holdout, c.ID) {
				return nil, fmt.Errorf("unexpected validation task %s", c.ID)
			}
		}
		original, err := os.ReadFile(filepath.Join(path, "control.md"))
		if err != nil {
			return nil, err
		}
		// compare writes one extra newline. Any earlier newlines were part
		// of the base when search appended the nominee's clauses.
		base, ok := strings.CutSuffix(string(original), "\n")
		if !ok || fileRole(base) == "" {
			return nil, fmt.Errorf("invalid frozen control role")
		}
		n.original = base
		n.proposed = g.Ranked[0].role(n.original)
		child, err := os.ReadFile(filepath.Join(path, h.Nominee+".md"))
		if err != nil {
			return nil, err
		}
		if string(child) != n.proposed+"\n" {
			return nil, fmt.Errorf("frozen roles do not match the nominated addition")
		}
		for _, v := range result.Variants {
			b := v.Variant
			b.Name, b.SystemPromptFile = "", ""
			if n.builder.Provider == "" {
				n.builder = b
			}
			if b.Provider == "" || b.Provider == "exhibit-mock" || b.Model == "" || b.SystemPromptAppend != "" || b.Extends != "" || !reflect.DeepEqual(n.builder, b) {
				return nil, fmt.Errorf("expected the same real builder and tools for both roles")
			}
			switch v.Name {
			case "control":
				n.prompts[0] = v.SystemPrompt
			case h.Nominee:
				n.prompts[1] = v.SystemPrompt
			}
		}
		suffix, ok := strings.CutPrefix(n.prompts[0], fileRole(n.original))
		if !ok || n.prompts[1] != fileRole(n.proposed)+suffix {
			return nil, fmt.Errorf("resolved system prompts differ from the frozen roles")
		}
	}
	return n, nil
}

func verifyWin(results *Results, g generation, id string) error {
	if len(results.Cases) == 0 || len(results.Runs) == 0 || g.Ranked[0].ID != id {
		return fmt.Errorf("nominee must have won training and validation")
	}
	population := make([]candidate, len(g.Ranked))
	for i, c := range g.Ranked {
		population[i] = candidate{ID: c.ID, Clauses: c.Clauses}
	}
	for _, r := range results.Runs {
		if r == nil {
			return fmt.Errorf("missing trial")
		}
	}
	reps := len(results.Runs) / (len(population) * len(results.Cases))
	if err := rank(population, results, results.Cases, reps, results.Judge != nil, false); err != nil {
		return err
	}
	if population[0].ID != id || !improved(population, reps*len(results.Cases)) {
		return fmt.Errorf("nomination unsupported by saved trials")
	}
	return nil
}
