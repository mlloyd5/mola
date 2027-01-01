# Mola

Mola runs coding agents in repeatable flows, on your own machine. You describe the agents and the steps in YAML, and start, watch and check the work from the command line or a terminal dashboard. The name is Latin for "mill".

```text
trigger ──event──▶ step ──▶ gate ──then──▶ step ──▶ done
                     ▲        │
                     └─else───┘
```

A step asks an agent, runs a command of yours, or decides where to go next. A flow can loop, so an agent can try again until your tests pass, within limits that you set. Mola works with Claude Code, Codex, Antigravity, Pi, OpenCode and any command that reads a prompt. Scheduling is built in, and everything it records stays in the project's directory.

## Try it

You need macOS or Linux, Git, Bash and the Go version in [go.mod](go.mod). These flows run offline and need no API key:

```bash
git clone https://github.com/mlloyd5/mola.git
cd mola
go build -o mola ./cmd/mola
./mola -C examples/starter run climb-demo
./mola -C examples/starter run best-of-n
./mola -C examples/starter ui
```

In the dashboard, press `6` for the runs, `Enter` to open one, and `q` to quit. **Don't start `mola serve` in `examples/starter`**: other flows there ask GitHub and call Claude.

[Install and first run](docs/getting-started.md) goes on from here to a project of your own.

## What a project looks like

One agent that may edit files, and one flow that sends it back until the tests pass, at most twice:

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

```bash
mola validate
mola run change -set task="Add a --json flag"
```

The second command calls a real model and costs money.

## Documentation

| Start here | |
|---|---|
| [Overview](docs/index.md) | What Mola does and what it doesn't |
| [Install and first run](docs/getting-started.md) | A finished run in ten minutes, then your own project |
| [Concepts](docs/concepts.md) | The words, and how they fit together |
| [Tutorial](docs/tutorial.md) | From an idea to a reviewed result, offline |
| [Cookbook](docs/cookbook.md) | Short recipes to copy |
| [Runnable examples](docs/examples.md) | Every project in [examples](examples) and how to run it |

| By job | |
|---|---|
| Write flows | [Flows and steps](docs/flows.md), [agents and harnesses](docs/agents.md), [parallel steps and votes](docs/parallel.md), [message board](docs/board.md) |
| Control agents | [Agent limits](docs/agent-limits.md), [hooks and checks](docs/hooks.md), [reviews](docs/reviews.md), [vendors and prices](docs/vendors.md) |
| Plan work | [Plans](docs/plans.md), [tickets and routing](docs/tickets.md), [routing by council](docs/councils.md), [moving from Beads](docs/moving-from-beads.md) |
| Compare agents | [Agent pools](docs/pools.md), [experiments and promotion](docs/experiments.md), [memory](docs/memory.md) |
| Run unattended | [Triggers and serve](docs/triggers.md), [let Mola decide](docs/autonomy.md), [dashboard](docs/dashboard.md), [worktrees](docs/worktrees.md), [cost and telemetry](docs/cost.md) |

| Look something up | |
|---|---|
| [Command line](docs/cli.md) | Every command, flag and exit code |
| [mola.yaml](docs/configuration.md), [flow files](docs/flow-reference.md) and [your settings](docs/settings.md) | Every key |
| [Templates and variables](docs/templates.md) | What prompts and commands can use |
| [Troubleshooting](docs/troubleshooting.md) | What a message means and what to do |

[Reference](docs/reference.md) has the rest.

## Before you use real agents

- **Mola isn't a sandbox.** Agents and commands run as you, with your files and your network. Mola passes limits on to the CLIs and compares the files after each call, but it reverts nothing. See [Security](docs/security.md).
- **Limits on cost are soft.** Mola learns what a call cost when it is over, also for the [daily cap](docs/settings.md). Set a hard limit with your provider. See [Cost and telemetry](docs/cost.md).
- **Codex and Antigravity are untested.** Their adapters have never run with the real CLIs. See [Vendors](docs/vendors.md).
- Mola sends no telemetry, and turns it off in the programs that it starts, where it knows how. It approves, pushes, merges or closes nothing by itself, unless you allow it in [your own settings](docs/autonomy.md).

## Work on Mola

```bash
go vet ./...
go test ./...
```

The tests need no API key. They run the examples as well, and check the documentation: links, the commands and keys in the reference, and the files that pages show in full. `docs/` is also a site for GitHub Pages, built by GitHub without a build step here.

[PLAN.md](PLAN.md) has the architecture, the roadmap and what counts as done. [Ticket store design](docs/ticket-store.md) describes how tickets are kept.
