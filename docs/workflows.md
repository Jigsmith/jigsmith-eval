# Testing a generated app through its interface

A workflow gives an independent Pi session a series of user goals. It operates
the saved export in Chromium. The harness decides whether each goal succeeded
using visible results. This catches buttons that do nothing, incorrect
calculations, disappearing data and exceptions that only occur after input.

## Run one example

Follow the [setup guide](../README.md) for the adapter and Pi. Inspecting the
suite and testing the assertions require only Go.

```sh
make build
bin/exhibit-eval list evals/workflows/suite.yaml
go test ./internal/agenteval -run '^TestWorkflowLibrary$'
```

The [workflow suite](../evals/workflows/suite.yaml) contains 49 cases across
calculators, organization tools, planning, games and learning. It uses
`opencode-go/deepseek-v4.1-flash` in separate builder, player and judge sessions.
The builder uses the adapter's current role. Start with one case. Real runs use
provider credits and need a working Chromium installation.

```sh
bin/exhibit-eval run -env-file ~/.config/exhibit-dev/opencode.env \
  -cases station-tally -parallel 1 evals/workflows/suite.yaml
```

Open `report.html` and expand **Interaction trace**. Check the starting
screen, the action labels and each resulting screenshot. In this case the
player boards two passengers, the harness reloads, one passenger leaves and
the player resets for the next trip. A saved count of two must still be visible
after a real reload. The report distinguishes completing all four steps from
a clean run. An exception during the final action still fails the workflow.

`-no-judge` skips the quality review. It leaves the player and the private
checks enabled. `-chromium off` works only when the selected cases have no
workflows. A filtered run of ordinary cases does not need a player key.

## Define a suite

A suite can mix cases written inline with files listed in `case_files`.
The runner loads inline cases first, then each file in order. Each file
contains a YAML sequence of ordinary cases. All relative paths, including
seed paths inside a case file, resolve from the suite directory. The loader
rejects duplicate IDs, unknown fields and multiple YAML documents.

```yaml
name: reading
variants:
  - name: baseline
    provider: opencode-go
    model: deepseek-v4.1-flash
player:
  provider: opencode-go
  model: deepseek-v4.1-flash
  thinking: low
case_files:
  - cases/books.yaml
```

The optional `judge` configuration works as in the
[experiment guide](agent-evals.md). Each model can use a different provider,
model and `api_key_env`. The player and judge each accept `screenshots: false`
for a text-only model. This setting controls what that model receives. The
local screenshots are still saved.

Put the following in `cases/books.yaml`.

```yaml
- id: reading-queue
  prompt: |
    Make a reading queue where I can add and remove books. Show my list
    and a count like "1 book". Start empty and keep the list between visits.
  requirements:
    - Adding a title updates the list and count.
    - Reloading preserves my list.
    - Removing the last title returns to the empty state.
  expect: {bar: any, persistence: true}
  workflow:
    - goal: Add the book "The Glass Orchard".
      see: ['(?i)the glass orchard', '(?i)\b1\s+book\b']
      max_actions: 5
    - reload: true
      see: ['(?i)the glass orchard', '(?i)\b1\s+book\b']
    - goal: Remove "The Glass Orchard".
      see: ['(?i)\b0\s+books?\b']
      absent: ['(?i)the glass orchard']
```

### Write checks that distinguish outcomes

- Write the request as a product brief. Give the player a concrete task with
  inputs. Keep the expected result in `see` and `absent`. The builder never
  sees the workflow. The player sees only the current goal, the request and
  follow-ups, recent attempts, the rendered text, control descriptions and,
  by default, the current screenshot.
- Each step has exactly one `goal` or `reload: true` and at least one expression.
  All `see` expressions must match and all `absent` expressions must be
  missing. Use Go regular expressions in single-quoted YAML strings. Empty
  matches and repeated expressions within a step are rejected. Allow for
  newlines between labels and values. Pin a format in the request when it
  matters, such as 24-hour times.
- Choose distinctive inputs and assert a computed result or persistent change.
  For filtering and deletion, check a surviving item as well as the removed
  item. For a validation error, follow up by correcting the input and
  completing the task. Specify the initial ordering for a sorting task.
  For multi-item lists, check the status immediately beside each title.
  Assert that the other item keeps its previous state. A broad expression
  between a title and its status can match the next row by mistake.
  For numeric fields, match a complete value next to its label. Test with
  swapped values, missing signs, extra digits and stale results.
- A goal whose expectations already hold before any input fails. This can
  reveal an ambiguous test or a static mockup. A blank page cannot pass a
  negative assertion. A wait alone cannot complete a goal. A reload is a
  separate action performed by the harness and can verify unchanged state.
- A case can have up to 16 steps. Each goal allows six actions by default,
  adjustable from 1 to 16 with `max_actions`. Each player response can plan
  up to five actions. The harness checks after every action and stops the
  batch as soon as the goal succeeds or a control becomes unavailable.
  This means a goal should have a single unambiguous stopping point.
  The player gets one retry for a malformed reply, with the same screen
  and action budget. The report includes the cost of both calls.
