package agenteval

import (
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

func TestOldEventTypesAreReadAsNewOnes(t *testing.T) {
	tr := newEventTracker(&Process{})
	assert.Equal(t, "jigsmith_artifact_saved", tr.observe([]byte(`{"type":"exhibit_artifact_saved"}`)).Type)
	assert.Equal(t, "agent_settled", tr.observe([]byte(`{"type":"agent_settled"}`)).Type)
}

func TestOldArtifactBarNamesStillCount(t *testing.T) {
	d := parseDocument(`<meta name="exhibit-bar" content="overlay"><style>.fab{position:fixed;bottom:var(--exhibit-bar,0px)}</style>`)
	assert.Equal(t, statusPass, checkArtifactBar(Expect{Bar: "overlay"}, d).Status)
}
