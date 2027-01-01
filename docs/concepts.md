---
title: Concepts
nav_order: 3
---

# Concepts

This page explains the words that the rest of the site uses, in the order you meet them. You can read it in one go, or come back to look one up.

```text
 you: mola run ──────────────┐
                             ▼
 trigger ─ event ─ delivery ─▶ a run of a flow
                               │
                               ├─ step ─▶ step ─▶ ... ─▶ succeeded, failed, limit or plateau
                               │   │  ▲
                               │   └──┘  loops, until a limit
                               │
                               └─ in a step: before hooks ─▶ agent call ─▶ after hooks

 plan ─ tasks ─▶ tickets ─ you approve ─▶ a route picks the flow ─▶ a run ─▶ you accept its work
```

- [Projects and flows](#projects-and-flows): project, flow, step, run, event
- [What starts a run](#what-starts-a-run): trigger, delivery
- [Who does the work](#who-does-the-work): agent, harness, call, hook
- [Planned work](#planned-work): ticket, route, approval, plan, council
- [Several attempts](#several-attempts): branch, pool, experiment
- [How a run ends](#how-a-run-ends)
- [Project layout](#project-layout)
- [What Mola never does by itself](#what-mola-never-does-by-itself)

## Projects and flows

**Project.** A directory with a `mola.yaml` file. It names your agents and settings. Commands work on the project in the current directory, or on the one you name with `mola -C <directory>`. Each project has its own history, tickets and rules.

**Flow.** A file in `flows/` that says what to do, as steps. The file's name is the flow's name: `flows/review.yaml` is the flow `review`. A flow can also have a trigger and limits.

**Step.** One node of a flow. A step asks an agent (a prompt step), runs a command (`shell`), decides yes or no (`gate`), rates something with a number (`score`), makes several attempts at once (`parallel`), or says whether committed work can be accepted (`accept`). An **edge** such as `next`, `then` or `else` says which step follows. An edge may go back to an earlier step, so a flow can loop. Each time a run executes a step is a **visit**. See [Flows and steps](flows.md).

**Run.** One execution of a flow. It has an ID such as `20261225-091829-6b4af0`: the date and time in UTC, and a random part. Mola records each step of a run with its output and cost. Read it later with `mola show <run-id>`.

**Event.** The JSON object that a run starts with. Prompts and commands read its fields. You give it with `mola run <flow> -set key=value`, or a trigger makes it.

## What starts a run

You can start any flow with `mola run <flow>`. A **trigger** starts it for you: at set times (`cron`), when a pull request changes (`github_pr`), when a command of yours prints something new (`script`), or when an approved ticket is ready (`ticket`). Triggers only work while something asks them: `mola poll <flow>` asks once, and `mola serve` keeps asking until you stop it.

**Delivery.** An event from a trigger that waits in the inbox, or was taken from it. Mola saves it before the run starts, so a crash doesn't lose it. An event ID runs once for each flow. If the run fails, the event isn't tried again by itself. If the worker dies during the run, the delivery waits for you to decide. A **worker** is a process of Mola that runs flows, such as `mola serve` or `mola poll`. See [Triggers and serve](triggers.md).

## Who does the work

**Agent.** A name in `mola.yaml` for a harness, a model and what it may do. Steps refer to agents by that name, so you can change the model in one place.

**Harness.** The adapter that starts an agent's CLI and reads its answer: `claude-code`, `codex`, `antigravity`, `pi`, `opencode`, or a command of your own. `echo` calls no model and answers with its prompt. Mola has no model of its own. The company that a harness sends your code and prompts to is its **vendor**. Only Anthropic is allowed until you list others. Mola can't tell where Pi, OpenCode and your own commands send your code, so it doesn't stop those. See [Agents and harnesses](agents.md) and [Vendors, prices and mola doctor](vendors.md).

**Call.** One prompt that one agent answers. It ends with an outcome such as `ok`, `timeout` or `violation`, which means that something changed that the agent's limits don't allow. See [Agent limits](agent-limits.md) and [the list of outcomes](calls.md#outcomes).

**Hook.** A command of yours that Mola runs around a call. A `before` hook decides whether the call may start. An `after` hook decides whether its result is accepted, and can send the agent back to fix it. A **check** is such a command with a name, so that several hooks, or a ticket, can ask for it. See [Hooks and checks](hooks.md).

## Planned work

You need none of this for `mola run`. It is for work that you write down first and let agents do one piece at a time.

**Ticket.** A piece of work with a title, a description and a state. Tickets are in the project's own `tickets.db`, and `mola ticket` creates and changes them. A run **claims** a ticket when it takes it, so that no other run does.

**Route.** A rule in `mola.yaml` that picks a ticket's flow by type, label or priority. The first rule that matches wins. `mola route` shows where each open ticket would go.

**Approval.** Your permission for a ticket to run in the flow it goes to now. It is a label, `approved` unless you choose another. No ticket runs without it. [Your settings](autonomy.md) can give it in your place. If a change sends the ticket to another flow, you have to approve it again. See [Tickets and routing](tickets.md).

**Plan.** A file in `plans/` whose **tasks** become tickets when you apply it. A task can wait for others. The plan's own ticket is an **epic**: it groups the others and never runs. If work passes through several flows, such as building and then reviewing, each of these is a **stage**. See [Plans](plans.md).

**Council.** A flow in which several agents judge a ticket, for example its effort, so that routes can use the verdict. It chooses a flow. It doesn't approve anything. See [Routing by council](councils.md).

A finished run doesn't close its ticket. The ticket waits until you accept the work, with `mola advance` or `mola ticket close`, or let it run again. If you allow it, Mola closes the ticket of work that an [accept step](autonomy.md#the-accept-step) has accepted.

## Several attempts

**Branch.** One of the attempts in a parallel step. This is not a Git branch, which this site always calls by that name. A branch's saved result is a **candidate**. The step can keep them all, or select a **winner** by a score, a vote or a judge. See [Parallel steps and votes](parallel.md).

**Pool.** An agent that picks one of several others, its **members**, each time it is asked. It learns from the results, so the better member gets more of the work. See [Agent pools](pools.md).

**Experiment.** A named series of attempts to improve something, over many runs. It remembers its **baseline**, the last result you accepted, and new attempts start from there. To **promote** a winner is to make it the baseline. This changes Mola's record and no file or Git branch of yours. See [Experiments and promotion](experiments.md).

## How a run ends

| Status | Meaning |
|---|---|
| `running` | Not finished. If its worker died, it stays like this until you [say what to do](troubleshooting.md#runs-that-lost-their-worker) |
| `succeeded` | The flow came to its end. This doesn't say that an agent's work is good: only your checks, a review or you can |
| `failed` | A step failed, the flow went to `fail`, or the run was stopped |
| `limit` | The run reached a limit on steps, visits, cost, time, runs for one piece of work, or what the project may cost in a day |
| `plateau` | The score stopped getting better, and the flow doesn't say what to do then |

`mola run` exits with 0 only for `succeeded`. `mola poll` exits with 0 even if runs failed.

## Project layout

```text
mola.yaml          settings, agents, routes, checks
flows/*.yaml       one flow for each file
prompts/           prompt files that flows use
scripts/           commands that steps, hooks and triggers run
plans/*.md         one plan for each file
.mola/             the state directory, which Mola makes
```

Only `mola.yaml` and `flows/` have fixed names that every project uses, and `plans/` if you use plans. The names `prompts/` and `scripts/` are a habit: flows give the path.

`.mola/` has everything that Mola remembers about the project:

| Path | Contents |
|---|---|
| `mola.db` | Runs, steps with their outputs, calls, prompts, findings, deliveries, experiments, pool results |
| `tickets.db` | Tickets with their history, from the first ticket on |
| `runs/<run-id>/` | The event, the output of each step, patches, files under review, and the worktrees of parallel branches |
| `logs/` | What background workers printed, such as those that the dashboard or `mola plan start` started |
| `doctor/` | Results of `mola doctor -live` |

Put `.mola/` in `.gitignore`. It can hold prompts, answers and code. **If you delete it, the history and the tickets are gone**, and events that already ran can run again. `settings.state_dir` puts it somewhere else.

## What Mola never does by itself

- **Undo an agent's change.** If an agent breaks its limits, the call fails and names the files. They stay as the agent left them, for you to look at.
- **Force a push, or change what is on another Git branch than its own and the default one.**

These things it does only if [your own settings](autonomy.md) allow them. They are in a file outside the project, so a project can't turn them on for you:

- **Merge or push.** Otherwise agents' changes stay in your checkout, or in a worktree with its own Git branch.
- **Approve a ticket, or close one.** Runs can create tickets, but those wait for you like any other.
- **Act on a finding.** What a reviewer reports is saved. Whether something is done about it is up to your flow and you. With [`findings: fix`](settings.md#fix-rounds-after-a-review), a review step that names a `fix` step goes there once.

This is about Mola itself. An agent with a shell can push, and so can a command in a flow. Mola isn't a sandbox: see [Security](security.md).
