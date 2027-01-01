---
title: Hooks and checks
parent: Guides
nav_order: 4
---

# Hooks and checks

A hook is a command of yours that Mola runs around an agent call. `before` hooks decide whether the call may start. `after` hooks decide whether its result is accepted, and can send the agent back to fix it.

<!-- {% raw %} -->

```yaml
steps:
  build:
    agent: builder
    prompt: "{{ .Event.task }}"
    after:
      - {name: tests, run: "make test || exit 1", retries: 2}
```

After each call by the builder, Mola runs the tests. If they fail, it starts the agent again, up to two more times, and tells it what they printed. If they still fail, the step fails.

**Exit 1 refuses the result. Any other exit code but 0 means that the hook itself is broken**, and the step fails without another try. `make` exits with 2 when a test fails, which is why the command ends with `|| exit 1`.

Try it offline with [the starter project](https://github.com/mlloyd5/mola/tree/main/examples/starter). Its check wants a second attempt. The first command prints the run ID for the second:

```bash
mola -C examples/starter run hook-demo
mola -C examples/starter show <run-id>
```

```text
── 1. write (prompt) refused → write  [69ms]
error: after hook says-more refused the result: Too short: say why the change is needed.
hook: before has-git · pass  [21ms]
call: dry · ok  [1ms]
hook: after says-more · refused · exit 1  [13ms]
   Describe the change.

── 2. write (prompt) ok → done  [96ms]
hook: before has-git · pass · attempt 2  [29ms]
call: dry · ok  [1ms]
hook: after says-more · pass · attempt 2  [9ms]
...
```

[examples/guarded-change](https://github.com/mlloyd5/mola/tree/main/examples/guarded-change) is a whole project with hooks and `protect`, also offline.

**Hooks check the work, not the agent's honesty.** They run your commands, so they catch wrong results and mistakes. An agent that can write anywhere on the machine can still get around them. Give it [limits](agent-limits.md) as well.

- [For one step or for every flow](#for-one-step-or-for-every-flow)
- [Fields](#fields)
- [Results](#results), [retries](#retries) and [parallel steps](#parallel-steps)
- [Where a hook runs](#where-a-hook-runs), and the variables it gets
- [If the files change](#if-the-files-change)
- [Checks that a ticket chooses](#checks-that-a-ticket-chooses)

## For one step or for every flow

A hook in a step is for that step. One in `mola.yaml` is for every agent call that it matches, in all flows. A check is a command with a name, so that several hooks can run it:

```yaml
# mola.yaml
checks:
  test: {run: "go test ./...", timeout: 10m}

hooks:
  - {name: on-branch, on: before, run: ./scripts/on-branch.sh, match: {access: [edit, full]}}
  - {name: tests, on: after, check: test, match: {agent: [builder]}, retries: 2, optional: true}
```

```yaml
# flows/build.yaml
steps:
  build:
    agent: builder
    prompt: "{{ .Event.task }}"
    after:                             # this step's own, after the project's
      - {name: lint, run: "golangci-lint run || exit 1", retries: 1}
    next: docs
  docs:
    agent: builder
    prompt: Update the docs.
    skip_hooks: [tests]                # only hooks marked optional
```

| Command | What it shows |
|---|---|
| `mola validate -v` | The hooks around every agent call, with their commands |
| `mola show <run-id>` | Each step with its calls and hooks |
| `mola calls -hooks <run-id>` | Hook results as JSON |

## Fields

| Field | Where | Meaning |
|---|---|---|
| `run` | all | The command, run with `sh -c`. It isn't a template: read the variables below. |
| `check` | hooks | The name of a check to run instead. This is a template, see [Checks that a ticket chooses](#checks-that-a-ticket-chooses). |
| `name` | hooks | Unique in `mola.yaml` and within a step. The default is the check's name. |
| `timeout` | all | The default is the check's, or else 10 minutes. It is separate from the agent's. |
| `retries` | `after` | How often a refusal may send the agent back, 0 to 5. The default is 0. |
| `on` | `mola.yaml` | `before` or `after`. |
| `match` | `mola.yaml` | `agent` and `access`: which calls. If both are set, both must hold. Without `match` it is every call. |
| `optional` | `mola.yaml` | Steps may leave the hook out with `skip_hooks`. |

`match: {agent: builder}` covers a pool named `builder` with all its members, and an agent of that name in any pool. `match: {access: [edit, full]}` doesn't cover an agent without `access`, whatever it can do. `mola validate -v` shows such a call with "no hooks".

Hooks wrap agent calls only: prompt steps, the branches of a parallel step, and judges. A judge gets the project's hooks. A parallel step's own `before` and `after` are for its branches. For shell, gate and score steps, put the command in a step. An [accept step](autonomy.md#the-accept-step) runs checks by name, without an agent: `$MOLA_AGENT` and `$MOLA_OUTPUT_FILE` are empty there.

## Results

| | `before` | `after` |
|---|---|---|
| exit 0 | next hook, then the call | next hook, then the result is accepted |
| exit 1 | the call doesn't start and the step fails | **refused**: the agent tries again, or the step fails if there are no retries left |
| anything else, a timeout, a missing script | the same | **broken**: the step fails at once |

The first hook that doesn't pass ends the list. `after` hooks run only if the call ended [`ok`](calls.md#outcomes).

A broken hook says nothing about the agent's work, so Mola doesn't ask the agent to fix it. **Some tools don't use exit 1**: `make` and `tsc` exit with 2 when they find something. Say that this is a refusal:

```yaml
checks:
  test: {run: "make test || exit 1"}
  types: {run: "npx tsc --noEmit || exit 1"}
```

**A process that a hook leaves running** isn't stopped or waited for. If it still holds the hook's output, as in `npm run dev &`, Mola gives up on that output after 6 seconds and goes by the hook's exit code. Redirect it to avoid the wait: `npm run dev >dev.log 2>&1 &`.

A [pool](pools.md) learns nothing from a call that a `before` hook stopped or whose `after` hook broke. If that ends a parallel step before a branch was chosen, it learns nothing from the other branches that passed either. With `reward: run`, a refusal alone is no loss: the pool learns how the whole run ended, also for the attempts that were refused on the way. With the other rewards, a refused branch of a parallel step earns 0.

The reason for a refusal is the end of what the command printed, up to 4 KB, with [secrets](security.md) replaced. It is saved as the step's error, so `mola memory search` finds it.

### Retries

A refused step is visited again. The agent starts a new session with the same prompt, and a section at the end that says which hook refused and why. `.Last`, `MOLA_LAST_STEP` and `MOLA_LAST_OUTPUT_FILE` are still the step before, not the refused attempt. Whatever the last attempt changed is still there, so a `before` hook that wants a clean checkout refuses every second attempt.

- Every attempt is a visit. It counts towards `max_visits`, `max_steps`, `max_cost_usd` and the objective's budget. `validate` refuses a `max_visits` that is too low for the retries, and warns about a `max_steps` that is too low even on the shortest way through the flow. Leave room there for each retry on longer ways too, or the run ends as `limit`.
- `retries` is per step and hook, for the whole run. A flow that loops back to the step doesn't get new ones.
- `before` hooks run again. `MOLA_HOOK_ATTEMPT` is 2 for the first retry.
- A refused visit has status `refused` in `mola show`. The last one, when no retries are left, has `error`. A parallel step that [runs again after a forbidden change](settings.md#another-try-after-a-forbidden-change) also has `refused`, without any hook. Its worktrees are new then, so `MOLA_HOOK_ATTEMPT` is 1 again.

There are no retries in a parallel step, for branches or the judge.

### Parallel steps

Hooks run for each branch, before scoring, voting or judging. A branch that is refused is a failed candidate, and so is one whose `before` hook fails. If an `after` hook breaks in any branch, the step fails once the others have ended: nobody can say whether that branch was good. A refused judge fails the step.

In a named experiment or with `checkpoint: tracked`, the patch is saved after the hooks, so it includes what they changed. Without `worktree: true`, hooks of different branches run in the same directory at the same time. There, one that writes files can count as a [change by another branch's agent](agent-limits.md#changes-by-something-else).

## Where a hook runs

A hook runs in the directory the agent worked in: the call's workdir, or the branch's worktree. That is where the changes are, and `go test ./...` tests them.

**Its script comes from the project directory**, so an agent in a worktree can't replace it. If `run` starts with a relative path (comments before it don't count), such as `./scripts/check.sh` or `scripts/check.sh`, Mola runs the copy next to `mola.yaml`, not the one in the worktree that the agent may have edited. So a script should use the current directory or `$MOLA_WORKDIR`. One that starts with `cd "$(dirname "$0")/.."` checks the project's own checkout and passes without looking at the agent's work. `gradlew` does the same: use `./gradlew -p "$MOLA_WORKDIR" test`.

Only the first word is replaced. In `sh scripts/check.sh` or `./a.sh && ./b.sh`, `scripts/check.sh` and `./b.sh` come from the workdir; write `"$MOLA_PROJECT/scripts/check.sh"` instead. `mola validate` warns about both mistakes where it can recognize them, and about a script that doesn't exist or that it can't identify.

Hooks get the [variables of every script](templates.md), `MOLA_BRANCH_INDEX` and the others in a parallel step, and:

| Variable | |
|---|---|
| `MOLA_HOOK`, `MOLA_HOOK_ON` | The hook's name, and `before` or `after` |
| `MOLA_HOOK_ATTEMPT` | 1, or more after a refusal |
| `MOLA_AGENT` | The agent, for a pool the one it picked |
| `MOLA_WORKDIR` | The same directory the hook starts in |
| `MOLA_OUTPUT_FILE` | `after`: a file with the agent's answer, with likely secrets replaced. Empty for `before` |

They don't get the agent's own `env`.

## If the files change

An agent that works in the project directory could change the script that checks it. So Mola remembers `mola.yaml`, the flow's file and the scripts that hooks and checks run as they were when it loaded them, and compares them before a run and before each hook:

- **Before the run**, `mola serve` refuses to start it: "config changed since mola started; restart it". The event stays queued.
- **During the run**, the run stops: "changed during the run". It doesn't matter who made the change, so don't edit these files while such a flow is running.

This applies only to flows with hooks. For an agent with [`access`](agent-limits.md), the scripts are also control files: changing one ends the call as `violation`.

The scripts are those in the project directory that a `run` names in one of these ways:

- a relative path as the first word: `./scripts/check.sh`
- a path that starts with `$MOLA_PROJECT/`, `$HOME/` or `~/`, or an absolute one, if it is
  - a command: `make && "$MOLA_PROJECT/scripts/check.sh"`
  - the script of an interpreter, whatever options come first: `python3 -W ignore "$MOLA_PROJECT/check.py"`. For `go run` these are the `.go` files it names.
  - code that an option of the interpreter loads: `node --require "$MOLA_PROJECT/setup.js"`, `awk -f "$MOLA_PROJECT/check.awk"`, `make -f "$MOLA_PROJECT/checks.mk"`
  - an executable file that the command gets as an argument: `./all.sh "$MOLA_PROJECT/scripts/check.sh"`

The command can stand behind others that run it: `env`, `sudo`, `xargs`, `nice`, `time`, `timeout`, `find -exec`, `uv run`, `poetry run`, `pipenv run`, `npx`, `npm exec`, `bundle exec` and the like.

A file that the command only reads, checks or writes may change, as in `grep -q done "$MOLA_PROJECT/notes.md"`, `test -s "$MOLA_PROJECT/report.md"`, `gofmt -l "$MOLA_PROJECT/main.go"` or `bash -n "$MOLA_PROJECT/x.sh"`. So may a settings file that an option names, unless it is executable: `--config`, `--env-file`, `--tsconfig`, `--with-requirements` and the like. So may an executable that a command writes, if Mola can tell: after `>`, `-o`, `--output` or `--out`, and as the last argument of `cp`, `mv`, `ln` or `install`. If a hook builds a program in the project directory another way, or a hook also runs it from there, the next hook finds it changed and stops the run. Build it in the workdir or a temporary directory instead.

A script that is named another way **isn't compared**, and neither is one outside the project directory. `mola validate` warns about these if they lead to something in the project and Mola can't tell what the hook runs:

- a path with another variable or a pattern in it: `"$MOLA_PROJECT/scripts/$MOLA_STEP.sh"`
- a script in a variable that the hook sets, or in a directory that such a variable holds: `S="$MOLA_PROJECT/scripts"; python3 "$S/check.py"`
- a directory of the project in `PATH`: `PATH="$MOLA_PROJECT/bin:$PATH" check`
- a directory or package: `go run "$MOLA_PROJECT/tools/check"`, `python3 -m tools.check`
- a script that isn't executable, as an argument of a command that Mola doesn't know: `pytest "$MOLA_PROJECT/tests/test_api.py"`. A script is a file with an extension such as `.sh` or `.py`, or with `#!` at the start.
- a file or directory where the script would be, after an option that Mola doesn't know: `node --new-option "$MOLA_PROJECT/check"`
- scripts whose names `xargs` or `find` fills in: `find "$MOLA_PROJECT/checks" -name '*.sh' -exec sh {} \;`
- a relative path to a script that isn't the first word: `make && sh scripts/check.sh`
- the same after a `cd` into the project: `cd "$MOLA_PROJECT/scripts" && sh check.sh`

The warnings are a guess from the text of the command. No warning doesn't mean that everything is compared. Mola can't see a script whose name comes from elsewhere, such as a variable that is set outside the hook, and it doesn't look for a command in a variable: `RUN="go run"; $RUN "$MOLA_PROJECT/tools/check"`. To be sure, name the script in one of the ways of the first list.

Mola doesn't follow what a script or command uses in turn: a `Makefile` or config file, the scripts in `package.json` that `npm run` and `bun run` start by name, the modules it imports, the tests. `mola validate` doesn't warn about these either. An agent can make `make test` pass by editing the `Makefile`. List such files under [`protect`](agent-limits.md#fields).

What a `before` hook changes, including commits, isn't held against the agent. Mola records the workspace after those hooks and before the call. Git filters are different: Mola runs only those that it knew when the first agent with limits started, after its `before` hooks. A later `before` hook can't add one to a repository's config, but in a worktree that Mola made it can choose among those that Mola knows. See [Filters](agent-limits.md#filters).

After that agent, Mola creates worktrees with Git hooks off. So what a project needs in a new worktree, such as an install or a link to `.env`, belongs in a `before` hook, not in `post-checkout`. See [New worktrees](agent-limits.md#new-worktrees).

## Checks that a ticket chooses

`check` can be a template, so an event can name the check that decides whether its work is done:

```yaml
after:
  - {name: acceptance, check: "{{ .Event.check }}", retries: 2}
```

`validate` checks its syntax. It can only choose among the `checks` in `mola.yaml`. An unknown name is a broken hook. **An empty one means there is nothing to run**, and the hook leaves no result. For a check that must always run, write its name.

<!-- {% endraw %} -->
