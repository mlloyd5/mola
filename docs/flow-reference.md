---
title: Flow files
parent: Reference
nav_order: 3
---

# Flow files

A flow is a YAML file in `flows/`. Its name is the file's name without `.yaml` or `.yml`. This page lists every key; [Flows and steps](flows.md) explains how to use them.

**Sections:** [the flow](#the-flow) · [trigger](#trigger) · [limits](#limits) · [keys of every step](#keys-of-every-step) · [prompt](#prompt-steps) · [shell](#shell-steps) · [gate](#gate-steps) · [score](#score-steps) · [parallel](#parallel-steps) · [accept](#accept-steps) · [experiments](#keys-for-experiments) · [before and after](#before-and-after) · [what validate finds](#what-validate-finds)

<!-- {% raw %} -->

## A complete example

This flow uses all kinds of steps but [accept](#accept-steps). It calls no model, because the harness `echo` returns its prompt. Save it as `flows/slogan.yaml`:

<!-- file: flows/slogan.yaml -->

```yaml
description: Write a slogan and improve it
trigger: {type: manual}             # the default: you start it with mola run
vars: {longest: 60}                 # for templates, as .Vars.longest
start: draft                        # the default: the first step
limits:
  max_steps: 12
  max_cost_usd: 1
  max_duration: 10m

steps:
  draft:                            # parallel: several calls at once
    parallel:
      agent: writer
      count: 3
      prompt: 'Attempt {{ .Branch.Index }}: {{ default "a mill" .Event.product }}'
      select: best                  # the branch with the best score wins
      score: 'wc -c < "$MOLA_BRANCH_OUTPUT_FILE"'
      minimize: true
    timeout: 5m
    next: short

  short:                            # gate: exit 0 takes then, exit 1 takes else
    gate: "test {{ len .Steps.draft.Output }} -le {{ .Vars.longest }}"
    then: polish
    else: fail

  polish:                           # prompt: one call
    agent: writer
    prompt: "Improve this slogan: {{ .Steps.draft.Output }}"
    max_visits: 5
    next: measure

  measure:                          # score: a number decides
    score: 'wc -w < "$MOLA_LAST_OUTPUT_FILE"'
    goal: ">= 20"
    patience: 2
    then: save
    else: polish
    plateau: save

  save:                             # shell: a command; no next, so the run ends
    shell: "cp {{ quote .Steps.polish.OutputFile }} slogan.txt"
```

It needs one agent in `mola.yaml`:

<!-- file: mola.yaml -->

```yaml
agents:
  writer: {harness: echo}
```

```bash
mola validate
mola run slogan
```

```text
ok: 1 agent, 1 flow
20261225-093146-5a1c0e  slogan  succeeded  steps=9  cost=$0.0000
```

The score never reaches 20 words here. After two rounds without a new best, the step takes `plateau`.

## The flow

| Key | Default | Meaning |
|---|---|---|
| `steps` | required | The steps, by ID, in the order you want to read them |
| `description` | none | Shown by `mola flows` |
| `trigger` | `{type: manual}` | What starts a run, see [trigger](#trigger) |
| `vars` | none | Your own values for templates, as `.Vars.<name>`: text, numbers, lists or maps |
| `start` | the first step | The ID of the step to start with |
| `limits` | from `mola.yaml` | When to stop, see [limits](#limits) |
| `memory` | `on` | `off` keeps all agents and scripts of the flow from using `mola memory` |
| `task_class` | none | A name for the kind of work. Pools with `by_task` learn separately for each |
| `constraints` | none | A list of texts for [`mola handoff`](cli.md#mola-handoff). Mola doesn't enforce them |
| `holdout` | `false` | The runs are for evaluation: pools don't learn from them, and other runs can't look at them. Not with a named experiment |

A step ID can't be `done` or `fail`, or contain a slash. With a dash in it, templates need [another way to write it](templates.md#steps). Two steps can't have the same ID.

**The order of the steps isn't the order of the run.** After a step, the run goes where `next`, `then` or `else` says. A step without `next` ends the run.

## trigger

| Key | For | Default | Meaning |
|---|---|---|---|
| `type` | all | `manual` | `manual`, `cron`, `script`, `github_pr`, `ticket` or `council` |
| `schedule` | `cron` | required | Five fields, such as `"0 3 * * *"`, in the computer's time zone |
| `command` | `script` | required | A command for `sh -c` in the project directory. Not a template. It may take 5 minutes |
| `repos` | `github_pr` | required | A list of `owner/name` |
| `state` | `github_pr` | `open` | `open`, `closed` (also merged ones), `merged` or `all` |
| `every` | `script`, `github_pr`, `ticket` | `settings.poll_interval` | How often `mola serve` asks |
| `backfill` | `github_pr` | `false` | Start a run for each pull request that is there at the first poll. Otherwise that poll only records where to begin. `cron` accepts it too, with hardly any effect |

A flow with any trigger can also be started with `mola run`. A `ticket` flow needs a [route](configuration.md#routes) and `limits.objective_fields: [issue]`, with a limit on runs or cost. A `council` flow is for [`tickets.council`](configuration.md#tickets). See [Triggers](triggers.md), and [event fields](templates.md#event-fields) for what each one sends.

## limits

| Key | Default | Meaning |
|---|---|---|
| `max_steps` | 50 | Steps in one run. Every visit counts, and every retry |
| `max_cost_usd` | no limit | Dollars for one run, checked before and after each step |
| `max_duration` | no limit | Time for one run. Stops a step that is running |
| `objective_fields` | none | Event fields that name a piece of work, such as `[repo, number]`. All runs with the same values share the limits below |
| `max_objective_runs` | no limit | Runs for one piece of work. Failed ones count |
| `max_objective_cost_usd` | no limit | Dollars for one piece of work. Needs `reserve_usd` |
| `reserve_usd` | none | What to set aside for each call until its cost is known. At most `max_objective_cost_usd` |
| `objective_group` | the flow | A name that several flows share, to have one budget together |

- A run that reaches a limit ends with status `limit`, and `mola run` exits with 1.
- A key that is missing or 0 takes its value from `settings.limits` in `mola.yaml`. A negative number is an error.
- **Mola learns the cost after a call**, so a run can end above `max_cost_usd`. A call whose cost isn't known counts as $0.
- `objective_fields` needs one of the two objective limits, and they need it.

See [Cost and telemetry](cost.md).

## Keys of every step

These keys work with every kind of step:

| Key | Default | Meaning |
|---|---|---|
| `agent`, `shell`, `gate`, `score`, `parallel` or `accept` | one is required | The step's kind, see the sections below. A step has exactly one |
| `output` | `text` | `json` parses the output, for `.Steps.<id>.JSON`, and fails the step if there is no JSON in it. `review` checks and saves [findings](reviews.md) |
| `timeout` | the agent's, or `30m` | How long one call or command may take. In a parallel step it holds for each branch, not for all together |
| `max_visits` | no limit | How often the run may come here. One more ends it with status `limit` |
| `review_input` | none | With `output: review`: a template for the path of the file to review |
| `review_base` | none | With `output: review`, instead of `review_input`: a template for a commit or Git branch. Mola has the [commits since then](reviews.md#review-commits) reviewed. One of the two is required |
| `fix` | none | With `output: review`: the prompt step that works on what the review found. The run goes there once, and only if [your settings](settings.md#fix-rounds-after-a-review) have `findings: fix` |

A negative `timeout`, `max_visits` or `patience` is an error.

`output: json` accepts prose and a code fence around the JSON. `output: review` works only on prompt steps and on parallel ones with `select: all`.

Where a step can go:

| Kind | `next` | `then` | `else` | `regress` | `plateau` |
|---|---|---|---|---|---|
| prompt | optional | no | no | no | no |
| shell | optional | no | no | no | no |
| gate | no | required | required | no | no |
| score | no | required | required | optional | optional |
| parallel | optional | no | only with `quorum` | no | no |
| accept | no | no | no | no | no |

Each target is the ID of a step, `done` (the run succeeds) or `fail` (the run fails). **A key that doesn't belong to the step's kind has no effect**, for example `next` on a gate or `goal` on a shell step, and `mola validate` warns about it. It refuses `before`, `after`, `skip_hooks`, `repos`, `review_input`, `review_base`, `fix` and `output: review` where they can't work, `output` on an accept step, `else` on a parallel step without a `quorum`, and a step of two kinds, such as one with `shell` and `prompt`.

## Prompt steps

One call of an agent.

| Key | Default | Meaning |
|---|---|---|
| `agent` | required | An agent or a pool from `mola.yaml` |
| `prompt` or `prompt_file` | one is required | A [template](templates.md), or the path of a file with one, relative to the project |
| `workdir` | the agent's | Where the agent runs. A template. If it comes out empty, the step fails before it starts |
| `repos` | none | More [repositories](configuration.md#repos) for this step, besides the agent's own |
| `before`, `after` | none | [Hooks](#before-and-after) |
| `skip_hooks` | none | Names of project hooks to leave out. Only those with `optional: true` |
| `next` | `done` | Where to go |

The output is the agent's answer. A call that fails, times out or changes what it may not fails the run.

## Shell steps

| Key | Default | Meaning |
|---|---|---|
| `shell` | required | A command for `sh -c`, in the project directory. A template |
| `next` | `done` | Where to go |

The output is what the command prints on standard output. Any exit code but 0 fails the run. Put [`quote`](templates.md#functions) around every value that comes from an event or an agent.

## Gate steps

| Key | Default | Meaning |
|---|---|---|
| `gate` | required | A command, as for `shell` |
| `then` | required | Where to go if it exits with 0 |
| `else` | required | Where to go if it exits with 1 |

Any other exit code fails the run, so a broken command can't pass for a "no".

## Score steps

| Key | Default | Meaning |
|---|---|---|
| `score` | required | A command, as for `shell`. Its last line that isn't empty is a number, or JSON such as `{"score": 0.9}` |
| `then` | required | Where to go when `goal` is met |
| `else` | required | Where to go otherwise |
| `goal` | none | `>=`, `<=`, `>`, `<` or `==` and a number, in quotes: `">= 0.9"`. Without it, the step never takes `then` |
| `minimize` | `false` | Whether lower is better |
| `regress` | same as `else` | Where to go if the score is worse than the best so far |
| `patience` | no limit | How many scores in a row may bring no new best |
| `plateau` | ends the run | Where to go when `patience` is used up. Without it, the run ends with status `plateau` |

They are tried in this order: `goal`, `patience`, `regress`, `else`. A score equal to the best is neither a new best nor worse.

## Parallel steps

Several calls at once. All keys but the shared ones, `next`, `else` and the hooks go inside the `parallel:` block.

| Key | Default | Meaning |
|---|---|---|
| `branches` | none | A list of branches. Each can have its own `agent`, `prompt` or `prompt_file`, and `workdir` |
| `count` | as many as listed | How many branches. If it is more than `branches` has, the rest use the defaults below |
| `agent` | none | For branches without their own |
| `prompt` or `prompt_file` | none | For branches without their own |
| `workdir` | the agent's | For branches without their own |
| `repos` | none | More repositories. With `worktree: true`, each branch gets its own copy of a writable one |
| `worktree` | `false` | Give each branch its own Git worktree, from the last commit |
| `concurrency` | all | How many branches run at the same time |
| `select` | `all` | `all`, `best`, `vote` or `judge` |

You need `branches` or `count`, and every branch needs an agent and a prompt. If two branches would work in the same place and one of them could spoil Mola's check of the other, `validate` asks for `worktree: true`.

These keys go with one way to select:

| Key | With | Default | Meaning |
|---|---|---|---|
| `score` | `best` | required | A command that runs in each branch's workdir and prints a number. A template |
| `minimize` | `best` | `false` | Whether lower is better |
| `threshold` | `best` | none | The step fails if even the best score doesn't reach this |
| `vote_fields` | `vote` | none | Vote on each of these JSON fields by itself |
| `quorum` | `vote` | none | How many branches must agree. Otherwise the step takes `else`, or fails if there is none |
| `judge` | `judge` | required | The agent that picks the winner |
| `judge_prompt` | `judge` | Mola's own | A template that sees `.Candidates`. It must ask for `{"winner": <index>}` |
| `blind` | `judge` | `false` | Tell the judge only number and answer of each branch, not its agent |

| `select` | Output of the step | Winner |
|---|---|---|
| `all` | JSON list of all branches | none |
| `best` | The winner's answer | The best score; for a tie, the lowest index |
| `vote` | The most common answer, or an object with the verdict for each of `vote_fields` | The first branch that gave it |
| `judge` | The winner's answer | The one that the judge names |

A branch that fails is left out. If all fail, the step fails. See [Parallel steps and votes](parallel.md).

### Keys for experiments

These also go inside `parallel:`. See [Experiments and promotion](experiments.md).

| Key | Needs | Meaning |
|---|---|---|
| `checkpoint` | `worktree: true` | `tracked`, the only value: save each branch's changes as a patch before scoring |
| `experiment` | `worktree: true`, `checkpoint`, `select: best`, `verify` | A name. Later runs start from the winner that you promoted. Branches can't have a `workdir` of their own |
| `verify` | `experiment` | A command that must pass before a promotion. Not a template |
| `measure_seed` | `experiment` | Measure the untouched commit, and each candidate for promotion, three times. The score command can't use templates or `MOLA_` variables |
| `evaluation_version` | `experiment` | A label for the task and its environment. Change the experiment's name when it changes |
| `auto_promote` | `measure_seed`, `evaluation_version` | Promote a measured improvement after a successful run |
| `min_improvement` | `measure_seed` | How much better, in units of the score, a promotion must be |
| `require_separation` | `measure_seed` | The worst new measurement must beat the best old one |
| `evaluation_files` | `experiment` | Tracked files or directories, from the top of the repository, that no candidate may change |
| `evaluation_inputs` | `experiment` | Files outside the worktree that the score depends on. Mola notices if they change |

## Accept steps

Checks what the run committed, and says whether it can be accepted. Always the last step of its path. The keys go inside the `accept:` block.

| Key | Default | Meaning |
|---|---|---|
| `checks` | required | Names of [checks](configuration.md#checks) that must pass in the workdir. The ticket's own check runs too |
| `review` | none | The ID of a step with `output: review` and `review_base`. Without it Mola never closes the ticket |
| `workdir` | the project directory | The checkout with the work. A template. If it comes out empty, the step fails |

If your settings allow it, the step also [pushes or merges the work](autonomy.md#deliver-the-work). The step's `timeout`, 30 minutes by default, is for each command that does so.

The output is JSON. Work that isn't accepted doesn't fail the run. See [Let Mola decide](autonomy.md#the-accept-step).

## before and after

Hooks for the calls of a prompt or parallel step. Each is an entry of a list:

```yaml
after:
  - {check: test, retries: 2}
  - {name: small, run: 'test "$(git diff | wc -l)" -lt 500', timeout: 1m}
```

| Key | Default | Meaning |
|---|---|---|
| `check` or `run` | one is required | The name of a [check](configuration.md#checks), as a template, or a command |
| `name` | the check's name | Required with `run`. Unique within the step |
| `timeout` | the check's, or `10m` | How long it may take |
| `retries` | 0 | Only for `after` in a prompt step: how often a refusal sends the agent back, 0 to 5 |

Exit code 0 accepts, 1 refuses, and anything else means that the hook is broken. `max_visits` must leave room for the retries. See [Hooks and checks](hooks.md).

<!-- {% endraw %} -->

## What validate finds

Every command refuses a project with unknown keys, missing ones, targets and agents that don't exist, or negative limits. `mola validate` also refuses what can never work, although your other flows still would:

- A `schedule` that isn't valid, or that names a day that never comes
- A wrong `state` or repository name for `github_pr`
- A template with a mistake in its syntax, also in a `prompt_file`
- A repository in a template, such as `.Repos.lib`, that `mola.yaml` doesn't name

It warns about what is probably a mistake:

- A key that belongs to another kind of step, such as `goal` on a shell step
- A template with a field that Mola doesn't have, such as `.Evnt`, or with a step that the flow doesn't have. It doesn't find every one: not inside `with`, `range` or `define`, not by way of a variable, and not in the `command` of a harness
- A `max_steps` that is too low for the retries of the hooks, even on the shortest way through the flow
- A `fix` that can't run: `max_steps` or `max_visits` is too low for the fixes of all reviews and another look at each, or the run always comes through that step before the review
- A script that a `script` trigger runs and that doesn't exist, if the command shows clearly which file it is
- A value in `mola.yaml` or an entry in [your settings](settings.md) that has no effect. With a daily cap, also agents without `limits.usd`, whether or not their CLI can take it, and flows and steps that need all of it or more. With `violations: retry`, agents in worktrees that it can't hold for
- An `autonomy.approve` that can't approve anything: because it asks for the approval label or for epics, or because a ticket flow has no `max_objective_runs`
- [Pool settings](pools.md#settings) that have no effect or keep the pool from learning

For each flow with an accept step, it also says in plain words [what will happen to its tickets](autonomy.md#see-what-it-does).

These mistakes show only in a run:

| Mistake | When you notice |
|---|---|
| A field that the event, `vars` or a step's JSON doesn't have | The template prints `<no value>`, or the step fails. See [missing values](templates.md#missing-values) |
| A step that hasn't run yet when a template asks for it | The step fails |
| A mistake in a shell command | The step fails |

So run a new flow once by hand, with `echo` in place of its agents, before you let `mola serve` start it.
