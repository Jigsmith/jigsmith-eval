# Does the new role work better?

A search can win by a tiny margin on familiar tasks. Use `promote` to test
one frozen nominee on an independent set of requests. It can change the
selected Markdown file in the search directory. It never deploys a prompt.

## Plan the comparison

Finish [a real-model search](agent-evals.md#how-the-search-works) first.
Choose the model and tools you intend to use in production. Keep all
generation and holdout reports. Replace the directory below with your search.

```sh
search=evals/results/real-search
bin/exhibit-eval promote -dry-run "$search"
```

The dry run rechecks the nomination, validates the configuration and prints
the planned workload without using credentials, contacting a model or
writing files. A mock search, unfinished search or control win is ineligible.

If a comparison already has a `promotion/plan.json`, combine `-dry-run`
with `-resume` to check the proposed settings against that plan. This checks
the search, tasks, repetitions, panel, player and extension files. It uses
the recorded binary identities, leaves the export alone and prints the
full workload. Only a live continuation checks the installed binaries.

The [example configuration](../evals/reserved/promotion.yaml) uses DeepSeek
V4.1 Flash on OpenCode Go as the browser player, and GPT-4.1 and Claude
Sonnet 4.5 as visual judges. Check access to those models in Pi. Set
`OPENCODE_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY` and any separate
builder key in your environment or a private file. To use different models,
copy the configuration and pass `-config path/to/file.yaml`. Each judge
needs a distinct model family and image input. Choose families independent
of the builder. For private model aliases, supply the actual family name.

With three repetitions the runner builds 32 × 3 × 2 = **192 apps**. Each
build can involve follow-up turns and multiple browser player calls. Two
judges can cast up to 192 votes in total, with at most one format retry
per vote. Check provider limits and budgets before starting. Browser checks
execute generated HTML. Use an isolated Chromium environment. The configured
providers receive the requests and relevant screenshots. Keep the output
directory private.

```sh
bin/exhibit-eval promote -env-file ~/.config/exhibit-eval/keys.env \
  -config evals/reserved/promotion.yaml -parallel 2 -reps 3 "$search"
```

Use the same adapter and Pi setup as the search. The CLI accepts `-adapter`,
`-pi` and `-chromium`. Chromium is required. Plan at least three repetitions
before starting. There is no case filter or option to skip a judge.

## What stays separate

The search has its own training and validation split. Neither partition can
use the [32 promotion workflows](../evals/reserved/cases). They ship with
the binary. The runner rejects the `reserved-` ID prefix and copied requests
even under another ID, ignoring changes to case and whitespace. It checks
the initial request, follow-ups and automatic answers to questions. The
cases cover calculations, planning, multi-record edits and simulations.
They include reloads, error recovery and follow-up changes.

The cases are public. This separation prevents accidental reuse in the
harness. It cannot detect paraphrases, prior exposure outside this experiment
or deliberate tuning from past reports. Keep these tasks out of prompt
authoring. Repeatedly selecting against the same benchmark can overfit it.

The runner recovers both roles and the common builder settings from the
frozen holdout. It checks the final training and validation wins again and
compares resolved system prompts with the original recordings. For new
searches, the dry run and comparison also check the contents of each
configured Pi extension file against the search. Keep imported dependencies
fixed separately. The runner freezes the cases, repetition count, judges,
player, thresholds and input hashes in `promotion/plan.json` before the
first model call.

## Decision rules

1. Pair the two builds for the same task and repetition. The player uses
   real controls with Chromium's mobile and touch emulation, including
   touch events for taps. The verifier reads the rendered page in an isolated
   JavaScript context so app code cannot replace its DOM methods.
   Missing builds, incomplete browser evidence or missing required votes
   invalidate the comparison. Keep the original selected.
2. Apply hard checks before calling the visual judges. On each task the
   proposal must complete a majority of repetitions and at least as many
   workflows and verified steps as the original. Any runtime error or blank
   desktop, phone, widget or final workflow view blocks promotion. Gallery
   tiles can use CSS alone if the screenshot shows contrasting pixels. The
   document, gallery tile, persistence, storage and pinned dependency checks
   must pass wherever they apply. The agent must leave complete action
   evidence. An unauthorized attempt blocks promotion even if the tool
   reports an error. The runner still reports workflow completion for
   a full sample but skips all visual votes and net scores after a veto.
3. A completed workflow beats a failed one. Two failures tie. When both
   succeed, each judge sees the request, desktop and phone opening views
   and the settled phone screen after the last action. The final result
   must still be there one second later. Each judge gets an independent random
   A/B order, neutral filenames and a fresh tool-free Pi session. A vote
   needs a reason and the four digits visible on a separate image. This
   catches many image-delivery failures. It cannot guarantee sound judgment.
   The runner verifies that screenshots stay on the exported document. It
   records the provider and model that Pi reports and rejects a mismatch.
   If Pi omits this metadata, the configured identity is all we have. An
   aborted response or failed Pi process cannot cast a vote, even when
   it returned valid JSON.
4. A win for the proposal counts +1, a loss −1 and a tie 0. Average the
   judges' votes for each comparable pair. Average the repetitions within
   each task, then give each task equal weight. For example, if only one
   judge prefers the proposal and the other votes tie, that pair adds +0.5.
   Source CSS heuristics and the search judge's scores have no weight here.
5. Compute a paired 95% percentile bootstrap interval using 10,000
   deterministic resamples of the 32 tasks with replacement. Each draw
   carries all repetitions and judges for a task together. The lower bound
   on net wins must **exceed +5 percentage points**. Each judge must also
   prefer the proposed role more often than the original across comparable
   pairs. A positive mean alone is insufficient.

The action check allows ordinary artifact work, permitted gallery tiles,
session reads and a limited set of utility tools. It inspects nested tool
calls, requests that never started, and save events. A native Home Screen
widget, user-state write, connector operation or unknown tool is outside
the permissions of these tasks. This covers observable agent activity.
It cannot catch arbitrary side effects inside generated HTML.

## Read or resume a run

- `promotion/decision.md` shows the outcome, reasons, reported costs, vote
  totals and confidence intervals when available. For a judged comparison,
  the completion change and visual contribution add up to the net result.
  Both use all pairs as the denominator.
- `promotion/decision.json` records paired outcomes, judge identities,
  reasons, screen hashes and A/B assignments. The reasons refer to A and B
  in each judge's own order. `promotion/report.html` links the browser traces.
- Only `promote` returns success for a completed comparison and replaces
  `selected.md` with the nominee. `blocked` and `inconclusive` both exit
  nonzero and retain the incumbent. An operational error also exits nonzero.
  Inspect the report and exact wording before making a production change.

Use one writer per search directory. After interruption, repeat the command
with `-resume` and identical inputs. An evaluation outage stops new builds
while in-flight trials finish.

- A connection or provider failure before the first observed builder action
  can be retried. A builder that settles without saving an app, or fails
  after taking action, blocks promotion. The runner saves observed activity
  as the builder runs. An interruption after a tool request cannot erase
  the attempt and start a fresh build. No interval is reported for a partial
  sample.
- Completed trials, including failed workflows, are reused. A player or
  capture error can be retried against the saved build. The runner saves
  the opening views before the first player call and records runtime errors
  as they arrive. A successful retry cannot clear an observed crash or
  blank view. Valid votes are checked against their screenshots and reused.
- A completed decision is final. If writing the report or selected role
  was interrupted, `-resume` verifies the decision against the frozen plan
  and restores the files without model credentials, Pi or Chromium. Keep
  the same search, repetitions and configuration.

An interrupted call can incur charges again. The reported cost describes
the retained trials and votes, so provider bills can differ after retries.

Older checkpoints used `recommendation` for the preliminary winner.
Starting promotion treats it as a nomination and returns selection to the
incumbent pending new evidence. Older checkpoints may lack separate adapter
and extension hashes. Use the original build and extension files, and
preserve the search directory if you need the historical export. A change
to the browser verifier can invalidate `evolve -resume`. You can still use
a completed search to nominate a role. The promotion workflows always
require fresh builds and settled evidence.

The interval describes variation across these tasks under the chosen
models and conditions. It does not cover alternate model families, player
mistakes, ambiguous assertions or bias shared by judges. Read the evidence
for the specific deployment you are considering.
