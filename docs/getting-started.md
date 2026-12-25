---
title: Install and first run
nav_order: 2
---

# Install and first run

This page takes you from nothing to a finished run and the dashboard in about ten minutes. You need no API key and no model until the last section, which says so.

- [Build Mola](#build-mola)
- [Run your first flow](#run-your-first-flow)
- [Open the dashboard](#open-the-dashboard)
- [Put mola on your PATH](#put-mola-on-your-path), and [update it](#update-mola)
- [Make your own project](#make-your-own-project)
- [Use a real agent](#use-a-real-agent)

## Build Mola

You need:

- macOS or Linux
- Git and Bash
- Go 1.27.5 or later, the version in [go.mod](https://github.com/mlloyd5/mola/blob/main/go.mod)

There is no ready-made download. Clone the repository and build the command:

```bash
git clone https://github.com/mlloyd5/mola.git
cd mola
go build -o mola ./cmd/mola
```

The first build downloads the Go modules that Mola uses, so it needs a network connection. The flows in the next two sections don't.

## Run your first flow

The repository has a project to try, `examples/starter`. A project is a directory with a `mola.yaml` file and its flows. `-C` says which project to use, and goes **before** the command:

```bash
./mola -C examples/starter validate
./mola -C examples/starter flows
```

```text
ok: 13 agents, 9 flows
FLOW            TRIGGER                 STEPS  DESCRIPTION
ask             manual                  1      Ask Pi or OpenCode via the assistant pool (real model call)
...
best-of-n       manual                  2      Offline best-of-N demo (parallel branches, scored, best one wins)
climb-demo      manual                  2      Offline hill-climbing demo (echo harness, fake score)
...
```

**Only `climb-demo`, `best-of-n`, `bandit-demo` and `hook-demo` run offline.** The other flows call real models or GitHub. Don't start `mola serve` in this project: it would poll GitHub and call Claude.

### A loop

```bash
./mola -C examples/starter run climb-demo
```

The log goes to stderr. The last line, on stdout, is the result:

```text
20261225-091829-6b4af0  climb-demo  succeeded  steps=8  cost=$0.0000
```

[The flow](https://github.com/mlloyd5/mola/blob/main/examples/starter/flows/climb-demo.yaml) has two steps. `attempt` asks an agent for a result, and `score` rates it and goes back to `attempt` until the score is 0.8. The agent is `echo`, which calls no model and answers with its own prompt. The scores are made up: 0.2, 0.4, 0.6, 0.8.

### Several attempts at once

```bash
./mola -C examples/starter run best-of-n
```

[This flow](https://github.com/mlloyd5/mola/blob/main/examples/starter/flows/best-of-n.yaml) makes three attempts in parallel, scores each and keeps the best. The score is the length of the answer.

### Look at what happened

`runs` lists the runs, the latest first. `show` prints one of them, step by step. Use the ID from your own list, or the first part of it if no other run starts the same:

```bash
./mola -C examples/starter runs
./mola -C examples/starter show <run-id>
```

```text
RUN                     FLOW        STATUS     STEPS  COST     STARTED       EVENT
20261225-091830-7450b4  best-of-n   succeeded  2      $0.0000  Dec 25 02:18  manual:2026-12-25T09:18:30.357293Z
20261225-091829-6b4af0  climb-demo  succeeded  8      $0.0000  Dec 25 02:18  manual:2026-12-25T09:18:29.997148Z
```

For `best-of-n`, `show` ends like this. Branches are counted from 0, so the third attempt won:

```text
── 1. attempts (parallel) ok → report score=57  [138ms]
call: b2 dry · ok  [1ms]
call: b0 dry · ok  [1ms]
call: b1 dry2 · ok  [1ms]
   Attempt 2 by dry: a much longer and more thorough answer.

── 2. report (shell) ok → done  [6ms]
   winner: branch 2 (dry), score 57
   output: Attempt 2 by dry: a much longer and more thorough answer.
```

To see all three attempts with their scores, run `./mola -C examples/starter experiments <run-id>`.

## Open the dashboard

Open a second terminal in the same directory:

```bash
./mola -C examples/starter ui
```

It opens on **Attention**, which lists what needs a decision from you. Nothing does now. Press `6` for **Runs**:

```text
 MOLA  / mission control    02:24:59
 1 Attention  2 Work  3 Plans  4 Live  5 Flows [6 Runs] 7 Inbox  8 Experiments  9 Pools
 starter
 › best-of-n        succeeded 2 steps   20261225-092455-8a23a2   90ms  $0.0000
   climb-demo       succeeded 8 steps   20261225-092455-cb8116  180ms  $0.0000
```

In a terminal of 110 columns or more, the columns have another order, and the details of the selected run are beside the list.

- `↑` and `↓` select a run, `Enter` opens its timeline, and `Esc` goes back.
- `?` lists what each key does for the selected row.
- `q` quits. Runs that are going on in another terminal carry on.

Start a flow in the first terminal and it shows up here within about a second. These flows end so fast that you will find them under Runs, not under Live. [Dashboard](dashboard.md) has the rest.

## Put mola on your PATH

From here on, this site writes `mola` instead of `./mola`. Build the command into a directory of your own, and add that to your `PATH`:

```bash
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/mola" ./cmd/mola
export PATH="$HOME/.local/bin:$PATH"
```

The `export` lasts until you close the terminal. Add the line to your shell's startup file, such as `~/.zshrc` or `~/.bashrc`, to keep it. Check it with `mola help`.

### Update Mola

Stop `mola serve` and `mola ui`. Then get the new code in your clone, build it to the same path, and start them again:

```bash
git pull
go build -o "$HOME/.local/bin/mola" ./cmd/mola
```

There is no version command. `go version -m "$HOME/.local/bin/mola"` prints the commit that it was built from, as `vcs.revision`.

## Make your own project

A project starts in a Git repository. Mola runs without one, but then it can't compare what an agent changed, and worktrees don't work. From the top directory of the Mola clone, this makes a new repository beside it:

```bash
mkdir -p ../hello-mola/flows
cd ../hello-mola
git init
echo '.mola/' > .gitignore
```

Mola keeps its databases and the files of each run in `.mola/`. They can hold prompts, answers and tickets, so keep them out of Git.

**`mola.yaml`** names your agents. The `harness` of an agent is the tool that answers: the CLI of a coding agent, or `echo`, which only repeats the prompt.

<!-- file: mola.yaml -->

```yaml
agents:
  writer:
    harness: echo
```

**`flows/hello.yaml`** is a flow with one step. The file's name is the flow's name:

<!-- {% raw %} -->

<!-- file: flows/hello.yaml -->

```yaml
description: Answer one question
steps:
  answer:
    agent: writer
    prompt: "Answer in one sentence: {{ .Event.question }}"
```

<!-- {% endraw %} -->

`.Event` is the data that a run starts with. Each `-set` puts one field in it. Check the project, commit it and run the flow:

```bash
mola validate
git add .
git commit -m "Add a Mola project"
mola run hello -set question="What is a Git worktree?"
mola show <run-id>
```

```text
── 1. answer (prompt) ok → done  [20ms]
call: writer · ok  [1ms]
   Answer in one sentence: What is a Git worktree?
```

`echo` repeated its prompt, which is what it is for: you see exactly what a model would get, for free.

You can do the same in a repository you already have. Put `mola.yaml` and `flows/` at its top. **Use only projects that you trust.** A project's flows run shell commands as you, with your files and credentials.

## Use a real agent

**From here on, `mola run` sends your prompt to a vendor and costs money.** This example needs Claude Code installed and signed in. Replace `mola.yaml`:

<!-- file: mola.yaml -->

```yaml
agents:
  writer:
    harness: claude-code
    model: claude-haiku-5-5
    access: read                    # it may read files, and change none
    limits: {turns: 5, usd: 0.25}   # for each call
```

The flow stays as it is. These three commands call no model:

```bash
mola validate
mola agents
mola doctor
```

`mola agents` prints what this agent may do and what Mola can't enforce, and `mola doctor` whether the CLI is installed and signed in.

This one does:

```bash
mola run hello -set question="What is a Git worktree?"
```

The result line now has the cost that Claude Code reported. Claude Code checks its spending after each reply, so a call can end a little above `limits.usd`.

Mola isn't a sandbox. It passes the limits on to the CLI and checks the workspace after the call, but it can't watch the network, and it reverts nothing. Read [Agent limits](agent-limits.md) before you let an agent edit files. For other CLIs, or a command of your own, see [Agents and harnesses](agents.md).

## Where to go next

- [Concepts](concepts.md): the words on these pages and how they fit together.
- [Tutorial](tutorial.md): from an idea to a reviewed result, offline.
- [Runnable examples](examples.md): projects to copy.
- [Experiments and promotion](experiments.md): improve something you can measure, such as speed, in a repository of your own.
- [Troubleshooting](troubleshooting.md): what a message means and what to do.
