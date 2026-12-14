# mola

*Mola* is Latin for "mill". It's a small AI factory: **triggers** produce events, and each event runs a **flow**. A flow is a graph of steps that call agents, run scripts and branch on the results. Loops are allowed and kept bounded by limits.

```
trigger ──event──▶ step ──▶ gate ──then──▶ step ──▶ done
                     ▲        │
                     └─else───┘          (cycles OK, bounded by limits)
```

Agents, prompts, harnesses and models are all set in mola's own YAML. Scheduling is built in, so nothing outside mola is required. Every flow can also be run from the command line, which means an external scheduler such as dagu or cron can drive it.

## Quick start

```bash
go build -o mola ./cmd/mola
./mola -C examples/starter flows
./mola -C examples/starter run climb-demo      # offline loop demo, no model calls
./mola -C examples/starter run bandit-demo     # offline agent-pool demo; then: ./mola -C examples/starter arms
./mola -C examples/starter run pr-digest       # real Claude call
./mola -C examples/starter runs
./mola -C examples/starter show <run-id>
./mola -C examples/starter serve               # poll every triggered flow
```

## Project layout

```
mola.yaml          settings, agents, custom harnesses
flows/*.yaml       one flow per file (file name = flow name)
prompts/           prompt templates (Go text/template)
scripts/           gate / score / shell / trigger scripts
.mola/             state: mola.db (sqlite) and runs/<id>/ working files
```

## Agents and harnesses

```yaml
agents:
  reviewer:
    harness: claude-code          # claude-code | codex | echo | <custom>
    model: claude-opus-5-5
    args: [--permission-mode, plan]
    workdir: ~/src/{{ base .Event.repo }}   # template; a step can override it
    timeout: 30m
    env: {FOO: bar}

harnesses:                        # any CLI that reads the prompt on stdin
  llm:
    command: [llm, -m, "{{.Model}}"]
```

`claude-code` runs `claude -p --output-format json` and records `total_cost_usd`, so cost limits work. `codex` runs `codex exec` (it has not been tested yet). Custom harnesses don't report cost.

## Agent pools

An agent can be a **pool** of other agents. A step that names the pool gets one of its members, picked by a multi-armed bandit that learns from run outcomes:

```yaml
agents:
  fixer-opus:   {harness: claude-code, model: claude-opus-5-5}
  fixer-sonnet: {harness: claude-code, model: claude-sonnet-5-5}
  fixer:                          # steps use `agent: fixer`
    pool: [fixer-opus, fixer-sonnet]
    strategy: thompson            # thompson (default) | ucb | epsilon | round_robin
    epsilon: 0.1                  # for epsilon
    sticky: true                  # default: one arm for the whole run; false re-picks on each visit
    reward: run                   # run (default): 1 if the run succeeded, else 0
                                  # score: the run's best score, clamped to [0,1]
    cost_weight: 0                # reward -= cost_weight * USD spent by the arm in the run
    min_pulls: 1                  # try every arm this many times first (in order)
```

Members must be concrete agents (no nested pools). Each visit is recorded in the `arm_pulls` table, and a run counts as one pull per arm. Rewards are settled when the run ends. Runs that are cancelled stay unsettled and never count. The chosen agent is available as `.Steps.<id>.Agent` and as `MOLA_AGENT` in the agent's environment. `mola arms [pool]` shows pulls, mean reward, cost and (for Thompson) the posterior mean of each arm. `examples/starter/flows/bandit-demo.yaml` is an offline demo.

## Triggers

| type        | fires when                                     | keys |
|-------------|------------------------------------------------|------|
| `manual`    | only via `mola run`                            | |
| `cron`      | each scheduled time (missed times collapse into one event) | `schedule` |
| `github_pr` | a PR's `updatedAt` moves (new commits, comments, reviews) | `repos`, `state`, `every` |
| `script`    | a command prints new items as a JSON array or JSON lines | `command`, `every` |

Shared keys: `every` sets the poll interval, and `backfill: true` fires for items that already exist on the first poll. By default the first poll only records a baseline.

A script trigger receives `MOLA_CURSOR`. It can print `{"_cursor": "..."}` to store a new cursor. Each item should have an `id`, which is used to dedupe events. The script trigger is the hook for a Slack channel or thread, a beads query, or anything else.

## Steps

Each step has exactly one kind:

| kind   | keys | routes to |
|--------|------|-----------|
| prompt | `agent`, `prompt` or `prompt_file`, `workdir` | `next` |
| shell  | `shell` (fails the run on non-zero exit) | `next` |
| gate   | `gate` (exit 0 / 1)  | `then` / `else` |
| score  | `score` (prints a number or `{"score": n}`), `goal`, `minimize`, `patience` | `then` / `else` / `regress` / `plateau` |
| parallel | `parallel:` block (see below) | `next` |

