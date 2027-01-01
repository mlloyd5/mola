---
title: Flows and steps
parent: Guides
nav_order: 1
---

# Flows and steps

A flow is a file that says what happens, in which order, and when to stop. This page shows how to build one, from a single prompt to a loop that improves something until it is good enough. Every key is listed in [Flow files](flow-reference.md).

<!-- {% raw %} -->

A flow needs one step. Put this in `flows/hello.yaml`; the file name is the flow's name:

```yaml
steps:
  answer:
    agent: dry
    prompt: 'Explain this in one sentence: {{ default "a Git worktree" .Event.task }}'
```

The agent `dry` is in `mola.yaml`, next to the `flows` directory. The `echo` harness answers with the prompt itself, so you can try a flow without a model:

```yaml
agents:
  dry: {harness: echo}
```

```bash
mola validate
mola run hello -set task="a cron schedule"
```

```text
ok: 1 agent, 1 flow
20261225-091844-b387cb  hello  succeeded  steps=1  cost=$0.0000
```

The first column is the run's ID. `mola show <run-id>` prints each step with its output, and the start of the ID is enough if no other run has it:

```text
── 1. answer (prompt) ok → done  [31ms]
call: dry · ok  [1ms]
   Explain this in one sentence: a cron schedule
```

- [The kinds of steps](#the-kinds-of-steps)
- [Where a run goes next](#where-a-run-goes-next)
- [Loops](#loops)
- [Pass data between steps](#pass-data-between-steps)
- [Quote everything in shell commands](#quote-everything-in-shell-commands)
- [JSON answers](#json-answers)
- [Improve something step by step](#improve-something-step-by-step)
- [A flow for real work](#a-flow-for-real-work)
- [Find mistakes](#find-mistakes)

## The kinds of steps

Each step is of exactly one kind. The key you use decides which: `agent` with a prompt, `shell`, `gate`, `score`, `parallel` or `accept`.

**A prompt step** gives an agent a prompt and keeps its answer. Write the prompt in the flow, or in a file with `prompt_file: prompts/fix.md.tmpl`, relative to the project. Both are [templates](templates.md). Every prompt starts a new conversation, so the agent knows nothing of earlier steps unless you put it in the prompt or in a file.

```yaml
steps:
  draft:
    agent: dry
    prompt: 'Write one line about {{ default "Git" .Event.topic }}.'
```

**A shell step** runs a command with `sh -c`. Any exit code but 0 fails the run. What the command prints on stdout is the step's output.

```yaml
steps:
  save:
    shell: cp notes.txt draft.txt && wc -c < draft.txt
```

**A gate** runs a command to choose between two ways. Exit 0 takes `then`, exit 1 takes `else`, and both are required. Any other exit code is a mistake in the command and fails the run. `make` and `tsc` exit with 2 when they find something, so write `make test || exit 1`.

```yaml
steps:
  long-enough:
    gate: test "$(wc -c < draft.txt)" -ge 20
    then: done
    else: fail
```

**A score step** runs a command that measures something. The last line it prints must be a number, or JSON such as `{"score": 0.8}`. The step compares it with a goal and with earlier scores: see [Improve something step by step](#improve-something-step-by-step).

```yaml
steps:
  rate:
    score: wc -w < draft.txt
    goal: ">= 3"
    then: done
    else: fail
```

**A parallel step** gives a prompt to several branches at once. It keeps all answers, or picks one by a score, a vote or a judge. With `worktree: true`, each branch works in its own copy of the repository. See [Parallel steps and votes](parallel.md).

```yaml
steps:
  options:
    parallel:
      agent: dry
      count: 3
      prompt: "Idea {{ .Branch.Index }}"
```

**An accept step** ends a flow that commits its work. It runs your checks, looks at what a review step found, and says whether the commits can be accepted. See [Let Mola decide](autonomy.md#the-accept-step).

Prompt and parallel steps can also collect what reviewers find in a file or in commits: see [Reviews and findings](reviews.md).

### Where commands run

Commands of shell, gate and score steps run in the project directory, whatever directory the agent before them worked in. So after a parallel step with `worktree: true`, a command sees the winner's work only if it [goes there first](worktrees.md#use-the-winners-work). Agents work in the project directory too, unless [the agent or the step has a `workdir`](agents.md#where-an-agent-works).

A step may take 30 minutes. Set `timeout: 5m` on it to change that. A command that runs into its timeout fails the run.

## Where a run goes next

A run starts at the first step in the file, or at the one that `start:` names. Then it follows the edges:

| Edge | Of | Taken when |
|---|---|---|
| `next` | prompt, shell, parallel | the step worked |
| `then` | gate, score | the command exited with 0, or the goal is met |
| `else` | gate, score | the command exited with 1, or the goal isn't met |
| `else` | parallel, with a `quorum` | too few branches agreed |
| `regress`, `plateau` | score | the score got worse, or stopped getting better |

An edge names a step, or one of two ends: `done` ends the run as `succeeded`, and `fail` as `failed`. A step without `next` ends the run as `succeeded`. If a step has an error, such as a command that exits with 3 or an agent that times out, the run ends there: no edge leads on from an error. Use a gate for what may go wrong.

| A run ends as | When |
|---|---|
| `succeeded` | It reached `done`, or a step without `next` |
| `failed` | It reached `fail`, or a step had an error |
| `limit` | It hit a limit, such as `max_visits` or `max_steps` |
| `plateau` | A score stopped getting better, and the step has no `plateau` edge |

`mola run` exits with 0 only for `succeeded`.

## Loops

An edge can lead back to an earlier step. This flow lets the agent try again until the test passes:

```yaml
steps:
  fix:
    agent: dry
    prompt: "Attempt {{ .Steps.fix.Visits }}"
    max_visits: 3
    next: test
  test:
    gate: test -f fixed.txt
    then: done
    else: fix
```

Each time a run executes a step is a visit. `max_visits` ends the run when it would start one more. Here the file never appears:

```text
20261225-091844-46da85  loop  limit  steps=6  cost=$0.0000
mola: run limit: step fix hit max_visits 3
```

Without `max_visits`, `max_steps` stops a loop. It counts every visit to every step, and is 50 unless you set it. Neither says anything about money: set `max_cost_usd` as well for agents that cost something. See [Cost and telemetry](cost.md).

```yaml
limits:
  max_steps: 20
  max_cost_usd: 5
  max_duration: 1h
```

If all you want is that the agent corrects its own work, a check after the call is shorter than a loop: it sends the agent back with the reason. See [Hooks and checks](hooks.md#retries). These retries count as visits and steps too.

## Pass data between steps

Every step's output is saved, and there are two ways to use it.

**In a file**, for anything long. `$MOLA_LAST_OUTPUT_FILE` is the output of the step before, and `.Steps.<id>.OutputFile` that of any earlier step:

```yaml
steps:
  write:
    agent: dry
    prompt: "Write a note about {{ .Event.topic }}"
    next: save
  save:
    shell: |
      cp "$MOLA_LAST_OUTPUT_FILE" note.txt
      wc -c < {{ quote .Steps.write.OutputFile }}
```

**In a template**, for a prompt or something short: `{{ .Steps.write.Output }}`, or `{{ .Last.Output }}` for the step before.

- In the files, likely secrets are [replaced by a marker](security.md). A template gets the original text.
- A step that ran more than once gives you its latest output.
- A step that hasn't run yet has no output, and asking for it fails the step. In a loop, test first: `{{ if .Steps.test }}{{ .Steps.test.Output }}{{ end }}`.
- If the ID has a dash in it, write `{{ (index .Steps "my-step").Output }}`.
- `$MOLA_RUN_DIR` is a directory of this run, for files that later steps need and the project doesn't.

What starts a run is its event. `-set key=value` puts text in it, and `-data '{...}'` or `-event file.json` any JSON. A field that the event doesn't have prints `<no value>`, so give it a default: `{{ default "Git" .Event.topic }}`. For values that you set in the flow, use `vars:` and `{{ .Vars.name }}`. [Templates and variables](templates.md) has everything you can use.

## Quote everything in shell commands

**Never put text from a ticket, an event or a model into a shell command without `quote`.** Mola fills in the template first and then gives the result to the shell, so unquoted text can run as a command. Quotation marks around the braces don't help, because the text can contain some too.

```yaml
steps:
  save:
    shell: |
      printf '%s\n' {{ quote .Event.topic }}      # safe
      # printf '%s\n' "{{ .Event.topic }}"        # not safe: the text can end the string
```

`quote` makes one shell word out of any value. With `-set topic='$(touch pwned)'`, the step above prints `$(touch pwned)` and makes no file. Put `quote` last in a chain: `{{ join ", " .Steps.classify.JSON.files | quote }}`. A missing value becomes the word `<nil>`.

The same goes for gates, scores and the `score` of a parallel step. Files are safer still, since the text never gets near the command: `"$MOLA_LAST_OUTPUT_FILE"` and `"$MOLA_EVENT_FILE"`.

Quoting protects the shell, not the agent. An agent that reads a ticket can be talked into things by it, so [limit what it may do](agent-limits.md).

## JSON answers

With `output: json`, Mola parses the answer, and later steps read its fields:

```yaml
steps:
  classify:
    agent: dry
    prompt: 'Sure! Here it is: {"kind": "bug", "files": ["a.go", "b.go"]}'
    output: json
    next: is-bug
  is-bug:
    gate: test {{ quote .Steps.classify.JSON.kind }} = bug
    then: report
    else: done
  report:
    shell: |
      printf 'files: %s\n' {{ join ", " .Steps.classify.JSON.files | quote }}
```

```text
── 3. report (shell) ok → done  [5ms]
   files: a.go, b.go
```

Text or a code fence around the JSON is fine, as here. An answer without any JSON fails the step, with "output is not JSON". Mola doesn't check which fields there are, so compare what you need in a gate, as above. `output: json` works for commands as well.

## Improve something step by step

A score step in a loop climbs a hill: the agent changes something, the score says whether it helped, and the loop ends when the result is good enough or stops getting better.

```yaml
limits: {max_steps: 20}
steps:
  improve:
    agent: dry
    prompt: |
      Improve the text.
      {{ if .HasBest }}The best score so far is {{ .Best }}. All scores: {{ .Scores }}.{{ end }}
    next: rate
  rate:
    score: ./scripts/score.sh
    goal: ">= 0.9"
    patience: 2
    then: done
    else: improve
    regress: undo
    plateau: report
  undo:
    shell: echo "worse than {{ .Steps.rate.Best }}, going back"
    next: improve
  report:
    shell: echo "stopped improving at {{ .Steps.rate.Best }}"
```

After each score, Mola takes the first of these that applies:

1. `then`, if the `goal` is met. A goal is `>=`, `<=`, `>`, `<` or `==` and a number.
2. `plateau`, if the last `patience` scores in a row were no better than the best. Without a `plateau` edge, the run ends with the status `plateau`.
3. `regress`, if this score is worse than the best. An equal score isn't worse, but it isn't an improvement either.
4. `else`.

With the scores 0.5, 0.7, 0.6 and 0.95, the flow goes back once and then reaches its goal:

```text
── 2. rate (score) ok → improve score=0.5  [176ms]
── 4. rate (score) ok → improve score=0.7  [18ms]
── 6. rate (score) ok → undo score=0.6  [16ms]
── 7. undo (shell) ok → improve  [7ms]
── 9. rate (score) ok → done score=0.95  [18ms]
```

- **`regress` undoes nothing by itself.** The step it leads to has to restore the last good version, for example from a commit or a copy that you made after each improvement.
- Higher is better, unless you set `minimize: true`.
- Without `goal`, `then` is never taken, so set `patience` or a limit.
- Each score step has its own history: `.Steps.rate.Best`, `.HasBest` and `.Scores`. The short forms `.Best` and `.Scores` belong to the score step that ran last.
- An agent that can edit the scoring script can also "improve" the score that way. List the script under [`protect`](agent-limits.md#fields).

Try it offline with [the climb-demo flow](https://github.com/mlloyd5/mola/blob/main/examples/starter/flows/climb-demo.yaml) of the starter project. To carry the best result from one run to the next, see [Experiments and promotion](experiments.md).

## A flow for real work

This one asks Claude Code to fix something and runs the tests. If they fail, it tries again with their output. **It calls a real model and costs money.**

<!-- file: flows/fix.yaml -->

```yaml
description: Fix something, with the tests as the judge
limits:
  max_cost_usd: 5
  max_duration: 1h
steps:
  fix:
    agent: builder
    prompt: |
      {{ .Event.task }}
      {{ if .Steps.test }}
      You have tried this before, and your changes are still there. The tests now say:
      {{ .Steps.test.Output }}
      {{ end }}
    max_visits: 3
    next: test
  test:
    gate: go test ./... 2>&1 || exit 1
    then: report
    else: fix
  report:
    shell: git diff --stat
```

<!-- file: mola.yaml -->

```yaml
agents:
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit
    commands: ["go test *"]
```

```bash
mola run fix -set task="Make the parser accept empty input"
```

It leaves the change in your checkout. Mola merges or pushes nothing unless a step of yours does, or [your settings](autonomy.md#deliver-the-work) allow it. [Agents and harnesses](agents.md) sets up the agent, and [Triggers and serve](triggers.md) starts a flow on a schedule, for a pull request or for a ticket.

## Find mistakes

`mola validate` checks the project without running anything:

```text
mola: flow build: step test: next points to unknown step "nope"
mola: flows/build.yaml: step test: yaml: unmarshal errors:
  line 2: field nxt not found in type config.Step
```

It doesn't run your commands or fill in templates. It finds a mistake in a template's syntax and a misspelled field of Mola's own, such as `.Evnt`, but a misspelled field of the event shows up only in a run. To see a flow's path without paying for it, set `harness: echo` on its agents for a while: they answer with the prompt they were given.

Templates and YAML both use quotation marks. If a prompt has `"` in it, put single quotes around it or use a block that starts with `|`. This one fails with "did not find expected key":

```text
prompt: "Topic: {{ default "Git" .Event.topic }}"
```

<!-- {% endraw %} -->
