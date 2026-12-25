# A plan whose tasks become tickets

A plan file with three tasks becomes three tickets. One flow does the work of a ticket and another reviews it, and a task that waits for another starts only after you have accepted that one.

It runs offline. The agents are `echo`, which repeats its prompt, so **nothing is really built**: you see how the work moves. It needs only `mola`. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/plans/. "$dir"
cd "$dir"
mola validate
```

```text
ok: 3 agents, 3 flows
```

## Apply the plan

```bash
mola plan check csv-export
mola plan apply csv-export -yes
```

```text
ok: 3 tasks, 2 with nothing to wait for
next: mola plan apply csv-export
+ epic      Export reports as CSV
+ endpoint  Serve a report as CSV      feature P1  → build  check answered · labels stage:build · line 17
+ button    Add a Download CSV button  feature P2  → build  after endpoint · labels stage:build · line 28
+ docs      Describe the CSV export    chore P2    → build  labels stage:build · line 37
applied to epic demo-gkjl: 4 created, 0 changed
next: mola plan start csv-export
```

Without `-yes`, `apply` shows the tickets and asks. The same goes for `start`.

## Start what can start

```bash
mola plan start csv-export -yes
until test "$(mola plan status csv-export | grep -c 'mola show')" -eq 2; do sleep 1; done
mola plan status csv-export
```

```text
endpoint  demo-co30  Serve a report as CSV      → build
button    demo-vagy  Add a Download CSV button  waits for endpoint
docs      demo-cl40  Describe the CSV export    → build
...
TASK      TICKET     STATE    ROUTE  BLOCKED BY  CHECK          TITLE
endpoint  demo-co30  review   build  -           answered pass  Serve a report as CSV
button    demo-vagy  blocked  build  endpoint    -              Add a Download CSV button
docs      demo-cl40  review   build  -           -              Describe the CSV export
```

`plan start` works in the background, so the second line waits until both runs have ended. The state `review` means that it is your turn.

## Accept, review, close

`mola advance` accepts the work and sends the ticket to the next stage, `review`:

```bash
id=$(mola plan status csv-export | awk '$1 == "endpoint" { print $2 }')
mola advance "$id" -approve
mola poll review
mola ticket show "$id"
mola ticket close "$id"
mola plan status csv-export
```

```text
demo-co30: build → review
1 run succeeded
...
notes:
2026-12-25T09:28:01Z mola:20261225-092801-949421:
   Built: mola show 20261225-092801-949421 (awaiting review)
2026-12-25T09:28:01Z mola:20261225-092801-eb683f:
   Reviewed: mola show 20261225-092801-eb683f (awaiting the operator)
...
endpoint  demo-co30  closed  -      -           answered pass  Serve a report as CSV
button    demo-vagy  ready   build  -           -              Add a Download CSV button
docs      demo-cl40  review  build  -           -              Describe the CSV export
```

Closing `endpoint` made `button` ready. Go on with `mola plan start csv-export` until every task is closed.

## Have a plan drafted

The flow `draft` asks an agent for a plan, checks the answer, and saves it as a file for you to read:

```bash
mola run draft -set name=dark-mode -set goal="Add a dark mode"
mola plan status
```

```text
...
PLAN        CLOSED  NOTE
csv-export  1 of 3  -
dark-mode   -       plans/dark-mode.md has not been applied: mola plan apply dark-mode
```

The `echo` agent only repeats the sample in its prompt, so `plans/dark-mode.md` has the text of `csv-export`. A name that is taken is refused.

## What to look at

- [plans/csv-export.md](plans/csv-export.md): the settings under each task, such as `after` and `check`.
- [mola.yaml](mola.yaml): `stages`, and a route for each of them.
- [flows/build.yaml](flows/build.yaml): the hook `acceptance` runs the check that the task names, and does nothing for a task without one. It may send the agent back once, and that is a step too, so `max_steps` is 4 for three steps.
- [flows/draft.yaml](flows/draft.yaml): `mola plan check` as a gate, with one round for corrections.

## With real agents

Replace `agents` in `mola.yaml` with this. **From then on, each run sends your code to Anthropic and costs money.**

```yaml
agents:
  planner: {harness: claude-code, model: claude-opus-5-5, access: read, limits: {usd: 2}}
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["mola ticket *"]
    limits: {turns: 40, usd: 2}     # for one call; a retry is another call
    timeout: 30m
  reviewer: {harness: claude-code, model: claude-opus-5-5, access: read, limits: {usd: 2}}
```

Before you do that:

- Replace the check `answered` with your tests, such as `tests: {run: "make test || exit 1"}`, and name it in the plan.
- These flows neither commit nor pass a diff on. The reviewer is told to run `mola show`, but an agent with `access: read` has no shell and can only read files. [examples/feature-delivery](../feature-delivery) has a build flow that commits, and a review of that commit.
- `mola validate` warns about flows that can get in each other's way under `mola serve`, one line for each pair:

  ```text
  warning: review/review (reviewer) may run while build/build (builder) changes the same checkout, which would count as a change by reviewer; run builder in worktrees
  ```

More: [Plans](../../docs/plans.md).
