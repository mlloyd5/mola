---
title: Templates and variables
parent: Reference
nav_order: 4
---

# Templates and variables

<!-- {% raw %} -->

Prompts and commands get their data in two ways: as template fields such as `{{ .Event.title }}`, which Mola fills in before the step starts, and as environment variables such as `$MOLA_RUN_ID`. This page lists all of both.

```yaml
steps:
  greet:
    shell: 'echo {{ quote .Event.name }} is run "$MOLA_RUN_ID"'
```

```bash
mola run greet -set name="Ada"
```

The step prints `Ada is run 20261225-093203-76b1a0`.

**Sections:** [where templates work](#where-templates-work) · [fields](#fields) · [steps](#steps) · [branches](#branches) · [reviews](#reviews) · [functions](#functions) · [missing values](#missing-values) · [event fields](#event-fields) · [environment variables](#environment-variables)

## Where templates work

| A template | Plain text |
|---|---|
| `prompt`, and the file of `prompt_file` | `run` of a hook or check |
| `shell`, `gate` and `score` | `verify` of an experiment |
| `judge_prompt` and `score` of a parallel step | `command` of a trigger |
| `workdir` of an agent, step, branch or accept step | `args` and `env` of an agent |
| `review_input` and `review_base` | paths in `repos` |
| `check` of a hook | everything else in `mola.yaml` |

The `command` of a [harness](configuration.md#harnesses) is a template with fields of its own.

They are [Go templates](https://pkg.go.dev/text/template): `{{ if }}`, `{{ range }}`, `{{ with }}` and functions such as `index`, `len`, `eq`, `and` and `printf` work. In YAML, put a value that starts with `{{` in quotes.

**Put `quote` around every value in a command** that comes from an event, a ticket or an agent. Without it, the text becomes part of your command:

```yaml
shell: "echo {{ quote .Event.title }}"
```

## Fields

| Field | What it is |
|---|---|
| `.Event` | The event that started the run, see [event fields](#event-fields) |
| `.EventID` | Its ID |
| `.Vars` | The flow's `vars` |
| `.Flow` | The flow's name |
| `.RunID` | The run's ID |
| `.RunDir` | The run's own directory, for files that later steps read |
| `.Repos.<name>` | The path of an attached [repository](configuration.md#repos) |
| `.Steps.<id>` | The last visit of a step, see [steps](#steps) |
| `.Last` | The step before this one, with the same fields. Empty in the first step |
| `.Iteration` | The number of this step in the run, from 1 |
| `.Cost` | What it has cost so far, in dollars |
| `.Best`, `.HasBest`, `.Scores` | The best score, whether there is one, and all scores of the most recent score step |
| `.Branch` | The branch, in a parallel step, see [branches](#branches) |
| `.Candidates` | The successful branches. Only in a `judge_prompt` |

After an `after` hook refused an attempt, `.Last` in the next one is still the step before, not the refused attempt.

## Steps

`{{ .Steps.build }}` alone prints the output of the step `build`. These are its fields:

| Field | Steps | What it is |
|---|---|---|
| `.Output` | all | The agent's answer, or what the command printed |
| `.OutputFile` | all | A file with the output, with likely secrets replaced |
| `.ID`, `.Seq` | all | The step's ID, and its number in the run |
| `.Visits` | all | How often the run has been here |
| `.Cost` | all | Dollars, over all visits |
| `.JSON` | with `output: json` | The parsed output, as in `.Steps.read.JSON.kind` |
| `.Exit` | gate | The command's exit code, 0 or 1 |
| `.Agent` | prompt | The agent that answered. With a pool, the member |
| `.Score` | score, and parallel with `select: best` | The last score, or the winner's |
| `.Best`, `.HasBest`, `.Scores` | score | The best score of this step, whether there is one, and all |
| `.Minimize` | score | Whether lower is better |
| `.Branches` | parallel | All branches, see [below](#branches) |
| `.Winner` | parallel | The index of the winner, or -1 if there is none. With `select: all`, only a step with a single branch has one |
| `.WinnerWorkdir`, `.WinnerBranch` | parallel with `worktree: true` | Where the winner's files are, and its Git branch. Empty without a winner |
| `.WinnerRepos.<name>` | parallel with `worktree: true` | The winner's copy of a writable repository |
| `.Judgment` | parallel with `select: judge` | The judge's whole answer |
| `.Agreement` | parallel with `select: vote` | The share of the successful branches that gave the winning answer, from 0 to 1. With `vote_fields`, the lowest of all fields |
| `.Votes.<field>` | parallel with `vote_fields` | `.Value`, `.Count` (who agreed), `.Cast` (who answered), `.Total` and `.Agreement` |

An ID with a dash can't be written with dots:

```yaml
prompt: 'Improve this: {{ (index .Steps "first-draft").Output }}'
```

A step that hasn't run yet has no fields, and asking for one fails the step. In a loop, use `with`, which leaves its content out:

```yaml
prompt: "Make it faster. {{ with .Steps.measure }}The last score was {{ .Score }}.{{ end }}"
```

## Branches

A prompt, a `workdir` and a score command inside a parallel step know their own branch:

| Field | What it is |
|---|---|
| `.Branch.Index` | Its number, from 0 |
| `.Branch.Agent` | The agent. With a pool, a prompt sees the name of the pool, and a score command the member that ran |
| `.Branch.Workdir` | Where it runs |
| `.Branch.Branch` | Its Git branch, with `worktree: true` |
| `.Branch.Experiment` | The name of the [experiment](experiments.md) |
| `.Branch.Parent` | The attempt that was promoted last, or empty |
| `.Branch.BaselineScore` | The score to beat, if there is one |

Give each branch another task with its index:

```yaml
prompt: 'Attempt {{ .Branch.Index }}: {{ if eq .Branch.Index 0 }}change as little as you can{{ else }}start from nothing{{ end }}.'
```

Later steps find each branch in `.Steps.<id>.Branches`, and a judge in `.Candidates`:

| Field | In JSON | What it is |
|---|---|---|
| `.Index`, `.Agent` | `index`, `agent` | Its number and agent |
| `.Output` | `output` | Its answer |
| `.Error` | `error` | Why it failed, or empty |
| `.Score` | `score` | With `select: best` |
| `.Cost` | `cost` | Dollars |
| `.Workdir` | `workdir` | Where it ran |
| `.Worktree`, `.Branch` | `worktree`, `branch` | Its worktree and Git branch |
| `.Repos` | `repos` | Its copies of writable repositories |
| `.Patch`, `.PatchSHA256` | `patch`, `patch_sha256` | The file with its changes, with `checkpoint: tracked` |

The JSON names are for the output of `select: all`, which is a list of such objects. With `blind: true`, a judge sees only `.Index` and `.Output`.

```yaml
shell: |
  {{ range .Steps.attempts.Branches }}
  echo {{ .Index }} {{ quote .Agent }} {{ quote .Error }}
  {{ end }}
```

## Reviews

After a step with `output: review`, `.Steps.<id>` also has:

| Field | What it is |
|---|---|
| `.Complete` | Whether every reviewer finished the job |
| `.Reviews`, `.Incomplete` | All reviewers, and those that didn't finish. Each has `.Agent`, `.Branch`, `.Complete`, `.Verdict`, `.Summary`, `.Detail`, `.Workdir`, `.Head` and `.Dirty` |
| `.Findings` | The findings, without invalid ones, the worst first |
| `.Critical`, `.High`, `.Medium`, `.Low` | The same by severity |
| `.Invalid` | Findings about a file or lines that don't exist |

A finding has `.ID`, `.Severity`, `.Title`, `.File`, `.LineStart`, `.LineEnd`, `.Location` (such as `parse.go:12-14`), `.Body`, `.Recommendation`, `.Status`, `.Group`, `.Agent` and `.Branch`. See [Reviews](reviews.md#in-a-flow).

## Functions

| Function | Example | Result |
|---|---|---|
| `quote` | `{{ quote "it's" }}` | `'it'\''s'`, safe as one word in a command |
| `default` | `{{ default "none" .Event.task }}` | `none` if the field is missing or empty text |
| `json` | `{{ json .Event }}` | `{"n":3}`, on one line |
| `prettyjson` | `{{ prettyjson .Event }}` | The same, over several lines |
| `join` | `{{ join ", " .Vars.items }}` | `a, b` |
| `trim` | `{{ trim "  a " }}` | `a` |
| `lower`, `upper` | `{{ upper "a" }}` | `A` |
| `truncate` | `{{ truncate 3 "abcdef" }}` | `abc…` |
| `base` | `{{ base "/a/b.txt" }}` | `b.txt` |
| `now` | `{{ now "2006-01-02" }}` | Today's date. The text is a [Go layout](https://pkg.go.dev/time#pkg-constants) |
| `env` | `{{ env "HOME" }}` | An environment variable of Mola's own, or nothing |

- `default` keeps `false` and `0`.
- `truncate` counts characters, not bytes.
- `trim`, `lower`, `upper` and `base` want text. A number or a missing field fails the step. Write `{{ lower (default "" .Event.kind) }}`.
- Whole numbers from an event or from `output: json` print with all their digits. **A number above 9007199254740992 has lost some**, and prints as `1.2345678901234568e+18`. Have the trigger send such an ID as text.
- `.EventID` is text. If the trigger's `id` is a number of seven digits or more, it is `1.2345678e+07`. Write `{{ .Event.id }}`, or have the trigger send the ID as text.
- A score of seven digits or more prints as `1.2345678e+07`. Write `{{ printf "%.0f" .Steps.measure.Score }}`.
- Numbers from an event have decimals inside, so `{{ eq .Event.number 7 }}` is an error. Compare with `7.0`, or in the shell.

## Missing values

| What is missing | What happens |
|---|---|
| A field of the event or of `vars`, as in `{{ .Event.nope }}` | Prints `<no value>` |
| The same inside `quote` | Gives `'<nil>'` |
| A field of a missing field, as in `{{ .Event.nope.name }}` | The step fails |
| A step that hasn't run, as in `{{ .Steps.later.Output }}` | The step fails |
| A repository that `mola.yaml` doesn't name | `mola validate` refuses it. The step fails |
| A step that the flow doesn't have | `mola validate` warns. The step fails |
| A field that Mola doesn't have, as in `{{ .Evnt }}` | `mola validate` warns. The step fails |

`mola validate` can't know the others before a run. It does refuse a template with a mistake in its syntax. Use `default` for a field that can be missing, and try each path of a flow once with the `echo` harness.

## Event fields

### mola run

The event is what you pass: `-data` or `-event` gives any JSON object, and each `-set name=value` adds a field. **Values from `-set` are always text**, so use `-data` for numbers, `true`, `false` and lists. The ID is `manual:` and the time, or what you give with `-id`.

### cron

| Field | What it is |
|---|---|
| `scheduled_at` | The time from the schedule |
| `fired_at` | When Mola noticed |

### script

The fields of the JSON object that the command printed. Its `id` is the event's ID; without one, the ID is a hash of the whole object.

### github_pr

| Field | What it is |
|---|---|
| `repo` | `owner/name` |
| `number`, `title`, `body`, `url` | From the pull request |
| `state`, `isDraft` | `OPEN`, `CLOSED` or `MERGED`, and whether it is a draft |
| `author.login` | Who opened it |
| `headRefName`, `headRefOid` | Its Git branch and last commit |
| `baseRefName` | The Git branch it is for |
| `createdAt`, `updatedAt`, `mergedAt` | Times |

The ID is `owner/name#number@updatedAt`, so each update of the pull request is a new event.

### ticket

| Field | What it is |
|---|---|
| `issue` | **The ticket's ID.** Use this one, also in `objective_fields` |
| `id` | The event's ID: the ticket's ID, `@` and its revision |
| `revision` | The ticket's revision when the run started |
| `title`, `description`, `acceptance` | Its text |
| `type`, `priority`, `labels` | A word, a number from 0 to 4, and a list |
| `route` | The number of the route that matched, from 1 |
| `council.<field>` | The [council's](councils.md) verdict. A field without one is missing |
| `plan`, `epic` | The name of the [plan](plans.md) and the ticket of its epic, or empty |
| `stage`, `check` | From the ticket's labels, or empty |
| `previous_run` | The last finished run for this ticket, or empty |

### council

`id`, `issue`, `title`, `description`, `acceptance`, `type` and `priority`, as for a ticket.

## Environment variables

Every step and agent gets these:

| Variable | What it is |
|---|---|
| `MOLA_PROJECT` | The project directory. `mola ticket`, `mola memory` and `mola board` find the project with it |
| `MOLA_BIN` | The path of the `mola` that runs this |
| `MOLA_FLOW`, `MOLA_STEP` | The names of the flow and the step |
| `MOLA_RUN_ID` | The run's ID. With it set, some commands refuse, see [Command line](cli.md#inside-a-run) |
| `MOLA_RUN_DIR` | The run's own directory |
| `MOLA_EVENT_ID` | The event's ID |
| `MOLA_EVENT_FILE` | A file with the event as JSON. Always complete, with likely secrets replaced |
| `MOLA_EVENT` | The event as JSON. **Empty for an event over 64 KB.** In a run that you start by hand, secrets are **not** replaced here, see [Security](security.md#secrets-in-saved-data). So don't post or log it |
| `MOLA_ITERATION` | The number of this step in the run, from 1 |
| `MOLA_COST_USD` | What it has cost so far |
| `MOLA_LAST_STEP`, `MOLA_LAST_OUTPUT_FILE` | The step before, and a file with its output. Not set in the first step |
| `MOLA_BEST_SCORE` | The best score. Not set before the first score |
| `MOLA_REPO_<NAME>` | The path of a repository, with its name in capitals |
| `MOLA_MEMORY` | `off` if the flow or the agent has `memory: off`. Otherwise not set |

Some calls and commands get more:

| Variable | Where | What it is |
|---|---|---|
| `MOLA_AGENT` | agents, their hooks | The agent's name |
| `MOLA_REVIEW_INPUT` | agents with `output: review` | The reviewer's own copy of the file to review |
| `MOLA_BRANCH_INDEX` | parallel: agents, hooks, score | The branch's number, from 0 |
| `MOLA_BRANCH_WORKDIR` | the same | Where it runs |
| `MOLA_BRANCH` | the same | Its Git branch. Empty without `worktree: true` |
| `MOLA_BRANCH_OUTPUT_FILE` | parallel: score | A file with the branch's answer |
| `MOLA_EXPERIMENT` | branches of a named experiment | Its name |
| `MOLA_PARENT_ATTEMPT` | the same | The attempt that was promoted last. Empty before the first |
| `MOLA_BASELINE_SCORE` | the same | The score to beat. Empty if there is none |
| `MOLA_CURSOR` | `command` of a script trigger | What the command last printed as `{"_cursor": "..."}`. The other variables aren't set there |

An agent also gets what its `env` says. Its hooks don't.

### In hooks

Hooks and checks get the variables of the step and the branch, and:

| Variable | What it is |
|---|---|
| `MOLA_HOOK`, `MOLA_HOOK_ON` | The hook's name, and `before` or `after` |
| `MOLA_HOOK_ATTEMPT` | 1, and one more for each retry |
| `MOLA_WORKDIR` | Where the agent works |
| `MOLA_OUTPUT_FILE` | A file with the agent's answer. Empty for `before` |

`run` isn't a template, so this is how a script gets its data:

```sh
#!/bin/sh
# scripts/short-enough.sh: refuse an answer of more than 200 words
words=$(wc -w <"$MOLA_OUTPUT_FILE")
[ "$words" -le 200 ] || { echo "$words words, want at most 200"; exit 1; }
```

### Variables that Mola reads

`MOLA_DIR`, `MOLA_PROJECTS` and `MOLA_SETTINGS` are for you to set. See [Command line](cli.md#environment).

<!-- {% endraw %} -->
