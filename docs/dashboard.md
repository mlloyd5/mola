---
title: Dashboard
parent: Guides
nav_order: 15
---

# Dashboard

`mola ui` shows in your terminal what needs you, what is running and what came of it, for all your projects. It is also the quickest way to approve tickets, start work and accept results. For scripts and a quick look there is [`mola status`](#mola-status).

```bash
cd path/to/project
mola ui
```

To show another project too, run `mola projects add path/to/another`.

**Nothing changes without a question first.** `y` says yes, and any other key says no. Work you started goes on when you quit.

Two keys are enough to begin with: `?` lists what you can do with the selected row, and why some keys don't work on it now. `q` quits. Every screen, drawn, and every key are in [Dashboard screens](tui.md).

- [The screens](#the-screens)
- [The daily round](#the-daily-round)
- [Start and stop work](#start-and-stop-work)
- [Find a row, and decide for several](#find-a-row-and-decide-for-several)
- [Small terminals](#small-terminals)
- [mola status](#mola-status)

## The screens

Press the number, or `←` and `→`:

| Screen | For |
|---|---|
| `1` Attention | Everything that waits for a decision by you. The dashboard opens here |
| `2` Work | All [tickets](tickets.md), with their state and the flow each goes to |
| `3` Plans | All [plans](plans.md) and their tasks: check, apply, start |
| `4` Live | What runs now, with each parallel branch and judge |
| `5` Flows | The steps of each flow, and starting one |
| `6` Runs | The 40 latest runs |
| `7` Inbox | [Events](triggers.md#the-inbox) that wait or were cut off |
| `8` Experiments | [Experiments](experiments.md), their baseline and candidates |
| `9` Pools | How the members of each [agent pool](pools.md) are doing |

The first three cover the current project and every project in `mola projects`. The others show one project at a time, and `o` goes to the next. A project without [routes](tickets.md#routes) lists no tickets on Work. If you start `mola ui` outside a project, it shows only the listed ones. Looking at a project that has never run creates nothing in it.

`Enter` opens the selected row: a ticket's text, a plan, or a run's timeline with its steps and calls. `t` opens the timeline of a ticket's run. `Esc` goes back. In a terminal of at least 110 columns, the text is beside the list already.

## The daily round

**1. Look at Attention.** The number of things that need you is at the top, on every screen:

```text
 MOLA  / mission control    21:06:33    12 need you
[1 Attention] 2 Work  3 Plans  4 Live  5 Flows  6 Runs  7 Inbox  8 Experiments  9 Pools
 all projects · tickets read 21:06:33
 › interrupted ops     32m  sync #1  example/repo#40@9f8e7d6
   quarantined ops          digest #5  example/repo#44@c3d4e5f
   stale       starter 4m   slow-worker  20261225-040205-9e5596
   failed      starter 2m   slow-par  manual:2026-12-25T04:03:19.401752Z
   failed      starter 7m   bandit-demo  manual:2026-12-25T03:58:50.075612Z
   failed      starter 7m   bandit-demo  manual:2026-12-25T03:58:48.623089Z
   winner      counter now  counter  score 4  double-step
   review      api     7m   api-ufjn  Crash on empty input
   review      web     6m   web-npyu  Describe the CSV export
   unrouted    api     7m   api-06h0  Tidy build scripts
   approval    api     7m   2 tickets to approve

 Stop the worker and check its effects before choosing · r-sync-0001

 r retry   a ack   enter timeline   space/* mark   / filter   ↑↓ select   ←→ tabs   q quit  ? keys
```

**2. Decide, from the top.** The last line shows the keys for the selected row.

| Row | What to do |
|---|---|
| `broken` | Read why, and correct the project's files. Then restart the dashboard and `mola serve` |
| `interrupted`, `stale` | A worker stopped reporting. Make sure that it is gone and see what it did, then use a key that the last line offers: `r` runs it again, `a` or `m` ends it without. See [the inbox](triggers.md#the-inbox) |
| `quarantined` | `a` acknowledges an event that Mola can't use |
| `failed` | `Enter` or `t` shows what went wrong. `x` hides the row. For a ticket, the keys are those of `review` |
| `review` | Read the result with `Enter`. If the flow ends with an [accept step](autonomy.md#the-accept-step), the row says whether it accepted the work, and why not. `c` accepts it and closes the ticket, `a` sends it to the next [stage](plans.md#stages), `r` lets it run again |
| `winner` | `d` shows the patch, `p` [promotes](experiments.md) it |
| `unrouted`, `council` | A ticket has no flow. Change the ticket or the rules, or see [Routing by council](councils.md#outages) |
| `approval` | `Enter` goes to the tickets that wait for approval |

A failed run leaves this screen after seven days, or when a later run for the same event or ticket starts or succeeds.

**3. Start work.** On Work, `a` approves a ticket and `n` starts it:

```text
 MOLA  / mission control    21:00:28    9 need you
 1 Attention [2 Work] 3 Plans  4 Live  5 Flows  6 Runs  7 Inbox  8 Experiments  9 Pools
 all projects · tickets read 21:00:28
   api   ·   6 tickets
     review      → fix          api-ufjn     P1  Crash on empty input  1.06s  $0.0000
     routed      → plan         api-8hui     P2  Faster search
     unrouted                   api-06h0     P2  Tidy build scripts
     unapproved  → plan         api-2d03     P1  Dark mode
 ›   unapproved  → plan         api-9dv6     P2  Add CSV export
     waiting     → plan         api-0lik     P2  Document CSV export
   counter   ·   no routes in mola.yaml
   ops   ·   no routes in mola.yaml
   starter   ·   no routes in mola.yaml
   web   ·   4 tickets

 needs label approved

 a approve   n start   x close   enter read   space/* mark   / filter   ↑↓ select   ←→ tabs…  ? keys
```

Read a ticket with `Enter` before you approve it. If someone changes it after that, the approval is refused until you have read it again. An approval is [for the flow that the row shows](tickets.md#approval). `h` takes it away.

**An approved ticket needs something that starts it:** `n`, or a running [`mola serve`](triggers.md#poll-or-serve).

## Start and stop work

`n` shows what would run, with the agents, their access, limits and hooks, and asks. Then:

- on a ticket, it approves the ticket if needed and starts that one alone
- on a plan, it does the same for every task that can start
- on a flow with a trigger, it checks for new work once, as `mola poll` does
- on a flow without one, it asks for the inputs as `key=value`, and runs it
- on the council's flow, it judges the tickets that wait for a verdict

**With real agents this costs money.** The work runs in the background. The message line names the process and its log in `.mola/logs/`.

`s` on Live, Work or Plans, or `mola stop <run-id>` in a terminal, stops one run within 10 seconds. The run ends as `failed`, and its ticket waits on Attention. **Files that the agent changed until then stay as they are.** If the ticket shouldn't run again, take the approval away with `h` before you release it.

## Find a row, and decide for several

`/` shows only rows that contain some words, as you type them. A project's or plan's name shows everything in it. `Enter` keeps the filter, `Esc` clears it.

To decide for several rows at once:

1. `Space` marks the selected row. On a project, it marks all its tickets. `*` marks every row that has a decision.
2. Press the key for the decision, such as `a` to approve or `x` to close.
3. The question lists what happens to each marked row, and says how many don't offer this decision and are left alone. Read to the end of the list, then press `y`.

Example: to drop a group of tickets, filter for a word they share, press `*`, then `x`. `Esc` clears the marks. For the tickets that one run filed there is a shorter way: `f` on the ticket it worked on lists them and closes them all.

## Small terminals

Everything works at 80 by 24. In a narrower terminal the row of screens becomes the name of the open one, but the numbers still work. Long names are cut, while state, time and cost stay.

The dashboard refreshes about once a second. `g` reads the tickets at once. It reads `mola.yaml` and the flows only when it starts, so restart it after you change them. Colors only repeat what the words say; `NO_COLOR=1 mola ui` turns them off.

## mola status

```bash
mola status
```

This is one look. `-watch` looks every second, until Ctrl-C. `-json` prints one JSON array, or with `-watch` one for each second.

```text
Mola  02:21:05  ·  1 unfinished run
FLOW  STATE    RUN                     STEP    KIND   VISIT  STEP TIME  DONE  COST     ELAPSED
slow  running  20261225-092102-9accf0  1:work  shell  1      3s         0     $0.0000  3s
```

There is one row for each unfinished run of this project: the step it is in and for how long, how many steps are done, and what those cost. The step that is running isn't in the cost yet. A parallel step is one row; its branches are on the dashboard's Live screen. Ctrl-C in `-watch` stops only the display.

If a running `mola serve` can't start a flow, a line below says why, for example that the [daily cap](settings.md#the-daily-cap) leaves no room. `-json` doesn't have these lines.

| STATE | Meaning |
|---|---|
| `running` | The worker has reported in the last 30 seconds. It does so every 10 |
| `stale` | It has reported nothing for more than 30 seconds. **It may still be alive**, for example if the computer was asleep. Look for the process before you decide |
| `unverified` | The run has started, but no step has reported yet |
| `finishing` | The step is done and saved, and the run is about to go on or end |
| `stopping` | You asked it to stop with `s` or `mola stop`, which its worker does within 10 seconds |

If a run stays `stopping`, its worker was started by an older version that can't be asked, and goes on. Stop that worker with `kill`.

A run that stays `stale` needs you: see [the inbox](triggers.md#the-inbox) for what to do. `mola status` only looks. It never stops, repeats or cleans up anything.

The output has no event data, prompts or answers in it. For runs that have ended, use `mola runs` and `mola show <run-id>`, with an ID from `mola runs`.
