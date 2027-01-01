---
title: Cost and telemetry
parent: Guides
nav_order: 17
---
# Cost and telemetry

Agents that loop can spend money while you sleep. This page shows how to limit a run, a single call, a whole piece of work and a day, where to see what was spent, and which telemetry Mola turns off.

```yaml
# flows/build.yaml
limits:
  max_steps: 20
  max_cost_usd: 5
  max_duration: 1h
```

```yaml
# mola.yaml
agents:
  builder: {harness: claude-code, model: claude-sonnet-5-5, access: edit, limits: {turns: 40, usd: 2}, timeout: 30m}
```

**None of this is a hard cap on your bill.** Mola adds up what the CLIs report after each call. Before you leave agents alone with an account that matters, set a spending limit at the provider too.

## Limits for a run

Set them in a flow under `limits`, or for all flows in `mola.yaml` under `settings.limits`. A flow's own value wins. A 0 in a flow doesn't turn a limit off: it takes the default from `mola.yaml`. A negative number is an error.

| Key | Default | Stops the run |
|---|---|---|
| `max_steps` | 50 | before the next step, when this many steps have run |
| `max_cost_usd` | none | after a step, when the total is over the limit; before a step, when it has reached it |
| `max_duration` | none | at once, whatever is running |

A step can also have `max_visits`, the most often that one run may enter it.

A run that hits a limit has status `limit`, and `mola run` exits with 1:

```text
20261225-091957-9ce8ba  money  limit  steps=3  cost=$1.2000
mola: run limit: max_cost_usd 1.00 exceeded (spent 1.2000) after step build
```

What to know:

