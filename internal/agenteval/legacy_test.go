package agenteval

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultAdapterPrefersTheNewNames(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("JIGSMITH_EVAL_ADAPTER", "")
	t.Setenv("EXHIBIT_EVAL_ADAPTER", "")
	assert.Equal(t, "jigsmith-eval-adapter", DefaultAdapter(), "the name to report when nothing is installed")

	old := filepath.Join(dir, "exhibit-eval-adapter")
	require.NoError(t, os.WriteFile(old, nil, 0700))
	assert.Equal(t, old, DefaultAdapter())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "jigsmith-eval-adapter"), nil, 0700))
	assert.Equal(t, "jigsmith-eval-adapter", DefaultAdapter())

	t.Setenv("EXHIBIT_EVAL_ADAPTER", "/old")
	assert.Equal(t, "/old", DefaultAdapter())
	t.Setenv("JIGSMITH_EVAL_ADAPTER", "/new")
	assert.Equal(t, "/new", DefaultAdapter())
}

func TestOldSuitesRunOnOldAndNewAdapters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "suite.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`name: old
variants: [{name: mock, provider: exhibit-mock, model: exhibit-mock-1}]
cases: [{id: counter, prompt: Build a counter}]
`), 0600))
	s, err := LoadSuite(path)
	require.NoError(t, err)
	v := s.Variants[0]
	assert.Equal(t, "jigsmith-mock", v.Provider)
	assert.Equal(t, "jigsmith-mock-1", v.Model)

	for prefix, info := range map[string]*adapterInfo{
		"jigsmith": {ProviderEnv: map[string]string{"jigsmith-mock": "JIGSMITH_MOCK_API_KEY"}},
		"exhibit":  {ProviderEnv: map[string]string{"exhibit-mock": "EXHIBIT_MOCK_API_KEY"}},
	} {
		provider, model := info.adapterNames(v.Provider, v.Model)
		assert.Equal(t, prefix+"-mock", provider)
		assert.Equal(t, prefix+"-mock-1", model)
		key, err := variantKey(Options{info: info}, v)
		require.NoError(t, err)
		assert.Equal(t, "mock-key", key)
	}
}

func TestOldMockMarkerMatchesOldAndNewMocks(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cases.yaml"), []byte(`
- {id: filed, prompt: Add a footer, expect: {must_match: ["updated by exhibit mock agent"]}}
`), 0600))
	path := filepath.Join(dir, "suite.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`name: old
variants: [{name: mock, provider: exhibit-mock, model: exhibit-mock-1}]
case_files: [cases.yaml]
cases: [{id: inline, prompt: Add a footer, expect: {must_match: ["updated by exhibit mock agent"]}}]
`), 0600))
	s, err := LoadSuite(path)
	require.NoError(t, err)
	require.Len(t, s.Cases, 2)
	for _, c := range s.Cases {
		for product, want := range map[string]string{"exhibit": statusPass, "jigsmith": statusPass, "another": statusFail} {
			source := "<!-- updated by " + product + " mock agent -->"
			assert.Equal(t, want, checkPattern(c.Expect.MustMatch[0], true, source).Status, "%s: %s", c.ID, product)
		}
	}
}

func TestWidenedMarkerPatternsKeepTheirMeaning(t *testing.T) {
	for pattern, frame := range map[string]string{
		`\Qupdated by exhibit mock agent\E`:         "<!-- %s -->",
		`<!-- \Qupdated by exhibit mock agent`:      "<!-- %s -->",
		`^updated by exhibit mock agent$`:           "%s",
		`(?i)<!-- updated by exhibit mock agent`:    "<!-- %s -->",
		`(?s)<body>.*updated by exhibit mock agent`: "<body>\n%s",
	} {
		re := eitherSignature(pattern)
		for _, marker := range []string{legacyMarker, currentMarker} {
			source := fmt.Sprintf(frame, marker)
			assert.Equal(t, statusPass, checkPattern(re, true, source).Status, "%s on %q", pattern, source)
		}
	}
	anchored := eitherSignature(`^updated by exhibit mock agent$`)
	assert.Equal(t, statusFail, checkPattern(anchored, true, "not "+currentMarker).Status)
	assert.Equal(t, "(updated by exhibit mock agent", eitherSignature("(updated by exhibit mock agent"), "left for the loader to reject")
}

func TestOldEventTypesAreReadAsNewOnes(t *testing.T) {
	tr := newEventTracker(&Process{})
	assert.Equal(t, "jigsmith_artifact_saved", tr.observe([]byte(`{"type":"exhibit_artifact_saved"}`)).Type)
	assert.Equal(t, "agent_settled", tr.observe([]byte(`{"type":"agent_settled"}`)).Type)
}

func TestOldArtifactBarNamesStillCount(t *testing.T) {
	d := parseDocument(`<meta name="exhibit-bar" content="overlay"><style>.fab{position:fixed;bottom:var(--exhibit-bar,0px)}</style>`)
	assert.Equal(t, statusPass, checkArtifactBar(Expect{Bar: "overlay"}, d).Status)
}

func TestArtifactBarModeFollowsTheApp(t *testing.T) {
	meta := func(name, content string) string { return `<meta name="` + name + `" content="` + content + `">` }
	for source, want := range map[string]string{
		meta("jigsmith-bar", "band") + meta("exhibit-bar", "overlay"):  "band",
		meta("exhibit-bar", "overlay") + meta("jigsmith-bar", "band"):  "band",
		meta("jigsmith-bar", "overlay") + meta("exhibit-bar", "band"):  "overlay",
		meta("exhibit-bar", "band") + meta("jigsmith-bar", "overlay"):  "overlay",
		meta("jigsmith-bar", "band") + meta("jigsmith-bar", "overlay"): "band",
		meta("exhibit-bar", "overlay") + meta("exhibit-bar", "band"):   "overlay",
		meta("jigsmith-bar", " overlay "):                              "overlay",
		meta("jigsmith-bar", "Overlay"):                                "band",
		meta("jigsmith-bar", "overlya"):                                "band",
		meta("Jigsmith-Bar", "overlay"):                                "band",
		`<meta name="jigsmith-bar">` + meta("exhibit-bar", "overlay"):  "band",

		// A template's contents are inert.
		"<template>" + meta("jigsmith-bar", "overlay") + "</template>" + meta("jigsmith-bar", "band"):                     "band",
		"<template><template></template>" + meta("jigsmith-bar", "overlay") + "</template>" + meta("exhibit-bar", "band"): "band",
		"<template><template>" + meta("jigsmith-bar", "band") + "</template></template>" + meta("exhibit-bar", "overlay"): "overlay",
	} {
		d := parseDocument(source + `<style>.fab{bottom:var(--jigsmith-bar,0px)}</style>`)
		assert.Equal(t, statusPass, checkArtifactBar(Expect{Bar: want}, d).Status, source)
	}
}
