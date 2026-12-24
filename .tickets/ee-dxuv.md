---
id: ee-dxuv
status: closed
deps: []
links: []
created: 2026-12-23T20:07:11Z
type: chore
priority: 2
assignee: Max Omdal
---
# Rename Exhibit evals to Jigsmith

The main app is now called Jigsmith. Rename the command, module, adapter protocol names, docs, suites and prompts to match.

## Acceptance Criteria

The CLI is jigsmith-eval and writes only new names. Adapters, variables, suites and artifacts that use the old names still work through one documented file. Recorded results stay readable.

