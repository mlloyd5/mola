---
title: Home
nav_order: 1
---

# Mola

Mola runs coding agents in repeatable flows, on your own machine. You describe the agents and the steps in YAML, and start, watch and check the work from the command line or a terminal dashboard. The name is Latin for "mill".

```text
trigger ──event──▶ step ──▶ gate ──then──▶ step ──▶ done
                     ▲        │
                     └─else───┘
```

A **flow** is a file of steps. A step asks an agent, runs a command of yours, or decides where to go next. It can go back to an earlier step, so an agent can try again until your tests pass, within limits that you set. An **event** starts a flow: you give it on the command line, or a schedule, a script, a pull request or a ticket does.

## What it looks like

This project has one agent and one flow. The agent may edit files and run one command. After each answer Mola runs your tests, and sends the agent back with their output if they fail, at most twice.

<!-- {% raw %} -->

<!-- file: mola.yaml -->

```yaml
# mola.yaml
agents:
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["make test"]
    limits: {turns: 30, usd: 1}
checks:
  test: {run: "make test || exit 1"}
```

<!-- file: flows/change.yaml -->

```yaml
# flows/change.yaml
limits: {max_steps: 5, max_cost_usd: 3}
steps:
  build:
    agent: builder
    prompt: "{{ .Event.task }}"
    after: [{check: test, retries: 2}]
```

<!-- {% endraw %} -->

`mola run change -set task="Add a --json flag"` starts it. **That calls a real model and costs money.** To try Mola for free, begin with [Install and first run](getting-started.md): its flows run offline and need no API key.

## What you can do with it

- **Let your tests decide.** [Hooks and checks](hooks.md) accept or refuse what an agent did.
- **Limit an agent.** Say what it may [change, run and spend](agent-limits.md). Mola compares the files after each call.
- **Work through a plan.** Write tasks in [one file](plans.md), turn them into [tickets](tickets.md), and approve what may run.
- **Get a second opinion.** Have another vendor's model [review a change](reviews.md), and prove what it finds with a command.
- **Compare agents.** Run [several attempts at once](parallel.md), and let a [pool](pools.md) learn which agent does best.
- **Leave it running.** [Triggers](triggers.md) start flows, and the [dashboard](dashboard.md) shows what needs you.
- **Look things up later.** Each run is saved on your machine with its steps, prompts and costs, and you can [search](memory.md) all of it.

## What it doesn't do

- **It isn't a sandbox.** Agents and commands run as you, with your files and your network. Read [Security](security.md) before you leave it alone.
- **It doesn't merge or push by itself**, and approves or closes a ticket only if [your settings](autonomy.md) say so. See [what Mola never does](concepts.md#what-mola-never-does-by-itself).
- **It runs on one machine.** Tickets and history belong to one checkout and aren't shared with others.
- It has no Windows version, and its adapters for Codex and Antigravity [have never run with the real CLIs](vendors.md).

## Where to go next

| You want to | Read |
|---|---|
| Try it, in ten minutes | [Install and first run](getting-started.md) |
| Know the words | [Concepts](concepts.md) |
| See a whole piece of work, from idea to review | [Tutorial](tutorial.md) |
| Do a certain job | [Guides](guides.md) |
| Copy something that works | [Cookbook](cookbook.md) or [Runnable examples](examples.md) |
| Look up a command or a key | [Reference](reference.md) |
| Understand an error message | [Troubleshooting](troubleshooting.md) |

The links in the repository's README open these same pages as files in `docs/`, on GitHub. The site has the same text, with a menu and a search box. Links to examples and source code go to GitHub from both.
