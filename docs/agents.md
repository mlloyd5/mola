---
title: Agents and harnesses
parent: Guides
nav_order: 2
---

# Agents and harnesses

An agent is a name for a command line tool, a model and what they may do. This page shows how to set one up for each CLI that Mola knows, and for a command of your own.

<!-- {% raw %} -->

<!-- file: mola.yaml -->

```yaml
# mola.yaml
agents:
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
```

<!-- file: flows/fix.yaml -->

```yaml
# flows/fix.yaml
steps:
  fix:
    agent: builder
    prompt: "{{ .Event.task }}"
```

```bash
mola agents builder
mola doctor builder
mola run fix -set task="Fix the typo in the README"
```

The first command prints what the agent may do and what Mola passes to its CLI. The second checks that the CLI is installed and signed in, and calls no model. **The third is a real call, which costs money.**

The harness is the adapter for a CLI. Mola doesn't talk to models itself: you install the CLI and sign in to it, and Mola starts it for each call.

- [Which harness](#which-harness)
- [Claude Code](#claude-code)
- [Pi and OpenCode](#pi-and-opencode)
- [Codex and Antigravity](#codex-and-antigravity)
- [echo, for trying a flow](#echo-for-trying-a-flow)
- [Your own command](#your-own-command)
- [Where an agent works](#where-an-agent-works)
- [Timeout](#timeout)
- [Environment variables](#environment-variables)
- [Check what an agent may do](#check-what-an-agent-may-do)

## Which harness

| Harness | Runs | Cost | Tokens | Can Mola limit it? |
|---|---|---|---|---|
| `claude-code` | `claude -p` | reported | reported | yes, with every field |
| `pi` | `pi --mode json` | reported, if it knows the price | reported | only `protect` and `memory` |
| `opencode` | `opencode run` | reported, if it knows the price | reported | only `protect` and `memory` |
| `codex` | `codex exec` | [estimated from your prices](vendors.md#prices) | reported | partly. Never run with the real CLI |
| `antigravity` | `agy -p` | [estimated from your prices](vendors.md#prices) | reported | only as a reader. Never run with the real CLI |
| `echo` | nothing | $0 | none | accepts everything, does nothing |
| your own | your command | unknown | none | only `protect` and `memory` |

"Limit" means the fields in [Agent limits](agent-limits.md), such as `access: read`. **A call whose cost isn't known counts as $0** towards `max_cost_usd`, so that limit doesn't stop it. `mola validate` warns about flows where that happens.

Only Anthropic may receive code and prompts unless you [allow other vendors](vendors.md#vendors). Mola can't tell where Pi, OpenCode and your own commands send them, so it doesn't stop those.

Each call is a new conversation, for every harness. What an agent should know has to be in its prompt or in files it can read.

## Claude Code

```yaml
agents:
  reviewer:
    harness: claude-code
    model: claude-opus-5-5
    access: read
    limits: {turns: 30, usd: 2}
    effort: high
```

Only `harness` is required. Without `model`, the CLI uses its default.

- Mola runs `claude -p --output-format json` with the prompt on stdin, then the flags for the agent's limits and your `args`.
- It records the cost, tokens, turns, refused tools and session of each call. `claude --resume <session-id>` opens a session, as long as Claude Code keeps it.
- Nobody is there to answer when Claude Code asks for permission, so it refuses what it would have asked about. An agent without `access` that should change files needs a permission mode in `args`. With `access: edit`, Mola passes it.
- `--permission-mode plan` isn't read-only. It blocks file edits, but a shell command can still change files. Use `access: read`.

Sign in by running `claude` once, or set its API key in the environment you start Mola from.

## Pi and OpenCode

```yaml
agents:
  pi:       {harness: pi, model: anthropic/claude-sonnet-5-5, args: [--no-tools]}
  opencode: {harness: opencode, model: anthropic/claude-sonnet-5-5, args: [--agent, plan]}
```

Write the model as `provider/model`, or leave it out to use the CLI's default.

- Mola runs `pi --mode json --no-session` or `opencode run --standalone --format json`, with the prompt on stdin. OpenCode has to be a 2.x version that knows `--standalone`.
- A step gets the final answer, not the events before it. No final answer is an error.
- Mola adds up the costs that the CLI reports. If one part has no price, `mola calls <run-id>` shows `"cost_known": false`: the call wasn't free, the total just isn't complete.
- `access`, `commands`, `limits`, `isolate` and `effort` are refused. Use the CLI's own options in `args`. The two examples above aren't equally strict, and neither is a sandbox.
- [Attached repos](worktrees.md#work-with-other-repositories) reach them only as paths in the prompt and in variables.

To switch between the two, or let results decide, put them in a [pool](pools.md):

```yaml
agents:
  pi:        {harness: pi, args: [--no-tools]}
  opencode:  {harness: opencode, args: [--agent, plan]}
  assistant: {pool: [pi, opencode], strategy: round_robin}
```

```bash
mola run ask -pin assistant=pi -set task="Explain a git worktree"
```

**This is a real call, which costs money.** `ask` is a flow in [the starter project](https://github.com/mlloyd5/mola/tree/main/examples/starter). `-pin` picks the member for this run. Without it the pool chooses. Mola doesn't try the other one if a call fails.

## Codex and Antigravity

**Neither adapter has ever run with the real CLI.** Both follow the vendors' documentation, and their tests use a stand-in. Run `mola doctor -live` before you rely on one; it makes real calls and asks first.

```yaml
vendors: [anthropic, openai, google]
agents:
  second-look:   {harness: codex, model: gpt-6.2-sol, access: read}
  google-review: {harness: antigravity, model: gemini-4-neon-high, access: read}
```

The `vendors` line allows Mola to send code and prompts to these companies. Antigravity works only as a reader that can't change files. Both report tokens but no cost. [Vendors, prices and mola doctor](vendors.md) has what each can do, how to sign in and what to watch out for.

## echo, for trying a flow

```yaml
agents:
  dry: {harness: echo}
```

`echo` calls nothing and answers with its own prompt. Use it to see what a template produces, or to walk through a flow without paying. It accepts every limit, so you can change `harness` on an agent and leave the rest.

## Your own command

Any program that reads a prompt and prints an answer can be a harness. Give it a name under `harnesses`:

```yaml
harnesses:
  my-script:
    command: [./scripts/answer.sh, "{{.Model}}"]
agents:
  helper: {harness: my-script, model: small}
```

```sh
#!/bin/sh
# scripts/answer.sh: the prompt comes on stdin. What this prints is the answer.
prompt=$(cat)
echo "I am $1 and read ${#prompt} characters."
```

With the prompt "Hello there", `mola show <run-id>` has:

```text
── 1. answer (prompt) ok → done  [299ms]
call: helper · ok  [259ms]
   I am small and read 11 characters.
```

The rules:

- The prompt is on stdin.
- Everything on stdout is the answer. Print progress and logs to stderr, which Mola shows only if the command fails.
- Any exit code but 0 fails the call. The error has what the command printed on stderr, or else on stdout. An empty answer with exit 0 is not an error.
- Mola can't learn the cost or the tokens.
- `access`, `commands`, `limits`, `isolate` and `effort` are refused, because Mola has no way to pass them on. `protect` and `memory` work, since they don't need the CLI.
- If the name is also that of a built-in harness, yours replaces it.

The command is a list: the program, then one element for each argument. No shell reads it, so `~`, `$HOME` and pipes do nothing. The agent's `args` come at the end. An element can contain:

| In `command` | Becomes |
|---|---|
| `{{.Model}}` | The agent's `model`, or nothing |
| `{{.Dirs}}` | The path of each [attached repo](worktrees.md#work-with-other-repositories). The element is repeated for each one, and left out if there is none |
| `{{.WriteDirs}}` | The same, only for repos that the agent may change |

So `command: [mycli, "--add-dir={{.Dirs}}"]` runs `mycli --add-dir=/src/lib --add-dir=/src/sdk`. The rest of what flow templates have, such as `.Event` and `quote`, doesn't work here.

**A relative path is looked up where the agent works**, not in the project. An agent with a `workdir` or a worktree therefore looks for the script there, and in a worktree it finds the committed version. To always run the project's copy:

```yaml
harnesses:
  my-script:
    command: [sh, -c, 'exec "$MOLA_PROJECT/scripts/answer.sh" "$@"', answer, "{{.Model}}"]
```

The word `answer` is there because `sh -c` takes the first argument after the command as its own name.

## Where an agent works

An agent starts in the project directory, unless it has a `workdir`. A relative one starts from the project, and `~/` works. It is a template, and a step can set its own:

```yaml
agents:
  coder:
    harness: claude-code
    workdir: '~/src/{{ base .Event.repo }}'
```

```yaml
steps:
  fix:
    agent: coder
    workdir: services/web      # instead of the agent's
    prompt: Fix the build.
```

The directory has to exist, or the call fails with "no such file or directory" or a similar message. If the template comes out empty, the step fails before it starts.

To give each agent a copy of the repository, use [worktrees](worktrees.md). To let an agent use other directories as well, attach them with [`repos`](worktrees.md#work-with-other-repositories):

```yaml
repos:
  lib: ../shared-lib
agents:
  coder: {harness: claude-code, repos: [lib]}
```

## Timeout

A call may take 30 minutes. Set `timeout` on the agent, or on a step, which wins:

```yaml
agents:
  coder: {harness: claude-code, timeout: 45m}
```

At the timeout Mola [stops the CLI](calls.md#how-mola-stops-a-call), the call ends as `timeout` and the run as `failed`, since nobody knows what the agent was in the middle of. Look at its changes before you run it again.

## Environment variables

Agents inherit the environment that you started Mola from. Add to it with `env`:

```yaml
agents:
  coder: {harness: claude-code, env: {GOFLAGS: -mod=vendor}}
```

These are fixed values, not templates. **Don't write keys and passwords there**, because `mola.yaml` is usually committed: export them before you start Mola. `mola validate` warns about what looks like one.

Agents also get Mola's own variables, such as `MOLA_AGENT` with the agent's name and `MOLA_RUN_DIR`. [Templates and variables](templates.md) lists them. `env` can't change `MOLA_RUN_ID`, `MOLA_PROJECT` and `MOLA_SETTINGS`: a `mola` that the agent starts goes by them. If you have no [settings](settings.md), `MOLA_SETTINGS` names an empty file. An agent with `access` doesn't get [the API keys of other vendors](agent-limits.md#credentials).

## Check what an agent may do

`mola agents` prints this for each agent, or for those you name. For a builder with `access: edit`, two allowed commands and `protect: ["**/*_test.go"]`:

```text
builder
  runs          claude-code, claude-sonnet-5-5
  access        edit
  commands      go test *, go vet *
  per call      45m
  sends to      anthropic
  CLI gets      --permission-mode acceptEdits --allowedTools 'Bash(go test *)' 'Bash(go vet *)'
  hidden        other vendors' credentials
  Mola checks   nothing changed in read-only repos or, from a worktree, in the project's checkout
  Mola checks   protected files: **/*_test.go
  ...
  not enforced  your Claude settings and the repository's load: their hooks run commands, and their allow rules apply
  not enforced  commands are matched as text, so an allowed command can start any other program
  ...
```

Read the lines "not enforced" before you leave an agent alone. An agent without `access` has "not set, so the CLI's defaults and args decide", and Mola checks nothing after its calls.

After a run, `mola show <run-id>` has how each call ended, and `mola calls <run-id>` its time, cost and tokens as JSON. See [Agent calls and saved prompts](calls.md).

<!-- {% endraw %} -->