- **`max_steps` counts every visit.** A loop of two steps uses two for each round, and each retry by an [`after` hook](hooks.md#retries) is one more. Leave room for them, or the run stops before its last step. `mola validate` warns if there is none even on the shortest way.
- **`max_cost_usd` is soft.** Mola looks at it between steps, so the last step can go over. The run above had a limit of $1 and calls of $0.40. A parallel step can go over by all of its branches: four of them ended at $1.60.
- **A call of unknown cost counts as $0.** That is every custom command, and Codex and Antigravity without a [price](vendors.md#prices). `mola validate` warns about flows where that happens. Use `max_steps`, `max_duration` and `timeout` there.
- What your scripts spend, for example with `curl` or another CLI, isn't seen at all.
- `max_duration` stops a call in the middle. Look at what it left behind before you run it again.

## Limits for one call

| Where | Key | Enforced by |
|---|---|---|
| Agent | `limits.turns`, `limits.usd` | The CLI. Only Claude Code has them. It checks its cost after each reply, so a call can end a little higher |
| Step or agent | `timeout` | Mola, for every harness. The step's comes first, then the agent's, then 30 minutes |

See [Agent limits](agent-limits.md). In a parallel step these apply to each branch.

## Limits for a piece of work

The limits above start again with each run. A pull request that gets ten pushes, or a ticket that fails and is released again, gets ten times the budget. Objective budgets count over all runs for the same thing:

```yaml
limits:
  objective_fields: [repo, number]
  max_objective_runs: 5
  max_objective_cost_usd: 24
  reserve_usd: 8
```

`objective_fields` are fields of the event. All runs of this flow with the same values share one budget.

| Key | Meaning |
|---|---|
| `objective_fields` | Event fields that identify the work. Each must be there, as text that isn't empty or a number. Otherwise the run fails before its first step |
| `max_objective_runs` | The most runs. Failed ones count too |
| `max_objective_cost_usd` | The most dollars over all runs. Needs `reserve_usd` |
| `reserve_usd` | What to set aside for each call until its real cost is known. Set it to the most that one call should cost |
| `objective_group` | A name that several flows share, to have one budget together |

You need `objective_fields` with a limit on runs, on cost, or on both. The next run over the limit ends before its first step:

```text
20261225-091958-2505c1  objruns  limit  steps=0  cost=$0.0000
mola: run limit: objective limit: max_objective_runs 2
```

What to know:

- **The first run fixes the policy.** If you later change `max_objective_runs`, `max_objective_cost_usd` or `reserve_usd`, every further run for that work is refused, also if you raised the number: `objective limit: max_objective_runs was 3 in the first run and is 5 now`. To go on, put the old number back, or give the flow a new `objective_group`. **That starts the count again**, for all work of the flow.
- **Text and numbers are different.** `-set number=7` gives the text `"7"`, which isn't the 7 of `-data '{"number": 7}'` or of a trigger. They have separate budgets.
- **The cost limit stops when it doesn't know.** If a call ends without a known cost, no further call for this work starts. That is the opposite of `max_cost_usd`. So don't use it with custom commands. A [council](councils.md) can't have it at all.
- Each call reserves its amount first, also when several run at once. With $0.80 spent, a limit of $1 and a reserve of $0.50, the next call is refused, although $0.20 is left:

```text
mola: run limit: objective limit: spent 0.8000, reserved 0.5000, unpriced calls 0 (max 1.0000)
```

- For a shared `objective_group`, use the same fields and the same numbers in each flow, and pass the fields on unchanged.

It counts only what this project's `mola.db` has recorded. Another copy of the project has its own count.

## Limit for a day

This one is yours, not the project's. It is in a file of your own, and holds for every project unless you say otherwise:

```yaml
# ~/.config/mola/settings.yaml
project_usd_per_day: 20
```

Mola refuses a call if what the project's calls cost since midnight, and what is reserved for this one, would be more:

```text
mola: run limit: daily cap: $18.40 of $20.00 is spent or reserved today, and the next work may need $2.00. ...
```

`mola serve` then waits for the next day with everything that needs an agent. A call whose cost isn't known, or is estimated from `prices`, counts as at least $1 here. Calls that are already running can still end above the cap. See [Your settings](settings.md#the-daily-cap).

## See what was spent

| Command | What it shows |
|---|---|
| `mola settings` | What this project has cost today, and what is left of the daily cap |
| `mola runs` | The total of each run |
| `mola show <run-id>` | The cost of each step |
| `mola calls <run-id>` | Each call as JSON, with tokens |
| `mola arms` | The cost of each member of a pool |
| `mola agents` | How Mola learns what each agent costs |

For sums, ask the database:

```bash
mola memory query "SELECT flow, count(*) runs, round(sum(cost_usd),2) usd FROM runs GROUP BY flow ORDER BY usd DESC"
```

In `mola calls`, look at two fields beside `cost_usd`. `cost_known: false` means that the amount is missing or incomplete, so **a cost of $0.0000 doesn't prove that a call was free**. `cost_estimated: true` means that Mola worked it out from tokens and your `prices`. `branch` is -1 for an ordinary prompt and -2 for a judge.

## Telemetry

Mola has no analytics and makes no network connections of its own. What it records stays in the project's state directory. The programs it starts, such as agent CLIs, `gh`, Git and your scripts, do use the network.

For everything it starts, also scripts, hooks and triggers, Mola turns off the reporting it knows about. It does this last, so neither your environment nor an agent's `env` can turn it on again:

| Program | What Mola does |
|---|---|
| Any | Sets `DO_NOT_TRACK=1`, removes `SENTRY_DSN` |
| OpenTelemetry | Removes all `OTEL_` variables and trace context (`TRACEPARENT`, `TRACESTATE`, `BAGGAGE`), then turns the SDK and its exporters off |
| Claude Code | `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, `DISABLE_TELEMETRY=1`, `DISABLE_ERROR_REPORTING=1`, and removes `CLAUDE_CODE_ENABLE_TELEMETRY` |
| Codex | Flags that turn off analytics, feedback, the update check and OpenTelemetry. Not tested with the real CLI |
| Pi | `PI_OFFLINE=1`, which stops traffic at its start, not model calls |
| OpenCode | No automatic updates and no download of the model list |
| GitHub CLI | No update notices |
| Beads | `BD_DISABLE_METRICS=1`, no OpenTelemetry, and no sending of Dolt events |

This changes nothing in your global settings. To turn off Beads metrics outside Mola too, run `bd metrics off`.

**What Mola can't turn off:**

- Prompts and code that a CLI sends to its model provider. That is what it is for. [Vendors](vendors.md) says which companies a project allows.
- Antigravity's telemetry. Google documents no setting that Mola could pass. Turn it off once with `/config` in `agy`.
- What plugins, MCP servers, shared sessions and your own scripts send. A script can also set these variables again for what it starts.

If nothing may leave the machine, you need a limit in the operating system. See [No network](security.md#no-network).
