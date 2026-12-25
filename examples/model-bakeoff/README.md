# A pool that finds out which model is better

Three "models" compete for the same small tasks, two at a time, and the pool learns from who wins. One is good at sums and another at words, so it keeps separate counts for each class of task.

It runs offline, with scripts that make the same mistakes each time in place of the models. It needs only `mola`. Start in a copy, so that nothing stays in this repository:

```bash
dir=$(mktemp -d)
cp -R examples/model-bakeoff/. "$dir"
cd "$dir"
mola validate
```

```text
ok: 5 agents, 3 flows
```

## One round

```bash
mola run sums
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

<!-- varies -->

```text
── 1. read (shell) ok → answers  [10ms]
   12 + 30
   2 + 3 * 4
   200 + 47
   100 - 8 / 4

── 2. answers (parallel) ok → report score=1  [68ms]
call: b1 amber · ok  [12ms]
call: b0 birch · ok  [13ms]
   42
   14
   247
   98

── 3. report (shell) ok → done  [8ms]
   branch 0: birch, score 0.5
   branch 1: amber, score 1
   winner: branch 1
```

The step has two branches, and the pool `models` picked a member for each. `scripts/score.sh` compares each answer with `tasks/sums.answers`, and the better one wins. You may see other names, or the same one twice, because the pool draws at random until it has learned something.

## Twenty rounds

```bash
for i in 1 2 3 4 5 6 7 8 9 10; do mola run sums; mola run words; done
mola arms -class sums models
mola arms -class words models
```

<!-- varies -->

```text
POOL    STRATEGY  ARM    PULLS  PENDING  MEAN   POSTERIOR  COST
models  thompson  amber  19     0        0.632  0.619      $0.0000
models  thompson  birch  5      0        0.200  0.286      $0.0000
models  thompson  cedar  4      0        0.250  0.333      $0.0000
POOL    STRATEGY  ARM    PULLS  PENDING  MEAN   POSTERIOR  COST
models  thompson  amber  5      0        0.200  0.286      $0.0000
models  thompson  birch  16     0        0.688  0.667      $0.0000
models  thompson  cedar  5      0        0.200  0.286      $0.0000
```

`amber` gets most of the sums, and `birch` most of the words. **Your numbers will differ**, because the strategy `thompson` keeps trying the others now and then. A few rounds can also favor the wrong one for a while.

- `PULLS` counts branches, so each run adds two. `MEAN` is the share of them that won.
- If the pool picks the same member for both branches, one of them wins and the other loses. So even the best member stays well below 1.
- Without `-class`, `mola arms` adds both classes up, and `amber` and `birch` look about the same. That is what `by_task: true` is for.

## Choose the member yourself

`-pin` makes the pool use one member for this run, for example to compare them on the same task:

```bash
mola run sums -pin models=birch
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
mola run sums -pin models=cedar
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

```text
branch 0: birch, score 0.5
branch 1: birch, score 0.5
winner: branch 0
branch 0: cedar, score 0.75
branch 1: cedar, score 0.75
```

A tie goes to the branch with the lower number. Pinned runs count in `mola arms` too.

## A judge that doesn't see the names

For a question without a right answer, another agent can pick. With `blind: true` it gets the answers by number, without the names of the agents that wrote them:

```bash
mola run slogan
mola show "$(mola runs -n 1 | tail -n 1 | cut -d ' ' -f 1)"
```

```text
── 1. slogans (parallel) ok → report  [69ms]
call: b0 amber · ok  [8ms]
call: b1 birch · ok  [8ms]
call: b2 cedar · ok  [10ms]
call: judge referee · ok  [7ms]
judge: {"winner": 1, "reason": "It says the same in fewer words."}
   Quiet all day. Open all night.

── 2. report (shell) ok → done  [5ms]
   winner: birch
   Quiet all day. Open all night.
```

## What to look at

- [mola.yaml](mola.yaml): the pool with `strategy`, `reward: winner` and `by_task`.
- [flows/sums.yaml](flows/sums.yaml): `count: 2`, `select: best`, `score`, and the `task_class` that every flow with this pool needs.
- [scripts/model.sh](scripts/model.sh): the mistakes. `birch` works out `2 + 3 * 4` from left to right, and `cedar` gets results above 200 wrong.
- [scripts/score.sh](scripts/score.sh): prints one number, the share of right lines.

The counts are in `.mola/`. Delete that directory in the copy to start again from nothing.

## With real agents

Replace `agents` and `harnesses` in `mola.yaml` with this. **From then on, each run sends its prompts to Anthropic and costs money**, for every branch and for the judge.

```yaml
agents:
  amber: {harness: claude-code, model: claude-haiku-5-5, access: none, limits: {usd: 0.05}}
  birch: {harness: claude-code, model: claude-sonnet-5-5, access: none, limits: {usd: 0.10}}
  cedar: {harness: claude-code, model: claude-opus-5-5, access: none, limits: {usd: 0.20}}
  models:
    pool: [amber, birch, cedar]
    strategy: thompson
    reward: winner
    cost_weight: 2            # $0.10 spent takes 0.2 off the reward, so a cheap member that wins is worth more
    by_task: true
  referee: {harness: claude-code, model: claude-opus-5-5, access: none, limits: {usd: 0.20}}
```

- **These tasks are too easy for real models.** If both branches get everything right, the lower number wins, and the pool learns nothing about the models. Take tasks from your own work on which they differ.
- Make the project a Git repository first. Mola needs it to see that an agent with `access: none` changed nothing, and `mola validate` warns without it.
- Put `limits: {max_cost_usd: 0.50}` into each flow before you run it in a loop. That limit is checked after a step, so one run can end above it.
- For agents that write code, add `worktree: true`, so that each branch works in its own copy, and use your tests as the score.

More: [Agent pools](../../docs/pools.md) and [Parallel steps and votes](../../docs/parallel.md).
