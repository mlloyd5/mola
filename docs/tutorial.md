---
title: "Tutorial: from an idea to a reviewed result"
nav_order: 4
---

# Tutorial: from an idea to a reviewed result

In this tutorial an idea becomes a plan, the plan becomes tickets, and each ticket is built, reviewed and closed. It runs offline and takes about 15 minutes. You need `mola` on your `PATH`, as in [Install and first run](getting-started.md#put-mola-on-your-path).

**Nothing gets built here.** The agents are `echo`, which calls no model and answers with its own prompt. So you see every step that work takes, but no code. [The last section](#use-real-agents) says how to put real agents in their place.

1. [Copy the project](#1-copy-the-project)
2. [Draft a plan](#2-draft-a-plan)
3. [Turn it into tickets](#3-turn-it-into-tickets)
4. [Start what can start](#4-start-what-can-start)
5. [Look at the work](#5-look-at-the-work)
6. [Send it to review](#6-send-it-to-review)
7. [Close, and start what waited](#7-close-and-start-what-waited)
8. [Do it again in the dashboard](#8-do-it-again-in-the-dashboard)

## 1. Copy the project

The example is in the Mola repository. Copy it to a new directory outside that repository, so that its history stays apart. From the top of the clone:

```bash
cp -R examples/plans ../mola-tutorial
cd ../mola-tutorial
mola validate
mola flows
```

```text
ok: 3 agents, 3 flows
FLOW    TRIGGER  STEPS  DESCRIPTION
build   ticket   3      Do one task of a plan, for an operator to check
draft   manual   5      Draft a plan file for a goal, for an operator to read and apply
review  ticket   3      Review the work of a ticket's previous run
```

You start `draft` yourself. `build` and `review` get tickets. These lines in `mola.yaml` say which flow a ticket goes to, and that work passes through two stages:

```yaml
tickets: {prefix: demo, approve_label: approved, stages: [build, review]}

routes:
  - match: {labels: ["stage:review"]}
    flow: review
  - match: {type: [bug, feature, task, chore]}
    flow: build
```

## 2. Draft a plan

Give the `draft` flow a name for the plan and a goal:

```bash
mola run draft -set name=report-export -set goal="Export reports as CSV"
```

```text
20261225-092454-e8de11  draft  succeeded  steps=4  cost=$0.0000
```

The flow asks an agent for a plan file, checks it with `mola plan check`, and saves it as `plans/report-export.md`. If the check finds a mistake, the agent gets to fix it.

**The draft is always the same CSV plan, whatever goal you give.** The prompt contains that plan as an example, and `echo` repeats its prompt.

Read the plan before you go on. Its text is what the agents will be told to do:

```bash
cat plans/report-export.md
```

```text
---
title: Export reports as CSV
---
...
## Tasks

### endpoint: Serve a report as CSV
type: feature
priority: 1
files: [internal/report/**]
check: answered

Add `GET /reports/<id>.csv` with a header row. Quote fields as RFC 4180 asks.

Done when:
- a test reads the rows back, commas and quotes included

### button: Add a Download CSV button
type: feature
after: endpoint
...
```

There are three tasks: `endpoint`, `button` and `docs`. `button` waits for `endpoint`. You can edit the file as you like. Then check it:

```bash
mola plan check report-export
```

```text
ok: 3 tasks, 2 with nothing to wait for
next: mola plan apply report-export
```

## 3. Turn it into tickets

`apply` shows the tickets it would make and asks. Answer `y`:

```bash
mola plan apply report-export
```

```text
+ epic      Export reports as CSV
+ endpoint  Serve a report as CSV      feature P1  → build  check answered · labels stage:build · line 17
+ button    Add a Download CSV button  feature P2  → build  after endpoint · labels stage:build · line 28
+ docs      Describe the CSV export    chore P2    → build  labels stage:build · line 37

Create 4 tickets? [y/N] y
applied to epic demo-qudu: 4 created, 0 changed
next: mola plan start report-export
```

The fourth ticket is the epic, which groups the others and never runs. Nothing has started. `route` says where each ticket would go, and what it is waiting for:

```bash
mola route
```

```text
TICKET     TYPE     P  ROUTE               WHY                                      TITLE
demo-8m65  feature  2  waiting (build)     blocked or deferred                      Add a Download CSV button
demo-e3o2  feature  1  unapproved (build)  needs label approved                     Serve a report as CSV
demo-othy  chore    2  unapproved (build)  needs label approved                     Describe the CSV export
demo-qudu  epic     2  waiting             epic: the tickets in it run, it doesn't  Export reports as CSV
```

**Your ticket IDs are different**, because they are random. This shell function looks up the ticket of a task, so that you can paste the commands below. Keep using the same terminal:

```bash
ticket() { mola plan status report-export | awk -v task="$1" '$1 == task { print $2; exit }'; }

endpoint=$(ticket endpoint)
button=$(ticket button)
docs=$(ticket docs)
echo "$endpoint $button $docs"
```

`mola route "$endpoint"` shows how each rule judged that one ticket.

## 4. Start what can start

`start` shows what would run and asks again. Your `y` approves the tickets, and starts them:

<!-- {% raw %} -->

```bash
mola plan start report-export
```

```text
endpoint  demo-e3o2  Serve a report as CSV      → build
button    demo-8m65  Add a Download CSV button  waits for endpoint
docs      demo-othy  Describe the CSV export    → build

build: 3 steps, a run stops at 4 step visits (no cost limit), at most 3 runs for the same issue
  claim  shell: "$MOLA_BIN" ticket claim (30m)
  build  agent builder: echo, no model call (30m)
           hooks: after acceptance (retries 1)
  note   shell: "$MOLA_BIN" ticket note {{ quote .Event.issue }} "Built: mol… (30m)

Approve 2 tickets and start 2 tickets now? [y/N] y
A worker for build finished: 2 runs succeeded · log .mola/logs/20261225-022454.844-poll-build.log
next: mola plan status report-export
```

<!-- {% endraw %} -->

The worker runs in the background, one ticket after the other. `echo` is so fast that it had finished before the command ended. With real agents the line says `Started a worker for build`, with its process ID, and you get your terminal back while it works.

## 5. Look at the work

```bash
mola plan status report-export
```

```text
report-export  Export reports as CSV  (epic demo-qudu)

TASK      TICKET     STATE    ROUTE  BLOCKED BY  CHECK          TITLE
endpoint  demo-e3o2  review   build  -           answered pass  Serve a report as CSV
button    demo-8m65  blocked  build  endpoint    -              Add a Download CSV button
docs      demo-othy  review   build  -           -              Describe the CSV export

endpoint: run 20261225-092454-c8cfcc finished; check it with mola show 20261225-092454-c8cfcc, then mola advance demo-e3o2 (or mola ticket close demo-e3o2)
...
```

The state `review` means that a run has finished and **you** should look at its work. It isn't the stage `review`, which comes next. `button` is still blocked: a finished run isn't enough, since you haven't accepted its work.

Copy the run ID from the line for `endpoint`:

```bash
mola show <run-id>
```

```text
...
── 1. claim (shell) ok → build  [14ms]
   3

── 2. build (prompt) ok → note  [32ms]
call: builder · ok  [1ms]
hook: after acceptance · pass  [4ms]
   Do the work of ticket demo-e3o2, one task of the plan report-export.
...
── 3. note (shell) ok → done  [15ms]
   4
```

The run claimed the ticket, asked the agent, ran the check that the task names, and left a note on the ticket. The check `answered` only tests that there is an answer. In a project of yours it would run the tests. The numbers `3` and `4` are the ticket's new revisions.

## 6. Send it to review

`advance` accepts the work and moves the ticket to the next stage:

```bash
mola advance "$endpoint"
```

```text
demo-e3o2: build → review
approve it and run review: mola ticket start demo-e3o2
```

Your approval was for the flow `build`, so it is gone now. `ticket start` shows what would run, asks for a new approval and starts the ticket:

```bash
mola ticket start "$endpoint"
```

```text
demo-e3o2  Serve a report as CSV  → review
...
A worker for review finished: 1 run succeeded · log .mola/logs/20261225-022455.054-poll-review.log
```

The note of each run is on the ticket:

```bash
mola ticket show "$endpoint"
```

```text
demo-e3o2  Serve a report as CSV
status in_progress  type feature  priority 1  revision 8
assignee mola:20261225-092455-0f2955
labels approved, check:answered, plan:report-export, stage:review, task:endpoint
...
notes:
2026-12-25T09:24:54Z mola:20261225-092454-c8cfcc:
   Built: mola show 20261225-092454-c8cfcc (awaiting review)
2026-12-25T09:24:55Z mola:20261225-092455-0f2955:
   Reviewed: mola show 20261225-092455-0f2955 (awaiting the operator)
```

## 7. Close, and start what waited

`review` is the last stage. Another `mola advance` would refuse and tell you to close the ticket. That is how you accept the result:

```bash
mola ticket close "$endpoint"
```

It prints the ticket's revision, here `9`. The change to the documentation needs no review, so close it right after the build:

```bash
mola ticket close "$docs"
```

`endpoint` is closed, so `button` can start. Run the same command as before, and answer `y`:

```bash
mola plan start report-export
```

```text
button  demo-8m65  Add a Download CSV button  → build
...
A worker for build finished: 1 run succeeded · log .mola/logs/20261225-022455.201-poll-build.log
```

Take it through the review. With `-approve`, `advance` also approves the ticket for the next flow, so `ticket start` doesn't ask:

```bash
mola advance -approve "$button"
mola ticket start "$button"
mola ticket close "$button"
mola plan status report-export
```

```text
...
TASK      TICKET     STATE   ROUTE  BLOCKED BY  CHECK          TITLE
endpoint  demo-e3o2  closed  -      -           answered pass  Serve a report as CSV
button    demo-8m65  closed  -      -           -              Add a Download CSV button
docs      demo-othy  closed  -      -           -              Describe the CSV export

every task is closed; to finish the plan: mola ticket close demo-qudu
```

Close the epic with the command it prints. Then the plan is done:

```bash
mola plan status
```

```text
PLAN           CLOSED  NOTE
csv-export     -       plans/csv-export.md has not been applied: mola plan apply csv-export
report-export  3 of 3  closed
```

## 8. Do it again in the dashboard

The example came with a plan of its own, `csv-export`, which is still waiting. Take this one through the dashboard:

```bash
mola ui
```

Every decision shows a question first. `y` goes ahead, and any other key cancels.

1. Press `3` for **Plans**, and `↓` until `csv-export` is selected.
2. Press `a` to see the tickets it would make, then `y`.
3. Press `n` to see what would run, then `y`. After a moment two tasks are in the state `review`:

   ```text
    ›   csv-export  applied      2 review · 1 blocked   Export reports as CSV         190ms  $0.0000
          review      endpoint  demo-kugb  → build  check pass  Serve a report as C…  100ms  $0.0000
          blocked     button    demo-sph1  → build  waits for endpoint  Add a Download CSV button
          review      docs      demo-wuy0  → build  Describe the CSV export            80ms  $0.0000
   ```

4. Select `endpoint` with `↓`. `Enter` shows what its run did, and `Esc` goes back.
5. Press `a`, then `y`. The ticket moves to the stage `review`.
6. Press `n`, then `y`, to approve and start the review.
7. When it is in the state `review` again, press `c`, then `y`, to accept the work and close the ticket.
8. Do `docs` and `button` the same way. `button` is `ready` now, so it starts with `n`.
9. When every task is closed, select the plan and press `x`, then `y`, to close it.

`?` lists what each key does for the selected row, and why a key can't be used now. `q` quits. See [Dashboard](dashboard.md).

## Use real agents

To let models do the work, change the `agents` block in `mola.yaml`. The flows stay as they are:

```yaml
agents:
  planner:
    harness: claude-code
    model: claude-opus-5-5
    access: read
    limits: {turns: 30, usd: 2}
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["go test *"]         # shell commands it may run
    limits: {turns: 60, usd: 3}
  reviewer:
    harness: claude-code
    model: claude-opus-5-5
    access: read
    limits: {turns: 30, usd: 2}
```

**This sends your code to Anthropic and costs money.** Before you start:

- Do it in a Git repository of your own that has at least one commit, not in this copy. Without Git, Mola can't check what the agents changed.
- Give the flows a cost limit, such as `max_cost_usd: 5` under `limits`.
- Replace the check `answered` with your tests, for example `run: "go test ./... || exit 1"`.
- The builder edits the files in your checkout. The `build` flow here doesn't commit. Commit in a `shell` step after the agent, or do it yourself before the next ticket starts.
- The reviewer here gets only the ID of the build run. It can't run `mola show` with `access: read`, so give it the diff as a file: see [Reviews and findings](reviews.md).
- Review a ticket while nothing is being built. Both flows use the same checkout, so a change by the builder would count against the reviewer. `mola validate` warns about this. To do both at once, run the builder [in a worktree](worktrees.md).
- Run `mola validate`, `mola agents` and `mola doctor`. They call no model.

[examples/feature-delivery](https://github.com/mlloyd5/mola/tree/main/examples/feature-delivery) is a project with the same two stages in which the agents really change files, run the tests, commit and review the diff. It runs offline too.

## Where to go next

- [Plans](plans.md): the file format, and what happens when you change a plan later.
- [Tickets and routing](tickets.md): tickets without a plan, and rules that pick the flow.
- [Hooks and checks](hooks.md): send work back until your tests pass.
- [Triggers and serve](triggers.md): let `mola serve` start approved tickets by itself.
