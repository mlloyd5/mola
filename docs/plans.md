---
title: Plans
parent: Guides
nav_order: 5
---

# Plans

A plan is one Markdown file, `plans/<name>.md`, that you write or have an agent draft. `mola plan apply` turns its tasks into [tickets](tickets.md), and `mola plan start` gives the ones that can start to the flows your routes pick.

```bash
mola plan new csv-export
mola plan check csv-export
mola plan apply csv-export
mola plan start csv-export
mola plan status csv-export
```

1. `new` writes a template to `plans/csv-export.md`. Fill it in.
2. `check` says what is wrong, by line.
3. `apply` shows the tickets it would make, asks, and makes them.
4. `start` shows what would run, asks, and starts it.
5. `status` shows where each task stands, and what to do next.

`mola plan status` with no name lists every plan. `apply` only makes tickets. Nothing runs until `start`, or an approval of your own.

The [tutorial](tutorial.md) goes through all of this with one plan. To try it by yourself with no API key, copy [examples/plans](https://github.com/mlloyd5/mola/tree/main/examples/plans) somewhere and run the commands above from `check` on. `plan status` then shows:

```text
csv-export  Export reports as CSV  (epic demo-g5jt)

TASK      TICKET     STATE    ROUTE  BLOCKED BY  CHECK          TITLE
endpoint  demo-pyf6  review   build  -           answered pass  Serve a report as CSV
button    demo-un2f  blocked  build  endpoint    -              Add a Download CSV button
docs      demo-g0vv  review   build  -           -              Describe the CSV export

endpoint: run 20261225-091917-888041 finished; check it with mola show 20261225-091917-888041, then mola advance demo-pyf6 (or mola ticket close demo-pyf6)
...
```

The example's echo agents call no model: they only repeat their prompt. Its flow `draft` writes a plan file for a goal:

```bash
mola run draft -set name=dark-mode -set goal="Add a dark mode"
```

## The file

```markdown
---
title: Export reports as CSV
---

## Problem

People copy the numbers of a report into a spreadsheet by hand.

## Approach

Stream the rows of the report that is on screen. No new dependency.

## Open questions

- Which columns?

## Tasks

### endpoint: Serve a report as CSV
type: feature
priority: 1
files: [internal/report/**]

Add `GET /reports/<id>.csv` with a header row.

Done when:
- a test reads the rows back, commas and quotes included

### button: Add a Download CSV button
type: feature
after: endpoint

Link the report page to its CSV file.
```

Each task starts with `### key: title`. The key is up to 50 lowercase letters, digits and dashes; it ties the task to its ticket, so keep it when you reword the title. The lines up to the first blank line are settings, in YAML; a comment among them doesn't end them:

<!-- {% raw %} -->

| Setting | Meaning |
|---|---|
| `type` | `bug`, `feature`, `task` (the default) or `chore` |
| `priority` | 0 (first) to 4; default 2 |
| `after` | keys of the tasks this one waits for |
| `files` | paths or patterns it will change; `**` is any number of directories. They go at the end of the ticket's description |
| `labels` | labels for the ticket, such as ones your routes match |
| `check` | one of the `checks` in `mola.yaml`, for the result. The flow runs it if a step has the hook `after: [{name: acceptance, check: "{{ .Event.check }}"}]` (see [Hooks and checks](hooks.md)), and `mola plan status` shows how it ended |

<!-- {% endraw %} -->

The rest is the description, for an agent that has read nothing else. What follows the last line that starts with `Done when:`, plain, bold or in italics, becomes the acceptance criteria. Use `####` for headings inside a task: a `##` heading ends the tasks.

The text outside the tasks, all but the open questions, goes into an epic: a ticket that groups the others and never runs itself. Text in code blocks is never read as headings. An HTML comment that starts a line is a note to yourself and reaches no ticket.

`check` refuses duplicate or malformed keys, unknown settings, an `after` that names no task or goes in a circle, a `check` that `mola.yaml` doesn't have, and a task that no route takes. It also refuses what would be lost without a word: a setting or the rest of its list below a blank line, and a `### key: title` under a `##` heading after the tasks. It warns about open questions that are left, about a `check` that the task's flow doesn't run, and about two tasks that name the same files while neither waits for the other. It also takes the path of any file, so a flow can check a draft: `check csv-export` is the project's plan, and `check csv-export.md` is that file in the current directory.

A plan can be written by a model, so `check` also refuses likely secrets, characters you couldn't see (terminal escapes, text direction marks, zero-width spaces) and the approval label. A file has at most 128 KB and 100 tasks, and a task at most 32 KB of text. Read the plan before applying it all the same: its text becomes the agents' instructions.

`mola plan new <name>` writes a template; a title after the name, as in `mola plan new csv-export "Export reports"`, goes into it. `mola plan new <name> -from <file>` copies a file that passes `check` into `plans/`. It never overwrites a plan. A run in a worktree gets the main project's plans, so `new` and `check` print the full path there. For an agent with [`access`](agent-limits.md) in such a worktree, or with `none` or `read` anywhere, writing that file is a change outside its limits, and its call ends as `violation`. Let it write a draft in its workdir, or as its answer, and save that with `mola plan new <name> -from <file>` in a shell step after it, as the [`draft` flow](https://github.com/mlloyd5/mola/blob/main/examples/plans/flows/draft.yaml) does.

## Applying

`apply` prints a line for each ticket it would create and the lines it would change in the others, then asks. `-dry-run` stops there and `-yes` doesn't ask. It writes everything or nothing. If the file or one of the plan's tickets changed after you were shown the difference, it writes nothing and exits 13; run it again.

Edit the file and apply it again as often as you like:

- New tasks become tickets.
- A task that no run was started for is updated, and **loses its approval** if anything in it changed. Labels and links that you added by hand stay, also a link between two tasks of the plan.
- A task that has been started or closed keeps its ticket as it is. A run counts even if its flow doesn't claim the ticket. `apply` says so when the file differs; put new work in a new task.
- A task you removed from the file keeps its ticket. `apply` names it, and you close it.

The tickets have the labels `plan:<name>`, `task:<key>` and `check:<name>`. Only tickets that you, not a run, created count as the plan's. The epic has a note with the file's path and hash, from which `status` tells that the file changed since.

If [your settings](autonomy.md#approve-tickets) approve some of the new tickets, `apply` says how many, before it asks and again at the end. A running `mola serve` starts those without `plan start`.

## Starting

`mola plan start <name>` lists every task that isn't closed: the flow it goes to, or why it can't start. For each of those flows, with `-all` also those of the tasks that start later, it shows the limits, the steps, and which agent, harness and model runs them. If you agree, it approves the tickets and starts one background worker for each flow, which runs only those tickets, one after another. The worker keeps going when you close the terminal; its log is in `.mola/logs`, and `mola status -watch` or `mola ui` shows it. The dashboard's [Plans](tui.md#3-plans) screen applies, starts and follows plans too, with the same questions.

- `mola plan start <name> <task>...` starts only the tasks you name.
- `-all` also approves the tasks that wait for others. A running `mola serve` starts each once nothing blocks it. Without it, run `mola plan start` again when a task is done.
- `-dry-run` shows everything and starts nothing.

A task that waits for others starts when their tickets are **closed**: a finished run isn't enough, since you haven't accepted its work yet.

A flow runs one ticket at a time. If it is busy, the ticket stays in its queue, and the worker's log says behind which run. `mola serve` runs it after that; without `serve`, start it again.

If a worker dies, its run counts as working for up to a minute. After that `plan status` shows the task as `interrupted`, with the commands that end the run and let the ticket start again. `ticket start` and `advance` name them too, and `r` and `m` do the same on the [dashboard](tui.md#3-plans). Make sure first that nothing the run started is still going.

For a ticket outside any plan, `mola ticket start <id>` does the same. It asks only if the ticket isn't approved yet. `mola poll <flow> -ticket <id>` is what the workers run.

If a rule needs the [council](councils.md), a ticket has no flow until it is judged, so there is nothing to approve yet: run `mola triage`, or wait for `serve` to do it, and then start it.

## Stages

If work goes through several flows, such as building and then reviewing, name the stages and route by their labels:

```yaml
tickets: {stages: [build, review]}
routes:
  - match: {labels: ["stage:review"]}
    flow: review
  - match: {type: [bug, feature, task, chore]}
    flow: build
```

A plan's tasks begin in the first stage, unless their labels name another. A stage you set by hand with `mola ticket label` stays, unless the file names one. When a run has finished and you are happy with its work:

```bash
mola advance <ticket>
mola ticket start <ticket>
```

The first command turns `stage:build` into `stage:review`. The second approves the ticket for the review flow and runs it.

`advance` also releases the ticket and removes its approval, which was for the flow that is done. `-approve` approves it for the next flow at once, so that `mola serve` picks it up. It refuses a ticket that no finished run holds, so the flow has to claim its ticket (`"$MOLA_BIN" ticket claim`); if the run failed, it asks first. After the last stage, accept the work with `mola ticket close`. Mola can [do both for you](autonomy.md#close-tickets) if a flow ends with an accept step.

A ticket outside a plan may have no stage. If the routes give the finished run's flow to the first stage and to no other, that stage is done and `advance` moves the ticket on to the second. Otherwise the ticket goes to the first stage, and `advance` says so.

The next flow finds the run before it in `.Event.previous_run`, for `mola show`.

## In a flow

<!-- {% raw %} -->

A ticket's event also has `.Event.plan`, `.stage` and `.check` (from its labels), `.epic` (the epic's ticket) and `.previous_run` (the last finished run for this ticket, not counting the council's). Each is empty if there is none. Quote them in a command like any ticket text: `{{ quote .Event.plan }}`.

<!-- {% endraw %} -->

A run may use `plan new`, `plan check` and `plan status`. `plan apply`, `plan start`, `ticket start` and `advance` are yours: with `MOLA_RUN_ID` set they refuse. Like the other limits on runs, this prevents accidents and is not access control.
