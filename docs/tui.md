# Terminal dashboard (`mola ui`)

This page shows every screen of `mola ui` as it works today. Start it with `mola -C PROJECT ui`. It takes no other arguments and reads the project's local database about once a second.

**What it can change:** only one thing, the accepted baseline of an experiment, through [promote](#promote-confirmation). Every other screen is read-only. Closing the dashboard doesn't stop runs started elsewhere.

- [Common layout](#common-layout)
- Tabs: [Live](#1-live), [Flows](#2-flows), [Runs](#3-runs), [Inbox](#4-inbox), [Experiments](#5-experiments), [Pools](#6-pools)
- Opened from a tab: [run timeline](#run-timeline), [verified patch](#verified-patch), [promote confirmation](#promote-confirmation)
- [Empty, loading and error states](#empty-loading-and-error-states)
- [Small terminals](#small-terminals)
- [Key reference](#key-reference)

## How these mockups were made

The mockups are screen text captured from the real program in a pseudo-terminal, 100 columns by 16 rows unless stated. The data comes from disposable copies of [examples/starter](../examples/starter) and [examples/experiment](../examples/experiment), with no model calls. Exceptions:

- **Live** and the active timeline use two small flows added to the copy, `slow-par` and `slow-worker`, whose shell agents sleep so there is something to see.
- **Inbox** rows were created with Mola's own storage functions, because reaching `review` and `quarantined` otherwise needs a crashed worker and an unusable payload. The screen itself is a normal capture.
- **The database error** was forced by renaming a table while the dashboard was open.
- **The loading screen** was rendered directly from the dashboard code, because it normally disappears too quickly to capture.

Plain text can't show color. In the terminal the open tab and the selected row have a blue background, the ` MOLA ` title and the message line are green, and the clock, other tabs, detail line and key hints are gray.

## Common layout

| Part | Position | Contents |
|---|---|---|
| Title | Line 1 | Time of the last refresh, in local time |
| Tabs | Line 2 | The six tabs. Highlighting marks the open one. |
| Run ID | Line 3 | Blank, except in a run timeline |
| Rows | Middle | The list. `›` marks the selected row. A long list scrolls to keep the selection in view, with no scroll indicator. |
| Detail | Third from last | More about the selected row |
| Message | Second from last | The promote prompt, its result, or an error from `d` or `p`. Normally blank. |
| Key hints | Last line | Keys for the current screen. `j`/`k` and `1`–`6` also work but aren't listed. |

The selection follows its row when a refresh reorders the list. Anything too wide is cut with `…`; there is no sideways scrolling. Control characters in names and text are shown as `?`.

## 1 Live

Runs that haven't finished, oldest first, with the agent calls in their current step.

```text
 MOLA  / mission control    15:15:31
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 › slow-par         running     20261215-221502-fd0ac7  #1 attempts ×1   29s   $0.0000
     └ branch 1   slow-b         ok         20s  $0.0000 + ?
     └ branch 0   slow-a         ok         20s  $0.0000 + ?
     └ branch 2   slow-c         ok         20s  $0.0000 + ?
     └ judge      judge          running    9s  $0.0000 + ?





 0 completed steps · reported cost · parallel

 ↑↓ select   ←→ tabs   q quit   enter timeline
```

**Run row:** flow, state, run ID, `#` step number and step name, `×` visit number (above 1 in a loop), time since the **run** started, and cost of completed steps.

| State | Meaning |
|---|---|
| `running` | The step is in progress and the worker sent a heartbeat in the last 30 seconds |
| `finishing` | The displayed step has been recorded and the run is moving on |
| `stale` | No heartbeat for more than 30 seconds. The worker may be dead, suspended or blocked. |
| `unverified` | No step has reported yet. The step shows as `#0  ×0`. |

**Call rows (`└`):** role, agent, outcome, call duration and cost. The role is `worker` for a single agent, `branch N` for a parallel branch, or `judge`. Branches are listed by start time, not number. Outcomes are `running`, `ok`, `error`, `timeout`, `cancelled` and `interrupted`. `+ ?` means the cost isn't known, either because the call is still running or because its harness doesn't report one. Steps that don't call an agent, such as shell steps, have no call rows.

**Detail line:** completed steps and the step kind for a run row; harness and model for a call row.

**Keys:** `Enter` on either kind of row opens the [timeline](#run-timeline). **Changes:** nothing. You can't stop or retry a run here.

## 2 Flows

Every flow in the project, in name order, with its steps and where each one leads.

```text
 MOLA  / mission control    15:15:52
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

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

 ↑↓ select   ←→ tabs   q quit
```

While a run is in progress, `●` replaces `├` on its current step:

```text
 MOLA  / mission control    15:19:28
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

     ├ summarize         prompt    → save
     ├ save              shell     → done
   pr-review   ·   github_pr   → review
     ├ review            prompt    → report
     ├ report            shell     → done
   slow-par   ·   manual   → attempts
     ├ attempts          parallel  → done
 › slow-worker   ·   manual   → work
     ● work              prompt    → done

 Slow single-agent demo (custom shell harness)

 ↑↓ select   ←→ tabs   q quit
```

**Flow row:** name, trigger type (`manual`, `cron`, `github_pr` and so on) and first step. **Step row:** step ID, kind and possible next steps. A plain name is the normal next step. `then` and `else` are the two results of a gate or goal; `regress` and `plateau` are the extra exits of a score step. `done` and `fail` end the run.

**Detail line:** the description for a flow row; the flow name and agent for a step row. The agent is blank for steps without one and for parallel steps.

**Keys:** selection only. `Enter` does nothing here. **Changes:** nothing. You can't start a run from this screen. The flow files are read once at startup, so restart the dashboard to see edits.

## 3 Runs

The 40 most recently started runs, newest first. This capture is scrolled down.

```text
 MOLA  / mission control    15:17:52
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

   bandit-demo      succeeded   20261215-221635-2e2224   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-d5b0de   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-458aea   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-d2cb34   2 steps   $0.0000
 › bandit-demo      failed      20261215-221635-c8652f   2 steps   $0.0000
   bandit-demo      succeeded   20261215-221635-7fdad8   2 steps   $0.0000
   bandit-demo      failed      20261215-221635-c7fce1   2 steps   $0.0000
   best-of-n        succeeded   20261215-221634-030472   2 steps   $0.0000
   climb-demo       succeeded   20261215-221634-b2c69e   8 steps   $0.0000

 mola show 20261215-221635-c8652f  ·  mola calls 20261215-221635-c8652f

 ↑↓ select   ←→ tabs   q quit   enter timeline
```

**Columns:** flow, status, run ID, recorded steps and cost. The status is `running`, `succeeded`, `failed`, `limit` (stopped by a step, cost or time limit) or `plateau` (the score stopped improving).

**Detail line:** the two commands that show more about the run. The dashboard doesn't show outputs or error messages; `mola show` does.

**Keys:** `Enter` opens the [timeline](#run-timeline). **Changes:** nothing.

## 4 Inbox

Deliveries from triggers that aren't finished, in arrival order. Completed deliveries disappear.

```text
 MOLA  / mission control    15:16:29
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 › #1     sync             review    example/repo#40@9f8e7d6
   #2     nightly-report   claimed   example/repo#41@0c1d2e3
   #3     triage           running   example/repo#42@a1b2c3d
   #4     triage           queued    example/repo#43@b2c3d4e
   #5     digest           quarantined example/repo#44@c3d4e5f





 Stop worker and check effects first: mola inbox ack|retry 1 · r-sync-0001

 ↑↓ select   ←→ tabs   q quit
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

**Keys:** selection only. **Changes:** nothing. Run the command from the detail line in another terminal. `N` is the delivery number from the first column.

## 5 Experiments

Each named experiment with up to 20 of its most recent candidates, newest first. Here one competition has finished and nothing has been promoted:

```text
 MOLA  / mission control    15:15:08
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

   counter   g0    best unmeasured
 ›   └ winner     double-step    2   20261215-221447-3f8a14:1:1
     └ candidate  increment      1   20261215-221447-3f8a14:1:0







 mola/20261215-221447-3f8a14/attempt-1 · 49b3c1213fc9e5da06c07a541d1b3924276285c817340c158216f9ddff…

 ↑↓ select   ←→ tabs   q quit   d patch   p promote
```

After two promotions and a third competition, most candidate states are visible (100 by 20):

```text
 MOLA  / mission control    15:16:10
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 › counter   g2    best 4   20261215-221548-bc21d2:1:1
     └ winner     double-step    6   20261215-221607-5e8fb4:1:1
     └ candidate  increment      5   20261215-221607-5e8fb4:1:0
     └ accepted   double-step    4   20261215-221548-bc21d2:1:1
     └ stale      increment      3   20261215-221548-bc21d2:1:0
     └ prior      double-step    2   20261215-221534-440824:1:1
     └ stale      increment      1   20261215-221534-440824:1:0







 improve/attempt · 73ed4cd41238dadb0e346652278a6a08008fee45

 ↑↓ select   ←→ tabs   q quit
```

**Experiment row:** name, generation (`g0`, then up by one for each accepted change), `best` score and accepted attempt. `best` is the score of the **accepted** baseline, not the highest candidate. It reads `unmeasured` until a baseline has a score.

**Candidate row:** state, agent, score and attempt ID (`RUN_ID:step:branch`). A missing score is `—`. `6 → 6` means a score of 6 that was measured again as 6 during promotion; this appears only in flows with `measure_seed: true`.

| State | Meaning |
|---|---|
| `winner` | Won its competition against the current baseline. Ready to promote. |
| `candidate` | Competed against the current baseline but wasn't selected |
| `accepted` | The current baseline |
| `prior` | Was the baseline earlier |
| `stale` | Competed against an older baseline |
| `failed` | Its agent, checkpoint or scoring failed |

**Detail line:** flow, step and base commit for an experiment row; Git branch and patch digest for a candidate.

**Keys:** `d` opens the [patch](#verified-patch) of a candidate that has one. `p` starts a [promotion](#promote-confirmation) of an unpromoted winner. Each appears in the key hints when the selected row supports it. A `stale` row that won its own round still offers `p`, but promoting it fails with `stale promotion: experiment baseline changed`.

**Changes:** the accepted baseline, through `p`. Rollback is only available on the command line.

## 6 Pools

One row for each member of each agent pool, with the results the pool uses to choose between them.

```text
 MOLA  / mission control    15:18:11
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 › assistant      pi             0 pulls   mean 0.000   pending 0   $0.0000
   assistant      opencode       0 pulls   mean 0.000   pending 0   $0.0000
   dry-pool       dry            2 pulls   mean 0.000   pending 0   $0.0000
   dry-pool       dry2           10 pulls   mean 1.000   pending 0   $0.0000
   quick          quick-opus     0 pulls   mean 0.000   pending 0   $0.0000
   quick          quick-sonnet   0 pulls   mean 0.000   pending 0   $0.0000
   quick          quick-haiku    0 pulls   mean 0.000   pending 0   $0.0000



 round_robin · reward: run · reported costs only

 ↑↓ select   ←→ tabs   q quit
```

**Columns:** pool, member, `pulls` (settled uses), `mean` reward, `pending` (uses in runs that haven't finished) and reported cost. A mean of `0.000` with 0 pulls means no data, not a bad result.

**Detail line:** the selection strategy and what counts as a reward. Harnesses that don't report a price add nothing to the cost.

**Keys:** selection only. **Changes:** nothing.

## Run timeline

Press `Enter` on a row in Live or Runs. This is a finished competition:

```text
 MOLA  / mission control    15:18:00
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools
 20261215-221634-030472
 › 15:16:34  #1 attempts · parallel   ok               159ms  $0.0000  score 57
   15:16:34    └ b2 dry               ok                  0s  $0.0000  score 57  ★
   15:16:34    └ b0 dry               ok                  0s  $0.0000  score 31
   15:16:35    └ b1 dry2              ok                  0s  $0.0000  score 32
   15:16:35  #2 report · shell        ok                 4ms  $0.0000





 20261215-221634-030472

 ↑↓ select   ←→ tabs   q quit   esc back
```

This one is still running, so its times keep increasing:

```text
 MOLA  / mission control    15:16:10
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools
 20261215-221602-d2b000
 › 15:16:02  #1 work · prompt         active          7.854s  $0.0000 + ?
   15:16:02    └ slow-a               running         7.854s  $0.0000 + ?








 20261215-221602-d2b000

 ↑↓ select   ←→ tabs   q quit   esc back
```

Line 3 shows the run ID. **Step rows** start with `#` and show the step name and kind. **Call rows** (`└`) show the agent, with `bN` for a branch or `judge`.

**Columns:** start time, step or call, status, duration, cost, then `score` if there is one and `★` for the winning branch. `+ ?` means the cost isn't fully known. A step's status is `active`, `ok` or `error`; calls use the same outcomes as [Live](#1-live). `ok` on a gate means it ran, not that it passed, so a run that ends through `else: fail` has no failed row. Check its status in Runs.

**Detail line:** the run ID, plus the model for a call that set one.

**Keys:** `↑`/`↓` move through the rows. `Esc` returns to the tab with the run still selected. Switching tabs also closes the timeline. **Changes:** nothing.

## Verified patch

Press `d` on a candidate in Experiments. Mola checks the saved patch against its recorded SHA-256 digest before showing it.

```text
 MOLA  / mission control    15:15:15
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 diff --git a/value.txt b/value.txt
 index 573541ac9702dd3969c9bc859d2b91ec1f7e6e56..0cfbf08886fca9a91cb753ec8734c84fcbe52c9f 100644
 --- a/value.txt
 +++ b/value.txt
 @@ -1 +1 @@
 -0
 +2





 ↑↓ scroll   esc close verified patch   q quit
```

"Verified" means only that the file matches its digest. It doesn't mean the patch passed any tests. The text is uncolored, long lines are cut off, and tab characters appear as `?`.

If the digest doesn't match, the patch stays closed and the message line says `checkpoint SHA-256 mismatch:` followed by the file's path.

**Keys:** `↑`/`↓` scroll one line at a time. `Esc` or `d` closes the patch. Tab keys do nothing until then. **Changes:** nothing.

## Promote confirmation

Press `p` on a winner in Experiments. The prompt appears in the message line, above the key hints:

```text
 MOLA  / mission control    15:15:23
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

   counter   g0    best unmeasured
 ›   └ winner     double-step    2   20261215-221447-3f8a14:1:1
     └ candidate  increment      1   20261215-221447-3f8a14:1:0







 mola/20261215-221447-3f8a14/attempt-1 · 49b3c1213fc9e5da06c07a541d1b3924276285c817340c158216f9ddff…
 Verify and promote 20261215-221447-3f8a14:1:1? y / any other key cancels
 ↑↓ select   ←→ tabs   q quit   d patch   p promote
```

Press `y` to continue. Any other key cancels, except `q` and `Ctrl-C`, which quit the dashboard. The patch isn't shown here, so press `d` first if you want to read it.

After `y`, the message line reads `Verifying ATTEMPT_ID`. Mola applies the patch in a fresh clone and runs the flow's `verify` command, which is trusted project code. `d` and `p` do nothing while this runs, although their hints stay visible. You can still switch tabs. When it succeeds:

```text
 MOLA  / mission control    15:15:44
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

   counter   g1    best 2   20261215-221534-440824:1:1
 ›   └ accepted   double-step    2   20261215-221534-440824:1:1
     └ stale      increment      1   20261215-221534-440824:1:0







 mola/20261215-221534-440824/attempt-1 · 49b3c1213fc9e5da06c07a541d1b3924276285c817340c158216f9ddff…
 Accepted 20261215-221534-440824:1:1
 ↑↓ select   ←→ tabs   q quit   d patch
```

The generation goes up, the winner becomes `accepted` and the other candidates from that round become `stale`.

If it fails, the baseline doesn't change and the message line shows the reason, such as `verify exited 1:` followed by any output from the command. The message stays until you press `Esc` or another one replaces it, even if you change tabs.

**Changes:** the accepted baseline in Mola's local database. It doesn't merge, commit or push anything.

## Empty, loading and error states

**Empty.** Every tab shows the same text when it has no rows:

```text
 MOLA  / mission control    15:14:56
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 No entries.











 ↑↓ select   ←→ tabs   q quit   enter timeline
```

**Loading.** Shown until the first read of a tab or timeline finishes. The clock isn't meaningful here, because nothing has been read yet:

```text
 MOLA  / mission control    17:00:04
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 Reading local state…











 ↑↓ select   ←→ tabs   q quit
```

**Error.** If a read fails, the error replaces the rows. Likely secrets are redacted. The dashboard keeps retrying every second and the rows return when a read succeeds:

```text
 MOLA  / mission control    15:17:19
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 SQL logic error: no such table: inbox (1)











 ↑↓ select   ←→ tabs   q quit
```

Errors from `d` and `p` go to the message line instead and leave the rows in place.

## Small terminals

**Under 65 columns**, the tab bar becomes the number and name of the open tab. All the keys still work. Nothing else adapts, so the right-hand columns are lost. In Live that includes the step name, elapsed time and run cost (60 by 16):

```text
 MOLA  / mission control    15:18:45
 1 / Live

 › slow-par         running     20261215-221837-24b306  #1 …
     └ branch 1   slow-b         running    8s  $0.0000 + ?
     └ branch 0   slow-a         running    8s  $0.0000 + ?
     └ branch 2   slow-c         running    8s  $0.0000 + ?






 0 completed steps · reported cost · parallel

 ↑↓ select   ←→ tabs   q quit   enter timeline
```

The promote prompt also loses its end (60 by 16):

```text
 MOLA  / mission control    15:17:09
 5 / Experiments

   counter   g0    best unmeasured
 ›   └ winner     double-step    2   20261215-221447-3f8a14…
     └ candidate  increment      1   20261215-221447-3f8a14…







 mola/20261215-221447-3f8a14/attempt-1 · 49b3c1213fc9e5da06…
 Verify and promote 20261215-221447-3f8a14:1:1? y / any oth…
 ↑↓ select   ←→ tabs   q quit   d patch   p promote
```

Run timelines lose durations, costs and scores at this width. Full Runs rows need more than 65 columns too.

**Under 7 rows**, the key hints are cut off first (100 by 6):

```text
 MOLA  / mission control    15:18:47
 1 Live  2 Flows  3 Runs  4 Inbox  5 Experiments  6 Pools

 › #1     sync             review    example/repo#40@9f8e7d6
 Stop worker and check effects first: mola inbox ack|retry 1 · r-sync-0001
```

## Key reference

| Key | Where | Action |
|---|---|---|
| `1`–`6` | Tabs and timeline | Open that tab |
| `→` or `Tab` | Tabs and timeline | Next tab, wrapping around |
| `←` or `Shift-Tab` | Tabs and timeline | Previous tab, wrapping around |
| `↓` or `j`, `↑` or `k` | Lists | Move the selection |
| `↓` or `j`, `↑` or `k` | Patch | Scroll one line |
| `Enter` | Live, Runs | Open the run timeline |
| `Esc` | Timeline | Go back to the tab |
| `Esc` | Any list | Clear the message line, unless a promotion is running |
| `d` | Experiments | Open the candidate's patch |
| `Esc` or `d` | Patch | Close the patch |
| `p` | Experiments | Ask to promote the selected winner |
| `y` | Promote prompt | Verify and promote |
| Any other key | Promote prompt | Cancel |
| `q` or `Ctrl-C` | Everywhere | Quit, including from the promote prompt |
