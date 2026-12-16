package agenteval

import (
	"fmt"
	"strings"
	"sync"

	"github.com/momja/exhibit-eval/evals/reserved"
)

const reservedCount = 32

// Decode afresh for promotion because normalizing a suite mutates its cases.
func reservedCases() ([]Case, error) {
	entries, err := reserved.Files.ReadDir("cases")
	if err != nil {
		return nil, err
	}
	var cases []Case
	seen := map[string]bool{}
	for _, entry := range entries {
		name := "cases/" + entry.Name()
		data, err := reserved.Files.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var batch []Case
		if err := decodeYAML(name, data, &batch); err != nil {
			return nil, err
		}
		for _, c := range batch {
			key := requestKey(c.Prompt)
			if !strings.HasPrefix(c.ID, "reserved-") || key == "" || seen[key] || len(c.Workflow) < 2 || len(c.Requirements) == 0 || c.Seed != nil {
				return nil, fmt.Errorf("%s: invalid or duplicate reserved task %q", name, c.ID)
			}
			seen[key] = true
			cases = append(cases, c)
		}
	}
	if len(cases) != reservedCount {
		return nil, fmt.Errorf("expected %d reserved tasks, got %d", reservedCount, len(cases))
	}
	return cases, nil
}

func requestKey(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

var reservedRequests = sync.OnceValues(func() (map[string]bool, error) {
	cases, err := reservedCases()
	if err != nil {
		return nil, err
	}
	prompts := map[string]bool{}
	for _, c := range cases {
		prompts[requestKey(c.Prompt)] = true
		for _, followup := range c.Followups {
			prompts[requestKey(followup)] = true
		}
	}
	return prompts, nil
})

// Also catch copies with a different ID and whitespace, including follow-ups.
func rejectReserved(cases []Case, defaultReply string) error {
	prompts, err := reservedRequests()
	if err != nil {
		return err
	}
	if prompts[requestKey(defaultReply)] {
		return fmt.Errorf("default question reply is reserved for promotion")
	}
	for _, c := range cases {
		if strings.HasPrefix(c.ID, "reserved-") || prompts[requestKey(c.Prompt)] || prompts[requestKey(c.QuestionReply)] {
			return fmt.Errorf("case %q is reserved for promotion", c.ID)
		}
		for _, followup := range c.Followups {
			if prompts[requestKey(followup)] {
				return fmt.Errorf("case %q uses a prompt reserved for promotion", c.ID)
			}
		}
	}
	return nil
}
