# Local Exhibit adapter protocol

The [reference adapter](https://github.com/momja/Exhibit/tree/dd5331b04ae0a648195715edf111f0ea07d43792/cmd/exhibit-eval-adapter)
lives with Exhibit so it can build the same router, tools and system prompt
as the application. The [CLI](../README.md) owns the suites, scoring, reports
and search. Select the binary with `-adapter`, `EXHIBIT_EVAL_ADAPTER`, or
`exhibit-eval-adapter` on PATH, in that order.

## Protocol 1

The CLI starts a local subprocess. Each command emits one JSON object to
stdout. Reserve stderr for diagnostics without credentials. Exit nonzero on
failure. The examples below abbreviate the prompt and provider list.

### describe

`exhibit-eval-adapter describe` takes no input and exits after its response.

```json
{
  "protocol": 1,
  "revision": "",
  "role": "You are the artifact builder inside Exhibit.",
  "provider_env": {
    "exhibit-mock": "EXHIBIT_MOCK_API_KEY",
    "opencode-go": "OPENCODE_API_KEY"
  }
}
```

The role is the default editable part of the system prompt. The provider
map supplies environment variable names only. The CLI records the Exhibit Git
revision when the build embeds one. It also hashes the executable for the
evolution checkpoint, so a different build cannot silently resume a search.

### serve

For each variant the CLI starts `exhibit-eval-adapter serve`, writes one JSON
object to stdin and keeps the pipe open. The mock uses a fixed placeholder key.

```json
{
  "protocol": 1,
  "work_dir": "/tmp/example/.work/mock",
  "pi_bin": "/opt/pi-bolt/pi",
  "provider": "exhibit-mock",
  "model": "exhibit-mock-1",
  "api_key": "mock-key",
  "role": "",
  "thinking": "",
  "exclude_tools": [],
  "extensions": []
}
```

The work directory must be a new child of an existing directory. The adapter
creates it with private permissions. An empty role uses Exhibit's default.
Extensions are local executable code. The CLI resolves their paths relative
to the suite before starting the adapter.

After binding a random port on IPv4 loopback, the adapter replies once.

```json
{
  "protocol": 1,
  "url": "http://127.0.0.1:49152",
  "token": "temporary-bearer-token",
  "system_prompt": "Rendered system prompt for a new artifact"
}
```

The CLI uses the bearer token for the existing Exhibit API. A seeded case
first creates the artifact and writes its widget and saved data. The client
creates a session with `POST /api/agent/sessions`, subscribes to its event
stream with the returned single-use ticket, then submits one prompt per turn.
It answers pending questions, waits for `agent_settled` and tracks artifact
saves. A stream gap, premature close or unsupported blocking interaction
fails the conversation. The client reads the source, widget and export
through the API, then deletes the session.

Closing stdin stops the adapter. The CLI removes the temporary workspace
unless `-keep-work` was selected. Use the [experiment guide](agent-evals.md)
for the report format and data handling.

## Trust boundary

The adapter runs with the caller's filesystem permissions. It receives only
basic process environment variables and the selected provider key via the
configuration pipe. A provider key never belongs in command-line arguments.
Use trusted executables and extensions. Protect the workspace, logs and results
as private data. Only enable browser checks in an environment suitable for
running generated JavaScript.
