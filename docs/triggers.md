---
title: Triggers and serve
parent: Guides
nav_order: 14
---

# Triggers and serve

<!-- {% raw %} -->

A trigger starts a flow without you: on a schedule, for a pull request, for each new item that a script finds, or for an approved ticket. `mola serve` watches the triggers of a project, and `mola poll` checks one once.

<!-- file: flows/watch.yaml -->

```yaml
# flows/watch.yaml
description: One run for each new file in inbox/
trigger:
  type: script
  every: 10s
  command: |
    for f in inbox/*.txt; do
      [ -e "$f" ] || continue
      printf '{"id":"%s","path":"%s"}\n' "$f" "$f"
    done
steps:
  read:
    shell: wc -c < {{ quote .Event.path }}
```

```bash
mkdir -p inbox
echo first > inbox/a.txt
mola poll watch
mola poll watch
```

The first look finds a file and starts a run. For the second one, nothing is new:

```text
20261225-091944-b9a305  watch  succeeded  steps=1  cost=$0.0000
1 run succeeded
no new events
```

- [Kinds of triggers](#kinds-of-triggers): [script](#script), [cron](#cron), [github_pr](#github_pr), [ticket and council](#ticket-and-council)
- [One event, one run](#one-event-one-run)
- [Poll or serve](#poll-or-serve), [run it as a service](#run-it-as-a-service), [use another scheduler](#use-another-scheduler)
- [The inbox](#the-inbox): what to do after a crash
- [What isn't guaranteed](#what-isnt-guaranteed)

**A trigger that starts real agents spends money while you aren't looking.** Try the flow with `mola run` first, and set [limits](cost.md). In [examples/starter](https://github.com/mlloyd5/mola/tree/main/examples/starter), `mola serve` would ask GitHub for pull requests and call Claude. [examples/inbox-watch](https://github.com/mlloyd5/mola/tree/main/examples/inbox-watch) is a larger example that runs offline.

## Kinds of triggers

| `type` | Starts a run | Other keys |
|---|---|---|
| `manual`, the default | Only with `mola run` | |
| `script` | For each new item that a command prints | `command` (required), `every` |
| `cron` | At each scheduled time | `schedule` (required) |
| `github_pr` | When a pull request is new or changes | `repos` (required), `state`, `every`, `backfill` |
| `ticket` | For an approved, ready ticket that a route sends here. [Your settings](autonomy.md) can approve some just before | `every` |
| `council` | When Mola needs a verdict on a ticket | |

`every` is the time between two checks under `mola serve`, such as `30s` or `5m`. The default is `settings.poll_interval`, which is 1 minute unless you set it.

`mola run` starts a flow of any kind by hand. You then give the event's fields yourself, as strings: `mola run watch -set path=inbox/a.txt`.

### script

Use this for everything that has no trigger of its own: a chat channel, another issue tracker, a directory, a queue. Mola runs `command` with `sh` in the project directory, and reads JSON from its output: one object on each line, or one array of objects. Each object becomes an event, and its fields are `.Event.<name>` in the flow.

- **`id` decides what is new.** Mola runs an ID once for each flow. Without `id`, Mola uses a hash of the whole object, so the same object runs once.
- **Send a long number as text**, such as `"id": "12345678"`. As a number of seven digits or more, it shows as `1.2345678e+07` in `mola runs` and `.EventID`. Above 9007199254740992, two IDs can become the same, and the second doesn't run. If a trigger already sends numbers, changing them to text makes its old events new.
- To run again when something changes, put the change into the ID, such as `<file>@<checksum>` or `<number>@<updated-at>`.
- `null` is no event. `jq` prints it when it finds nothing.
- If the command exits with an error, or runs longer than 5 minutes, nothing is queued and the next check tries again.
- The first check starts runs for everything the command prints. There is no `backfill` for scripts.
- `command` isn't a template. `{{ }}` in it isn't replaced.

A script that can ask for "everything since" can save where it was. An object with only `_cursor` sets the value that the next call gets in `MOLA_CURSOR`. It is empty at first:

<!-- file: flows/log-lines.yaml -->

```yaml
# flows/log-lines.yaml
description: One run for each new line of events.log
trigger:
  type: script
  command: |
    from=${MOLA_CURSOR:-0}
    total=$(wc -l < events.log)
    awk -v from="$from" 'NR > from {printf "{\"id\":\"line-%d\",\"line\":%d}\n", NR, NR}' events.log
    printf '{"_cursor":"%d"}\n' "$total"
steps:
  say: {shell: 'echo line {{ .Event.line }}'}
```

The cursor is saved together with the events, so none is lost if Mola stops in between. A large number that an older Mola saved can reach the script once more as `1.766666666e+09`; print cursors as text, as above, to rule that out.

### cron

<!-- file: flows/digest.yaml -->

```yaml
# flows/digest.yaml
trigger:
  type: cron
  schedule: "0 17 * * 1-5"    # minute, hour, day, month, weekday: 17:00 from Monday to Friday
steps:
  say: {shell: 'echo digest for {{ quote (default "now" .Event.scheduled_at) }}'}
```

- Times are in the machine's time zone. For another one, start the schedule with `CRON_TZ=UTC` and a space. `@hourly`, `@daily` and `@every 30m` work too.
- The event has `scheduled_at`, the time that was due, and `fired_at`, the time Mola noticed. Mola looks every 15 seconds.
- **The first check only starts counting** and runs nothing. After that, a check runs the flow if a scheduled time has passed since the last one.
- If several times passed while nothing was watching, you get one run, for the latest.
- `backfill: true` is accepted, but makes hardly a difference: the first check then also runs a time that was due within the last second.
- `mola validate` refuses a schedule that isn't valid. So do `mola poll` and `mola serve`.
- To run the flow now, use `mola run digest`. That run has no `scheduled_at`, so give it a `default`, as here.

### github_pr

<!-- file: flows/pr-watch.yaml -->

```yaml
# flows/pr-watch.yaml
trigger:
  type: github_pr
  repos: [example/repo]    # owner/name, one or more
  state: open              # the default; or merged, closed (merged too) or all
  every: 5m
limits: {max_steps: 3}
steps:
  look: {shell: 'printf "%s\n" {{ quote .Event.title }}'}
```

It needs the GitHub CLI `gh`, signed in. An event is one state of a pull request: new commits, comments and reviews all change its `updatedAt`, and so start another run. **That includes a comment that your own flow writes.** Check the author in a first step if the flow comments.

- The first check records where to start and runs nothing. With `backfill: true` it starts a run for every matching pull request that exists, which can be many.
- The event has `repo`, `number`, `title`, `body`, `url`, `state`, `isDraft`, `author.login`, `headRefName`, `headRefOid`, `baseRefName`, `createdAt`, `updatedAt` and `mergedAt`.
- Two changes to one pull request with the same `updatedAt` are one event.

Title, body and branch names were written by others, and anyone can open a pull request in a public repository. In a shell command use `quote`, or read them from the file `$MOLA_EVENT_FILE`. In a prompt, say that they are data. Give the agent that reads them [as few rights as it needs](agent-limits.md).

### ticket and council

A flow with `type: ticket` runs the tickets that your routes send to it. See [Tickets and routing](tickets.md#routes). A flow with `type: council` judges tickets for routes, and `mola triage` or `mola serve` starts it. See [Routing by council](councils.md).

The ID of a ticket's event is the ticket with its revision, such as `t-8k2p@3`. Any edit makes a new revision, and so new work, unless a run has claimed the ticket.

## One event, one run

Mola saves each event before it starts a run, in `.mola/mola.db`. An ID that was seen once isn't started again by later checks, even after a restart.

**A run that failed has used up its event.** It isn't repeated, so a broken flow doesn't run all night. To try again:

- For a ticket, `mola ticket release <id>`.
- For anything else, start it by hand with the same data, with `mola run <flow> -set key=value`, or let the source give the item a new ID.

## Poll or serve

`mola poll <flow>` checks one flow once. It first runs events that are still queued, then looks for new ones, and runs those one after another in your terminal. It prints a line for each run and a count:

```text
3 runs, 2 succeeded, 1 failed
```

**`mola poll` exits with 0 even if runs failed.** It exits with 1 if the check itself failed, for example because the script did, or if the daily cap leaves no room. In a script, read the count or `mola runs`.

`mola serve` does this for all flows with a trigger, until you press Ctrl-C:

```bash
mola serve
```

```text
time=2026-12-25T02:19:44.836-07:00 level=INFO msg=serving flows=2
time=2026-12-25T02:19:44.836-07:00 level=INFO msg=watching flow=watch trigger=script every=10s
time=2026-12-25T02:19:44.836-07:00 level=INFO msg=watching flow=digest trigger=cron every=15s
...
```

- **It serves one project**, and all flows with a trigger in it. You can't choose some of them. For several projects, start one `mola serve` in each.
- **Each flow runs one event at a time.** Different flows run at the same time, in the same checkout, unless their agents work in [worktrees](worktrees.md).
- **It reads `mola.yaml` and `flows/` when it starts.** Restart it after a change.
- With a [daily cap](settings.md#the-daily-cap), flows that call agents start nothing more once it is used up. Events stay where they are until midnight.
- A check that fails is logged and tried again. The dashboard shows the flow as `broken` meanwhile.
- When you stop it, the runs it is working on end as `failed` and wait [in the inbox](#the-inbox) for you. So stop it when `mola status` shows nothing.

`mola poll` is safe to use while `mola serve` is running: an event is given to only one of them.

## Run it as a service

`mola serve` is an ordinary program that stays in the foreground and writes its log to stderr. Any service manager can run it, such as launchd or systemd. Mola doesn't come with a service file. Take care of these:

- Start it in the project directory, or as `mola -C /path/to/project serve`.
- Run it as the user who is signed in to the agent CLIs, with that user's `HOME`.
- A service often has a short `PATH`. It has to contain `mola`, the agent CLIs, and what your scripts and checks use.
- Give it the environment variables that your agents need, but not in a file that is in Git.
- Keep the log somewhere. Have the service restart it if it exits, and once after you change the configuration.
- A laptop that sleeps doesn't check anything. Missed `cron` times become one run afterwards.

`mola doctor`, run with the service's environment, shows whether the agent CLIs are found and signed in.

## Use another scheduler

You don't need `mola serve` for something that runs once a day. Any scheduler can start `mola`, for example a line in your crontab:

```text
0 17 * * 1-5  cd /path/to/project && mola run digest >> .mola/digest.log 2>&1
*/10 * * * *  cd /path/to/project && mola poll watch >> .mola/watch.log 2>&1
```

`mola run` starts the flow whether or not something is new, and exits with 1 if the run didn't succeed. `mola poll` runs only what is new. Cron starts commands with a short `PATH`, as a service does. If a check takes longer than the time to the next one, the second `mola poll` leaves the flow's running event alone.

## The inbox

A run that is cut off, by a crash, a restart or Ctrl-C, may already have changed something: pushed a commit, or sent a message. Mola doesn't repeat it by itself. It keeps the event in the inbox until you decide.

```bash
mola inbox
```

```text
[{"id":1,"flow":"watch","event_id":"inbox/a.txt","state":"review","attempts":1,"run_id":"20261225-092102-9accf0"}]
```

| State | Meaning | What to do |
|---|---|---|
| `queued` | Waits for `mola poll` or `mola serve` | Nothing |
| `claimed` | Taken, and the run is about to start. If its worker disappears, it is queued again, up to three tries in all | Nothing |
| `running` | A run is at work, or its worker has just disappeared | Nothing, or see below |
| `review` | The run was cut off, or three tries to start it failed | Check, then `ack` or `retry` |
| `quarantined` | Mola can't use the event | `ack` |

An event whose run ended, also as `failed`, isn't listed.

For `review`, first make sure that the old worker isn't running any more, and see what the run already did with `mola show <run-id>` and `mola calls <run-id>`, with the `run_id` from the list. Then choose one:

| Command | What it does |
|---|---|
| `mola inbox ack <delivery-id>` | Ends the delivery. It isn't repeated |
| `mola inbox retry <delivery-id>` | Queues it again: a new run, from the first step. If `mola serve` isn't running, start it with `mola poll <flow>` |

`<delivery-id>` is the `id` in the list. For a ticket, end the lost run with `ack`, and then use `mola ticket release <id>` to let it run again, or `mola ticket close <id>`.

**After a hard crash** the event stays `running`. A worker reports every 10 seconds, and [`mola status`](dashboard.md#mola-status) shows its run as `stale` after 30. The event moves to `review` when a worker next looks for work in that flow and has heard nothing for 60 seconds. So run `mola poll <flow>`, or let `mola serve` do it. Programs that the crashed worker had started, such as an agent, may still be running: look for them and stop them first.

**A run you started with `mola run`** isn't in the inbox. If its worker is gone for a minute, mark it as failed, with the full run ID:

```bash
mola reconcile <run-id>
```

`ack`, `retry` and `reconcile` don't stop programs, remove files or undo anything.

**Quarantined.** Mola replaces likely [secrets](security.md) before it saves an event. If a whole event is one, for example because it is the same as a JSON credential in your environment, nothing usable is left, and the event is quarantined. So is a damaged event from an older version. It can't be retried. Acknowledge it, correct the source, and have it send the item with a new ID. The events after it aren't held up.

On the dashboard, all of this is on [Attention](dashboard.md).

## What isn't guaranteed

- **A run isn't exactly once.** An event starts one run by itself, but you can `retry` a run that had already done half its work. If a flow writes to another service, make that write safe to repeat, for example with a key that comes from the event's ID.
- A script that forgets an item before Mola has seen it loses it. Print items until you are sure, and rely on the ID. Printing an item too often does no harm.
- Changes between two checks are seen together. A pull request that changed five times since the last check starts one run.
- Mola doesn't limit how many events arrive. The limits in a flow are for one run, or for one piece of work. For a day, set [`project_usd_per_day`](settings.md#the-daily-cap), and a hard limit with the vendor.

<!-- {% endraw %} -->
