---
title: mola.yaml
parent: Reference
nav_order: 2
---

# mola.yaml

`mola.yaml` holds everything that the flows of a project share: agents, limits, checks, repositories and the rules for tickets. It is in the project directory, next to `flows/`. This page lists every key.

**Sections:** [settings](#settings) · [agents](#agents) · [pools](#pools) · [harnesses](#harnesses) · [repos](#repos) · [vendors](#vendors) · [prices](#prices) · [checks](#checks) · [hooks](#hooks) · [tickets](#tickets) · [routes](#routes) · [common errors](#common-errors)

<!-- {% raw %} -->

## A complete example

A small project needs only `agents`. This file uses most of the other keys too:

<!-- file: mola.yaml -->

```yaml
settings:
  poll_interval: 2m                 # how often mola serve asks the triggers
  limits:                           # defaults for every flow
    max_steps: 30
    max_cost_usd: 5
    max_duration: 1h
  workspace:
    retention: keep-dirty           # remove clean worktrees that lost
  secrets:
    allow: [fake-key-used-in-fixtures]
  log:
    prompts: true

vendors: [anthropic, openai]        # who may receive code and prompts

prices:                             # USD per million tokens; look up the real ones
  gpt-6.2-sol: {in: 2, out: 10, cache_read: 0.2}

repos:
  shared: ../shared                 # read-only
  notes: {path: ../notes, write: true}

checks:
  test: {run: "make test || exit 1", timeout: 10m}
  own-branch: {run: ./scripts/own-branch.sh}

hooks:                              # around every call that matches
  - {check: own-branch, on: before, match: {access: edit}}

harnesses:
  local-llm:                        # any command: prompt on stdin, answer on stdout
    command: [./scripts/local-llm.sh, --model, "{{ .Model }}"]

agents:
  builder:
    harness: claude-code
    model: claude-sonnet-5-5
    access: edit                    # it may change files
    commands: ["git diff *", "make test"]
    limits: {turns: 40, usd: 2}     # for one call
    protect: ["**/*_test.go"]       # but not these files
    timeout: 20m
    repos: [shared]
  reviewer: {harness: claude-code, model: claude-opus-5-5, access: read, effort: high}
  second-look: {harness: codex, model: gpt-6.2-sol, access: read}
  haiku: {harness: claude-code, model: claude-haiku-5-5, access: none}
  local: {harness: local-llm, model: small}
  sizer:                            # a pool: Mola picks a member for each run
    pool: [haiku, local]
    strategy: thompson
    reward: run

tickets:
  prefix: app
  approve_label: approved

routes:                             # the first rule that matches a ticket wins
  - match: {type: [bug, feature], priority: [0, 1, 2]}
    flow: build
```

The route needs a flow `build` with a ticket trigger, in `flows/build.yaml`:

<!-- file: flows/build.yaml -->

```yaml
trigger: {type: ticket}
limits: {objective_fields: [issue], max_objective_runs: 3}
steps:
  build:
    agent: builder
    prompt: "Do ticket {{ .Event.issue }}: {{ .Event.title }}"
    after: [{check: test, retries: 2}]
```

```bash
mola validate
```

```text
ok: 6 agents, 1 flow
```

## Rules for the whole file

- Every key is optional. Without a `mola.yaml`, a directory counts as an empty project, and `mola validate` says `ok: 0 agents, 0 flows`. A directory that doesn't exist is an error.
- An unknown key is an error, so a typo can't go unnoticed.
- Durations are text with a unit: `90s`, `30m`, `1h30m`. A bare number is an error.
- Relative paths start at the project directory, not at the directory where you run `mola`.
- Values are plain text, unless this page says that they are [templates](templates.md). Mola doesn't replace `$HOME` or other variables in them.
- `mola serve`, `mola poll` and the dashboard read the file when they start. Restart them after a change.
- Don't put credentials here. Agents and scripts inherit the variables of the shell where you start Mola. `mola validate` warns if a value looks like a secret.

## settings

| Key | Default | Meaning |
|---|---|---|
| `state_dir` | `.mola` | Where Mola keeps its databases, outputs and worktrees |
| `poll_interval` | `1m` | How often `mola serve` asks a trigger that has no `every` |
| `limits` | see below | Defaults for the [limits](flow-reference.md#limits) of every flow |
| `log.prompts` | `true` | Save the text of each prompt. With `false`, Mola keeps only its hash |
| `secrets.allow` | none | Exact texts that look like secrets and aren't, such as keys in test data |
| `workspace.backend` | `git` | What makes worktrees: `git` or [`worktrunk`](worktrees.md#worktrunk) |
| `workspace.retention` | `keep-dirty` | `keep-dirty` removes clean worktrees that lost; `all` keeps every one |
| `workspace.project_vars` | `false` | Write a short result to the Git branch's variables. Only with `worktrunk` |
| `project_usd_per_day` | none | The most that this project may cost in a day. Counts only if [your own settings](settings.md) don't have a lower one |
| `autonomy` | empty | Makes [your own settings](settings.md#keys) stricter, with the same keys `approve`, `close`, `findings`, `violations` and `deliver`. It can't allow anything |
| `measurement_lock` | in `state_dir` | Absolute path of a lock file, to share between projects that [measure on one machine](experiments.md#share-a-machine) |

`settings.limits` takes the same keys as a flow. A flow that doesn't set one, or sets it to 0, gets the value from here. A negative number is an error. `max_steps` is 50 if neither sets it. The other limits have no default: **without `max_cost_usd`, a run may spend any amount.**

## agents

An agent is a name for a harness with its model and limits. Each entry is either one agent or a [pool](#pools).

| Key | Default | Meaning |
|---|---|---|
| `harness` | required | `claude-code`, `codex`, `antigravity`, `pi`, `opencode`, `echo` or one from [harnesses](#harnesses) |
| `model` | the CLI's own | The model's name, as the CLI spells it. `antigravity` needs one, and so does an agent whose cost comes from [prices](#prices) |
| `args` | none | More arguments for the CLI, after Mola's own. Those that contradict the keys below are refused |
| `workdir` | the project | Where the agent runs. A [template](templates.md); `~/` works. The directory must exist |
| `env` | none | More environment variables, as plain text |
| `timeout` | `30m` | For one call. A step's `timeout` comes first. A negative one is an error |
| `repos` | none | Names from [repos](#repos) that this agent can use |
| `access` | not set | `none`, `read`, `edit` or `full`: what it may do to files |
| `commands` | none | Shell commands it may run without asking, as patterns. Only with `access: edit` |
| `limits.turns` | none | The most turns in one call, 1 or more |
| `limits.usd` | none | The most dollars for one call, more than 0 |
| `isolate` | `true` for `none` and `read` | Ignore the CLI's settings, hooks and MCP servers |
| `effort` | the CLI's own | `low`, `medium`, `high`, `xhigh` or `max`; `codex` also has `ultra` |
| `protect` | none | [Patterns](agent-limits.md#fields) of files it may not change, relative to its workdir |
| `env_pass` | none | Names of other vendors' credentials it may see. Needs `access` |
| `memory` | `on` | `off` keeps the agent from using `mola memory` and Claude Code's own memory |

**Without `access`, Mola limits nothing**: the CLI's own defaults and your `args` decide. Not every harness takes every key, and Mola refuses one that it can't pass on. Of the keys from `access` down, `pi`, `opencode` and your own commands take only `protect` and `memory`. See [Agent limits](agent-limits.md) for what each one does and doesn't enforce, and run `mola agents` to see it for yours.

## Pools

A pool is a list of agents from which Mola picks one, and learns which does best. Use its name wherever a step wants an agent.

| Key | Default | Meaning |
|---|---|---|
| `pool` | required | The members: names of other agents, each once. A pool can't be a member |
| `strategy` | `thompson` | `thompson`, `ucb`, `epsilon` or `round_robin` |
| `epsilon` | 0 | How often `epsilon` picks at random, from 0 to 1 |
| `sticky` | `true` | Use the same member for the whole run |
| `reward` | `run` | `run`, `score`, `winner`, `promoted`, `verified` or `improvement` |
| `reward_objective` | none | With `reward: score`, the score step that counts |
| `reward_range` | none | Two numbers, low and high: the scores that are worth 0 and 1 |
| `cost_weight` | 0 | What to take off the reward for each dollar |
| `min_pulls` | 1 | Try each member this often before learning decides |
| `by_task` | `false` | Learn separately for each `task_class`. Every flow that uses the pool then needs one |

Everything else, such as `model` or `timeout`, belongs to the members. See [Pools](pools.md) for how to choose a strategy and a reward.

## harnesses

Makes any command usable as an agent:

```yaml
harnesses:
  local-llm:
    command: [./scripts/local-llm.sh, --model, "{{ .Model }}", "--add-dir={{ .Dirs }}"]
agents:
  local: {harness: local-llm, model: small}
```

| Key | Default | Meaning |
|---|---|---|
| `command` | required | The program and its arguments, as a list |

- The prompt comes on standard input. Everything the command prints on standard output is the answer. Any exit code but 0 fails the call.
- Each element is a template that knows `{{ .Model }}`, `{{ .Dirs }}` (all attached repositories) and `{{ .WriteDirs }}` (the writable ones). An element with one of the last two is repeated for each directory, and left out if there is none.
- The agent's `args` come after the command.
- A program with a relative path is looked up from the agent's workdir, which is the project directory unless you set another. `mola validate` doesn't check that it exists.
- Mola learns no cost and no tokens from it. Such a call counts as $0 towards `max_cost_usd`.
- A harness here with the name of a built-in one, such as `claude-code`, replaces that.

## repos

Names other directories that agents and scripts can use:

```yaml
repos:
  shared: ../shared
  notes: {path: ~/work/notes, write: true}
```

| Key | Default | Meaning |
|---|---|---|
| `path` | required | A directory: absolute, relative to the project, or with `~/`. Not a template |
| `write` | `false` | Whether agents may change files there |

- `name: path` is short for a read-only repository. Mola [compares it](agent-limits.md#what-mola-compares) after each call of an agent with `access: none`, `read` or `edit`, also if it [isn't in Git](agent-limits.md#directories-outside-git).
- A name starts with a letter and has only letters, digits and `_`. It can't be `lock`, and two names can't differ only in case.
- An agent sees a repository if its own `repos`, or those of the step, name it. Every script gets all of them, as `$MOLA_REPO_SHARED` and in templates as `{{ .Repos.shared }}`.
- `mola validate` doesn't check that the directory exists. A step that needs a missing one fails.

See [Work with other repositories](worktrees.md#work-with-other-repositories).

## vendors

A list of the companies that may receive your code and prompts: `anthropic`, `openai` and `google`. The default is `[anthropic]`.

If an agent uses `codex` without `openai` in the list, or `antigravity` without `google`, the project doesn't load. **For `pi`, `opencode` and your own commands, Mola can't know who gets the data, and allows them.** Neither the Codex nor the Antigravity adapter has ever run with its real CLI. See [Vendors](vendors.md).

## prices

What a model costs, in US dollars per million tokens. Mola uses it only for a CLI that reports tokens and no cost: `codex` and `antigravity`. The key is the agent's `model`, spelled the same way.

| Key | Default | Meaning |
|---|---|---|
| `in` | required | Input tokens |
| `out` | required | Output tokens |
| `cache_read` | same as `in` | Input read from the cache |
| `cache_write` | 1.25 times `in` | Input written to the cache |

Once `prices` is there, every `codex` agent needs a `model`. Mola has no price list of its own.

## checks

Named commands for [hooks](#hooks), for the `before` and `after` of a step, and for the `check:` of a [plan's task](plans.md#the-file).

| Key | Default | Meaning |
|---|---|---|
| `run` | required | A command for `sh -c`. Not a template: it reads [variables](templates.md#in-hooks) |
| `timeout` | `10m` | How long it may take |

A name starts with a letter or digit and can also have `_`, `.` and `-`. Let the command exit with 0 to accept, 1 to refuse, and anything else if it couldn't tell.

## hooks

A list of commands that run around the agent calls of every flow. For a single step, use [`before` and `after`](flow-reference.md#before-and-after) there.

| Key | Default | Meaning |
|---|---|---|
| `name` | the check's name | Must be unique. Required with `run` |
| `run` or `check` | one is required | A command, or the name of a [check](#checks). `check` is a template |
| `on` | required | `before` or `after` the call |
| `match.agent` | every agent | One name or a list. A pool's name covers its members |
| `match.access` | any, also not set | One level or a list |
| `timeout` | the check's, or `10m` | How long it may take |
| `retries` | 0 | With `on: after`: how often a refusal sends the agent back, 0 to 5 |
| `optional` | `false` | Whether a step may leave it out with `skip_hooks` |

If both parts of `match` are set, both must hold. A relative path at the start of `run` means the project's own copy of the script, also in a worktree. See [Hooks and checks](hooks.md).

## tickets

| Key | Default | Meaning |
|---|---|---|
| `prefix` | `t` | The start of ticket IDs, as in `app-7k2q`. A lowercase letter, then lowercase letters and digits |
| `approve_label` | `approved` | The label without which no ticket runs |
| `stages` | none | Names for `mola advance`, in order, such as `[build, review]`. Lowercase letters, digits and dashes, up to 50 |
| `council` | none | A flow that votes on tickets, see below |
| `source` | `native` | Leave it out. `beads` is no longer supported |

A [council](councils.md) judges a ticket before the routes that ask for its verdict:

```yaml
tickets:
  council:
    flow: size                      # has trigger: {type: council}
    step: vote                      # its parallel step with select: vote
    fields:
      effort: [easy, hard]
```

| Key | Default | Meaning |
|---|---|---|
| `council.flow` | required | The flow that votes. It has `trigger: {type: council}` |
| `council.step` | required | Its parallel step with `select: vote` |
| `council.fields` | required | The fields of the answer, each with the values that count. Write the values in lower case; answers are compared in lower case too |

The step must list each field in `vote_fields` and have a `quorum` of more than half its branches. The flow needs `objective_fields: [issue]` and a `max_objective_runs` of 4 or more, and can't have `max_objective_cost_usd`.

## routes

A list of rules that say which flow gets which ticket. The first one that matches wins.

| Key | Default | Meaning |
|---|---|---|
| `match` | required | What the ticket must have. `{}` matches every ticket, so only the last rule can have it |
| `match.type` | any | `bug`, `feature`, `task` or `chore`: one of these |
| `match.labels` | any | The ticket must have **all** of these. The approval label isn't allowed here |
| `match.priority` | any | 0 (first) to 4: one of these |
| `match.council` | any | For each field, the verdicts that match |
| `flow` | required | A flow with `trigger: {type: ticket}` |

Each condition is one value or a list, and all of them must hold. An epic never runs, so it matches nothing. Every flow with a ticket trigger needs at least one route. To see what your rules do, run `mola route`, or `mola route <ticket>` for one ticket. Neither starts anything. See [Tickets and routing](tickets.md).

<!-- {% endraw %} -->

## Common errors

`mola validate` stops at the first error, so run it again after each fix.

| Message | What to do |
|---|---|
| `field modle not found in type config.Agent` | A typo, or a key in the wrong place. The line number is before it |
| `missing unit in duration "60"` | Write `60s` or `60m` |
| `agent a: harness is required` | Add `harness`, or `pool` if it is a pool |
| `harness codex sends code and prompts to openai, which this project doesn't allow` | Add the `vendors` line that the message prints, if you agree |
| `harness w can't enforce access: edit` | Your own command can't take limits. Remove the key |
| `commands only apply to access: edit` | Add `access: edit`, or remove `commands` |
| `--permission-mode in args contradicts the agent's limits` | Remove it from `args` and use `access` |
| `strategy, epsilon, sticky, reward, cost_weight and min_pulls only apply to pools` | Move them to the agent with `pool` |
| `hook t: needs exactly one of run or check` | Keep one |
| `run is not a template` | Read `$MOLA_EVENT_FILE` and the other [variables](templates.md#environment-variables) in the script |
| `retries only apply to after` | A `before` hook can't send an agent back that hasn't started |
| `flow f has a ticket trigger but no route sends it tickets` | Add a route |
| `ticket flows need limits.objective_fields: [issue]` | Add it, with `max_objective_runs` |
| `route 1 accepts any ticket, so the routes after it can never match` | Move `match: {}` to the end |

`mola validate` finds mistakes in the structure. It doesn't check that a model or a repository exists, and finds [only some mistakes in templates](flow-reference.md#what-validate-finds). Try a new flow with the `echo` harness first.
