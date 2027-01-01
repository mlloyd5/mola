---
title: Troubleshooting
nav_order: 9
---

# Troubleshooting

Find the message or the state you see, then why it is there and what to do. The search box finds messages too.

These commands change nothing in your project and call no model:

| Command | What it tells you |
|---|---|
| `mola validate` | Is the configuration right |
| `mola show <run-id>` | What each step of a run did, and its error |
| `mola route <ticket>` | Why a ticket does or doesn't run |
| `mola status` | Which runs aren't finished |
| `mola inbox` | Which deliveries wait, or wait for you |
| `mola doctor` | Are the agents' CLIs installed and signed in |

- [Starting Mola and reading the configuration](#starting-mola-and-reading-the-configuration)
- [A run failed](#a-run-failed)
- [An agent changed something it shouldn't](#an-agent-changed-something-it-shouldnt)
- [Hooks](#hooks)
- [Status limit](#status-limit) and `plateau`
- [Tickets and plans](#tickets-and-plans)
- [Triggers and deliveries](#triggers-and-deliveries)
- [Runs that lost their worker](#runs-that-lost-their-worker)
- [Worktrees](#worktrees)
- [Databases](#databases)
- [Beads and older projects](#beads-and-older-projects)
- [Exit codes](#exit-codes)

## Starting Mola and reading the configuration

### `has no mola.yaml`

```text
mola: "/path/to/directory" has no mola.yaml; run this in the project directory or pass -C <project dir>
```

You are in the wrong directory. Only `ticket`, `plan`, `advance`, `memory`, `board`, `findings` and `finding` say so. **The other commands take such a directory as an empty project**, without an error, since a project can also have only `flows/`:

| What you see | Command |
|---|---|
| `ok: 0 agents, 0 flows` | `mola validate` |
| `unknown flow "hello"` | `mola run hello` |
| `no open tickets` | `mola route` |
| `no flows with triggers; nothing to do` | `mola serve` |
| A list with only its header | `mola flows`, `mola runs` |

`mola ui` is different: it opens a project from the list of [`mola projects`](cli.md#mola-projects), if there is one.

Go to the project, or use `mola -C <directory> <command>`.

### `flag provided but not defined: -C`

`-C` goes before the command: `mola -C <directory> run <flow>`.

### `the directory ... doesn't exist; check -C`

The directory after `-C`, in `MOLA_DIR` or in the list of [`mola projects`](cli.md#mola-projects) doesn't exist. Check the path. If you moved the project, remove the old entry with `mola projects remove NAME` and add the new one.

### `unexpected argument`

The command doesn't take what the message quotes. Look for a missing `-` before a flag, or missing quotes around a text with spaces. `-h` right after the command shows what it takes.

### `field ... not found in type`

```text
mola: mola.yaml: yaml: unmarshal errors:
  line 2: field harnes not found in type config.Agent
```

A key is misspelled or in the wrong place. Mola refuses keys it doesn't know. As long as the configuration has an error, nearly every command stops with it, also `mola show`. See [mola.yaml](configuration.md) and [Flow files](flow-reference.md).

### `which this project doesn't allow`

```text
mola: agent helper: harness codex sends code and prompts to openai, which this project doesn't allow. To allow that, add this line to mola.yaml:

vendors: [anthropic, openai]
```

Of the vendors that Mola knows, only Anthropic may receive code and prompts until you say otherwise. If you agree that this company gets them, add the line. See [Vendors](vendors.md#vendors).

### `can't enforce`

```text
mola: agent coder: harness worker can't enforce access: edit: Mola has no way to pass it to this CLI
```

The agent has a limit that its CLI doesn't know, and Mola refuses to start rather than ignore it. Remove the limit or use another harness. For a command of your own, only `protect`, `memory` and `timeout` work. [Agent limits](agent-limits.md) has what each harness takes.

### `must be finite and not negative`

```text
mola: flow build: limits.max_steps must be finite and not negative
```

A limit is below 0. Leave the key out if you don't want to set it. The same goes for a `timeout`, and for `max_visits` and `patience` of a step. There the message ends in `must not be negative`.

### `config changed since mola started`

```text
level=ERROR msg="poll failed" flow=tick err="config changed since mola started; restart it (flows/tick.yaml)"
```

`mola serve`, a worker or the dashboard read the configuration when they started, and a file behind a flow with hooks is different now. Stop the process and start it again. The event stays in the queue and runs then.

**Mola only notices this for flows with hooks.** For all others it goes on with the old configuration and says nothing. So restart `mola serve` and `mola ui` after every change to `mola.yaml` or a flow.

### `could not open TTY`

`mola ui` needs a terminal. In a script, or where there is none, use `mola status`, `mola runs` and `mola route`.

## A run failed

`mola show <run-id>` prints the error, and under each step what it printed. If an agent's call failed, `mola calls <run-id>` has its outcome and details. [Outcomes](calls.md#outcomes) lists what each one means.

| Error | Why | What to do |
|---|---|---|
| `step two: shell exited 3: ...` | A `shell` step's command failed. The text after the code is what it wrote to stderr | Look at the step in `mola show`, which has its stdout. Run the command by hand |
| `gate exited 2 (0=then, 1=else)` | A gate's command must exit with 0 or 1. Anything else ends the run | If the code means no, make the command exit with 1, as for [a broken hook](#is-broken) |
| `score output must end with a number or {"score": n}` | The last line that isn't empty has to be the score | Print the score last, and logs to stderr |
| `output is not JSON: no JSON value found` | The step has `output: json` and the answer has no JSON | Ask for only JSON in the prompt |
| `flow reached fail` | An edge led to `fail`, as the flow says | See which step chose it |
| `bad character U+002D '-'` | A step ID with a dash can't be used as `.Steps.my-step` | Write `index .Steps "my-step"` |
| `workdir: the template ... gave an empty path` | The step's or agent's `workdir` came out empty, so there is nowhere to work. `.WinnerWorkdir` is empty after `select: all` with several branches, or a missed `quorum` | Send that case to another step with `else`, or use a field that is always there |
| `unknown repo "lib"` | `.Repos.lib` isn't under `repos` in `mola.yaml`. `mola validate` finds this too | Add the repository |
| `the directory ... doesn't exist` | The `workdir` of the step or its agent isn't there. A relative one starts at the project | Correct it, or create the directory in an earlier step |
| `claude: exec: "claude": executable file not found in $PATH` | The CLI isn't installed, or not on the `PATH` that Mola was started with | Run `mola doctor` |
| `timed out` | The step took longer than its `timeout`, 30 minutes unless you set one | Look at what the step left behind, then set a longer `timeout` |
| `interrupt signal received` | You pressed `Ctrl-C` | Start the run again |
| `stopped by operator` | Somebody used `mola stop`, or `s` on the dashboard | If it had a ticket, decide about that on the Attention screen |

A run doesn't undo anything when it fails. Look at your checkout before you start it again.

**Mola can't resume a run.** Starting the flow again makes a new run that begins at the first step, with new sessions, and pays for every step again. To keep what a long run has done, let its flow save it on the way, for example with a commit after each part.

### `<no value>` in a prompt

<!-- {% raw %} -->

The prompt reads a field that the event doesn't have. `{{ .Event.task }}` prints `<no value>` then, not an empty text, and the run goes on. Pass the field, for example with `-set task="..."`, or give a default:

```yaml
prompt: 'Do this: {{ default "nothing yet" .Event.task }}'
```

<!-- {% endraw %} -->

`mola calls -prompts <run-id>` shows the prompt that each call was given.

### `missing or non-scalar objective field "issue"`

The flow has `objective_fields: [issue]`, and the event has no `issue`. This happens if you start a ticket flow with `mola run`. Use `mola ticket start <ticket>`.

## An agent changed something it shouldn't

### `changed during the call` and the outcome `violation`

```text
mola: run failed: step fix: changed during the call, by the agent or by something else (nothing was reverted): protected files: tests/run.sh
```

Something changed that the agent's `access` or `protect` doesn't allow. The call and its step fail, whatever the agent answered.

**Nothing was undone.** Look at the change with `git status` and `git diff`, and keep it or restore the files yourself. Do this before the next run, which takes the workspace as it finds it.

Mola can't tell who made the change. If you edited or committed in the same checkout while the agent was working, that counts too. So does another flow. Use a worktree for long calls. [What Mola compares](agent-limits.md#what-mola-compares) has the details.

For parallel steps with `worktree: true`, your settings can allow [one more try](settings.md#another-try-after-a-forbidden-change).

### A protected file changed, and there was no violation

Look at the patterns under `protect`:

- They start at the agent's workdir, not at the top of the repository. `tests/**` covers `tests/run.sh` there, and not `web/tests/run.sh`. Use `**/tests/**` for both.
- A `*` stays inside one directory: `*.sh` covers `run.sh` at the top, and not `tests/run.sh`. Use `**/*.sh` for all. `tests/*` covers only the files right in `tests`. Use `tests/**` for all of them.

A new file that Git ignores doesn't count, and neither does a change after the call has ended. See [What isn't compared](agent-limits.md#what-isnt-compared).

### `needs the Git filter ..., which is turned off`

```text
mola: run failed: step two: the call did not start, because Mola could not record the workspace first: a.bin needs the Git filter up, which is turned off, because the filter's setting changed during the run, or Mola didn't know it when the first agent with limits started. ...
```

A file needs a filter, such as Git LFS, that is new or whose setting has changed since the first agent with limits started. It may be an agent's, so Mola doesn't run it. The same message stops a new worktree or a checkpoint, before Mola writes its files or the patch.

A setting can also change because you switched branches during the run. Then start the run again. Otherwise set the filter up before you start the flow, or in a `before` hook of that agent. If the file is in another repository, list that under `repos` in `mola.yaml`. See [Filters](agent-limits.md#filters).

### `is not in a Git repository, and Mola can't compare it`

An attached directory that the agent may only read isn't in Git, and Mola may not read all of it, or it is too large to compare. The call didn't start. Put the directory in Git, or leave it out of the agent's and the step's `repos`. See [Directories outside Git](agent-limits.md#directories-outside-git).

### `works outside Git`

```text
warning: fix/fix (coder) works outside Git in /path/to/project, so its calls will fail: protect needs a Git repository
```

Mola compares files with the help of Git. Without a repository, an agent with `protect` can't start. One with only `access` starts, but Mola checks just a few control files, such as `mola.yaml` and the flows. Run `git init` and make a commit.

## Hooks

### `refused the result`

```text
mola: run failed: step one: after hook tests refused the result: 2 tests failed
```

The hook exited with 1, so your check found the work not good enough. The text after the colon is what the hook printed. With `retries` the agent gets that text and tries again. This error means that no retries are left, or that there were none.

### `is broken`

```text
mola: run failed: step one: after hook tests is broken: make: *** [test] Error 1
exit 2. If 2 means the check failed, write `make test || exit 1`.
```

A hook says yes with exit code 0 and no with 1. With any other code Mola takes the hook itself to be broken, and ends the run without asking the agent again. `make` and `tsc` exit with 2 when they find a problem, so end the command with `|| exit 1`.

| Also says | Why |
|---|---|
| `exit 127. The shell could not run a command: is it installed and executable?` | The script or program doesn't exist where Mola looked. A path such as `./check.sh` starts from the project directory |
| `exit 126. ...` | The script isn't executable: `chmod +x` |
| `stopped at its 10m0s timeout` | Set a longer `timeout` for the hook |
| `changed during the run, by the agent or by something else: ...` | `mola.yaml`, the flow or a hook's script was edited while the run was going on. Read the change, then start the run again |

### `so a change to it during a run won't be noticed`

```text
warning: check test: can't tell which files in $MOLA_PROJECT/tools/check this runs, so a change to it during a run won't be noticed; see "If the files change" in docs/hooks.md
```

`mola validate` says that this hook seems to run something from the project, and that Mola can't tell which file. The hook works, but an agent could change that file in the middle of a run. Name the script directly, as in `"$MOLA_PROJECT/scripts/check.sh"`, or list the files under `protect`. See [If the files change](hooks.md#if-the-files-change).

### `failed, so the call did not start`

```text
mola: run failed: step one: before hook tests failed, so the call did not start: main has uncommitted changes
```

A `before` hook said no. The agent wasn't called and nothing was spent. If this only happens on a second attempt, the hook probably wants a clean checkout: what the refused attempt changed is still there.

## Status limit

A run ends as `limit` when it reaches a limit. The error says which one:

| Error | Where the limit is |
|---|---|
| `max_steps 3 reached before step note` | `limits.max_steps`, or else `settings.limits`, or 50 |
| `step one hit max_visits 2` | `max_visits` of that step |
| `max_cost_usd 0.01 exceeded (spent 0.0200) after step one` | `limits.max_cost_usd` |
| `max_duration 1s exceeded` | `limits.max_duration` |
| `objective limit: max_objective_runs 3` | `limits.max_objective_runs`: this ticket or event has had all its runs |
| `objective limit: max_objective_runs was 3 in the first run and is 5 now` | You changed the objective's limits. Put the old number back, or see [below](#at-limit) |
| `objective limit: ... unpriced calls 1 (max 1.0000)` | `max_objective_cost_usd` stops as soon as the cost of one call isn't known |
| `daily cap: $18.40 of $20.00 is spent or reserved today` | `project_usd_per_day` in [your settings](settings.md), or in `mola.yaml` if that is lower. `mola settings` shows which |

After the daily cap, a running `mola serve` goes on after midnight. Without it, run the command again then. To go on now, raise the cap, and restart `serve` if it is running. Wait until no agent with `access` is working: a call during which the settings file changes ends as `violation`. If the message says that Mola reserves a lot for one agent, a dear call in the last 30 days is why. For an agent that uses Claude Code, `limits.usd` sets another amount. If the run holds a ticket, `mola ticket release <id>` lets that start again.

**A flow with retries needs more steps than it has.** Each attempt that an `after` hook refuses is a step and a visit. Three steps, of which one has `retries: 1`, need `max_steps: 4`. `mola validate` warns if even the shortest way through the flow has no room for them.

The cost is known only after a call, so a run can spend more than `max_cost_usd`. A command of your own reports no cost, and counts as $0 there. With `max_objective_cost_usd` such a call blocks all further runs for the same work, so use `max_objective_runs` for these agents. See [Cost and telemetry](cost.md).

### Status `plateau`

The score didn't get better for as many visits in a row as the step's `patience` says. If that is fine, name a step under `plateau`, or `done`, and the flow goes on there. See [Flows and steps](flows.md).

## Tickets and plans

`mola route` lists every open ticket with its state and the reason. `mola route <ticket>` shows how each rule judged it.

| ROUTE | Why it doesn't run | What to do |
|---|---|---|
| `unapproved (fix)` | You haven't approved it for this flow, or your settings [no longer approve it](#your-settings-no-longer-approve-it) | `mola ticket start <ticket>`, or add the approval label |
| `waiting (fix)` | It waits for another ticket, is deferred or is assigned | `mola ticket show <ticket>` names what it waits for. Close that first |
| `waiting` | It is an epic, which never runs | Start the tickets in it |
| `unrouted` | No rule matches | Add a route, or change the ticket's type or labels |
| `triaging` | A rule needs the council's verdict | See [below](#triaging) |
| `at limit (fix)` | The flow has run it as often as it may | See [below](#at-limit) |
| `queued (fix)` | It is in the flow's inbox. A flow runs one ticket at a time | Wait, or run `mola poll fix` if no worker is running |
| `done (fix)` | This version of the ticket already ran | Check the run, then close the ticket |
| `→ fix` | Nothing is in the way, but no worker is asking | `mola poll fix`, or `mola serve` |

A ticket that a run has claimed isn't in this list. `mola ticket list` has it as `in_progress`.

### `unapproved` after an edit

```text
demo-cau2  task   2  unapproved (plan)  approved to run fix, but now goes to plan; approve it again  Crash on empty input
```

An approval is for one flow. The edit, or a changed rule or verdict, sends the ticket to another. Look at it, then add the label again or run `mola ticket start`.

**An edit that doesn't change the flow keeps the approval.** The new text can then run without another question. To hold a ticket back, remove the label: `mola ticket label <ticket> approved -remove`. `mola plan apply` is stricter: it takes the approval from every ticket it changes.

### `your settings no longer approve it`

Your [settings](autonomy.md#approve-tickets) had approved the ticket, and don't any more: they or the ticket's type or labels changed, or `mola.yaml` did since `mola serve` started. Add the approval label to approve it yourself.

### `needs a daily cap`

```text
mola: /home/me/.config/mola/settings.yaml: autonomy.approve needs a daily cap: set project_usd_per_day as well, or write autonomy.approve: never
```

Nobody looks at tickets that your settings approve before they cost money. Set [`project_usd_per_day`](settings.md#keys) next to it.

### My settings don't approve a ticket

Look at `mola settings` first. Then go through [the conditions](autonomy.md#approve-tickets). The usual ones: the ticket was changed less than two minutes ago, a run filed it, you took its approval away once, or the flow has no `max_objective_runs`.

### `not accepted`

An [accept step](autonomy.md#the-accept-step) didn't accept the work. `mola show <run-id>` has the reasons. The run is over: accept the work yourself with `mola ticket close`, or let it run again with `mola ticket release`.

### Accepted, and the ticket is still open

The project's checkout doesn't have the commit yet, so merge it. Or `autonomy.close` isn't `accepted`: see `mola settings`. If `mola show <run-id>` says that Mola leaves the ticket to you, it says why.

If you merged a pull request of Mola's, pull. If you merged it with a squash or a rebase, your checkout never gets the accepted commit, so close the ticket yourself.

### Accepted, and nothing was merged

`mola show <run-id>` has the reason in the line `delivery:`. If there is no such line, `autonomy.deliver` was `never`: see `mola settings`. The usual reasons:

| Reason | What to do |
|---|---|
| `main has 2 commits that origin doesn't (...); push them first` | Look at your own commits and push them. Mola pushes only what its run made |
| `the project's checkout is on parser and has 1 commit that main on origin doesn't (...)` | Switch the checkout back to `main`. Mola starts each worktree from the commit that the checkout is on, so pushing `parser` changes nothing |
| `the work has 1 commit that its run didn't make in its own worktree (...)` | The agent merged something else, such as a branch or a stash entry of yours, or it worked in a worktree that it made itself. Look at the work, and merge it yourself. If this names each commit, `core.logAllRefUpdates` is off in your Git config, and then Mola can't tell |
| `the next stage is review. Once you have merged this one, push it too` | Mola delivers a ticket only after its last stage. Merge the work of this one and run `git push`, so that the next stage starts from what `origin` has |
| `the work isn't in a worktree that this run made` | Let the flow build in a [parallel step with `worktree: true`](autonomy.md#deliver-the-work), and name that as `workdir` in `accept` |
| `a commit changes a file that is in Git LFS`, or `the submodule` | Look at the content yourself. Push the submodule first, and then the work |
| `it needs user.name and user.email in your Git config` | Set both with `git config --global`. An address that GitHub gives you is fine |
| `... can still arrive: look at main on origin` | `origin` didn't answer in time. Run `git pull`: if the merge is there, all is well |
| `main is protected on GitHub, or GitHub doesn't say` | Nothing: merge the pull request yourself |
| `in a fresh worktree of the work merged with main ...: check tests failed` | The check needs files that Git ignores, or the work doesn't go with what others have pushed. Merge it into a checkout of yours and look |
| `a commit has the sensitive path ".env"`, or a likely secret | Nothing was published. Take it out of the commits. If it is a real credential that an agent has read, replace it |
| `Mola pushes only to a directory on this computer, or to a GitHub server that gh is signed in to` | Run `gh auth login`, or push yourself. Mola knows no other servers |

The work is in the run's worktree, on the Git branch `mola/<run-id>/<step>-<i>`. Mola doesn't try again, so merge or push it yourself.

### `merged, waiting for your checkout`

Mola merged the work on `origin` and couldn't bring the project's checkout up to date. `mola status` says why, as of the last poll. Switch back to the default branch, or move the file that is in the way. The next poll of `mola serve` tries again, or do it yourself with `git pull --ff-only`. While a run of the project is going on, Mola waits for its end. Don't close the ticket before that: the next one would start without this work.

If it says `main has 1 commit that origin doesn't`, you have committed on `main` meanwhile. Run `git pull` to merge the two, and then `git push`, or Mola can't deliver the next ticket either.

If somebody else changed `mola.yaml` or a flow in what came with it, restart `mola serve`.

### `perhaps merged into main on origin`

Mola was stopped while it pushed, or `origin` didn't answer in time. Run `git pull`. If the merge comes with it, the ticket goes on as usual. If it doesn't, nothing was merged: `mola ticket release <id>` lets the ticket start again. For work without a ticket, Mola stops looking after a day.

If Mola was killed, or the computer went down, its run still counts as running, and the ticket waits for that. `mola plan status` has the command that ends it: `mola inbox ack <delivery-id>`, a minute after the end of Mola.

### `at limit`

```text
at limit (fix): flow fix won't run it again (max_objective_runs 3); that takes a new limits.objective_group in flows/fix.yaml, since changing the number isn't enough
```

Every run for a ticket counts, also one that failed. **A higher number doesn't help**, because the limit is fixed by the ticket's first run. If you change it, the message says so: `max_objective_runs was 3 in the first run and is 5 now`.

First find out why so many runs weren't enough. Then give the flow a new group name, which starts the count again **for every ticket of this flow**:

```yaml
limits:
  objective_group: fix-2
  objective_fields: [issue]
  max_objective_runs: 3
```

Or do the work yourself and close the ticket.

### `triaging`

```text
t-6rcj  task  2  triaging  rule 1 is waiting for the council  A thing
```

A rule needs a verdict that the ticket doesn't have. `mola serve` asks the council by itself. Without it, run `mola triage`, or `mola triage <ticket>` for one. If the ticket stays like this, `mola route <ticket>` says why: often too few of the agents answered. See [Routing by council](councils.md).

If you approved the ticket while it was `triaging`, approve it again afterwards. The first approval wasn't for any flow.

### Exit code 13

```text
mola: the ticket changed in the meantime; nothing was written
```

Somebody, or a run, changed the ticket after you or your script read it. Read it again, then decide again. `mola plan apply` exits with 13 too, if the plan or one of its tickets changed after you saw the list. In a run it looks like this:

```text
step claim: shell exited 13: mola: the ticket changed in the meantime; nothing was written
```

The ticket was edited after the run was started for it. If it is still approved, the next poll starts a run for the new version.

### `can't start`

`mola ticket start` says what is in the way, for example:

| Message | What to do |
|---|---|
| `no route in mola.yaml matches it` | Add a route |
| `run ... finished; check it with mola show ..., then mola ticket close ...` | It ran already. Accept the work, or let it run again with `mola ticket release <ticket>` |
| `the council has to judge it first` | `mola triage <ticket>` |

If a run was interrupted, the message has the command that ends it. See [Runs that lost their worker](#runs-that-lost-their-worker).

### `without a terminal to ask on; pass -yes`

```text
mola: not applying the plan without a terminal to ask on; pass -yes
```

The command wants an answer and can't ask for one, as in a script. Look at the list with `-dry-run`, then pass `-yes`. `mola doctor -live` has no `-yes`: it always needs a terminal, because it costs money.

### `is for the operator, not a run`

`MOLA_RUN_ID` is set, so Mola takes the command to come from a run. Runs can't approve, start, advance or close tickets, accept or clean up what was done, or stop other runs. If you see this in your own terminal, you probably started the shell from inside a run: `unset MOLA_RUN_ID`.

### `no route sends it tickets`

```text
mola: flow o has a ticket trigger but no route sends it tickets
```

Every flow with a ticket trigger needs a route that leads to it. It also needs `objective_fields: [issue]` with `max_objective_runs` or `max_objective_cost_usd`, or you see `ticket flows need limits.objective_fields`.

## Triggers and deliveries

### `no new events`

`mola poll` found nothing to do. Often that is right:

- **The event has run before.** An event ID runs once for each flow, even if the data is different now. A script that wants a new run has to print a new `id`.
- **It ran and failed.** That counts as handled. Fix the cause, then start it by hand with `mola run <flow> -data '...'`, or give the event a new ID.
- **It is the first poll** of a `cron` or `github_pr` trigger. That only records where to begin, unless the trigger has `backfill: true`.
- **The ticket isn't approved, or can't run.** See `mola route`.
- **The event was quarantined.** See [below](#quarantined).

### `trigger script exited 1` or `trigger script output: ...`

The command of a script trigger failed, or printed something that isn't a JSON object on each line, or an array of objects. Run it by hand in the project directory. Logs belong on stderr. With `mola serve`, the other flows go on, and this one is asked again at its next interval.

### `flow a has a manual trigger; use mola run`

`mola poll` is for flows with a trigger. Start this one with `mola run`. For a council's flow, use `mola triage`.

### `quarantined`

```text
[{"id":1,"flow":"t","event_id":"9","state":"quarantined","attempts":0}]
```

Mola couldn't use the event's data. Mostly that is because the whole event looked like a secret, and nothing was left after it was replaced. It never runs, and `retry` is refused. Run `mola inbox ack <delivery-id>` to put it away, and send a corrected event with a new ID. If you start such an event with `mola run`, the message is `refusing event: redaction removed the entire payload`.

### `review` in the inbox

The worker died during this delivery's run. Mola doesn't know how far it came, so it doesn't start it again. Other deliveries go on. See the next section.

## Runs that lost their worker

If a worker is killed, or the computer goes off, its run stays `running`. `mola status` shows it as `stale` when it has given no sign of life for more than 30 seconds. **The worker isn't necessarily dead**: a sleeping computer or a busy disk looks the same. [mola status](dashboard.md#mola-status) explains the other states.

Mola never ends such a run by itself. First make sure that the worker, and whatever it started, is gone: look for `mola`, the agent's CLI and your scripts with `ps`. Then check what the run did: `mola show <run-id>`, and `git status` in the checkout.

A minute after the last sign of life, you can decide. How depends on what started the run. `mola inbox` lists the run if it was a trigger or a ticket:

| The run is in the list | Command | What it does |
|---|---|---|
| Yes | `mola inbox ack <delivery-id>` | Ends it, and doesn't repeat it |
| Yes | `mola inbox retry <delivery-id>` | Ends it, and runs the event again from the start |
| No, you started it with `mola run` | `mola reconcile <full-run-id>` | Marks it as failed |

The delivery's ID is the `id` in the list.

After `retry`, the next `mola poll <flow>`, or a `mola serve` that is running, starts the event again at the first step. If the run had already sent a message or pushed something, that happens twice. After `ack`, a ticket is still held by the run: `mola ticket release <ticket>` lets it start again. On the dashboard, these runs are on the Attention screen with the same choices.

| Message | Why |
|---|---|
| `expected a stale manual run with no heartbeat for over 1m0s` | It is too early, the ID isn't complete, or a trigger started the run. Then use `mola inbox` |
| `delivery 1 is not awaiting review or cannot be retried (quarantine permits ack only)` | The run is still going on, the delivery is only queued, or it is quarantined |

## Worktrees

### `keeping worktree`

```text
level=WARN msg="keeping worktree" path=/path/to/project/.mola/runs/20261225-092245-6a4689/worktrees/try-1 state=dirty
```

A branch that lost has changes that aren't committed, so Mola doesn't delete them. `mola cleanup <run-id>` lists the worktrees of a run, and keeps these too:

```text
[{"path":"/path/to/project/.mola/runs/.../worktrees/try-0","decision":"keep"}, ...]
```

Look at the files. If you don't need them, remove them yourself with `git worktree remove --force <path>`. **This deletes the changes.** The Git branch `mola/<run-id>/<name>` stays, also after a clean-up. See [Worktrees and other repositories](worktrees.md).

### `not a git repository` or `Needed a single revision`

`worktree: true` needs a Git repository with at least one commit. Changes that you haven't committed aren't in a new worktree.

## Databases

### `can't use tickets.db`

```text
mola: can't use tickets.db: this process needs write access to the state directory, which an agent's sandbox may block: attempt to write a readonly database (1544)
```

Even reading a ticket needs write access to `.mola/`. If an agent sees this, its sandbox blocks the directory: allow it there, or put what the agent needs in its prompt. If you see it, check who owns `.mola/` and its files. `can't use mola.db` means the same.

### `the ticket store is busy`

Another process has been writing for several seconds. Try again. If it stays like this, look for a `mola` process that hangs.

### `tickets.db has schema version ...`

A newer Mola has used this project. [Update the `mola`](getting-started.md#update-mola) you are running. Different directories on your `PATH` can have different versions: `which -a mola` lists them.

## Beads and older projects

### `found Beads tickets in ... but none in ...`

```text
mola: found Beads tickets in /path/to/project/.beads but none in /path/to/project/.mola/tickets.db: Mola no longer reads Beads. Run mola ticket import -from-beads to move them, or set tickets: {source: native} in mola.yaml to start without them
```

Mola keeps tickets itself now, and refuses to show you an empty list while your tickets may still be in Beads. Follow [Moving a project from Beads](moving-from-beads.md), or add the setting if you don't want those tickets. The `.beads` directory can also be in a parent directory, up to the top of the Git checkout.

### `tickets.source: beads is no longer supported`

Remove `source: beads` from `mola.yaml`. Then import the tickets, unless they are in `tickets.db` already.

### The history is gone after an upgrade

This happens if the project's path has a `#`, a `?` or a `%` with two hexadecimal digits, such as `%20`. Older versions of Mola wrote `mola.db` to the wrong place: the path was cut at `#` or `?`, and `%20` became a space. For a project in `proj #2`, the old file is next to it and is called `proj `, with a space at the end.

This version uses `.mola/mola.db`. It starts without the old runs and **without the record of which events were handled, so old events can run again**. Before you upgrade:

1. Stop `mola serve` and every other Mola process of the project.
2. Move the old file to `.mola/mola.db`. If there are files with the same name and `-wal` or `-shm` at the end, move them too, as `mola.db-wal` and `mola.db-shm`.
3. [Install the new version](getting-started.md#update-mola) and look at `mola runs`.

If the new version has run already, there is a new `.mola/mola.db`. Moving the old one there replaces it, so keep a copy.

## Exit codes

See [Exit codes](cli.md#exit-codes) on the command line page. **`mola poll` exits with 0 even if a run failed**, so read the lines it prints.

## Report a problem

If a message isn't here, search the [issues](https://github.com/mlloyd5/mola/issues) or open one. Add the output of `mola version` and `mola show <run-id>`, and read it first: it can have your code, prompts and paths in it.
