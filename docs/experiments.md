---
title: Experiments and promotion
parent: Guides
nav_order: 12
---
# Experiments and promotion

An experiment lets several agents compete to improve something you can measure, and carries an accepted improvement into the next run. Mola keeps every attempt as a patch and remembers which one is the baseline. **Promoting an attempt changes only Mola's baseline, in `.mola/mola.db`.** It never changes your files, a Git branch or a remote.

On this page: [two rounds offline](#two-rounds-offline), [every attempt of a run](#every-attempt-of-a-run), [checkpoints](#checkpoints), [named experiments](#named-experiments), [measured decisions](#measured-decisions), [rollback](#roll-back), [handing over](#hand-over-to-another-run), [your own project](#your-own-optimization-project).

## Two rounds offline

Two scripted workers each edit the file `value.txt` in their own Git worktree. One adds 1, the other adds 2, and the higher number wins. Worktrees need a Git repository with a commit, so make a disposable one. In a clone of the Mola repository:

```bash
demo=$(mktemp -d)
cp -R examples/experiment/. "$demo/" && cd "$demo"
git init -q && git add .
git -c user.name=Demo -c user.email=demo@example.invalid commit -qm seed
mola run improve
```

```text
20261225-091848-a676a4  improve  succeeded  steps=1  cost=$0.0000
```

Warnings that say `keeping worktree` are normal here: Mola doesn't delete a worktree with uncommitted edits. Look at the two candidates with the run ID from that line:

```bash
mola experiments <run-id>
```

```text
    "seq": 1,
    "index": 1,
    "winner": true,
    "agent": "double-step",
    "score": 2,
```

The second branch won with 2. **Winning doesn't make it the baseline.** That is a decision of yours:

```bash
mola promote <run-id> 1
mola run improve
mola experiments -name counter
```

```text
accepted 20261225-091848-a676a4:1:1 for counter (score 2)
```

The `1` is `seq`, the number of the step in the run. It isn't the index of the branch: Mola always takes the step's winner.

The second run starts from the accepted patch:

| Round | Starts from | Scores | Baseline afterwards |
|---|---|---|---|
| 1 | 0 | 1 and 2 | 2, after you promoted it |
| 2 | 2 | 3 and 4 | still 2, until you promote again |

`cat value.txt` still prints 0. To see the diff before you decide, open `mola ui`, press `8`, select the winner and press `d`. There you can also promote with `p`, then `y`.

## Every attempt of a run

`mola experiments <run-id>` prints all branches of all parallel steps of a run as JSON, also those that lost or failed. It works for every parallel step, not only for named experiments. A run without one gives `[]`.

Each record has the agent, harness and model, the output or error, the score, and the cost of that branch. The cost of a judge belongs to the step. For a branch with its own worktree there is also:

- `worktree`, `branch`, `base_commit` and `head_commit`: where it worked, and from which commit
- `checkout_state`: `clean`, `dirty` or `unverified` when the step ended. It doesn't say whether the directory still exists
- `patch` and `patch_sha256`, if the step saves checkpoints

**`head_commit` doesn't include uncommitted edits.** Look into a dirty worktree before you delete it. What Mola keeps and removes is in [Worktrees](worktrees.md).

## Checkpoints

With `checkpoint: tracked`, Mola saves each branch's change as a Git patch, after the agent and its hooks and before the score:

```yaml
parallel:
  worktree: true          # required
  checkpoint: tracked     # off by default
```

The patch, such as `001-attempt-b1.patch` in the run directory, holds everything that differs from the commit the branch started from: edits, commits by the agent, and new files that were staged.

**Not in the patch:** files that Git ignores, the content of submodules, and what was staged and what wasn't. So it doesn't hold installed dependencies or build output.

Mola refuses some checkpoints. The branch then fails before it is scored, no patch is written, and its worktree stays:

| Reason | Message |
|---|---|
| New files that nobody staged, since they would be missing from the patch | `untracked files: explicitly stage intended new files before checkpointing` |
| A path that usually holds credentials was changed or deleted, such as `.env*`, `*.pem`, `*.key`, `.npmrc`, `.ssh/` or `.aws/` | `refusing checkpoint of sensitive path ".env.local"` |
| The patch has a [likely secret](security.md#secrets-in-saved-data) in it, even in a line that was removed or is only context | `refusing checkpoint: patch contains github-token in a/a.txt b/a.txt` |
| The patch, or a list of files that Git makes for it, is over 16 MiB | `refusing checkpoint: git output exceeds 16 MiB` |
| There are unresolved merge conflicts | `resolve conflicts before checkpointing` |
| A changed file needs a [Git filter](agent-limits.md#filters) that Mola didn't know before the first agent with limits started | `a.bin needs the Git filter lfs, which is turned off, ...` |

Mola looks for secrets in each hunk of the patch by itself, so it can miss a credential of several lines that is only partly in the patch.

Mola also refuses paths under `.mola/` and `.beads/`. It never stages anything itself. Tell the agent to `git add` its new files, or let a hook do it:

```yaml
after:
  - {name: stage, run: git add -A}
```

Patches can hold anything that is in your code. Mola writes them so that only you can read them.

### Replay a patch

Check the file against `patch_sha256`, then apply it in a fresh checkout of `base_commit`:

```bash
shasum -a 256 /path/to/file.patch
git worktree add ../replay <base_commit>
cd ../replay
git apply --check /path/to/file.patch
git apply --index /path/to/file.patch
```

This is also how you bring an accepted baseline into your own Git branch. `mola experiments` prints its `patch` and `base_commit`. An empty patch needs no applying.

## Named experiments

A name turns a parallel step into an experiment that goes on over many runs:

```yaml
steps:
  attempt:
    parallel:
      experiment: parser-speed
      worktree: true
      checkpoint: tracked
      branches: [{agent: writer-a}, {agent: writer-b}]
      prompt: Improve parser throughput without changing the API.
      select: best
      score: ./measure-throughput
      verify: go test ./...
```

`worktree`, `checkpoint: tracked`, `select: best`, `score` and `verify` are all required. A name belongs to one step of one flow in a project.

| Command | What it does |
|---|---|
| `mola experiments` | Lists all experiments and their baselines |
| `mola experiments -name parser-speed` | Shows every attempt, over all runs |
| `mola experiments -history parser-speed` | Shows decisions, baselines and measurements |
| `mola promote <run-id> <seq>` | [Promotes](#what-promote-checks) a winner |

### Where each run starts

The first run fixes the starting commit, called the seed. Every later run starts from **that commit plus the accepted patch**, not from your latest commit. The patch is cumulative. If your code has moved on, start an experiment with a new name.

**With Git LFS, commit `.gitattributes` before the experiment.** If a patch adds both an LFS rule and the first file for it, the next round gets an LFS pointer instead of the file.

The agents get `MOLA_EXPERIMENT`, `MOLA_PARENT_ATTEMPT` and `MOLA_BASELINE_SCORE`, and prompts can use `.Branch.Experiment`, `.Branch.Parent` and `.Branch.BaselineScore`. Before the first promotion there is no parent, and no score either unless you [measure the seed](#measured-decisions).

### What promote checks

`mola promote` accepts the winner of a successful run only if all of this holds. The word in brackets is the `stage` that a refusal has in `-history`.

1. The baseline is the same as when the run started (`baseline`). If two runs start from one baseline, only one can be promoted.
2. The flow still defines the experiment the same way (`definition`).
3. The score is strictly better than the baseline's (`improvement`). The very first one has nothing to beat, unless you measure the seed.
4. The patch is unchanged since it was saved, isn't empty, and isn't the current baseline (`checkpoint`).
5. `verify` exits with 0 (`verification`).
6. The score meets `threshold`, if there is one (`threshold`).

`verify` runs with `sh -c` in a temporary clone of the seed with the patch applied. The clone has only committed files, so **installed dependencies such as `node_modules` aren't there**. The only [Git filters](agent-limits.md#filters) there are those in your own Git config. The command isn't a template, gets none of Mola's variables about the run, and is stopped after the step's `timeout`, 30 minutes by default. It isn't a sandbox either: it runs code that an agent wrote, as you.

By default the score that counts is the one from the run. Use `verify` for correctness, and [measure again](#measured-decisions) if scores vary.

### What can't change

An experiment is bound to its flow, step, repository and directory, to `minimize`, `score`, `verify` and `threshold`, and to the settings for measuring below. After a change to one of them the next run fails:

```text
experiment "counter" is bound to a different flow, step, checkout or evaluator; use a new name
```

If `score` names an [attached repo](worktrees.md), the path of that repo is part of the definition too. Prompts and agents may change. Mola saves a hash of both with each attempt, the agent's without its `env`. It can't see a change in a script that `score` calls, in your tools or in the machine. Take a new name when the benchmark changes, or [declare its files](#measured-decisions).

All branches share one `workdir`, set on the parallel block. If an agent has a `workdir` of its own, the block needs one too.

Keep `.mola/` and the Git repository together. Without the database, the patch or the starting commit, an experiment can't go on.

## Measured decisions

Scores that vary from one run to the next can make luck look like progress. With `measure_seed: true`, Mola measures the seed and each winner three times in fresh clones, and compares the medians. Add this second flow to the demo project:

```yaml
# flows/auto.yaml
description: Improve a counter with measured automatic promotion
steps:
  attempt:
    parallel:
      experiment: autonomous-counter
      worktree: true
      checkpoint: tracked
      branches: [{agent: increment}, {agent: double-step}]
      prompt: Improve the counter.
      select: best
      score: cat value.txt
      verify: 'test "$(cat value.txt)" -gt 0'
      measure_seed: true
      evaluation_version: counter-v1
      min_improvement: 1
      require_separation: true
      auto_promote: true
```

```bash
for i in 1 2 3 4 5; do mola run auto; done
mola experiments -history autonomous-counter
```

Each run ends with a line such as `msg="baseline promoted" experiment=autonomous-counter ... score=2`. The baseline goes from 0 to 2, 4, 6, 8 and 10:

```text
  "changes": [
    {
      "generation": 1,
      "previous": "",
      "accepted": "20261225-091858-fd4f73:1:1",
      "action": "promote",
...
  "measurements": [
    {
      "attempt": "",
      "median": 0,
...
      "attempt": "20261225-091858-fd4f73:1:1",
      "median": 2,
```

| Key | Meaning |
|---|---|
| `measure_seed` | Measure the seed before the first run's workers start, and each winner when it is promoted. `score` must then work by itself: no template, and none of Mola's `MOLA_` variables |
| `evaluation_version` | A label of yours for the task, tools and machine. Change it together with the experiment's name when one of them changes |
| `min_improvement` | How much better the median must be, in units of the score |
| `require_separation` | The worst of the three new samples must beat the best of the baseline's three. This is cautious, but not a test of significance |
| `evaluation_files` | Tracked files or directories, relative to the top of the Git repository, that no attempt may change, such as the benchmark and its tests |
| `evaluation_inputs` | Single files outside the attempt, relative to the project directory or absolute. If the content of one changes, the experiment's definition has changed |
| `auto_promote` | Promote without asking. Needs `measure_seed` and `evaluation_version` |

The branch scores still decide who wins. The measurement decides whether the winner is accepted, and `-history` then shows `measurement` or `separation` as the stage of a refusal.

**With `auto_promote`, a run can succeed without a promotion.** Mola promotes after the run has ended, looks only at the last visit of each step, and logs `baseline not promoted` with the reason if a check fails. The time this takes isn't covered by the flow's `max_duration`. Look at `reviews` in the history. One that stays `pending` was interrupted, and Mola doesn't repeat it.

Leave `auto_promote` out until you trust the benchmark. `evaluation_files` protects only what you list. An agent can still change code that the benchmark depends on, and get a good number for the wrong reason.

### Share a machine

Measurements that run at the same time disturb each other. Within one state directory, Mola runs them one after the other. For several projects on one machine, give all of them the same lock file:

```yaml
settings:
  measurement_lock: /path/to/measure.lock
```

The path must be absolute, and its directory must exist. The lock covers only these measurements. The scores during a run and other programs still run whenever they like. A measurement waits for the lock for up to the step's `timeout`.

## Roll back

Go back to an attempt that was promoted before, or to the seed:

```bash
mola rollback autonomous-counter <attempt-id>
mola rollback autonomous-counter seed
```

An attempt ID looks like `20261225-091858-fd4f73:1:1`: run, step and branch. You find it under `accepted` in the history.

Mola runs `verify` on the target first. In this demo it wants a positive value, so the seed is refused:

```text
mola: autonomous-counter stays as it is, because its seed can't be verified: verify exited 1 and printed nothing
```

If the command prints something, the message ends with that. A rollback adds an entry to the history and deletes nothing. Attempts that were based on the baseline you left can't be promoted any more, even if you return to it. What a [pool](pools.md#rewards) has learned stays.

## Hand over to another run

`mola handoff` packs what another run needs to know into an event:

```bash
mola handoff <run-id> > handoff.json
mola run <next-flow> -event handoff.json
```

The flow finds it in `.Event.handoff`: the first flow's description, `constraints` and `task_class`, the attempts with their scores and patch hashes, promotion decisions, current baselines, and what is left of an [objective budget](cost.md#limits-for-a-piece-of-work). The run must have ended.

It leaves out the event, prompts, answers, errors, paths and patches. **So it is no backup.** To go on with an experiment you need the project with its `.mola/` and Git repository. Descriptions and constraints are copied as you wrote them: read the file before you give it to someone else.

If the next flow has `objective_fields`, add them with `-set`.

## Your own optimization project

You need a Git repository, a benchmark that prints a number, and tests that don't depend on the benchmark. This example is for a Go project. **It calls real models, sends them your code and costs money.**

<!-- file: mola.yaml -->

```yaml
# mola.yaml
settings:
  workspace: {retention: all}          # keep all worktrees while you learn how it works
  limits: {max_steps: 10, max_cost_usd: 5, max_duration: 2h}
agents:
  sonnet-coder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["go test *", "git add *"]
    limits: {usd: 2}
    timeout: 15m
  opus-coder:
    harness: claude-code
    model: claude-opus-5-5
    access: edit
    commands: ["go test *", "git add *"]
    limits: {usd: 2}
    timeout: 15m
  optimizer:
    pool: [sonnet-coder, opus-coder]
    reward: improvement
    reward_range: [0, 100]
    by_task: true
```

<!-- file: flows/optimize.yaml -->

```yaml
# flows/optimize.yaml
description: Improve application throughput
task_class: performance
constraints:
  - Preserve the public API
  - All tests must pass
steps:
  optimize:
    parallel:
      experiment: application-throughput-v1
      worktree: true
      checkpoint: tracked
      agent: optimizer
      count: 2
      prompt_file: prompts/optimize.md.tmpl
      select: best
      score: sh scripts/benchmark.sh
      verify: go test ./...
      measure_seed: true
      evaluation_version: v1
      evaluation_files: [scripts/benchmark.sh]
```

<!-- {% raw %} -->

<!-- file: prompts/optimize.md.tmpl -->

```text
Improve application throughput. The accepted score is {{ .Branch.BaselineScore }}.
Preserve the public API. Do not change tests, benchmarks or fixtures.
Work only in this checkout. Stage new source files with git add.
Do not commit or push. Say what you changed and why it should help.
```

<!-- {% endraw %} -->

That last file is `prompts/optimize.md.tmpl`. Then:

1. Write `scripts/benchmark.sh`. It has to work on the untouched commit and on every attempt, exit with something other than 0 if it fails, and end with a number or `{"score": 1245.7}`. Higher is better. For latency, add `minimize: true` to the parallel block.
2. Set `reward_range` to the size of improvement you expect. With `[0, 100]`, a gain of 30 is worth 0.3 to the pool.
3. Add your test files and fixtures to `evaluation_files`. `constraints` are only notes that Mola saves. Nothing enforces them.
4. Put `.mola/` into `.gitignore`, and **commit everything**: the config, prompt, benchmark and tests. Worktrees and clones have only committed files.

```bash
mola validate
mola run optimize
mola experiments -name application-throughput-v1
mola promote <run-id> 1
```

`count: 2` can pick the same member twice. For one attempt by each, replace `agent` and `count` with `branches: [{agent: sonnet-coder}, {agent: opus-coder}]`. The pool then learns nothing from them.

Pi and OpenCode agents work too, but Mola can't limit what they may do: see [Agents and harnesses](agents.md). A worktree separates files, not logins or processes. Read [Security](security.md#before-you-run-it-unattended) and [Cost](cost.md) before you let this run unattended.
