# Getting started with Mola

Start with a local workflow, watch three candidates compete, then carry the winning implementation into a second run. **You don't need a model, API key or Worktrunk for the first five sections.** The [Pi and OpenCode walkthrough](#6-try-pi-or-opencode) is optional and can incur provider charges.

## 1. Build and check the starter project

Use macOS or Linux with Git, Bash and a Go toolchain compatible with [go.mod](go.mod). The first build may need network access to download dependencies. If you already have the repository, skip the clone and open its root directory.

```bash
git clone https://github.com/mlloyd5/mola.git
cd mola
```

```bash
go build -o mola ./cmd/mola
./mola -C examples/starter validate
./mola -C examples/starter flows
```

`-C` selects a **project**: a directory containing `mola.yaml` and `flows/`. Put it **before** the command. The starter should validate with 13 agents and 9 flows. Each project keeps its own history in `.mola/` by default.

The examples below use `./mola` from the repository root. To also make `mola` available from other directories, install it somewhere on your `PATH`:

```bash
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/mola" ./cmd/mola
export PATH="$HOME/.local/bin:$PATH"
```

## 2. Open mission control

In one terminal at the repository root, run:

```bash
./mola -C examples/starter ui
```

Leave it open and run the next section in a second terminal at the **same repository root**. It opens on Attention, which lists anything that needs you, so an empty screen is normal. The examples often finish between refreshes; press **6** to find them in Runs.

| Key | View | What to look for |
|---|---|---|
| `1` | Attention | What needs you: tickets to approve or check, failed runs and winners |
| `2` | Work | Every ticket, and what it waits for |
| `3` | Plans | Each plan with its tasks |
| `4` | Live | Active steps, agents, branches, elapsed time and costs |
| `5` | Flows | Steps, routing decisions and loops |
| `6` | Runs | Recent results; press `Enter` for a timeline |
| `7` | Inbox | Queued events and interrupted work awaiting review |
| `8` | Experiments | Baselines, candidates and patches for named experiments |
| `9` | Pools | Agent selection counts, rewards and reported costs |

Use ↑/↓ to select a row, `Esc` to go back and `q` to quit. Closing the viewer doesn't stop a worker running in another terminal. For a noninteractive view, use `./mola -C examples/starter status -watch`.

## 3. Run three offline workflows

### Follow a loop to its goal

```bash
./mola -C examples/starter run climb-demo
./mola -C examples/starter runs
```

Open the run in **Runs**. The [flow](examples/starter/flows/climb-demo.yaml) alternates between `attempt` and `score`. The simulated scores rise from **0.2 → 0.4 → 0.6 → 0.8**. At 0.8 the goal is met and the loop stops.

### Compare candidates

```bash
result=$(./mola -C examples/starter run best-of-n)
printf '%s\n' "$result"
run_id=${result%% *}
./mola -C examples/starter show "$run_id"
./mola -C examples/starter experiments "$run_id"
./mola -C examples/starter calls "$run_id"
```

The first field of the run summary is its ID. `show` explains which steps ran, `experiments` shows **every candidate**, and `calls` shows the individual agent invocations. In [this example](examples/starter/flows/best-of-n.yaml) the longest answer wins, so expect branch **2**. This is a single competition, not a named experiment with a persistent baseline.

### Watch a pool learn

```bash
for i in {1..20}; do
  ./mola -C examples/starter run bandit-demo || continue
done
./mola -C examples/starter arms dry-pool
```

Failures are intentional **in this demo**. The [gate](examples/starter/flows/bandit-demo.yaml) accepts only `dry2`. Look for a higher mean reward for `dry2` on the Pools screen. The selection strategy explores, so exact counts vary.