- For new cases in the shipped suite, add one representative visible state
  per step in [the verifier fixtures](../internal/agenteval/testdata/workflow-screens.yaml).
  `TestWorkflowLibrary` checks that each state passes its expressions and that
  the previous state fails the next goal. Use a live pilot to check the UI
  assumptions before interpreting a large comparison.

## What is measured

Each workflow starts in a fresh browser context after generation and
follow-ups finish. Chromium uses the same 390 × 844 portrait phone and 2×
pixel density as the phone opening render. The player gets a 390 × 844
screenshot. A seeded case receives the supplied saved state once before
the export opens. Normal reloads reuse the same origin and storage. Other
runs get separate contexts. No player action accepts a CSS selector, script,
URL, filesystem path or direct storage edit.

The player can tap a numbered control or a screenshot position, fill,
select, press a key, scroll, drag or wait. Control actions check the current
label, role, visibility and hit target. The `click` operation sends a touch
tap, including when focusing a text field. Chromium dispatches compatible
clicks for ordinary buttons. Drags use touch gestures. The `scroll` operation
uses a wheel event at the center of the phone because Chromium can stall
on touch scrolling while its virtual clock is paused. This tests scrolling
but does not exercise touch-only swipe handlers. Use `drag` for those.
Keyboard input uses Chromium's keyboard events. The emulator cannot
reproduce every device or mobile keyboard behavior.

Native select and picker fields use the visible form control's value and
emit input and change events only for a changed selection. Pickers reject
values outside the field's minimum, maximum and step.
Chromium accepts native dialogs automatically. The player cannot inspect the
source or use the generator's tools.
Chromium's virtual clock pauses during model calls so slow inference does
not consume a timed confirmation. A normal action advances it by 350 ms.
A wait adds 600 ms. After the final action Chromium advances one more
second. The verifier checks a successful final step again and saves the
settled screenshot and text on the last action. A disappearing result,
a blank screen or a delayed navigation can revoke that step. The harness
reads the remaining console messages before closing the tab. Errors later
than this window can still go undetected. The workflow has a separate
ten-minute wall-clock limit.

The verifier uses rendered DOM text, including scrollable content. It
excludes hidden fields, clipped text fragments, offscreen fixed elements,
chooser options, editable text and transparent text. It checks whether a
solid overlay covers the text in the viewport. Text behind complex images
or pseudo-elements and low contrast can still fool this check. Hidden and
disabled native options cannot be selected.
The verifier marks the evaluation incomplete if the screen text exceeds
64,000 UTF-16 code units. The shorter text excerpt sent to the player has
a separate 6,000-byte limit. Results drawn only on a canvas or inside an
image need a visible text readout for deterministic checking. Text alone
cannot prove every behavior, layout, animation, audio cue or accessibility
property. Screenshots and the judge's
reasons help distinguish a product issue from an ambiguous check or a player
mistake. Browser checks run generated code and can make network requests.
Use a suitably isolated environment and synthetic data. Keep logs, images,
prompts and saved state private.

## Interpret the results

`results.json` and each `run.json` retain a `journey` with completed steps,
action records, screenshots, player calls and reported cost. An invalid control
or an unchanged text, control and scroll snapshot counts as ineffective.
A purely visual change can leave that snapshot unchanged. Exceptions and
console errors are recorded from page load through the interaction, including
the most recent action number. A blocked player, action budget exhaustion or
runtime error fails the workflow. A provider, protocol or browser failure
marks the evaluation incomplete and surfaces as a command error. Incomplete
workflows have a separate count in the report. Their calls, actions and costs
are retained and their goals are excluded from pass rates. If a required
screenshot cannot be captured, the report records `browser.capture_errors`
and skips the player and judge for that run.

The judge receives the trace and, when enabled, a bounded selection of
screenshots. Each requested requirement needs its own true or false verdict.
A malformed workflow grade is retried once. The reported judge cost
includes both calls. The `interaction_quality` dimension considers
discoverability, effort, hierarchy, feedback and recovery. It is a
subjective 1–5 score. The deterministic `workflow` check determines
task success.

To check a new rubric, compare two copies of one app with the same inputs.
For example, reduce the button size and contrast in the second copy while
leaving the behavior intact. Both copies should finish the task. Inspect how
the visual and interaction scores respond, and check whether the reasons
cite the change you made. Separately, try an exception after a successful
save to verify that the functional check catches it.

In `evolve`, a failed workflow or app runtime error on a workflow case earns zero
for that trial. A challenger that fails any required workflow cannot breed,
enter the held-out comparison or be nominated. If an entire generation
has no eligible challengers, another generation starts from the guidance pool.
When this happens in the last training round the holdout stays unused.
Inspect the report or resume with more generations. Missing evaluation
evidence, including an unsuccessful screenshot capture, invalidates the round.
Start with a small set of calibrated tasks and reserve separate cases for
validation. The [promotion library](../evals/reserved/cases) is separate from
both partitions. The CLI keeps its IDs and requests out of ordinary runs and
searches. [Promotion](promotion.md) runs that entire library on the frozen pair.
