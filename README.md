# jigsmith-eval

Compare system prompts, models and tool sets for [Jigsmith](https://github.com/momja/Jigsmith)'s
artifact agent. Run the same requests against each variant and review the
resulting artifacts, checks, screenshots, tool calls and costs side by side.

The `evolve` command breeds prompt additions over multiple generations.
It keeps the original role as a control, evaluates the strongest challenger on
reserved cases, and exports a role file for human review. It never writes to
a Jigsmith checkout or updates a deployed prompt.

## Try the CLI

Go 1.25.7 or newer is enough to build the CLI, inspect suites, compare existing
results and run the unit tests.

```sh
git clone https://github.com/momja/jigsmith-eval.git
cd jigsmith-eval
make build test
bin/jigsmith-eval list evals/artifacts/suite.yaml
bin/jigsmith-eval list evals/workflows/suite.yaml
```

## Run without API keys

A run uses a local **Jigsmith adapter** and **Pi Bolt**. Each variant gets a
fresh Jigsmith database, blob store, API router and agent manager. The smoke
suite uses the real tools with Jigsmith's scripted model. It exercises follow-up
requests, questions and edits to an existing artifact with saved data.

On Linux x86-64 or arm64 with glibc, install Git, Make, Go, Node.js 22 with npm,
Python 3 with fontTools and Brotli, curl, sha256sum and tar with xz support.
Then run these commands in the clone.

```sh
make adapter pi
export JIGSMITH_EVAL_ADAPTER="$PWD/bin/jigsmith-eval-adapter"
export PI_BIN="$PWD/bin/pi-bolt/pi"
make smoke
```

`make adapter` fetches a [pinned Jigsmith revision](https://github.com/momja/Jigsmith/tree/dd5331b04ae0a648195715edf111f0ea07d43792)
into a temporary directory, builds its web assets and compiles the adapter.
That revision predates the rename from Exhibit, which the CLI
[still supports](docs/adapter.md#names-from-before-the-rename).
To evaluate a local change use `make adapter JIGSMITH_DIR=../Jigsmith` with a
checkout that contains the adapter. `make pi` installs [Pi Bolt 1.3.1](https://github.com/opensec-git/Pi-Bolt/releases/tag/bolt-v1.3.1)
under `bin/` after verifying the archive against Jigsmith's pinned SHA-256.
If you already have compatible executables, set the two environment variables
to their absolute paths and skip those builds.

Open the printed path to `report.html`. `make smoke` disables the browser.
To add screenshots, run `bin/jigsmith-eval run evals/smoke/suite.yaml` with a
working Chromium installation. `make integration` exercises both repositories
through the local [adapter protocol](docs/adapter.md).

## Exercise a generated app

The [browser workflows](docs/workflows.md) give an independent Pi player a
task and a rendered interface. The harness checks visible outcomes after
each action, tests saved state across reloads and records runtime errors.
The report links each action to a screenshot and separates verified task
completion from the judge's assessment of interaction quality.

The suite includes 49 tasks. Start with one case using a working Chromium
installation and a private file containing `OPENCODE_API_KEY`. These model
calls can incur charges.

```sh
bin/jigsmith-eval run -env-file ~/.config/jigsmith-dev/opencode.env \
  -cases station-tally evals/workflows/suite.yaml
```

See [how to write a case](docs/workflows.md#define-a-suite) to add a workflow
to an existing suite or share cases between suites.

## Evolve a prompt

Use the same environment to exercise selection, crossover, mutation and
held-out validation at zero model cost.

```sh
bin/jigsmith-eval evolve -base mock -holdout meal-plan-question -chromium off \
  -o evals/results/first-search evals/smoke/suite.yaml
```

Read `evals/results/first-search/evolution.md`. The scripted model
ignores prompt changes, so the control should win on ties. For a real search,
choose the holdout before training, configure a provider and budget for all
conversations and judge calls. The [experiment guide](docs/agent-evals.md)
covers the fitness function, custom mutations, `-train-only`, `-resume` and
how to evaluate a proposed change on fresh requests.

### Reading the results

- `evolution.md` shows rankings, lineage, cost and links to every comparison.
- `evolution.json` checkpoints completed generations. Use a fresh directory for
  a different experiment.
- `challenger.md` and `selected.md` contain complete role overrides. A
  challenger must outperform the control on training and held-out cases
  without reducing check pass rates to be recommended. In a workflow
  experiment it also has to pass every required task in both rounds.

Run only trusted adapters, extensions and suites. Browser checks execute
generated HTML and can access the network. Protect output directories, which
may contain private prompts, model responses, logs, generated code and images.
Keep credentials outside the repository.

## Origin and license

Jigsmith and this tool were previously called Exhibit and `exhibit-eval`.
Extracted from the [Jigsmith evaluation harness](https://github.com/momja/Jigsmith/pull/351)
and [prompt evolution work](https://github.com/momja/Jigsmith/pull/354).
The CLI uses Jigsmith's public HTTP and event stream interfaces through the
local adapter. It has no Go dependency on Jigsmith.

Licensed under the [Apache License 2.0](LICENSE), the same license as Jigsmith.
