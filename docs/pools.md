---
title: Agent pools
parent: Guides
nav_order: 11
---
# Agent pools

A pool is an agent that stands for several others. Each run gets one member, and Mola learns from the results which member to pick more often. Use it when you don't know which model or CLI is best for a task that you run many times.

<!-- file: mola.yaml -->

```yaml
# mola.yaml
agents:
  fixer-opus:   {harness: claude-code, model: claude-opus-5-5, access: edit}
  fixer-sonnet: {harness: claude-code, model: claude-sonnet-5-5, access: edit}
  fixer:
    pool: [fixer-opus, fixer-sonnet]
```

A flow uses `agent: fixer` like any other agent. Later steps find the member that ran in `.Steps.<id>.Agent`, and the member's CLI gets its own name as `MOLA_AGENT`. `mola arms` shows what the pool has learned. It calls a member an arm.

## Watch a pool learn

This demo is offline. Start it in a clone of the repository. Its pool has two members, and the flow's gate passes only for one of them, `dry2`. So **the runs that pick `dry` fail on purpose**.

```bash
dir=$(mktemp -d)
cp -R examples/starter/. "$dir"
cd "$dir"
for i in $(seq 20); do
  mola run bandit-demo
done
mola arms dry-pool
```

```text
POOL      STRATEGY  ARM   PULLS  PENDING  MEAN   POSTERIOR  COST
dry-pool  thompson  dry   1      0        0.000  0.333      $0.0000
dry-pool  thompson  dry2  19     0        1.000  0.952      $0.0000
```