Shared keys: `output: json` parses the output (this tolerates prose and code fences around the JSON), `timeout`, and `max_visits`. The targets `done` and `fail` end the run. A step with no `next` ends the run successfully. The first step listed is the start unless `start:` says otherwise.

**Hill climbing** uses a score step. It keeps `.Best` and `.Scores`, and takes `then` once `goal` is met. If the score got worse than the best, it takes `regress` when that is set, for example to revert. After `patience` scores in a row with no improvement, it takes `plateau`, or ends the run with status `plateau` if there is none. Otherwise it takes `else`, which usually loops back to the agent step.

## Parallel

A parallel step runs the same task on several branches at once and picks a winner:

```yaml
steps:
  attempts:
    parallel:
      branches:                  # each may override agent, prompt / prompt_file, workdir
        - {agent: opus}
        - {agent: sonnet}
        - {agent: codex, prompt: "Try a different approach ({{ .Branch.Index }})"}
      count: 3                   # or N identical branches (pads the list above if larger)
      agent: opus                # defaults for branches
      prompt_file: prompts/fix.md.tmpl
      worktree: true             # each branch gets its own git worktree
      select: best               # all (default) | best | vote | judge
      score: make test-score     # best: sh -c in the branch's workdir
      minimize: false
      judge: reviewer            # judge: agent that picks a winner
      judge_prompt: ...          # judge: optional; must make it reply {"winner": <index>}
      concurrency: 0             # max branches at once, 0 = all
    next: apply
```

- **all** has no winner; the output is a JSON array of `{index, agent, output, score, error, ...}`.
- **best** runs `score` per branch (with `MOLA_BRANCH_INDEX` and `MOLA_BRANCH_OUTPUT_FILE`) and takes the highest (lowest with `minimize`).
- **vote** takes the most common output (JSON compared structurally; ties go to the lowest index). Good for classification.
- **judge** shows the judge agent every successful output as `.Candidates` and parses `{"winner": n}` from its reply.

Branch prompts also see `.Branch.Index | .Agent | .Workdir | .Branch`. With `worktree: true` the branch's workdir (which must be in a git repo) is checked out with `git worktree add` on a branch `mola/<run>/<step>-<i>` under `<run dir>/worktrees/`. The winner's worktree is kept and the others are removed; every git branch is kept. Failed branches are left out of the selection; the step fails only if every branch fails. The step's cost is the sum of all branches plus the judge. Later steps can use `.Steps.<id>.Winner` (-1 if none), `.Branches`, `.WinnerWorkdir` and `.WinnerBranch`. Each branch's output is saved as `<seq>-<step>-b<i>.out` in the run dir. Try `mola -C examples/starter run best-of-n`.

**Pools in branches.** A branch's agent can be a pool. Each branch picks its own arm, ignoring `sticky`, so a parallel step can sample several models from one pool. The pool's reward is still based on how the whole run ended, not on whether its branch won. `examples/starter/flows/best-of-models.yaml` does this for real: Sonnet, Haiku and a `quick` pool branch answer, and an Opus judge picks the winner. That costs about $0.50 per run.

## Limits

These can be set in `mola.yaml` under `settings.limits` as defaults, or on each flow:

```yaml
limits:
  max_steps: 20        # steps executed in one run
  max_cost_usd: 5      # summed harness cost
  max_duration: 1h
```

A run that hits a limit ends with status `limit`.

## Templates

Commands, prompts and workdirs are Go templates with this data:

`.Event` · `.EventID` · `.Vars` (from the flow's `vars:`) · `.Steps.<id>.Output | .JSON | .Exit | .Score | .Visits | .Cost | .Agent` · `.Last` · `.Iteration` · `.Cost` · `.Best` · `.HasBest` · `.Scores` · `.RunID` · `.RunDir`

Functions: `json`, `prettyjson`, `quote` (sh single-quote), `join`, `default`, `trim`, `base`, `lower`, `upper`, `now "2006-01-02"`, `truncate`, `env`. Step IDs that contain `-` need `index .Steps "my-step"`.

Scripts also receive environment variables: `MOLA_RUN_ID`, `MOLA_RUN_DIR`, `MOLA_FLOW`, `MOLA_STEP`, `MOLA_EVENT`, `MOLA_EVENT_FILE`, `MOLA_LAST_STEP`, `MOLA_LAST_OUTPUT_FILE`, `MOLA_ITERATION`, `MOLA_COST_USD` and `MOLA_BEST_SCORE`. Agents also receive `MOLA_AGENT`.

## Roadmap ideas

- A native Slack trigger (channel or thread watch)
- A beads trigger and sink: run on newly ready issues, and let agents file follow-ups
- A Dolt store backend, for branchable and diffable run history
- Concurrency per flow, a web UI for runs, and resuming Claude sessions across loop iterations
