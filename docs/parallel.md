---
title: Parallel steps and votes
parent: Guides
nav_order: 10
---
# Parallel steps and votes

A parallel step gives one task to several agents at once and then decides what to do with the answers: keep them all, take the best score, count votes, or ask a judge. Use it to compare agents, to get several attempts, or to classify something more reliably than one agent would.

Try it offline, in a clone of the repository:

```bash
dir=$(mktemp -d)
cp -R examples/starter/. "$dir"
cd "$dir"
mola run best-of-n
mola show <run-id>
```

`mola run` prints the run ID first. The longest answer wins in this example:

```text
── 1. attempts (parallel) ok → report score=57  [226ms]
call: b2 dry · ok  [2ms]
call: b0 dry · ok  [1ms]
call: b1 dry2 · ok  [1ms]
   Attempt 2 by dry: a much longer and more thorough answer.

── 2. report (shell) ok → done  [5ms]
   winner: branch 2 (dry), score 57
   output: Attempt 2 by dry: a much longer and more thorough answer.
```

`b2` is the branch with index 2. A branch here is one attempt of the step, not a branch in Git.

On this page: [branches](#branches), [choosing a winner](#choosing-a-winner), [votes on fields](#votes-on-fields), [worktrees](#worktrees), [what later steps see](#what-later-steps-see), [failed branches](#failed-branches), [cost and time](#cost-and-time).

## Branches

List the branches, give a `count`, or both. This project calls no model, because `echo` agents answer with their own prompt. All examples below run with it:

<!-- file: mola.yaml -->

```yaml
# mola.yaml
agents:
  haiku: {harness: echo}
  sonnet: {harness: echo}
  opus: {harness: echo}
```

For real answers, use `{harness: claude-code, model: claude-haiku-5-5, access: read}` and so on. **Every branch is then a paid call.**

<!-- {% raw %} -->

<!-- file: flows/ideas.yaml -->

```yaml
# flows/ideas.yaml
steps:
  ideas:
    parallel:
      branches:
        - {agent: sonnet}
        - {agent: opus, prompt: "Find an unusual idea for: {{ .Event.task }}"}
      count: 3
      agent: haiku
      prompt: "Idea {{ .Branch.Index }} for: {{ .Event.task }}"
      concurrency: 2
```

- `branches` is a list. Each can set `agent`, `prompt` or `prompt_file`, and `workdir`. What a branch leaves out comes from the parallel block.
- `count` is the number of branches. If it is more than the list has, the rest are filled up with the defaults. Here branch 2 is a `haiku`. A `count` below the length of the list is an error.
- `concurrency` is how many run at once. 0, the default, means all.
- The prompt sees `.Branch.Index` (from 0), `.Branch.Agent`, `.Branch.Workdir` and `.Branch.Branch`, the name of the Git branch if the step uses worktrees.

The agents also get `MOLA_BRANCH_INDEX`, `MOLA_BRANCH_WORKDIR` and `MOLA_BRANCH` in their environment. All branches of one step see the same event and earlier steps, but not each other's answers.

An agent can be a [pool](pools.md#pools-in-branches). Each branch then picks its own member. A prompt sees the pool's name in `.Branch.Agent`, since the member is recorded after the call.

## Choosing a winner

`select` says what happens to the answers.

| `select` | The step's output | Winner |
|---|---|---|
| `all` (default) | A JSON array of all branches | None |
| `best` | The answer with the best score | The highest score, or the lowest with `minimize: true` |
| `vote` | The most common answer, or one value for each field | The first branch that gave it |
| `judge` | The answer that the judge picked | The judge's choice |

### all

Keep everything, and let a later step use it:

```yaml
steps:
  ideas:
    parallel:
      branches: [{agent: sonnet}, {agent: opus}]
      prompt: "Idea {{ .Branch.Index }} from {{ .Branch.Agent }} for: {{ .Event.task }}"
    next: list
  list:
    shell: |
      {{ range .Steps.ideas.Branches }}
      printf '%s\n' {{ printf "%d %s: %s" .Index .Agent .Output | quote }}
      {{ end }}
```

```text
── 2. list (shell) ok → done  [6ms]
   0 sonnet: Idea 0 from sonnet for: faster tests
   1 opus: Idea 1 from opus for: faster tests
```

`quote` matters: an agent's answer must never become part of a shell command.

### best

`score` is a command that runs for each branch, in the branch's workdir. The last line it prints must be a number or `{"score": 12.5}`.

```yaml
steps:
  attempts:
    parallel:
      agent: sonnet
      count: 3
      prompt: "{{ if eq .Branch.Index 1 }}A longer answer{{ else }}Answer{{ end }} {{ .Branch.Index }}"
      select: best
      score: wc -c < "$MOLA_BRANCH_OUTPUT_FILE"
      threshold: 10
```

```text
── 1. attempts (parallel) ok → done score=17  [42ms]
...
   A longer answer 1
```

- `score` is a template and runs with `sh -c`. It gets the branch variables above, and `MOLA_BRANCH_OUTPUT_FILE` with the answer. Likely secrets in that file are replaced.
- A tie goes to the lowest index.
- `threshold` is the least that the best score has to reach, or the most with `minimize: true`. If it doesn't, the step fails, and with it the run.
- A score command that exits with anything but 0, or prints no number, makes that branch a failed one.

To score code, use `worktree: true` and a benchmark or test suite. To carry the winner into the next run, use a [named experiment](experiments.md).

### vote

Take the most common answer. This suits short answers from a fixed set:

```yaml
steps:
  kind:
    parallel:
      branches:
        - {agent: haiku, prompt: bug}
        - {agent: sonnet, prompt: bug}
        - {agent: opus, prompt: feature}
      select: vote
    next: show
  show:
    shell: |
      printf '%s\n' {{ printf "%s, agreement %.2f, first by branch %d" .Steps.kind.Output .Steps.kind.Agreement .Steps.kind.Winner | quote }}
```

```text
bug, agreement 0.67, first by branch 0
```

Answers that are JSON are compared by their content, so spaces and the order of keys don't matter. With `output: json` on the step, text or a code fence around the JSON is ignored. Other text has to be the same letter for letter, apart from space at the ends. A tie goes to the answer of the lowest index.

`quorum` is how many branches must agree. See [quorum and else](#quorum-and-else).

### judge

Another agent reads all successful answers and picks one:

```yaml
steps:
  answers:
    parallel:
      branches: [{agent: haiku}, {agent: sonnet}]
      prompt: "Answer {{ .Branch.Index }} by {{ .Branch.Agent }}"
      select: judge
      judge: opus
      blind: true
      judge_prompt: |
        {{ range .Candidates }}{{ .Index }}: {{ .Output }} (by "{{ .Agent }}")
        {{ end }}
        {"winner": 1, "reason": "offline"}
```

```text
call: judge opus · ok  [1ms]
judge: 0: Answer 0 by haiku (by "")?1: Answer 1 by sonnet (by "")??{"winner": 1, "reason": "offline"}?
   Answer 1 by sonnet
```

- Leave `judge_prompt` out to use Mola's own, which shows the candidates and asks for `{"winner": <index>, "reason": "..."}`. This one ends with a fixed reply only so that the example works with `echo`.
- Your own `judge_prompt` must make the judge answer with JSON that has a number in `winner`: the index of a successful branch. Any other reply fails the step.
- `blind: true` gives the judge only the index and the answer, not the agent, cost or paths. It doesn't look for names inside the answers, as this output shows.
- The judge doesn't see the task unless your `judge_prompt` contains it. Mola's own prompt shows only the answers. If the task matters for the choice, write `{{ .Event.task }}` into a prompt of your own.
- `mola show` prints the judge's reply.

## Votes on fields

To classify something along several axes, ask for a JSON object and list its fields in `vote_fields`. Each field gets its own vote:

```yaml
steps:
  size:
    parallel:
      branches:
        - {agent: haiku, prompt: '{"effort": "easy", "scope": "narrow"}'}
        - {agent: sonnet, prompt: '{"effort": "Easy", "scope": "broad"}'}
        - {agent: opus, prompt: '{"effort": "hard", "scope": "narrow"}'}
      select: vote
      vote_fields: [effort, scope]
      quorum: 2
    output: json
    next: agreed
    else: split
  agreed:
    shell: |
      printf '%s\n' {{ printf "effort %v, scope %v, winner %d, agreement %.2f" .Steps.size.JSON.effort .Steps.size.JSON.scope .Steps.size.Winner .Steps.size.Agreement | quote }}
  split:
    shell: |
      {{ range $field, $vote := .Steps.size.Votes }}
      printf '%s\n' {{ printf "%s: %d of %d" $field $vote.Count $vote.Total | quote }}
      {{ end }}
```

```text
effort easy, scope narrow, winner 0, agreement 0.67
```

The output is one object with the winning value of each field, even if no single branch gave that combination.

- Text is compared without regard to case and to spaces at the ends. The verdict uses the most common spelling, so apply `lower` before you compare it in a gate.
- A branch whose reply isn't a JSON object, or that leaves a field out or sets it to `null`, votes for nothing there. It still counts in the total.
- `.Winner` is the first branch that agrees with the verdict on every field, or -1 if none does.
- Without `quorum` the most common value wins, and a tie goes to the lowest index. If no branch gave a value for a field, the step fails.

### Quorum and else

With `quorum: 2`, at least two branches must agree on the answer, or on every field. If they don't, the step goes to `else`. Without `else` it fails. `else` is allowed only with a quorum.

With `quorum: 3`, the example above ends in `split`:

```text
effort: 2 of 3
scope: 2 of 3
```

A missed quorum has no winner: `.Winner` is -1, all worktrees are kept, and a pool with `reward: winner` pays nobody. The output is the most common value of each field, or without `vote_fields` the JSON array of all branches.

**Failed branches don't lower the quorum.** With three branches, `quorum: 2`, and two failures, the quorum is missed. A quorum above half of the branches rules out a tie.

To let such a vote decide which flow a ticket goes to, see [Routing by council](councils.md).

## Worktrees

Without `worktree: true` all branches work in the same directory. That is fine for answers, but not for agents that edit files.

```yaml
steps:
  attempts:
    parallel:
      agent: builder
      count: 3
      prompt: "{{ .Event.task }}"
      worktree: true
      select: best
      score: ./scripts/score.sh
```

Each branch gets its own Git worktree with a Git branch such as `mola/<run-id>/attempts-0`. It starts from the last commit, so **your uncommitted edits aren't in it**. Mola doesn't merge the winner by itself, unless an accept step accepts its work and [your settings](autonomy.md#deliver-the-work) allow it. `.WinnerWorkdir` and `.WinnerBranch` say where it is.

Once an [agent with limits](agent-limits.md#new-worktrees) has started, Mola creates worktrees with Git hooks off. Set a worktree up in a [`before` hook](hooks.md) instead.

After the choice, Mola removes the worktrees of losers that have no uncommitted or ignored files. It keeps the rest, and all Git branches. See [Worktrees](worktrees.md) for clean-up and for `parallel.repos`, and [Experiments](experiments.md#checkpoints) for saving each branch's change as a patch.

## What later steps see

| Field of `.Steps.<id>` | Meaning |
|---|---|
| `.Output` | See the table [above](#choosing-a-winner) |
| `.JSON` | The output, parsed, with `output: json` |
| `.Winner` | The winner's index, or -1. A step with only one branch has a winner if that succeeded, also with `select: all` |
| `.Score` | With `best`: the winner's score |
| `.Branches` | All branches. Each has `.Index`, `.Agent`, `.Output`, `.Score`, `.Cost`, `.Error`, `.Workdir`, `.Branch`, `.Worktree`, `.Patch` and `.PatchSHA256` |
| `.WinnerWorkdir`, `.WinnerBranch`, `.WinnerRepos` | Where the winner worked: directory, Git branch, attached repos. Empty without a winner, and a step whose `workdir` comes out empty fails before it starts |
| `.Agreement` | With `vote`: the share of successful branches that gave the winning answer. With `vote_fields`, the lowest of all fields |
| `.Votes.<field>` | With `vote_fields`: `.Value`, `.Count` (who agreed), `.Cast` (who gave a value), `.Total` (successful branches) and `.Agreement` |
| `.Cost` | All branches and the judge, for all visits of the step |

<!-- {% endraw %} -->

`mola experiments <run-id>` prints every branch as JSON, also the losers. The run directory has each answer in a file such as `001-attempts-b0.out`.

## Failed branches

A branch fails if its call, its [hooks](hooks.md#parallel-steps), its checkpoint or its score command fails. It can't win or vote, and the judge doesn't see it. The others go on.

- If every branch fails, the step fails. There is one exception, which your settings must allow: [another try after a forbidden change](settings.md#another-try-after-a-forbidden-change).
- **If an agent or a score command times out, the whole run fails**, even if another branch answered. Nobody knows what the stopped command was in the middle of. Look at what it did before you run it again. The exception is a reviewer in a step with [`output: review`](reviews.md#complete-and-incomplete) that changed nothing in its Git checkout: its review is incomplete, and the run goes on.
- If an `after` hook breaks, the step fails, because nobody can say whether that branch was good.

With `select: all`, a failed branch is in the array with an `error`. Check it before you use the answer. There are no retries by hooks in a parallel step.

## Cost and time

A parallel step costs the sum of its branches and its judge. It is one step and one visit, so `max_steps` counts it once however many branches it has.

**`max_cost_usd` is checked only between steps.** With `max_cost_usd: 1` and four branches of $0.40, the run ends as `limit` after it has spent $1.60. Set `limits: {usd: ...}` on the agents to limit each call. See [Cost and telemetry](cost.md).

`timeout` on the step applies to each agent call, each score command and the judge separately, not to the step as a whole.

[examples/starter](https://github.com/mlloyd5/mola/tree/main/examples/starter) has two flows that call real models: `best-of-models` has a judge, `triage-council` votes on two fields. Both have `max_cost_usd: 1`. [Flow files](flow-reference.md) lists every key of a parallel block.
