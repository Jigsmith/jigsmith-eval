package agenteval

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdapterProtocolAndKeyIsolation(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "adapter")
	write := func(body string) { require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nset -eu\n"+body), 0700)) }
	write(`echo '{"protocol":99}'`)
	opt := Options{Adapter: bin}
	require.ErrorContains(t, opt.prepare(t.Context()), "protocol")
	t.Setenv("UNRELATED_SECRET", "private")
	write(`test -z "${UNRELATED_SECRET:-}"
case "$1" in
 describe) echo '{"protocol":1,"role":"base","provider_env":{"test":"TEST_KEY"}}' ;;
 serve)
  test -z "${TEST_KEY:-}"
  read -r config
  case "$config" in *'"api_key":"sample-key"'*) ;; *) exit 1 ;; esac
  echo '{"protocol":1,"url":"http://127.0.0.1:12345","token":"local","system_prompt":"base"}'
  cat >/dev/null
  ;;
esac`)
	t.Setenv("TEST_KEY", "sample-key")
	opt.Env = os.Getenv
	require.NoError(t, opt.prepare(t.Context()))
	require.NotEmpty(t, opt.info.Digest)
	log, err := os.CreateTemp(dir, "log")
	require.NoError(t, err)
	defer func() { _ = log.Close() }()
	h, err := newHarness(t.Context(), opt, dir, log, &Suite{}, Variant{Name: "foo", Provider: "test"})
	require.NoError(t, err)
	h.close()
	require.Equal(t, "base", h.systemPrompt)
}

func TestRejectPartialStream(t *testing.T) {
	await := func(stream string) error {
		events := bufio.NewScanner(strings.NewReader(": ping\n\n" + stream))
		conv := &conversation{}
		return (&harness{}).awaitSettle(t.Context(), "", events, Case{}, conv, newEventTracker(&conv.Process))
	}
	require.EqualError(t, await("data: {\"type\":\"message_end\"}\n\n"), "the event stream closed before the turn settled")

	// A settle follows each terminal event, so ignoring the event would succeed.
	const settled = "data: {\"type\":\"agent_settled\"}\n\n"
	for _, prefix := range []string{"jigsmith_", "exhibit_"} {
		for event, want := range map[string]string{
			`stream_gap"`:     "incomplete event stream: jigsmith_stream_gap",
			`session_closed"`: "incomplete event stream: jigsmith_session_closed",
			`interaction","pending":true,"kind":"approval","blocking":true`: `unhandled interaction "approval"`,
		} {
			line := `data: {"type":"` + prefix + event + "}\n\n"
			require.EqualError(t, await(line+settled), want, line)
		}
	}
}

func testBrowser(t *testing.T) *browser {
	t.Helper()
	if testing.Short() || FindChromium("") == "" {
		t.Skip("requires Chromium")
	}
	b, err := newBrowser(FindChromium(""))
	if err != nil && strings.Contains(err.Error(), "No usable sandbox") && os.Getenv("CHROMIUM_BIN") == "" && os.Getenv("CHROMIUM_TEST_BINARY") == "" {
		t.Skip("auto-detected Chromium has no usable sandbox on this host")
	}
	require.NoError(t, err)
	t.Cleanup(b.Close)
	return b
}

func TestBrowserScopesStorageAndFilesToOneShot(t *testing.T) {
	b := testBrowser(t)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "server.log"), []byte("private"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "export.html"), []byte(`<!doctype html><body>Checking<script>
 if (localStorage.getItem("seen")) console.error("storage leaked");
 localStorage.setItem("seen","yes");
 fetch("/server.log").then(r=>document.documentElement.style.backgroundColor=r.status===404?"green":"red");
 </script></body>`), 0600))
	for _, vp := range viewports[:2] {
		errs := set{}
		shot, err := b.shoot(t.Context(), root, ".", "export.html", vp, errs)
		require.NoError(t, err)
		require.Equal(t, "rgb(0, 128, 0)", shot.background)
		require.NotContains(t, strings.Join(errs.sorted(10), " "), "storage leaked")
	}
}
