package agenteval

import (
	"fmt"
	"regexp"
	"strings"
)

// Player is deliberately independent of the generator and the judge.
type Player struct {
	Provider    string `yaml:"provider" json:"provider"`
	Model       string `yaml:"model" json:"model"`
	Thinking    string `yaml:"thinking" json:"thinking,omitempty"`
	APIKeyEnv   string `yaml:"api_key_env" json:"api_key_env,omitempty"`
	Screenshots *bool  `yaml:"screenshots" json:"screenshots,omitempty"`
}

// Step describes the user's intent and a private, observable postcondition.
// Reload steps run without consulting the player.
type Step struct {
	Goal       string   `yaml:"goal" json:"goal,omitempty"`
	Reload     bool     `yaml:"reload" json:"reload,omitempty"`
	See        []string `yaml:"see" json:"see,omitempty"`
	Absent     []string `yaml:"absent" json:"absent,omitempty"`
	MaxActions int      `yaml:"max_actions" json:"max_actions,omitempty"`
}

func (s *Suite) hasWorkflows() bool {
	for _, c := range s.Cases {
		if len(c.Workflow) > 0 {
			return true
		}
	}
	return false
}

// A filtered suite can contain only static checks or reloads.
func (s *Suite) workflowPlayer(opt Options) (navigator, error) {
	for _, c := range s.Cases {
		for _, step := range c.Workflow {
			if !step.Reload {
				if opt.player != nil {
					return opt.player, nil
				}
				if s.Player == nil {
					return nil, fmt.Errorf("case %s requires a player", c.ID)
				}
				return newPlayer(opt, s.Player)
			}
		}
	}
	return nil, nil
}

func (s *Step) validate(player *Player) error {
	if (strings.TrimSpace(s.Goal) != "") == s.Reload {
		return fmt.Errorf("choose exactly one of goal or reload")
	}
	if s.Reload {
		if s.MaxActions != 0 {
			return fmt.Errorf("reload cannot have max_actions")
		}
	} else {
		if player == nil {
			return fmt.Errorf("goal requires a suite player")
		}
		if s.MaxActions == 0 {
			s.MaxActions = 6
		}
		if s.MaxActions < 1 || s.MaxActions > 16 {
			return fmt.Errorf("max_actions must be 1..16")
		}
	}
	if len(s.See)+len(s.Absent) == 0 {
		return fmt.Errorf("need at least one see or absent expression")
	}
	seen := map[string]bool{}
	for _, patterns := range [][]string{s.See, s.Absent} {
		for _, pattern := range patterns {
			r, err := regexp.Compile(pattern)
			if err != nil {
				return err
			}
			if strings.TrimSpace(pattern) == "" || r.MatchString("") || seen[pattern] {
				return fmt.Errorf("empty-matching or repeated expression %q", pattern)
			}
			seen[pattern] = true
		}
	}
	return nil
}

func (s Step) unmet(text string) []string {
	var missing []string
	for _, pattern := range s.See {
		if !regexp.MustCompile(pattern).MatchString(text) {
			missing = append(missing, "missing "+pattern)
		}
	}
	for _, pattern := range s.Absent {
		if regexp.MustCompile(pattern).MatchString(text) {
			missing = append(missing, "still visible "+pattern)
		}
	}
	return missing
}