Your counts will differ, because the pool tries members at random to some degree. [examples/model-bakeoff](https://github.com/mlloyd5/mola/tree/main/examples/model-bakeoff) is a longer offline example.

| Column | Meaning |
|---|---|
| `PULLS` | Results that count |
| `PENDING` | Runs still going, without a result |
| `MEAN` | Average reward. With the default reward it is the share of runs that succeeded |
| `POSTERIOR` | Only for `thompson`: the estimate it works with. It starts at 0.5 and moves to the mean as results come in |
| `COST` | What the member's calls cost, also in runs without a result. Unknown costs are missing |

`mola arms` without a name lists all pools. The dashboard has them on screen `9`.

## Settings

| Key | Default | Meaning |
|---|---|---|
| `pool` | | The members: names of other agents. A pool can't be in a pool |
| `strategy` | `thompson` | How to pick, see below |
| `epsilon` | 0 | For `epsilon`: how often to pick at random, from 0 to 1. Other strategies ignore it, and `mola validate` says so |
| `sticky` | `true` | One member for the whole run. `false` picks again on each visit of a step |
| `reward` | `run` | What counts as success, see [Rewards](#rewards) |
| `reward_objective` | | For `reward: score`: the score step to use |
| `reward_range` | `[0, 1]` | For `score`, `verified` and `improvement`: the scores that are worth 0 and 1 |
| `cost_weight` | 0 | Reward to subtract for each dollar spent |
| `min_pulls` | 1 | Try each member until it has this many results, in the order of the list. After [runs without a result](#runs-without-a-result) it waits longer for its next try |
| `by_task` | `false` | Learn separately for each `task_class`, see [Task classes](#task-classes) |

Model, limits, `access`, `env`, `timeout` and everything else belong to the members. Setting them on the pool is an error.

| Strategy | Picks |
|---|---|
| `thompson` | At random, in proportion to how likely each member is to be the best. It explores less as it gets surer. A good default |
| `ucb` | The highest mean plus a bonus for members that were tried less often |
| `epsilon` | The highest mean, except for a share of `epsilon` at random. With `epsilon` left out or 0 it never explores after `min_pulls`; `mola validate` warns if it is left out. Of members with the same mean it picks the first in the list, or the one tried least often if one of them had a [run without a result](#runs-without-a-result). A member without any result counts as 0, or as the worst of the others if that is lower |
| `round_robin` | The member that was tried least often. It learns nothing, and is good for an even comparison |

A pool doesn't retry. If the member it picked fails, the step fails.

## Force a member

`-pin` picks the member for one run you start by hand. Repeat it for other pools:

```bash
mola run fix -pin fixer=fixer-opus
```

It applies to every use of the pool in that run, also in parallel branches. The result counts like any other, so pinning is a way to try a new member first. The name must be a member of that pool.

`examples/starter` has a pool `assistant` of Pi and OpenCode. **These commands call real models, send them your prompt and can cost money.** Install and sign in to the CLI first:

```bash
mola run ask -pin assistant=pi -set task="Explain a git worktree"
mola run ask -pin assistant=opencode -set task="Explain a git worktree"
mola show <run-id>
```

If you always want the same CLI, don't use a pool. Change the agent's `harness`.

## Rewards

The reward is a number, normally from 0 to 1. Not every one makes sense everywhere, and `mola validate` refuses the others:

| `reward` | Pays | Prompt step | Parallel branch | Judge |
|---|---|---|---|---|
| `run` | 1 if the run succeeded, otherwise 0 | yes | yes | yes |
| `score` | The score, scaled by `reward_range` | yes | with `select: best` and no `reward_objective` | yes |
| `winner` | 1 for the winning branch of a successful run, otherwise 0 | no | with `best`, `vote` or `judge` | no |
| `promoted` | 1 for a winner that is promoted | no | in a [named experiment](experiments.md#named-experiments) | no |
| `verified` | The winner's measured score, scaled, once it is promoted | no | with `measure_seed: true` | no |
| `improvement` | How much the winner's measured score beats the baseline, divided by the width of `reward_range`, once it is promoted | no | with `measure_seed: true` | no |

- **`score` in a prompt step** takes the best score of the flow's score step. If more than one score step ran, name one in `reward_objective`. If the step didn't run, or the choice isn't clear, the run gives no result. `mola validate` warns if `reward_objective` names no score step.
- **`score` in a branch** takes the branch's own score, whether it won or not. A failed branch gets 0.
- **`promoted`, `verified` and `improvement`** pay 0 to losers at once. The winner's result stays open until you promote it, and doesn't count before that, not even as a try. So `min_pulls` keeps picking a member that only wins, unless one of its runs ended without a result.

`reward_range: [0, 200]` turns a score of 50 into 0.25. When lower scores are better, it is 0.75. Scores outside the range count as its nearest end. Without a range, any score above 1 is worth 1, so **set one if your scores aren't between 0 and 1**.

### Prefer a cheaper member

```yaml
  quick:
    pool: [quick-opus, quick-sonnet, quick-haiku]
    reward: winner
    cost_weight: 2          # $0.10 costs 0.2 of the reward
```

The reward goes down by `cost_weight` times what the member's calls cost, and can become negative. **If the cost of a call isn't known, there is no result.** Custom commands never report a cost, and Codex and Antigravity need [`prices`](vendors.md#prices). Leave `cost_weight` out for pools with such members. `mola validate` warns about them.

### One result for each run

With `reward: run`, a member gets one result for each run, however often the run used it. So does any pool in a prompt step. In parallel branches, every other reward counts each branch separately.

## Pools in branches

Each branch that names a pool picks its own member, whatever `sticky` says. So `count: 2` can pick the same member twice:

<!-- file: mola.yaml -->

```yaml
agents:
  small: {harness: small}
  large: {harness: large}
  writer:
    pool: [small, large]
    reward: winner
harnesses:
  small: {command: [sh, -c, "cat >/dev/null; echo short"]}
  large: {command: [sh, -c, "cat >/dev/null; echo a longer answer"]}
```

<!-- file: flows/compete.yaml -->

```yaml
# flows/compete.yaml
steps:
  attempts:
    parallel:
      agent: writer
      count: 2
      prompt: Explain worktrees.
      select: best
      score: wc -c < "$MOLA_BRANCH_OUTPUT_FILE"
```

After 12 runs:

```text
POOL    STRATEGY  ARM    PULLS  PENDING  MEAN   POSTERIOR  COST
writer  thompson  small  3      0        0.000  0.200      $0.0000
writer  thompson  large  21     0        0.571  0.565      $0.0000
```

`large` won all 12, but its mean is 0.571: when both branches pick it, one of them loses. With `winner`, compare members with each other, not with 1.

To have each member once, list them as `branches` instead. Calls that name an agent directly don't teach a pool anything.

## Task classes

A member can be good at one kind of task and bad at another. Give each flow a `task_class`, and set `by_task` on the pool:

```yaml
# mola.yaml
  sorted:
    pool: [small, large]
    by_task: true
```

```yaml
# flows/parser.yaml
task_class: parser
```

Every flow that uses the pool then needs a `task_class`. In this example `large` is right for `parser` and `small` for `docs`, after 10 runs of each:

```bash
mola arms sorted
mola arms -class parser sorted
```

```text
POOL    STRATEGY  ARM    PULLS  PENDING  MEAN   POSTERIOR  COST
sorted  thompson  small  10     0        0.900  0.833      $0.0000
sorted  thompson  large  10     0        0.900  0.833      $0.0000

POOL    STRATEGY  ARM    PULLS  PENDING  MEAN   POSTERIOR  COST
sorted  thompson  small  1      0        0.000  0.333      $0.0000
sorted  thompson  large  9      0        1.000  0.909      $0.0000
```

Without `-class`, `mola arms` and the dashboard add all classes up, which hides the difference. A flow can also have `constraints`, a list of sentences. Both are saved with the run and passed on by [`mola handoff`](experiments.md#hand-over-to-another-run). Mola doesn't check that the constraints are kept.

## Test without teaching

To measure your agents without changing what the pools know, set `holdout: true` at the top of a flow:

```yaml
holdout: true
steps:
  a: {agent: fixer, prompt: "..."}
```

The pool still picks a member, and calls and costs are recorded. The run doesn't count in the pool, and `mola arms` leaves its cost out too. Holdout runs are also hidden from the agents of other runs, as [Memory](memory.md#what-is-left-out) describes. A holdout flow can't have a named experiment.

## Runs without a result

These leave no result, only the cost:

- Runs that you stopped, or that ended at `max_duration`, and runs in which an agent or score command timed out.
- Calls that a [`before` hook](hooks.md#results) stopped, or whose `after` hook was broken. If that ends a parallel step before a branch was chosen, its other branches don't count either.
- Calls of unknown cost in a pool with `cost_weight`.
- Holdout runs.
- Runs that the [daily cap](settings.md#the-daily-cap) ended.

Any other run that doesn't succeed counts as a loss with `reward: run`. That includes a run that ended as `limit` at `max_steps` or `max_cost_usd`.

What an `after` hook refused does count. With `reward: run` a refusal alone is no loss: the pool learns how the whole run ended, also for the attempts that were refused on the way. With the other rewards, a refused branch of a parallel step earns 0.

**A run without a result still counts as a try**, unless it was a holdout run or the member waits for a promotion. `ucb` and `round_robin` go by tries. `min_pulls` waits for results, but after one run without a result a member gets its next turn only when the others had 2 tries, then 4, 8 and so on. So a member that timed out once gets another chance, and in a prompt step one that times out every time doesn't keep the pool from the others.

In a parallel step such a member can still block the pool: one timeout leaves the whole run without a result, for the other members too. Nor does a pool learn that the member is bad, so `thompson` can go on picking it. If `mola arms` shows no pulls for a member after several runs, look at `mola calls <run-id>`. Then fix the member, or take it out of the list.

Mola keeps the results by the pool's name. It doesn't reinterpret old ones when you change `reward`, a member's model or the task. Use a new pool name for that.
