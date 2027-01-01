---
title: Command line
parent: Reference
nav_order: 1
---

# Command line

Every command of `mola`, with its flags and an example. For a short list in the terminal, run `mola help`.

```text
mola [-C dir] [-v] <command> [flags]
```

**Sections:** [overview](#overview) · [run and watch](#run-and-watch) · [project checks](#project-checks) · [tickets and plans](#tickets-and-plans) · [review and memory](#review-and-memory) · [experiments and pools](#experiments-and-pools) · [operations](#operations) · [the project directory](#the-project-directory) · [flags](#flags) · [inside a run](#inside-a-run) · [environment](#environment) · [exit codes](#exit-codes)

## Overview

"In a run" says whether a step or an agent may use the command. "Calls agents" means that it costs money if your agents call real models.

| Command | What it does | Changes | Asks | In a run |
|---|---|---|---|---|
| [`run`](#mola-run) | Runs a flow once | calls agents | no | yes |
| [`poll`](#mola-poll) | Asks a trigger once and runs what is new | calls agents | no | yes |
| [`serve`](#mola-serve) | Asks all triggers until you stop it | calls agents | no | yes |
| [`triage`](#mola-triage) | Has the council judge tickets | calls agents | no | yes |
| [`ui`](#mola-ui) | The dashboard | what you decide there | yes | needs a terminal |
| [`status`](#mola-status) | Runs at work | no | no | yes |
| [`stop`](#mola-stop) | Stops a run in the background | the run | no | no |
| [`runs`](#mola-runs) | Past runs | no | no | yes |
| [`show`](#mola-show) | One run and its steps | no | no | yes |
| [`calls`](#mola-calls) | The agent calls of a run | no | no | yes |
| [`validate`](#mola-validate) | Checks the project | no | no | yes |
| [`settings`](#mola-settings) | What Mola may spend in a day | no | no | yes |
| [`flows`](#mola-flows) | Lists the flows | no | no | yes |
| [`agents`](#mola-agents) | What each agent may do | no | no | yes |
| [`doctor`](#mola-doctor) | Checks the agents' CLIs | with `-live`: calls agents | with `-live` | yes |
| [`scan`](#mola-scan) | Looks for secrets in text | no | no | yes |
| [`ticket`](#mola-ticket) | Reads and changes tickets | tickets; `start` calls agents | [some](#mola-ticket) | [in part](#inside-a-run) |
| [`route`](#mola-route) | Where each ticket would go | no | no | yes |
| [`plan`](#mola-plan) | Turns a plan into tickets and starts them | plans, tickets; `start` calls agents | `apply`, `start` | not `apply`, `start` |
| [`advance`](#mola-advance) | Sends a ticket to its next stage | tickets | after a failed run | no |
| [`projects`](#mola-projects) | The list for all-project views | the list | no | yes |
| [`findings`](#mola-findings) | What reviewers found | no | no | yes |
| [`finding`](#mola-finding) | Reads and decides one finding | its status | no | not `confirm`, `dismiss` |
| [`memory`](#mola-memory) | Searches what was recorded | no | no | yes |
| [`board`](#mola-board) | Messages between agents, and claims on pieces of work | messages, claims | no | yes |
| [`experiments`](#mola-experiments) | Candidates and baselines | no | no | yes |
| [`promote`](#mola-promote) | Accepts a winner | the baseline | no | no |
| [`rollback`](#mola-rollback) | Goes back to an older baseline | the baseline | no | no |
| [`cleanup`](#mola-cleanup) | Removes worktrees that lost | with `--apply` | no | not with `--apply` |
| [`handoff`](#mola-handoff) | A run's result as an event | no | no | yes |
| [`arms`](#mola-arms) | What pools have learned | no | no | yes |
| [`inbox`](#mola-inbox) | Events that wait or were cut off | `ack`, `retry` | no | not `ack`, `retry` |
| [`reconcile`](#mola-reconcile) | Ends a run that lost its worker | the run's status | no | no |
| [`purge`](#mola-purge) | Deletes saved prompts | deletes text | yes | no |
| [`version`](#mola-version) | Which build of Mola this is | no | no | yes |

"Yes" for a run only means that Mola doesn't refuse. If an agent shouldn't be able to start runs, don't let it run `mola` freely: list what it needs in [`commands`](agent-limits.md#access).

## Run and watch

### mola run

```text
mola run <flow> [-event file | -data json] [-set name=value] [-id ID] [-pin pool=agent]
```

| Flag | Default | Meaning |
|---|---|---|
| `-event` | none | A file with the event, a JSON object. `-` reads standard input |
| `-data` | none | The same, written in the command |
| `-set` | none | One field of the event, always as text. Repeatable |
| `-id` | `manual:` and the time | The event's ID. The same ID can run again |
| `-pin` | none | Use this member of a pool for this run. Repeatable |

Runs the flow in the foreground, also one with a trigger. The log goes to standard error, and one line to standard output:

```bash
mola run slogan -set product="a mill"
```

```text
20261225-093146-5a1c0e  slogan  succeeded  steps=9  cost=$0.0000
```

It exits with 1 unless the status is `succeeded`. Ctrl-C stops the run, which then counts as `failed`. To keep the run's ID in a script:

```bash
id=$(mola run slogan | cut -d' ' -f1)
```

### mola poll

```text
mola poll <flow> [-ticket ID]
```

Asks the flow's trigger once, runs every new event, one after another, and exits. `-ticket` (repeatable) runs only that ticket, if it is approved and routed to this flow.

```bash
mola poll inbox
```

```text
20261225-092757-2c3486  inbox  succeeded  steps=2  cost=$0.0000
20261225-092757-f686f7  inbox  succeeded  steps=2  cost=$0.0000
2 runs succeeded
```

If there is nothing to do, it prints `no new events`. **It exits with 0 even if runs failed.** It refuses a flow with a manual trigger, and one of a council.

### mola serve

```text
mola serve
```

Asks the triggers of all flows, each at its own interval, and runs what is new until you stop it with Ctrl-C. It also has the council judge tickets. It writes only a log, to standard error. It reads the configuration when it starts, so restart it after a change.

### mola triage

```text
mola triage [-force] [<ticket>]
```

Runs the [council](councils.md) on every open ticket that waits for it, or on one. `-force` judges that ticket again, although it has a verdict.

```bash
mola triage
```

```text
judged 1 ticket
```

### mola ui

```text
mola ui
```

Opens the [dashboard](dashboard.md). It needs a terminal, and asks before each decision.

### mola status

```text
mola status [-watch] [-json]
```

Shows the runs at work now, which flows a running `mola serve` can't start, and which work Mola has merged that [waits for your checkout](autonomy.md#merges). `-watch` repeats it every second until you press Ctrl-C, which doesn't stop the runs. `-json` prints a list, one line each time.

```text
Mola  02:33:38  ·  1 unfinished run
FLOW  STATE    RUN                     STEP  KIND   VISIT  STEP TIME  DONE  COST     ELAPSED
f     running  20261225-093336-c9482c  1:s   shell  1      1s         0     $0.0000  1s
```

`DONE` and `COST` count only finished steps. A state of `stale` means that the run gave no sign of life for 30 seconds: its worker crashed, or the computer slept. [mola status](dashboard.md#mola-status) explains the other states.

### mola stop

```text
mola stop <run-id>
```

Stops one run that works in the background, such as one from `mola ticket start`, `mola plan start` or `mola serve`, and nothing else its worker does. `s` on the [dashboard](dashboard.md#start-and-stop-work) does the same. The start of a run's ID is enough.

```text
asked run 20261225-093336-c9482c to stop; it does within 10s
```

The run ends as `failed`, with the error `stopped by operator`. Files that its agent changed stay as they are, and its ticket, if it has one, waits on the dashboard's Attention screen. The command doesn't wait for the end: `mola status` shows the run as `stopping` until then. It exits with 1 if the run has ended, hasn't begun its first step, or lost its worker.

### mola runs

```text
mola runs [-flow name] [-n 20]
```

Lists the latest runs, the newest first. `-n` says how many.

```text
RUN                     FLOW   STATUS     STEPS  COST     STARTED       EVENT
20261225-092427-e234de  build  succeeded  1      $0.0000  Dec 25 02:24  demo-mei1@4
```

### mola show

```text
mola show <run-id>
```

Prints each step with its status, cost, calls, hooks and output. The start of a run's ID is enough, if no other run has the same.

```text
── 1. build (prompt) refused → build cost=$0.0100  [651ms]
error: after hook test refused the result: a.txt is not good yet
call: builder · ok · 1 turn  [393ms]
hook: after test · refused · exit 1  [21ms]
```

### mola calls

```text
mola calls [-prompts | -hooks] <run-id>
```

Prints the agent calls of a run as JSON: agent, model, outcome, time, tokens and cost. `-prompts` prints the text of each prompt instead, and `-hooks` the results of the hooks as JSON. Put the flag before the ID. See [Agent calls](calls.md).

## Project checks

### mola validate

```text
mola validate [-v]
```

Loads `mola.yaml` and every flow, and stops at the first error. Warnings go to standard error and don't change the exit code. `-v` also lists the hooks around each agent call. See [what it finds](flow-reference.md#what-validate-finds), and what it can't. It also says what Mola would [approve, deliver or close by itself](autonomy.md#see-what-it-does), if anything.

```text
ok: 6 agents, 1 flow
```

### mola settings

```text
mola settings [-json]
```

Shows each of [your settings](settings.md) as it holds for this project, and where it comes from: `default`, `settings.yaml`, the project's entry there, or `mola.yaml`. Then it shows what today's calls have cost and what is left of the daily cap, and what your [listed projects](#mola-projects) may spend together. At the end it names up to ten tickets that Mola would [approve by itself](autonomy.md#see-what-it-does) now, and says what happens to the tickets and the work of each flow with an accept step. If accepted work may be [delivered](autonomy.md#deliver-the-work) and that can't work at the moment, for example because you have commits that `origin` doesn't, it says why. It doesn't create `.mola/`.

```text
Settings file: /home/me/.config/mola/settings.yaml

KEY                  VALUE   FROM
project_usd_per_day  $20.00  settings.yaml
autonomy.approve     never   default
autonomy.close       never   default
autonomy.findings    record  default
autonomy.violations  stop    default
autonomy.deliver     never   default

Today: $1.25 spent, $18.75 left
2 listed projects may spend up to $25.00 a day together
```

With `-json`, `value` is `null` for a key that nothing sets, and `left_usd` is `null` without a cap.

### mola flows

```text
mola flows
```

```text
FLOW     TRIGGER         STEPS  DESCRIPTION
nightly  cron 0 3 * * *  4      Write a digest of the day
```

### mola agents

```text
mola agents [name...]
```

For each agent, or those you name: its limits, the flags that its CLI gets, who receives the data, what Mola checks, and what nothing enforces.

### mola doctor

```text
mola doctor [-live] [agent...]
```

Checks for each CLI that your agents use: is it installed, which version is it, and is it signed in. That calls no model. With `autonomy.deliver: merge` it also checks that Git is new enough. Exits with 1 if it finds a problem.

**`-live` makes real calls that cost money**, to [test whether the limits hold](vendors.md#checking-a-cli). It asks first, needs a terminal, and has no flag to skip the question. Put it before the names of agents.

### mola scan

```text
mola scan
```

Reads standard input and exits with 1 if it finds a likely secret. It prints the line and the kind, never the text.

```bash
git diff --cached | mola scan
```

```text
line 1: github-token
mola: found 1 likely secret(s)
```

## Tickets and plans

### mola ticket

These commands read. All but `context` print a table or text, and all take `-json`:

| Command | Flags | What it prints |
|---|---|---|
| `mola ticket list` | `-status`, `-label`, `-type` (each repeatable), `-all` | Tickets that aren't closed. `-all` adds closed ones. With several `-label`, a ticket needs all of them |
| `mola ticket show <id>` | `-notes` (default 5, 0 for all) | One ticket with its links and latest notes |
| `mola ticket ready` | | Tickets that nothing blocks and nobody has, in the order in which they run |
| `mola ticket search <words>` | `-limit` (default 20) | Tickets that contain every word |
| `mola ticket context <id>` | | A summary for an agent's prompt |

These commands write. Each prints the ticket's new revision, and `new` prints the ID:

| Command | Flags | What it does |
|---|---|---|
| `mola ticket new <title>` | `-type` (default `task`), `-p` (0 to 4, default 2), `-d`, `-acceptance`, `-label`, `-blocked-by`, `-blocks`, `-from` | Creates a ticket. The flags for labels and links are repeatable, but `-from` isn't |
| `mola ticket edit <id>` | `-title`, `-d`, `-acceptance`, `-type`, `-p` | Changes what you name |
| `mola ticket note <id> <text>` | | Adds a note |
| `mola ticket label <id> <label>` | `-remove` | Adds or removes a label. `approved` lets a ticket run |
| `mola ticket link <id>` | `-blocked-by`, `-blocks`, `-related`, `-from`, `-parent` | Links it to another ticket |
| `mola ticket unlink <id>` | the same | Removes a link |
| `mola ticket defer <id>` | `-until` | Hides it until you reopen it. With a time such as `2027-01-31T09:00:00Z`, it stays open and only waits until then |
| `mola ticket reopen <id>` | | Opens a closed or deferred ticket, also one that waits for a date |
| `mola ticket claim` | | For a run: takes the ticket that it was started for |
| `mola ticket release <id>` | `-force` | Takes it back from its run. `-force` also while the run is at work |
| `mola ticket close <id>` | `-note`, `-force` | Closes it. `-force` also with open child tickets |
| `mola ticket close -filed-by <run-id>` | `-note`, `-yes` | Closes every unclaimed ticket that a run created. Asks first |

- Types are `bug`, `feature`, `task`, `chore` and `epic`. Statuses are `open`, `in_progress`, `deferred` and `closed`.
- `-rev N` works with every write but `new` and `note`. If the ticket has changed since revision N, nothing is written, and the exit code is 13.
- `-` in place of a text reads it from standard input. After `--`, a text may start with a dash.

```bash
id=$(mola ticket new "Fix the typo" -type bug -p 1)
mola ticket label "$id" approved
mola ticket show "$id"
```

```text
demo-lel9  Fix the typo
status open  type bug  priority 1  revision 2
labels approved
created 2026-12-25T09:24:20Z by operator
```

Three commands are only for you, not for a run:

| Command | Flags | What it does |
|---|---|---|
| `mola ticket start <id>` | `-dry-run`, `-yes` | Shows what would run and starts it in the background; to stop it, use [mola stop](#mola-stop). Asks if the ticket isn't approved yet, and approves it. **Calls agents** |
| `mola ticket export` | `-o file` | Writes all tickets with their history, one JSON object for each line |
| `mola ticket import <file>` | `-from-beads`, `-default-type` | Restores an export into a project without tickets. `-from-beads` reads [Beads tickets](moving-from-beads.md) instead |

See [Tickets and routing](tickets.md) and [Ticket store design](ticket-store.md).

### mola route

```text
mola route [-json] [-all]
mola route [-json] <ticket>
```

Shows which flow each open ticket would go to, and why. It starts nothing. `-all` covers every project of `mola projects`. With a ticket, it shows what each rule said.

`-json` prints the same as JSON. `state` and `why` in `decision` are what the table shows under ROUTE and WHY, such as `at limit`. A ticket with an arrow has the state `routed`.

```text
TICKET     TYPE  P  ROUTE               WHY                       TITLE
demo-lel9  bug   1  → build             rule 2: type task or bug  Fix the typo
demo-mei1  task  2  unapproved (build)  needs label approved      Add a health check
```

### mola plan

| Command | Flags | What it does |
|---|---|---|
| `mola plan new <name> [title]` | `-from file` | Writes a template to `plans/<name>.md`, or a copy of a file that passes `check` |
| `mola plan check <name or file>` | | Lists what is wrong, with line numbers |
| `mola plan apply <name>` | `-dry-run`, `-yes` | Shows what would change in the tickets, asks, and changes it |
| `mola plan status [name]` | | Every plan, or the tasks of one and what to do next |
| `mola plan start <name> [task...]` | `-all`, `-dry-run`, `-yes` | Shows what would run, asks, approves the tasks and runs them in the background. `-all` also approves tasks that still wait. **Calls agents** |

Without a terminal to ask on, `apply` and `start` refuse unless you pass `-yes`. A run can't use them. See [Plans](plans.md).

```bash
mola plan apply csv-export -yes
```

```text
+ epic      Export reports as CSV
+ endpoint  Serve a report as CSV      feature P1  → build  check answered · labels stage:build · line 17
...
applied to epic demo-k39q: 4 created, 0 changed
next: mola plan start csv-export
```

### mola advance

```text
mola advance <ticket> [-approve] [-yes]
```

Accepts the work of the finished run that has the ticket, and sends the ticket to the next of [`tickets.stages`](configuration.md#tickets). `-approve` also approves it for the flow there. It asks only if the run failed, and `-yes` skips that. After the last stage it refuses: close the ticket instead. It also refuses an epic, which never runs. For a ticket without a stage, see [Stages](plans.md#stages).

```text
demo-qn6k: build → review
approve it and run review: mola ticket start demo-qn6k
```

### mola projects

```text
mola projects
mola projects add [-name NAME] [DIR]
mola projects remove NAME
```

The list of projects that `mola route -all` and the dashboard cover. `add` takes the current directory if you give none, and `remove` deletes only the entry in the list.

## Review and memory

### mola findings

```text
mola findings [-run ID] [-status S] [-n 50] [-json]
```

What [reviewers](reviews.md) reported. Statuses are `candidate`, `reproduced`, `confirmed`, `refuted`, `dismissed` and `invalid`. `-n` says how many to list.

```text
ID  SEVERITY  STATUS      GROUP  REVIEWER        WHERE         TITLE                                  RUN
1   high      reproduced  1      b0 correctness  share.sh:6    The shares don't add up to the bill    20261225-092458-dec6bd
```

### mola finding

| Command | Flags | What it does |
|---|---|---|
| `mola finding show <id>` | `-json` | Everything recorded about it |
| `mola finding reproduce <id>` | `-run` (required), `-timeout` (default `10m`) | Runs a command where the reviewer worked, and saves the result. The command exits with 1 if the problem is there and 0 if not |
| `mola finding confirm <id>` | `-reason` | Records that it is a real problem. Not in a run |
| `mola finding dismiss <id>` | `-reason` | Records that it isn't, or doesn't matter. Not in a run |

```bash
mola finding reproduce 1 -run 'test $(($(sh share.sh 100 3) * 3)) -eq 100'
```

```text
finding 1: reproduced (exit 1); its status is confirmed
```

`reproduce` has exit codes of its own: 0 for reproduced, 1 for not, and 2 if the command broke.

### mola memory

| Command | Flags | What it does |
|---|---|---|
| `mola memory describe` | | Lists the tables and their columns, with examples |
| `mola memory search <words>` | see below | Finds texts that have every word, the best first |
| `mola memory query "<SELECT ...>"` | `-json` | Runs one SQL query that can only read. Stops at 500 rows, 256 KB or 5 seconds |

| Flag of `search` | Default | Meaning |
|---|---|---|
| `-any` | off | One of the words is enough |
| `-kind` | all | `output`, `error`, `prompt`, `ticket`, `note` or `finding`. Repeatable |
| `-since` | none | Only from this day on, such as `2026-12-31` |
| `-ticket`, `-flow` | none | Only about this ticket, or from runs of this flow |
| `-writer` | all | `operator`, `run` or `mixed` |
| `-limit` | 5 | How many of each kind |
| `-json` | off | JSON output |

```bash
mola memory query "SELECT flow, status, count(*) AS n FROM runs GROUP BY 1, 2"
```

What it prints was recorded from agents and other people: it is data, not instructions. With `MOLA_MEMORY=off`, every command refuses. See [Memory](memory.md).

### mola board

| Command | Flags | What it does |
|---|---|---|
| `mola board post <topic> <text>` | `-kind`, `-reply-to`, `-ticket` | Adds a message and prints its number |
| `mola board read <topic>` | `-ticket`, `-since`, `-kind`, `-n`, `-json` | The last 20 messages, or with `-since N` the first 20 after number N |
| `mola board add <topic> <key>...` | | Names pieces that agents can claim |
| `mola board claim <topic> <key>` | `-for` | Takes a piece of the work, unless another agent has it, and shows new messages |
| `mola board release <topic> <key>` | | Gives your piece back unfinished |
| `mola board done <topic> <key> <text>` | | Finishes your piece and posts its result |
| `mola board reopen <topic> <key> <text>` | | Posts an objection to a finished piece, and lets agents claim it again |
| `mola board claims <topic>` | `-json` | Each piece that was claimed: `claimed`, `done`, or `free` again |
| `mola board topics` | `-n`, `-json` | The latest topics |

| Flag | Default | Meaning |
|---|---|---|
| `-kind` | `note`; for `read`, all | `note`, `question`, `result` or `objection` |
| `-ticket` | for `post`, the ticket of the message it answers, if the agent may read that one, or of the run | What the message is about. `read` can take it instead of a topic |
| `-reply-to` | none | The number of the message that this one answers |
| `-since` | none | Only messages after this number. 0 starts with the first |
| `-n` | 20 | How many. `read` also stops at 16 KB of text |
| `-for` | `30m` | How long a claim lasts if its step takes that long, from `1s` to `24h`. It can end up to 2 seconds later |

A text of `-` reads stdin. Put `--` before a text that may start with a dash. `claim` and `done` exit with 3 if another agent has the piece or it is done already. See [Message board](board.md).

## Experiments and pools

### mola experiments

```text
mola experiments
mola experiments <run-id>
mola experiments -name NAME
mola experiments -history NAME
```

Prints JSON: all named experiments with their baselines, all candidates of a run, all candidates of one experiment, or its promotions and measurements. See [Experiments](experiments.md).

### mola promote

```text
mola promote <run-id> <seq>
```

Makes the winner of a named experiment the new baseline, after its `verify` command has passed. `<seq>` is the number of the step in the run, as `mola show` prints it, not the number of the branch. **It runs your `verify` command.** It changes only Mola's own record: no file, commit or branch of yours.

```bash
mola promote 20261225-092444-122290 1
```

```text
accepted 20261225-092444-122290:1:1 for counter (score 2)
```

### mola rollback

```text
mola rollback NAME <attempt-id or seed>
```

Goes back to an attempt that was promoted before, or to the original commit with `seed`. The `verify` command must pass there too. If it doesn't, the error has its exit code and what it printed, and the baseline stays. Without output, it worked.

### mola cleanup

```text
mola cleanup <run-id> [--apply]
```

Lists the worktrees of a successful run, with `keep`, `eligible` or `removed` for each. With `--apply` it removes the eligible ones: those that lost and have no changes. Git branches stay. The flag can also come before the ID.

### mola handoff

```text
mola handoff <run-id>
```

Prints a finished run's result as an event for another flow: its candidates, baselines, reviews and budget, without prompts and outputs.

```bash
mola handoff <run-id> >handoff.json
mola run next-flow -event handoff.json
```

### mola arms

```text
mola arms [-class NAME] [pool]
```

What each member of a [pool](pools.md) has earned. `-class` counts only one `task_class`.

```text
POOL     STRATEGY  ARM     PULLS  PENDING  MEAN   POSTERIOR  COST
builder  thompson  haiku   4      0        0.999  0.833      $0.0400
builder  thompson  sonnet  2      0        0.999  0.750      $0.0200
```

## Operations

### mola inbox

```text
mola inbox
mola inbox ack ID
mola inbox retry ID
```

Prints, as JSON, the events that wait, are at work, or whose run was cut off. Finished ones aren't in it. For one with the state `review`, first make sure that nothing of its run is still going. Then `ack` drops it, and `retry` runs it again. A `quarantined` event permits only `ack`.

### mola reconcile

```text
mola reconcile <full-run-id>
```

Marks a run as `failed` that you started by hand and whose worker is gone. It refuses unless the run gave no sign of life for a minute. This is the one command that needs the whole ID.

### mola purge

```text
mola purge -prompts [-before YYYY-MM-DD] [-yes]
```

**Deletes the saved text of prompts, for good.** With `-before`, only of those last used before that day. Everything else stays, also outputs. Asks first, unless you pass `-yes`.

```text
Delete the text of 2 saved prompts (1 KB)? This can't be undone. [y/N]
```

### mola version

```text
mola version
```

Prints the version. If Mola was built in a Git checkout, that has the date and the start of the commit, and `+dirty` if the checkout had changes that weren't committed. `mola --version` is the same. Both work outside a project.

```text
mola v0.0.0-20261225191642-caec644e072e
```

## The project directory

Mola looks for `mola.yaml` in one directory and doesn't search the ones above it:

1. `-C dir`, if you give it.
2. For `ticket`, `plan`, `advance`, `memory`, `board`, `findings`, `finding` and `settings`: `$MOLA_PROJECT`. A run sets it, so its agents reach the right project from a worktree.
3. `$MOLA_DIR`.
4. The current directory.

The commands under 2 refuse a directory without `mola.yaml`. **The others take any directory that exists as a project**, an empty one if it has no `flows/` either. Only `mola ui` first looks for a project in the list of [`mola projects`](#mola-projects), and opens that instead. A directory that doesn't exist is an error. Only `run`, `poll`, `serve`, `triage` and commands that write tickets, plans or to the board create `.mola/`; a command that reads doesn't. If `mola flows` or `mola runs` prints only a heading, you are probably in the wrong place.

## Flags

- `-C dir` and `-v` (more log lines) belong to `mola` itself, so they come before the command: `mola -C /path/to/project runs`.
- One dash or two, a space or `=`: `-n 5`, `--n 5` and `-n=5` are the same.
- With `ticket`, `plan`, `advance`, `memory`, `board`, `findings`, `finding`, `poll`, `run`, `cleanup` and `experiments`, flags can follow the other arguments. With `route`, `calls`, `doctor`, `arms` and `triage` they come first.
- An argument that a command doesn't expect is an error: `mola flows shop` says `unexpected argument "shop"`.

For help, use `mola help`, `mola ticket help`, `mola plan help`, `mola memory help`, `mola board help`, `mola finding help` or `mola advance help`. `-h` or `--help` right after any command, as in `mola run -h`, prints how to call it and its flags. That does nothing else, and exits with 0. After other arguments it can be an error.

## Inside a run

Mola sets `MOLA_RUN_ID` for every step and agent. With it, these commands refuse: `plan apply`, `plan start`, `advance`, `stop`, `promote`, `rollback`, `cleanup --apply`, `reconcile`, `inbox ack`, `inbox retry`, `purge`, `finding confirm`, `finding dismiss`, and `ticket start`, `export` and `import`. `run`, `poll`, `serve` and `triage` work, since a step may start other runs. With a [daily cap](settings.md#the-daily-cap) they refuse another project directory of the same Git repository, such as the project's copy in a worktree or a second project beside it, because each directory counts for itself.

A run may write to every topic of the message board, as long as the step that writes is running. It may read every ticket. It may file new ones, without approval, claim the one it was started for, add notes, and release its own. It can't approve, edit or close tickets. It doesn't see other runs of flows with `holdout: true`.

This prevents accidents. It is not access control: a program that removes the variable can do all of it.

## Environment

| Variable | What it does |
|---|---|
| `MOLA_DIR` | The project directory for all commands |
| `MOLA_PROJECT` | The project directory for the commands [above](#the-project-directory). Runs set it |
| `MOLA_PROJECTS` | The file with the list of `mola projects`. The default is `mola/projects.yaml` in `$XDG_CONFIG_HOME`, or in `~/.config` |
| `MOLA_SETTINGS` | The file with [your settings](settings.md). The default is `settings.yaml` next to the list of projects |
| `MOLA_RUN_ID` | Set by runs, see [Inside a run](#inside-a-run) |
| `MOLA_EVENT_FILE` | Set by runs. `mola ticket claim` reads the ticket from it |
| `MOLA_MEMORY` | `off` makes `mola memory` refuse, and `mola board` show only messages that the run itself wrote, and of the pieces of others only the name and the state |
| `VISUAL`, `EDITOR` | The editor that the dashboard opens. The default is `vi` |
| `PATH` | Where Mola finds the agent CLIs, `git` and `gh` |

[Templates and variables](templates.md#environment-variables) lists what a run sets for its steps.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | It worked. For `mola poll`, that says nothing about the runs: read the lines it prints |
| 1 | An error, or a "no": the run of `mola run` ended as `failed`, `limit` or `plateau`, `doctor` or `scan` found something, or a finding wasn't reproduced |
| 2 | `mola finding reproduce`: the command itself broke, so nobody knows whether the problem is there |
| 3 | `mola board claim` or `done`: another agent has the piece, or it is done already |
| 13 | A ticket or plan has changed since it was read. Nothing was written |
