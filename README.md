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

Shared keys: `output: json` parses the output (this tolerates prose and code fences around the JSON), `timeout`, and `max_visits`. The targets `done` and `fail` end the run. A step with no `next` ends the run successfully. The first step listed is the start unless `start:` says otherwise.

**Hill climbing** uses a score step. It keeps `.Best` and `.Scores`, and takes `then` once `goal` is met. If the score got worse than the best, it takes `regress` when that is set, for example to revert. After `patience` scores in a row with no improvement, it takes `plateau`, or ends the run with status `plateau` if there is none. Otherwise it takes `else`, which usually loops back to the agent step.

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

`.Event` · `.EventID` · `.Vars` (from the flow's `vars:`) · `.Steps.<id>.Output | .JSON | .Exit | .Score | .Visits | .Cost` · `.Last` · `.Iteration` · `.Cost` · `.Best` · `.HasBest` · `.Scores` · `.RunID` · `.RunDir`

Functions: `json`, `prettyjson`, `quote` (sh single-quote), `join`, `default`, `trim`, `base`, `lower`, `upper`, `now "2006-01-02"`, `truncate`, `env`. Step IDs that contain `-` need `index .Steps "my-step"`.

Scripts also receive environment variables: `MOLA_RUN_ID`, `MOLA_RUN_DIR`, `MOLA_FLOW`, `MOLA_STEP`, `MOLA_EVENT`, `MOLA_EVENT_FILE`, `MOLA_LAST_STEP`, `MOLA_LAST_OUTPUT_FILE`, `MOLA_ITERATION`, `MOLA_COST_USD` and `MOLA_BEST_SCORE`.

## Roadmap ideas

- A native Slack trigger (channel or thread watch)
- A beads trigger and sink: run on newly ready issues, and let agents file follow-ups
- A Dolt store backend, for branchable and diffable run history
- Concurrency per flow, a web UI for runs, and resuming Claude sessions across loop iterations