For OS-level network restrictions, try `scripts/offline ./mola -C examples/starter run best-of-n`. The launcher blocks direct network access, including remote providers and host loopback services. See [network restrictions and limitations](README.md#telemetry-and-network-access).

## 4. Carry an improvement into the next run

The [counter experiment](examples/experiment/) uses two shell workers. Each edits `value.txt` in its own Git worktree. One adds 1 and the other adds 2. Mola saves a patch before scoring each candidate.

Make a **disposable Git repository** so the experiment doesn't create branches in the Mola source repository. Keep using the same shell for this section and the next one.

```bash
demo=$(mktemp -d)
printf 'Demo project: %s\n' "$demo"
cp -R examples/experiment/. "$demo/"
git -C "$demo" init -q
git -C "$demo" add .
git -C "$demo" -c user.name=Demo -c user.email=demo@example.invalid commit -qm seed
./mola -C "$demo" validate
```

Run the first competition and inspect its two candidates:

```bash
first=$(./mola -C "$demo" run improve)
first_id=${first%% *}
./mola -C "$demo" experiments "$first_id"
```

Look for `"winner": true` in the JSON. The winning score is **2**, but the baseline hasn't changed. **Winning and promotion are separate decisions.** To inspect the diff first, open `./mola -C "$demo" ui`, press **8**, select the winner, press `d`, then `Esc` and `q`. The UI you opened for `examples/starter` won't show this separate project.

Promote the winner and run a second competition:

```bash
./mola -C "$demo" promote "$first_id" 1
./mola -C "$demo" run improve
./mola -C "$demo" experiments -name counter
./mola -C "$demo" experiments -history counter
cat "$demo/value.txt"
```

The `1` in `promote` is the **step sequence** (`seq`), not the branch index. You can also promote from the UI with `p` then `y`; use one method, not both.

| Round | Starting value | Candidate scores | Accepted value after these commands |
|---|---:|---|---:|
| 1 | 0 | 1, 2 | 2 |
| 2 | 2 | 3, 4 | 2, until you promote again |

The source file still reads **0**. Promotion verifies the patch in a fresh clone and changes the baseline in SQLite. It doesn't merge, commit or push. Warnings about keeping dirty worktrees are expected. Keep the project, `.mola/` and Git history together if you want to resume later.

## 5. Try automatic promotion offline

Add a second flow to the disposable project. Use a new experiment name because the evaluation policy is changing. This leaves the manual `counter` history intact.

```bash
cat > "$demo/flows/auto.yaml" <<'YAML'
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
YAML
./mola -C "$demo" validate
for i in {1..5}; do
  ./mola -C "$demo" run auto || break
done
./mola -C "$demo" experiments -history autonomous-counter
```

On a fresh experiment, expect **0 → 2 → 4 → 6 → 8 → 10**. Mola measures the untouched seed, then verifies and remeasures each winning patch in fresh clones. Here the median must improve by at least 1, and the worst new sample must beat the best baseline sample. A run can succeed without promotion, so check `reviews` and `changes` in the history.

To undo an acceptance, copy a previously accepted attempt ID from `changes` and run `./mola -C "$demo" rollback autonomous-counter ATTEMPT_ID`, replacing `ATTEMPT_ID`. Rollback verifies that implementation and records a new generation. This demo's verifier requires a positive value, so it won't accept a rollback to the zero seed.

## 6. Try Pi or OpenCode

**These commands can send data to a provider and incur charges.** Install and authenticate the CLI you want to try. The [starter profiles](examples/starter/mola.yaml) use Pi with `--no-tools` and OpenCode with `--agent plan`. These are different permission modes, not equivalent sandboxes.

Run either command, or both for a comparison:

```bash
./mola -C examples/starter run ask -pin assistant=pi \
  -set 'task=Explain how a multi-armed bandit works.'
./mola -C examples/starter run ask -pin assistant=opencode \
  -set 'task=Explain how a multi-armed bandit works.'
```

To read each answer, run `./mola -C examples/starter show RUN_ID`, replacing `RUN_ID` with the ID from the run summary. `-pin` selects a pool member for one run without changing [the workflow](examples/starter/flows/ask.yaml). If both CLIs are configured, omit `-pin` to let the starter's round-robin pool choose:

```bash
./mola -C examples/starter run ask -set 'task=What is a Git worktree?'
./mola -C examples/starter arms assistant
```

## 7. Set up your own optimization project

Start in a trusted Git repository with a repeatable benchmark and independent correctness tests. The example below assumes a Go project and coding-capable Pi and OpenCode profiles. Review each CLI's tool permissions before allowing edits. Worktrees separate files, **not credentials or processes**.

Add `.mola/` to `.gitignore`. Create `flows/`, `prompts/` and `scripts/` if needed. If the project already has a `mola.yaml`, merge these settings rather than overwriting it.

**`mola.yaml`**

```yaml
settings:
  workspace: {backend: git, retention: all}
  limits: {max_steps: 10, max_cost_usd: 5, max_duration: 30m}
agents:
  pi-coder: {harness: pi, timeout: 15m}
  opencode-coder: {harness: opencode, timeout: 15m}
  optimizer:
    pool: [pi-coder, opencode-coder]
    strategy: thompson
    reward: improvement
    reward_range: [0, 100]
    by_task: true
```

**`flows/optimize.yaml`**

```yaml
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
      auto_promote: false
```

**`prompts/optimize.md.tmpl`**

```text
Improve application throughput. The accepted score is {{ .Branch.BaselineScore }}.
Preserve the public API. Do not change tests, benchmarks or fixtures.
Work only in this checkout. Explicitly stage intended new source files.
Do not commit or push. Summarize your change and why it should help.
```

**`scripts/benchmark.sh`** is project-specific. It must run on the untouched commit and each candidate, exit nonzero on failure and print a number or `{"score": 1245.7}` on its last nonempty line. Higher wins by default. For latency, set `minimize: true` inside `parallel`. Adjust `reward_range` to the scale of your metric. Add trusted test files and fixture directories to `evaluation_files`; the `constraints` list alone doesn't enforce correctness.

Commit the configuration, prompt, benchmark and tests **before running** so fresh checkouts contain everything they need. With `mola` on your `PATH`, run from your project root:

```bash
mola validate
mola run optimize
mola experiments -name application-throughput-v1
mola ui
```

`count: 2` samples the pool twice and may pick the same worker twice. For exactly one attempt per CLI, replace `agent` and `count` with `branches: [{agent: pi-coder}, {agent: opencode-coder}]`. Those direct calls won't train the pool.

Keep manual promotion until you trust the benchmark and independent checks. A local cost limit is **not a hard spending cap**: concurrent calls can exceed it and some harnesses don't report prices. Review [objective budgets](README.md#limits) before unattended runs.

## 8. Add optional tools and scheduling

- **Worktrunk:** With `wt` installed, change `settings.workspace.backend` to `worktrunk`. Set `project_vars: true` alongside it to expose candidate labels in Worktrunk. See [workspace configuration](README.md#optional-worktrunk-backend).
- **Tickets:** See how [tickets are routed to flows](README.md#routing-tickets), then [try native tickets](README.md#try-native-tickets) in `examples/tickets`, offline. A project that kept its tickets in Beads [moves them](README.md#moving-a-project-from-beads) with `mola ticket import -from-beads`.
- **Scheduling:** Add a trigger at the flow root, alongside `steps`. For example, `trigger: {type: cron, schedule: "0 */4 * * *"}` schedules a run every four hours. `mola serve` watches **all triggered flows in the selected project**. Review them before starting it; the starter includes real GitHub and Claude integrations. Open `mola ui` in a second terminal to monitor it.

If a worker stops unexpectedly, inspect `mola inbox` and [the recovery instructions](README.md#durable-delivery-and-recovery) before retrying. For the full configuration reference, see the [README](README.md).
