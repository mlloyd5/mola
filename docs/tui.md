# Terminal dashboard (`mola ui`)

This page shows every screen of `mola ui` as it works today. Start it with `mola ui` in a project, or `mola -C PROJECT ui`. Outside a project it opens the first one in `mola projects`. It takes no other arguments.

**What it can change:** nothing without asking. Decisions such as approving or closing a ticket, promoting a winner or starting a worker each show a [question](#answering-a-question) first. You can [mark several rows](#deciding-for-several-rows) and decide for all of them at once. Closing the dashboard doesn't stop runs, including the ones it [started](#starting-work).

- [Common layout](#common-layout), [answering a question](#answering-a-question), [deciding for several rows](#deciding-for-several-rows) and [starting work](#starting-work)
- All projects: [Attention](#1-attention), [Work](#2-work)
- One project at a time: [Live](#3-live), [Flows](#4-flows), [Runs](#5-runs), [Inbox](#6-inbox), [Experiments](#7-experiments), [Pools](#8-pools)
- Opened from a screen: [ticket](#ticket), [run timeline](#run-timeline), [verified patch](#verified-patch)
- [Empty, loading and error states](#empty-loading-and-error-states)
- [Small terminals](#small-terminals)
- [Key reference](#key-reference)

## How these mockups were made

The mockups are screen text captured from the real program in a pseudo-terminal, 100 columns by 16 rows unless stated. The data comes from disposable copies of [examples/starter](../examples/starter), [examples/experiment](../examples/experiment) and a Beads example project (since removed with the Beads adapter; [examples/tickets](../examples/tickets) gives the same screens), with no model calls. Exceptions:

- **Live** and the active timeline use two small flows added to the copy, `slow-par` and `slow-worker`, whose shell agents sleep so there is something to see. The stale run in the copied data never finished.
- **Inbox** rows, also seen in Attention, were created with Mola's own storage functions, because reaching `review` and `quarantined` otherwise needs a crashed worker and an unusable payload.
- **[Deciding for several rows](#deciding-for-several-rows) and [starting work](#starting-work)** use the flows of [examples/tickets](../examples/tickets) in two new projects, plus a manual flow named `ask`.
- **The database error** was forced by renaming a table while the dashboard was open.
- **The loading screen** was rendered directly from the dashboard code, because it normally disappears too quickly to capture.

Plain text can't show color. In the terminal the open screen's tab and the selected row have a blue background, the ` MOLA ` title and the message line are green, and the clock, other tabs, project line, detail line and key hints are gray.

## Common layout

| Part | Position | Contents |
|---|---|---|
| Title | Line 1 | Time of the last refresh, in local time |
| Tabs | Line 2 | The eight screens. Highlighting marks the open one. |
| Project | Line 3 | `all projects` and when the oldest ticket rows were read, or the project shown. A timeline adds its run ID. |
| Rows | Middle | The list. `›` marks the selected row. A long list scrolls to keep the selection in view, with no scroll indicator. |
| Detail | Above the message | More about the selected row |
| Message | Above the key hints | A question, the result of a decision, or an error. Normally one blank line; a long message takes up to three. |
| Key hints | Last line | What the selected row offers, then general keys. `j`/`k` and `1`–`8` also work but aren't listed. |

Local state refreshes about once a second. While Attention or Work is open, tickets are read again on each refresh, at once after a decision about a ticket, and when you press `g`. The project line says `reading…` until the first reading arrives.

The selection follows its row when a refresh reorders the list. Anything too wide is cut with `…`; there is no sideways scrolling. Control characters, and characters a terminal would show as nothing, such as zero-width spaces and tag characters, are shown as `?` in names and text.

A message stays until you press `Esc`, change screens or make another decision.

## Answering a question

Pressing a decision key, such as `a` to approve, never acts by itself. The question replaces the detail and message lines, and the key hints show how to answer:

```text
 MOLA  / mission control    15:52:34
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 15:52:24
   api   ·   4 tickets
     review      → fix          api-jas      P1  Crash on empty input
     unrouted                   api-1yu      P2  Tidy build scripts
 ›   unapproved  → plan         api-opz      P2  Add CSV export
     waiting     → plan         api-op9      P2  Document CSV export
   web   ·   2 tickets
     routed      → plan         web-qs1      P2  Dark mode
     unapproved  → plan         web-hql      P2  Faster search
   counter   ·   no routes in mola.yaml


 Approve api-opz to run plan?
 y yes   any other key cancels
```

Press `y` to go ahead. Any other key cancels, except `q` and `Ctrl-C`, which quit the dashboard.

A question about a list too long for one line, such as `f` close filed or any decision about marked rows, shows the list in place of the rows. `↑`/`↓` scroll it, and `y` (or `Enter`, if it takes text) works only once its last line has been on screen. If the terminal is too small to show any of the list, make it taller.

Some questions also take a line of text: a reason when closing a ticket, or a manual flow's [inputs](#starting-work). Type it, then press `Enter` to go ahead or `Esc` to cancel; `q` is typed like any other letter. `Backspace` deletes a character and `Ctrl-U` clears the line. Text that looks like it contains a secret is refused: the line above says so, and `Enter` does nothing until you remove it.

```text
 Close api-opz without doing it?
 reason, optional: planner misread the spec█
 enter go ahead   esc cancel   ctrl+u clear
```

While a decision is being carried out, the message line says `Working:` and the decision's name. You can change screens, but other decisions and `d` do nothing until it finishes, although their hints stay visible. Quitting would stop it part way, so the first `q` or `Ctrl-C` only says so and the second one quits. Most decisions are checked again at that point: if the item has since changed, the decision fails with a reason and changes nothing.

## Deciding for several rows

`Space` marks the selected row and moves down; on a project row of [Work](#2-work) it marks every ticket in that project. `*` marks every row on the screen that offers a decision. Pressing `Space` or `*` again when those rows are all marked unmarks them, and `Esc` clears every mark. Marks are also cleared after any decision and when you change screen or project.

While anything is marked, a mark column appears, and decision keys act on the marked rows, not on the selected one. The hints list every decision that some marked row offers. A key that means two things for them shows both, as in `x dismiss/close`:

```text
 MOLA  / mission control    16:38:56
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 16:38:56
     web   ·   5 tickets
 › ●   unapproved  → plan         web-86po     P2  Document the CSV format
   ●   unapproved  → plan         web-dkc9     P2  Add an export button
   ●   unapproved  → plan         web-nu5a     P2  Stream large exports
   ●   unapproved  → plan         web-vhcs     P2  Plan: CSV exports
   ●   in progress → plan         web-h9i5     P1  Dark mode
     api   ·   1 ticket
       unapproved  → fix          api-t0cc     P1  Crash on empty input


 needs label approved

 5 marked: a approve  x close  h hold   esc unmark   ↑↓ select   ←→ tabs   q quit
```

The question is about a list, with one line for each row, even if only one is marked: what will happen to it and, for a ticket, its flow and title. Approving several starts with a count for each flow. Marked rows that don't offer the decision are left alone, and the question says how many. When you approve, it also says how many of those wait for the [council](../README.md#routing-by-council), since they have no flow yet:

```text
 MOLA  / mission control    16:38:56
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 16:38:56
 4 to run plan in web

 web-86po  approve to run plan in web  ·  Document the CSV format
 web-dkc9  approve to run plan in web  ·  Add an export button
 web-nu5a  approve to run plan in web  ·  Stream large exports
 web-vhcs  approve to run plan in web  ·  Plan: CSV exports





 Approve 4 marked, as listed above? 1 other marked can't and is left alone.
 ↑↓ scroll   y yes   esc cancel
```

Each ticket is approved for the flow on its line and no other. One that was approved for another flow before says so, as in `approve again, to run plan in web, instead of fix`. If a ticket goes elsewhere while the question is open, for example because the council judged it again, that ticket is refused and the rest are approved.

Each row is decided in turn, with the same checks as on its own. A parent ticket is closed after its children, whatever the order of the list. The message line counts how many succeeded and shows the first failure. A run whose filed tickets couldn't all be closed counts as failed, and the message names the ones kept. Rows that failed stay marked, so you can try them again, unless you have opened another screen or project meanwhile.

**A mark holds for the row as you saw it.** If a marked ticket's text, labels, state or flow changes, also through a council's verdict, or another run takes the row over, the mark is dropped and the message line says `Changed, so unmarked:` with the ticket's ID, the latest first. If that was the last mark, decision keys do nothing until you choose a row, by moving, marking or opening one, or press `Esc`; otherwise a key meant for the marked rows would act on the selected one. If you opened a ticket's text and it has changed since, approving, completing or closing the marked rows is refused until you read it again or unmark it.

For example, after a planning run whose tickets you don't want, mark the project row and press `x`: tickets that someone is working on are skipped, and the rest are closed with one reason.

## Starting work

`n` starts a worker without waiting for `mola serve` or the next poll. It is offered on `routed` and `queued` tickets in [Work](#2-work) and on each flow in [Flows](#4-flows).

- **Run now** on a ticket, or on a flow that receives tickets, runs `mola poll FLOW` once. That runs everything ready for the flow, not only the selected or marked tickets. Marked tickets of the same flow start one worker, and the question also lists up to ten tickets that are ready but not marked:

```text
 MOLA  / mission control    16:59:20
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 16:59:20
 2 to poll fix in web

 w-cwaq  poll fix in web  ·  Dark mode
 w-yems  poll fix in web  ·  Faster search

 Ready but not marked, and will run too:
 w-j1jo  poll fix in web  ·  Export button
 w-s8y9  poll fix in web  ·  Crash on empty input


 Run now 2 marked, as listed above? Starts 1 worker, which keeps going if you quit. A ticket flow's
 worker runs everything ready for it, not only what is marked.
 ↑↓ scroll   y yes   esc cancel
```

- **Poll now** on a flow with another trigger also runs `mola poll FLOW` once. There may be nothing to run: a `cron` flow runs only if a scheduled time has passed since its last poll, and its first poll only starts counting.
- **Triage now** on the flow that `tickets.council` names runs `mola triage`: the [council](../README.md#routing-by-council) judges every `triaging` ticket in the project, one at a time, also those Mola stopped trying. Tickets aren't approved by it, and `triaging` tickets on Work don't offer `n`. To judge a single one, use `mola triage TICKET`.
- **Run** on a manual flow asks for inputs as `key=value` pairs, as `mola run FLOW -set key=value` would take them. A word without `=` continues the previous value, so `question=why is it slow n=2` gives two inputs. Put a value in double quotes to keep it as typed; inside them, write `\"` for a quote and `\\` for a backslash. Several marked manual flows all get the same inputs. The line above the text names the fields it gives:

```text
 Run ask now in the background? It keeps going if you quit.
 Fields: question, depth
 inputs as key=value, or blank: question="why is it slow when n=2" depth=full█
 enter go ahead   esc cancel   ctrl+u clear
```

The worker runs in its own session, so it keeps going if you quit the dashboard, and writes its output to `logs/` in the project's state directory, `.mola` by default. Its runs appear on Live and Runs like any other. The message line names the process and the log, and the log names the process too:

```text
 Started run ask in web · pid 55677 · log .mola/logs/20261224-163906.683-run-ask.log
```

If the worker stops within a second, the message says `finished` or `failed` instead, with the last line of its log, for example `no new events`, `judged 2 tickets` or an error in `mola.yaml`. `mola poll` succeeds even if the runs it started failed, so its last line counts them, as in `3 runs, 2 succeeded, 1 failed`; [Attention](#1-attention) has the failed ones. `mola triage` fails if a ticket got no verdict, but the others keep theirs, so its last line starts with how many it judged: `judged 2 tickets; the council gave no verdict on …`. The log names every ticket without one. A worker that fails later without starting a run shows only in its log.

**To stop a worker,** run `kill PID` in a terminal. The run it was working on ends as `failed`, and if a trigger started it, it waits in Attention as `interrupted`. A ticket that the council was judging stays `triaging`.

## 1 Attention

What needs you, across the current project and every project in `mola projects`. The dashboard opens here (100 by 18):

```text
 MOLA  / mission control    15:52:06
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 15:52:01
 › interrupted ops                 sync #1  example/repo#40@9f8e7d6
   quarantined ops                 digest #5  example/repo#44@c3d4e5f
   stale       starter        32m  slow-worker  20261215-221951-fa76e9
   failed      starter        35m  bandit-demo  manual:2026-12-15T22:16:35.190973Z
   failed      starter        35m  bandit-demo  manual:2026-12-15T22:16:35.166978Z
   winner      counter             counter  score 2  double-step
   review      api            now  api-jas  Crash on empty input
   unrouted    api                 api-1yu  Tidy build scripts
   approval    api                 1 ticket to approve
   approval    web                 1 ticket to approve


 Stop the worker and check its effects before choosing · r-sync-0001

 r retry   a ack   enter timeline   space/* mark   ↑↓ select   ←→ tabs   q quit
```

**Columns:** kind, project, age and the item. The age counts from the start of a run, or from the end of the run for a ticket. Other kinds have no age.

| Kind | What happened | Decisions |
|---|---|---|
| `broken` | A project, its local state or its tickets can't be read. The detail line says why. | None |
| `interrupted` | A worker stopped reporting after its run started. Mola won't retry it by itself. | `r` retry, `a` ack |
| `quarantined` | A delivery's payload can't be used safely | `a` ack |
| `stale` | An unfinished run hasn't sent a heartbeat for more than 30 seconds | `m` mark failed |
| `failed` | A run failed or hit a limit in the last seven days | `x` dismiss. For a ticket, as for `review` |
| `winner` | The best candidate that could replace an experiment's baseline | `p` promote, `x` dismiss, `d` [patch](#verified-patch) |
| `review` | A run finished a ticket and its result needs checking | `c` complete, `r` release, `f` close filed, `x` close |
| `unrouted` | An approved ticket that no route matches | `h` hold, `x` close |
| `council` | A ticket whose [council](../README.md#routing-by-council) gave no verdict, and that Mola stopped trying. The detail line says why and what to do: `mola triage`, or `n` on the council's flow in [Flows](#4-flows), tries again, unless the ticket is at the council's run limit. | `h` hold if approved, `x` close |
| `approval` | How many tickets are waiting for approval | `Enter` opens Work |

Rows appear in that order, with `interrupted` and `quarantined` together, and `unrouted` and `council` too. A ticket whose run failed appears once, as `failed`, with the decisions for a `review` ticket. Tickets that still have the approval label also offer `h` hold.

A failed run disappears by itself once a later run of the same flow for the same event, ticket or schedule is running or has succeeded. Failed runs of the council aren't listed for a ticket that has no verdict: `serve` tries it again, or it has a `council` row once Mola stops trying. Closing the ticket removes that row too. Winners that failed verification aren't listed.

**Before you choose** `retry`, `ack` or `mark failed`, stop the old worker and check what it already did. Mola can't check either for you. `mark failed` works only for runs started by hand; a triggered run moves to `interrupted` when its flow is next polled.

**Dismissing** hides the row here and changes nothing else. The run stays in Runs and the candidate in Experiments.

**Other keys:** `Enter` opens the [ticket](#ticket) or [timeline](#run-timeline), and `t` opens a ticket's timeline.

## 2 Work

Every project's tickets, with where each one is or would go. A project needs [routes](../README.md#routing-tickets) to list any.

```text
 MOLA  / mission control    15:52:32
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 15:52:24
   api   ·   4 tickets
     review      → fix          api-jas      P1  Crash on empty input
     unrouted                   api-1yu      P2  Tidy build scripts
 ›   unapproved  → plan         api-opz      P2  Add CSV export
     waiting     → plan         api-op9      P2  Document CSV export
   web   ·   2 tickets
     routed      → plan         web-qs1      P2  Dark mode
     unapproved  → plan         web-hql      P2  Faster search
   counter   ·   no routes in mola.yaml

 needs label approved

 a approve   x close   enter read   space/* mark   ↑↓ select   ←→ tabs   q quit
```

**Project row:** name and number of tickets, or why there are none. The detail line is the project's folder. **Ticket row:** state, flow, ticket ID, priority and title. The detail line explains the state.

| State | Meaning | Decisions |
|---|---|---|
| `review` | A run finished; check its result | `c` complete, `r` release, `f` close filed, `h` hold if approved, `x` close |
| `failed` | A run failed or hit a limit | `c` complete, `r` release, `f` close filed, `h` hold if approved, `x` close |
| `running` | A run is in progress | None |
| `queued` | In its flow's inbox | `h` hold, `n` run now, `x` close |
| `routed` | Approved; its flow picks it up at the next poll | `h` hold, `n` run now, `x` close |
| `unrouted` | No route matches its type, labels and priority | `h` hold if approved, `x` close |
| `triaging` | A route needs the [council](../README.md#routing-by-council)'s verdict first; the detail line says if it failed | `h` hold if approved, `x` close |
| `unapproved` | Ready, but not approved, or approved for a flow it no longer goes to | `a` approve, `h` hold if it has the label, `x` close |
| `in progress` | Started, but not by a run that this project knows | `h` hold if approved |
| `waiting` | Blocked, deferred (with or without a date) or assigned to someone | `h` hold if approved, `x` close |

- **Approve** adds the approval label for the flow in the question. If the ticket later goes to another flow, it is `unapproved` again, the detail line names both flows, and the question asks to run the new one `instead of` the old. A `triaging` ticket has no flow yet, so it can't be approved. If you opened the ticket's text with `Enter` and the ticket has changed since, in any way, `a` asks nothing and says `… changed since you read it; press enter to read it again`, on Work and Attention alike. If you never opened it, what counts is the row as shown when you pressed `a`. A change while the question is open fails the approval, so you can't approve text or a flow you haven't seen.
- **Hold** removes the label. It doesn't stop a run that has started.
- **Complete** closes the ticket and notes the accepted run. It follows the same rule as approve. Approving a ticket, and a run claiming or noting it, change it too, so if you read it before the run, read it again before completing it.
- **Release** is offered while the ticket is still assigned to a run. It clears the assignee and reopens the ticket, which runs again if it is still approved for the flow it goes to.
- **Close filed** is offered when the run filed open tickets no one has claimed. It lists them, one `ID  title` line each, and closes exactly those; one claimed or edited since stays open. Complete and release say how many filed tickets will stay open, since their row, and with it `f`, goes away: after that, `mola ticket close -filed-by <run>` closes them.
- **Close** closes a ticket nobody should work on, adding `Closed from the Mola dashboard without doing it` and your optional reason to its notes. It follows the same rule as approve. On a ticket held by a finished run, the run is also removed from Attention. A ticket with open children can't be closed before them; [mark](#deciding-for-several-rows) them all to close them together.
- **Run now** [starts a worker](#starting-work) for the ticket's flow.

Use [marks](#deciding-for-several-rows) to approve, hold or close many tickets at once.

To send a ticket to another flow, change its type, labels or priority: `mola ticket edit` and `mola ticket label`.

**Other keys:** `Enter` reads the [ticket](#ticket) and `t` opens the timeline of its run.

## 3 Live

Runs that haven't finished, oldest first, with the agent calls in their current step.

```text
 MOLA  / mission control    15:54:21
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter
 › slow-worker      stale       20261215-221951-fa76e9  #1 work ×1   34m30s   $0.0000
     └ worker     slow-a         running    34m30s  $0.0000 + ?
   slow-par         running     20261215-225353-2aa555  #1 attempts ×1   27s   $0.0000
     └ branch 2   slow-c         ok         20s  $0.0000 + ?
     └ branch 1   slow-b         ok         20s  $0.0000 + ?
     └ branch 0   slow-a         ok         20s  $0.0000 + ?
     └ judge      judge          running    7s  $0.0000 + ?



 0 completed steps · reported cost · prompt

 ↑↓ select   ←→ tabs   q quit   enter timeline   o next project
```

**Run row:** flow, state, run ID, `#` step number and step name, `×` visit number (above 1 in a loop), time since the **run** started, and cost of completed steps.

| State | Meaning |
|---|---|
| `running` | The step is in progress and the worker sent a heartbeat in the last 30 seconds |
| `finishing` | The displayed step has been recorded and the run is moving on |
| `stale` | No heartbeat for more than 30 seconds. The worker may be dead, suspended or blocked. Its calls still say `running`. |
| `unverified` | No step has reported yet. The step shows as `#0  ×0`. |

**Call rows (`└`):** role, agent, outcome, call duration and cost. The role is `worker` for a single agent, `branch N` for a parallel branch, or `judge`. Branches are listed by start time, not number. The outcome is `running` until the call ends, then [one of these](calls.md#outcomes). `+ ?` means the cost isn't known, either because the call is still running or because its harness doesn't report one. Steps that don't call an agent, such as shell steps, have no call rows.

**Detail line:** completed steps and the step kind for a run row; harness and model for a call row.

**Keys:** `Enter` on either kind of row opens the [timeline](#run-timeline), and `o` shows the next project. **Changes:** nothing. Stale runs can be marked failed from [Attention](#1-attention).

## 4 Flows

Every flow in the project, in name order, with its steps and where each one leads.

```text
 MOLA  / mission control    15:52:50
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter
 › ask   ·   manual   → answer
     ├ answer            prompt    → done
   bandit-demo   ·   manual   → attempt
     ├ attempt           prompt    → check
     ├ check             gate      → then done  /  else fail
   best-of-models   ·   manual   → answers
     ├ answers           parallel  → report
     ├ report            shell     → done
   best-of-n   ·   manual   → attempts

 Ask Pi or OpenCode via the assistant pool (real model call)

 n run   space/* mark   ↑↓ select   ←→ tabs   q quit   o next project
```

While a run is in progress, `●` replaces `├` on its current step:

```text
 MOLA  / mission control    15:54:42
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter
     ├ summarize         prompt    → save
     ├ save              shell     → done
   pr-review   ·   github_pr   → review
     ├ review            prompt    → report
     ├ report            shell     → done
   slow-par   ·   manual   → attempts
 ›   ├ attempts          parallel  → done
   slow-worker   ·   manual   → work
     ● work              prompt    → done

 slow-par ·

 space/* mark   ↑↓ select   ←→ tabs   q quit   o next project
```

**Flow row:** name, trigger type (`manual`, `cron`, `github_pr`, `ticket`, `council` and so on) and first step. **Step row:** step ID, kind and possible next steps. A plain name is the normal next step. `then` and `else` are the two results of a gate or goal; `regress` and `plateau` are the extra exits of a score step. `done` and `fail` end the run.

**Detail line:** the description for a flow row; the flow name and agent for a step row. The agent is blank for steps without one and for parallel steps.

**Keys:** `o` shows the next project. `Enter` does nothing here. On a flow row, `n` [starts it now](#starting-work). The flow files are read once at startup, so restart the dashboard to see edits.

## 5 Runs

The 40 most recently started runs, newest first. This capture is scrolled down.

```text
 MOLA  / mission control    15:52:55
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter
   bandit-demo      succeeded   20261215-221635-7f58fa   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-2e2224   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-d5b0de   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-458aea   2 steps   $0.0000
 › bandit-demo      succeeded   20261215-221635-d2cb34   2 steps   $0.0000
   bandit-demo      failed      20261215-221635-c8652f   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-7fdad8   2 steps   $0.0000
   bandit-demo      failed      20261215-221635-c7fce1   2 steps   $0.0000
   best-of-n        succeeded   20261215-221634-030472   2 steps   $0.0000

 mola show 20261215-221635-d2cb34  ·  mola calls 20261215-221635-d2cb34

 ↑↓ select   ←→ tabs   q quit   enter timeline   o next project
```

**Columns:** flow, status, run ID, recorded steps and cost. The status is `running`, `succeeded`, `failed`, `limit` (stopped by a step, cost or time limit) or `plateau` (the score stopped improving).

**Detail line:** the two commands that show more about the run. This screen doesn't show outputs or error messages; `mola show` does, and [Attention](#1-attention) shows the error of a recent failure.

**Keys:** `Enter` opens the [timeline](#run-timeline), and `o` shows the next project. **Changes:** nothing.

## 6 Inbox

Deliveries from triggers that aren't finished, in arrival order. Completed deliveries disappear.

```text
 MOLA  / mission control    15:53:05
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 ops
 › #1     sync             review    example/repo#40@9f8e7d6
   #2     nightly-report   claimed   example/repo#41@0c1d2e3
   #3     triage           running   example/repo#42@a1b2c3d
   #4     triage           queued    example/repo#43@b2c3d4e
   #5     digest           quarantined example/repo#44@c3d4e5f





 Stop worker and check effects first: mola inbox ack|retry 1 · r-sync-0001

 ↑↓ select   ←→ tabs   q quit   o next project
```

**Columns:** delivery number, flow, state and event ID.

| State | Meaning | Detail line |
|---|---|---|
| `queued` | Waiting for a worker | `attempt N ·` |
| `claimed` | A worker has reserved it but no run has started. If the worker disappears, it is requeued, up to three attempts. | `attempt N ·` |
| `running` | A run has started | `attempt N · RUN_ID` |
| `review` | The worker stopped reporting after the run started, or three claims expired. Mola won't retry it by itself. | `Stop worker and check effects first: mola inbox ack\|retry N · RUN_ID` |
| `quarantined` | The payload can't be used safely. It can be acknowledged, not retried. | `Unusable payload · ack only: mola inbox ack N` |

An abandoned delivery moves to `review` only when a worker next looks for work in that flow. Until then it still says `running`.

**Keys:** `o` shows the next project. **Changes:** nothing. Decide about `review` and `quarantined` deliveries from [Attention](#1-attention), or run the command from the detail line in another terminal.

## 7 Experiments

Each named experiment with up to 20 of its most recent candidates, newest first. Here one competition has finished and nothing has been promoted:

```text
 MOLA  / mission control    15:53:20
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 counter
   counter   g0    best unmeasured
 ›   └ winner     double-step    2   20261215-225154-7ca677:1:1
     └ candidate  increment      1   20261215-225154-7ca677:1:0







 mola/20261215-225154-7ca677/attempt-1 · 49b3c1213fc9e5da06c07a541d1b3924276285c817340c158216f9ddff…

 p promote   d patch   space/* mark   ↑↓ select   ←→ tabs   q quit   o next project
```

After two promotions and a third competition, most candidate states are visible (100 by 20):

```text
 MOLA  / mission control    15:53:50
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 counter
 › counter   g2    best 4   20261215-225328-24a38c:1:1
     └ winner     double-step    6   20261215-225342-c7ec0a:1:1
     └ candidate  increment      5   20261215-225342-c7ec0a:1:0
     └ accepted   double-step    4   20261215-225328-24a38c:1:1
     └ stale      increment      3   20261215-225328-24a38c:1:0
     └ prior      double-step    2   20261215-225154-7ca677:1:1
     └ stale      increment      1   20261215-225154-7ca677:1:0







 improve/attempt · 02f6ae76a87930d9da26a43e1490c1478db76ed3

 space/* mark   ↑↓ select   ←→ tabs   q quit   o next project
```

**Experiment row:** name, generation (`g0`, then up by one for each accepted change), `best` score and accepted attempt. `best` is the score of the **accepted** baseline, not the highest candidate. It reads `unmeasured` until a baseline has a score.

**Candidate row:** state, agent, score and attempt ID (`RUN_ID:step:branch`). A missing score is `—`. `6 → 6` means a score of 6 that was measured again as 6 during promotion; this appears only in flows with `measure_seed: true`.

| State | Meaning |
|---|---|
| `winner` | Won its competition against the current baseline. Ready to promote. |
| `candidate` | Competed against the current baseline but wasn't selected |
| `accepted` | The current baseline |
| `prior` | Was the baseline earlier |
| `stale` | Competed against an older baseline, so it can no longer be promoted |
| `failed` | Its agent, checkpoint or scoring failed |

**Detail line:** flow, step and base commit for an experiment row; Git branch and patch digest for a candidate.

**Keys:** `d` opens the [patch](#verified-patch) of a candidate that has one, `p` promotes a `winner`, and `o` shows the next project.

### Promoting

The patch isn't shown with the question, so press `d` first if you want to read it.

```text
 MOLA  / mission control    15:53:22
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 counter
   counter   g0    best unmeasured
 ›   └ winner     double-step    2   20261215-225154-7ca677:1:1
     └ candidate  increment      1   20261215-225154-7ca677:1:0








 Verify and promote 20261215-225154-7ca677:1:1?
 y yes   any other key cancels
```

After `y`, Mola applies the patch in a fresh clone and runs the flow's `verify` command, which is trusted project code. When it succeeds:

```text
 MOLA  / mission control    15:53:27
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 counter
   counter   g1    best 2   20261215-225154-7ca677:1:1
 ›   └ accepted   double-step    2   20261215-225154-7ca677:1:1
     └ stale      increment      1   20261215-225154-7ca677:1:0







 mola/20261215-225154-7ca677/attempt-1 · 49b3c1213fc9e5da06c07a541d1b3924276285c817340c158216f9ddff…
 Accepted 20261215-225154-7ca677:1:1
 d patch   ↑↓ select   ←→ tabs   q quit   o next project
```

The generation goes up, the winner becomes `accepted` and the other candidates from that round become `stale`.

If it fails, the baseline doesn't change and the message line shows the reason, such as `verify exited 1:` followed by any output from the command.

**Changes:** the accepted baseline in Mola's local database. Promoting doesn't merge, commit or push anything. Rollback is only available on the command line.

## 8 Pools

One row for each member of each agent pool, with the results the pool uses to choose between them.

```text
 MOLA  / mission control    15:52:58
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter
 › assistant      pi             0 pulls   mean 0.000   pending 0   $0.0000
   assistant      opencode       0 pulls   mean 0.000   pending 0   $0.0000
   dry-pool       dry            2 pulls   mean 0.000   pending 0   $0.0000
   dry-pool       dry2           10 pulls   mean 1.000   pending 0   $0.0000
   quick          quick-opus     0 pulls   mean 0.000   pending 0   $0.0000
   quick          quick-sonnet   0 pulls   mean 0.000   pending 0   $0.0000
   quick          quick-haiku    0 pulls   mean 0.000   pending 0   $0.0000



 round_robin · reward: run · reported costs only

 ↑↓ select   ←→ tabs   q quit   o next project
```

**Columns:** pool, member, `pulls` (settled uses), `mean` reward, `pending` (uses in runs that haven't finished) and reported cost. A mean of `0.000` with 0 pulls means no data, not a bad result.

**Detail line:** the selection strategy and what counts as a reward. Harnesses that don't report a price add nothing to the cost.

**Keys:** `o` shows the next project. **Changes:** nothing.

## Ticket

Press `Enter` on a ticket in Attention or Work.

```text
 MOLA  / mission control    15:52:33
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 15:52:24
 Add CSV export

 feature · priority 2 · open
 labels:
 unapproved: needs label approved

 Description
 Export the report table as CSV, one row per run.
 Keep the existing JSON output unchanged.



 ↑↓ scroll   esc close api-opz   q quit
```

It shows the title, type, priority, status, labels, routing state, description and acceptance criteria. Long lines wrap. Likely secrets are redacted. The text is as of the last ticket refresh before you opened it, and stays as it was while it is open.

**Keys:** `↑`/`↓` scroll one line at a time. `Esc` or `Enter` closes it. Decisions are made from the list, not from here.

## Run timeline

Press `Enter` on a row in Live or Runs, or on a run in Attention. For a ticket with a run, press `t`. This is a finished competition:

```text
 MOLA  / mission control    15:57:05
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter  20261215-221634-030472
 › 15:16:34  #1 attempts · parallel   ok               159ms  $0.0000  score 57
   15:16:34    └ b2 dry               ok                  0s  $0.0000  score 57  ★
   15:16:34    └ b0 dry               ok                  0s  $0.0000  score 31
   15:16:35    └ b1 dry2              ok                  0s  $0.0000  score 32
   15:16:35  #2 report · shell        ok                 4ms  $0.0000





 20261215-221634-030472

 ↑↓ select   ←→ tabs   q quit   esc back   o next project
```

This one is still running, so its times keep increasing:

```text
 MOLA  / mission control    15:54:46
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter  20261215-225428-4d37b2
 › 15:54:28  #1 work · prompt         active         18.486s  $0.0000 + ?
   15:54:28    └ slow-a               running        18.485s  $0.0000 + ?








 20261215-225428-4d37b2

 ↑↓ select   ←→ tabs   q quit   esc back   o next project
```

Line 3 shows the project and run ID. **Step rows** start with `#` and show the step name and kind. **Call rows** (`└`) show the agent, with `bN` for a branch or `judge`.

**Columns:** start time, step or call, status, duration, cost, then `score` if there is one and `★` for the winning branch. `+ ?` means the cost isn't fully known. A step's status is `active`, `ok` or `error`; calls use the same outcomes as [Live](#3-live). `ok` on a gate means it ran, not that it passed, so a run that ends through `else: fail` has no failed row. Check its status in Runs.

**Detail line:** the run ID, plus the model for a call that set one.

**Keys:** `↑`/`↓` move through the rows. `Esc` returns to the list with the same row selected. Changing screens also closes the timeline. Opening a run from Attention or Work also makes its project the one shown by screens 3 to 8. **Changes:** nothing.

## Verified patch

Press `d` on a candidate in Experiments or a winner in Attention. Mola checks the saved patch against its recorded SHA-256 digest before showing it.

```text
 MOLA  / mission control    15:53:21
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 counter
 diff --git a/value.txt b/value.txt
 index 573541ac9702dd3969c9bc859d2b91ec1f7e6e56..0cfbf08886fca9a91cb753ec8734c84fcbe52c9f 100644
 --- a/value.txt
 +++ b/value.txt
 @@ -1 +1 @@
 -0
 +2





 ↑↓ scroll   esc close verified patch   q quit
```

"Verified" means only that the file matches its digest. It doesn't mean the patch passed any tests. The text is uncolored, long lines are cut off, and each tab character is shown as four spaces.

If the digest doesn't match, the patch stays closed and the message line says `checkpoint SHA-256 mismatch:` followed by the file's path.

**Keys:** `↑`/`↓` scroll one line at a time. `Esc`, `d` or `Enter` closes the patch. Tab keys do nothing until then. **Changes:** nothing.

## Empty, loading and error states

**Nothing to do.** Attention says so only after tickets have been read. Before that it says `Nothing local needs you. Reading tickets…`.

```text
 MOLA  / mission control    15:55:06
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 15:55:02
 Nothing needs you.











 ↑↓ select   ←→ tabs   q quit
```

**Empty.** The single-project screens show the same text when they have no rows:

```text
 MOLA  / mission control    15:55:08
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 new
 No entries.











 ↑↓ select   ←→ tabs   q quit   enter timeline
```

**Loading.** Shown until the first read of a screen or timeline finishes. The clock isn't meaningful here, because nothing has been read yet:

```text
 MOLA  / mission control    17:00:04
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 starter
 Reading local state…











 ↑↓ select   ←→ tabs   q quit   enter timeline
```

**Error.** If a read fails on a single-project screen, the error replaces the rows. Likely secrets are redacted. The dashboard keeps retrying every second and the rows return when a read succeeds:

```text
 MOLA  / mission control    15:55:19
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 err
 SQL logic error: no such table: inbox (1)











 ↑↓ select   ←→ tabs   q quit
```

In Attention the same problem is one `broken` row, so other projects stay visible:

```text
 MOLA  / mission control    15:55:21
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 all projects · tickets read 15:55:09
 › broken      err                 could not read local state









 SQL logic error: no such table: inbox (1)

 ↑↓ select   ←→ tabs   q quit
```

A project that doesn't load is retried at each ticket refresh. Errors from decisions and from `d` go to the message line and leave the rows in place.

## Small terminals

**When the tab bar doesn't fit** (under 79 columns), it becomes the number and name of the open screen. All the keys still work. Columns don't adapt, so the right-hand ones are lost. In Live that includes the step name, elapsed time and run cost (60 by 16):

```text
 MOLA  / mission control    15:54:28
 3 / Live
 starter
 › slow-worker      stale       20261215-221951-fa76e9  #1 …
     └ worker     slow-a         running    34m37s  $0.0000…
   slow-par         running     20261215-225353-2aa555  #1 …
     └ branch 2   slow-c         ok         20s  $0.0000 + ?
     └ branch 1   slow-b         ok         20s  $0.0000 + ?
     └ branch 0   slow-a         ok         20s  $0.0000 + ?
     └ judge      judge          running    14s  $0.0000 + ?



 0 completed steps · reported cost · prompt

 ↑↓ select   ←→ tabs   q quit   enter timeline   o next pro…
```

Questions wrap instead of being cut off (60 by 16):

```text
 MOLA  / mission control    15:52:43
 1 / Attention
 all projects · tickets read 15:52:36
 › interrupted ops                 sync #1  example/repo#40…
   quarantined ops                 digest #5  example/repo#…
   stale       starter        32m  slow-worker  20261215-22…
   failed      starter        36m  bandit-demo  manual:2026…
   failed      starter        36m  bandit-demo  manual:2026…
   winner      counter             counter  score 2  double…
   review      api            now  api-jas  Crash on empty …
   unrouted    api                 api-1yu  Tidy build scri…
   approval    api                 1 ticket to approve

 Worker stopped and effects checked? Run #1 again from the
 start?
 y yes   any other key cancels
```

Run timelines lose durations, costs and scores at this width. Full Runs rows need more than 65 columns too.

**Under 7 rows**, the key hints are cut off first, then the message and detail lines. The selected row stays on screen (100 by 6):

```text
 MOLA  / mission control    15:53:13
 1 Attention  2 Work  3 Live  4 Flows  5 Runs  6 Inbox  7 Experiments  8 Pools
 ops
 › #1     sync             review    example/repo#40@9f8e7d6
 Stop worker and check effects first: mola inbox ack|retry 1 · r-sync-0001
```

## Key reference

| Key | Where | Action |
|---|---|---|
| `1`–`8` | Lists and timeline | Open that screen |
| `→` or `Tab` | Lists and timeline | Next screen, wrapping around |
| `←` or `Shift-Tab` | Lists and timeline | Previous screen, wrapping around |
| `↓` or `j`, `↑` or `k` | Lists | Move the selection |
| `↓` or `j`, `↑` or `k` | Ticket, patch | Scroll one line |
| `Enter` | Attention, Work | Read the ticket, or open the run or screen |
| `Enter` | Live, Runs | Open the run timeline |
| `t` | Rows with a run | Open the run timeline |
| `d` | Experiments, winners in Attention | Open the candidate's patch |
| `o` | Screens 3–8 | Show the next project |
| `g` | Attention, Work | Read tickets now |
| `Esc` | Ticket, patch, timeline | Go back to the list |
| `Esc` | Any list | Clear the message line, unless a decision is being carried out |
| `Space` | Lists | Mark the row, or a project's tickets, and move down |
| `*` | Lists | Mark every row that offers a decision, or clear every mark |
| `Esc` | Lists with marks | Clear the marks |
| `a` | Attention, Work | Approve a ticket, or acknowledge a delivery |
| `c` | Attention, Work | Complete a ticket |
| `f` | Attention, Work | Close the tickets a run filed |
| `h` | Attention, Work | Hold a ticket |
| `m` | Attention | Mark a stale manual run failed |
| `n` | Work, Flows | Start a worker for the flow now, or have the council judge tickets |
| `p` | Attention, Experiments | Promote a winner |
| `r` | Attention, Work | Release a ticket, or retry a delivery |
| `x` | Attention | Dismiss a failed run or winner |
| `x` | Attention, Work | Close a ticket without doing it |
| `y` | Question | Go ahead |
| `↓`, `↑` | Question with a list | Scroll the list |
| Any other key | Question | Cancel |
| `Enter`, `Esc` | Question with text | Go ahead, cancel |
| `Ctrl-C` | Everywhere | Quit, including from a question. Press it twice while a decision is being carried out |
| `q` | Everywhere, except while typing text | The same |
