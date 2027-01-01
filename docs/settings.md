---
title: Your settings
parent: Reference
nav_order: 8
---

# Your settings

`settings.yaml` is your own file, outside every project. It says what Mola may spend in a day, and what it may [decide without asking you](autonomy.md), for all your projects or for some of them. Without this file there is no daily cap, and Mola approves and closes nothing by itself.

**Sections:** [the file](#the-file) · [keys](#keys) · [which value counts](#which-value-counts) · [the daily cap](#the-daily-cap) · [mistakes in the file](#mistakes-in-the-file) · [what it isn't](#what-it-isnt)

## The file

It is `~/.config/mola/settings.yaml`, next to the list of [`mola projects`](cli.md#mola-projects). `$XDG_CONFIG_HOME` and `$MOLA_PROJECTS` move both. `$MOLA_SETTINGS` names another file. Write its whole path: `~` works there only if your shell replaces it. If the file that you named isn't there, or `settings.yaml` is a link that leads nowhere, that is a [mistake](#mistakes-in-the-file), not "no settings": you would believe in a cap that isn't there. Without a home directory, as a service can be, Mola can't find the file. Commands that start work then warn that there is no cap from it and go on, so set `HOME` or `MOLA_SETTINGS` for the service.

```yaml
# ~/.config/mola/settings.yaml
project_usd_per_day: 20        # for each project
autonomy:
  approve: {type: [bug, chore], labels: [auto-ok]}
projects:
  ~/repositories/shop:         # this directory and everything below it
    project_usd_per_day: 5
```

`mola settings` shows what holds for a project, and which file says so:

```bash
mola settings
```

```text
KEY                  VALUE                             FROM
project_usd_per_day  $5.00                             settings.yaml, ~/repositories/shop
autonomy.approve     type bug or chore, label auto-ok  settings.yaml
autonomy.close       never                             default

Today: $1.25 spent, $1.00 reserved for calls that run, or whose cost is unknown or estimated, $2.75 left
2 listed projects may spend up to $25.00 a day together
Your settings approve 1 ticket now, and mola serve starts them: shop-ui9r
```

## Keys

| Key | Default | Meaning |
|---|---|---|
| `project_usd_per_day` | no cap | The most dollars that the agent calls of one project may cost in a day. More than 0 |
| `autonomy.approve` | `never` | Which tickets Mola [approves](autonomy.md#approve-tickets), see below. Needs a daily cap in `settings.yaml` too |
| `autonomy.close` | `never` | `accepted` lets Mola [close tickets](autonomy.md#close-tickets) whose work an accept step has accepted, or send them to their next stage |
| `projects` | none | Other values for some directories. Only in `settings.yaml` |

`autonomy.approve` is `never` or a block with these keys. `type` or `labels` is needed:

| Key | Default | Meaning |
|---|---|---|
| `type` | any | One ticket type, or a list of which any will do |
| `labels` | none | Labels that the ticket needs, all of them |
| `filed_by_runs` | `false` | Also tickets that a run filed, if it worked on one that no run filed |

Each key under `projects` is a directory that starts with `/` or `~/`. Its entry can have the same keys, but no `projects`. It holds for everything below the directory too, such as the project's worktrees. `mola validate` warns about an entry if the directory has no `mola.yaml` and no listed project is below it.

`mola.yaml` can have them under [`settings`](configuration.md#settings). An agent's `env` can't point to another settings file: a `mola` that the agent starts reads yours, or none if you have none. The project's own commands can, see [What it isn't](#what-it-isnt).

## Which value counts

1. The entry for the project's directory. If several entries hold for it, the nearest one that sets the key counts, and may allow more than the others. Links are followed first.
2. Otherwise the value at the top of `settings.yaml`.
3. A value in `mola.yaml` counts only if it is stricter. A project can lower your cap and never raise it. `mola validate` warns about a value that has no effect.

A key that isn't there says nothing: the next place decides. `never` is a value like any other, so an entry can use it to turn off what the top of the file allows. An `approve` block replaces the one from the next place as a whole. If `mola.yaml` has one too, a ticket has to match both.

**Mola reads the file again before each call.** What you make stricter counts at once, also for a `mola serve` that is running. What you make looser counts only after you restart it, also if you only take back what you made stricter a moment ago. So a change that something else makes to the file can't give a running Mola more room.

If the file can't be read at that moment, or `mola.yaml` has changed since Mola started, the cap stays as it was, and Mola approves and closes nothing.

## The daily cap

Mola adds up what the calls of a project cost since midnight, in your time zone. A call counts for the day on which it started. Before each call it checks whether there is room for one more. Every call counts: branches, judges, reviewers, retries, councils, and what you start by hand with `mola run`.

**What a call will cost isn't known before it ends.** So Mola reserves an amount for it. That is one of these, but at least $1 and at most the cap:

- The agent's own [`limits.usd`](agent-limits.md#fields)
- Without one, the most that a call by this agent cost in the last 30 days

The reservation counts until the real cost is known. If a call never reports one, the reservation stays. The same goes for a CLI that reports tokens and a cost of $0, as OpenCode and Pi do for a model that they have no price for. Such a call always counts as at least $1, also with a free model on your own computer. The built-in `echo` reserves nothing.

**A cost that Mola estimates counts as at least $1 too.** Codex and Antigravity report only tokens, and the [prices](vendors.md#prices) for them are in `mola.yaml`. So a project could otherwise set low prices and get around your cap. An estimate above $1 counts in full. For other CLIs `prices` has no effect.

**When there is no room:**

- A run that needs another call ends as `limit`. The error says how much was counted and where the cap is set. Members of a [pool](pools.md#runs-without-a-result) get no result from it.
- `mola serve` and `mola poll` start no more runs of flows that call agents. They need room for the flow's `max_cost_usd`, or for its dearest step if that is more. A parallel step needs room for all its branches and its judge. What is queued stays there, and new events stay with the trigger. After midnight a running `serve` goes on by itself. Until then the dashboard, `mola status` and `mola route` say why. Without `serve` nothing starts by itself: `mola ticket start`, `plan start`, `poll` and `triage` fail with an error, so run them again the next day.
- A [council](councils.md) judges no more tickets. That doesn't count as a failed try. If the cap stops it in the middle of a ticket, `serve` leaves that ticket until the next day.
- Flows without agents go on.

To go on the same day, raise the cap and restart `mola serve`. A ticket that a stopped run still holds needs `mola ticket release <id>`.

What to know:

- **The cap can be exceeded.** A call that is running isn't stopped, so it can end above its reservation. For agents that use Claude Code, set `limits.usd`. No other CLI has such a limit, and Mola refuses the key there. `mola validate` names both: the agents that could have it, and those that can't.
- **A flow whose `max_cost_usd` is as high as the cap** starts only while nothing else was spent that day. The same goes for a step that reserves that much. `mola validate` warns about both.
- **A parallel step can need more than the whole cap.** With three branches and a cap of $2, Mola refuses the third call if the other two are still running, and the run ends. `mola validate` names such steps. Use fewer branches or a higher cap.
- **Flows that run at the same time can still stop each other halfway.** Before a run starts, Mola looks at what is spent and reserved by then. It doesn't add what other runs may still need up to their `max_cost_usd`. Leave room for that in the cap.
- **The cap is for one project directory.** Each directory has its own `.mola` and its own count. So if there is a cap, a run may not use `mola run`, `poll`, `serve` or `triage` in another project directory of the same Git repository. That can be the project's copy in a worktree, or another project if the repository has several. Start such work outside the run: you still can.
- **A `TZ` in an agent's `env` moves midnight** for a `mola` that this agent starts. So near the day's end its runs can count from another hour than yours.
- Mola sees only calls of agents in its flows. It doesn't count `mola doctor -live`, or what your scripts and your own sessions with an agent CLI spend.

## Mistakes in the file

An unknown key or a value that makes no sense is an error with its place:

```text
mola: /home/me/.config/mola/settings.yaml:3: unknown key project_usd
```

It stops `run`, `poll`, `serve`, `triage`, `ticket start`, `plan start`, `validate` and `settings`, and everything on the dashboard that starts work. All other commands print it as a warning and go on, so you can still look around.

A `mola serve` that is already running goes on with the last cap that it could read.

## What it isn't

This guides agents that mean well. It isn't a security boundary: an agent with a shell runs as you and can write this file, or the database that has the costs. The same holds for every command in the project's files: a step's `shell`, a harness, a hook, a check or a score command. Such a command can start a `mola` with other settings, or call an agent's CLI itself. So read the flows of a project that you didn't write before you run it. The file is one of the [control files](agent-limits.md#what-mola-compares), so a call by an agent with `access` ends as `violation` if the file changed meanwhile, also if it was you who changed it. For a limit that holds in any case, set one with your provider. See [Security](security.md).
