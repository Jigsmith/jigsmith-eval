package agenteval

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Jigsmith was called Exhibit. Adapters, suites, shells and artifacts from
// before the rename still use the old names. This file is the only Go code
// that knows them: it accepts an old name and hands the rest of the package
// the new one.

const (
	currentPrefix = "jigsmith"
	legacyPrefix  = "exhibit"
	mockProvider  = currentPrefix + "-mock"
	legacyMock    = legacyPrefix + "-mock"
)

// DefaultAdapter is the adapter to use when -adapter is not given: the one
// named by JIGSMITH_EVAL_ADAPTER, or else jigsmith-eval-adapter on PATH.
func DefaultAdapter() string {
	for _, key := range []string{"JIGSMITH_EVAL_ADAPTER", "EXHIBIT_EVAL_ADAPTER"} {
		if bin := os.Getenv(key); bin != "" {
			return bin
		}
	}
	const name = "jigsmith-eval-adapter"
	if _, err := exec.LookPath(name); err != nil {
		if old, err := exec.LookPath("exhibit-eval-adapter"); err == nil {
			return old
		}
	}
	return name
}

// currentName replaces a leading old product name, as in the event type
// exhibit_artifact_saved or the provider exhibit-mock.
func currentName(name string) string {
	if rest, ok := strings.CutPrefix(name, legacyPrefix); ok && (strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "_")) {
		return currentPrefix + rest
	}
	return name
}

// The scripted model signs the artifacts it changes, under the product's name at
// the time. A check for the old signature has to accept both.
const (
	legacyMarker  = "updated by " + legacyPrefix + " mock agent"
	currentMarker = "updated by " + currentPrefix + " mock agent"
)

// eitherSignature widens a pattern that quotes the old signature to match the
// new one too. It repeats the whole pattern, since the signature may sit inside
// \Q...\E or other syntax where an alternation would not be read as one.
func eitherSignature(pattern string) string {
	if _, err := regexp.Compile(pattern); err != nil || !strings.Contains(pattern, legacyMarker) {
		return pattern // nothing to widen, or a mistake for the loader to report
	}
	// A group keeps each copy's flags to itself.
	group := func(p string) string {
		if _, err := regexp.Compile("(?:" + p + ")"); err != nil {
			p += `\E` // an open \Q would quote the closing parenthesis
		}
		return "(?:" + p + ")"
	}
	return group(pattern) + "|" + group(strings.ReplaceAll(pattern, legacyMarker, currentMarker))
}

// useCurrentNames updates a suite written before the rename: the scripted
// model's name, and checks for what it writes.
func (s *Suite) useCurrentNames() {
	for i := range s.Variants {
		v := &s.Variants[i]
		v.Provider, v.Model = currentName(v.Provider), currentName(v.Model)
	}
	for _, c := range s.Cases {
		for i, re := range c.Expect.MustMatch {
			c.Expect.MustMatch[i] = eitherSignature(re)
		}
	}
}

// adapterNames spells a provider and model the way this adapter knows them. An
// adapter built before the rename offers only the old name for the scripted model.
func (a *adapterInfo) adapterNames(provider, model string) (string, string) {
	_, current := a.ProviderEnv[mockProvider]
	_, legacy := a.ProviderEnv[legacyMock]
	if provider != mockProvider || current || !legacy {
		return provider, model
	}
	return legacyMock, strings.Replace(model, mockProvider, legacyMock, 1)
}

// barMode is the artifact bar setting an artifact asks for, read as the app
// reads it: the first jigsmith-bar element decides, or without one the first
// exhibit-bar element, so an artifact saved before the rename still opts in.
func (d *document) barMode() string {
	mode, ok := d.FirstMeta["jigsmith-bar"]
	if !ok {
		mode = d.FirstMeta["exhibit-bar"]
	}
	return strings.TrimSpace(mode)
}

func (d *document) usesBarHeight() bool {
	return strings.Contains(d.Source, "--jigsmith-bar") || strings.Contains(d.Source, "--exhibit-bar")
}
