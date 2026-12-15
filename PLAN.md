# Mola implementation plan

Mola should be able to answer three questions after a run: **What did we try? Did it work? Can we reproduce or continue it with another agent?** This plan distinguishes the existing engine from proposed work. `README.md` is the reference for features available today.

## Product and architecture

Keep the orchestration engine in Go. Mola owns the outer loop: acquire work, select a strategy, isolate the attempt, measure it, decide whether to retry or promote, and record the evidence. A harness owns the inner loop: model requests, context, tools and immediate reasoning. A successful CLI exit is not evidence of a successful change.

```text
manual / cron / GitHub / script / future Beads
                   ↓
       durable inbox → bounded flow → candidate workspaces
                            ↑           ↓
                      retry / stop ← independent evaluation
                                        ↓
                              checkpoint + decision → learning
```

Keep YAML for repeatable flows and Go templates for prompts. Preserve CLI and headless operation. Don't rewrite in TypeScript or require an interactive agent, a database server or a particular editor. Add optional Pi extensions in TypeScript only for capabilities that genuinely require running inside Pi.

## Decisions and boundaries

| Component | Responsibility | Boundary |
|---|---|---|
| Mola + SQLite | Authoritative queue, run/step history, budgets, attempts, measurements and rewards | Never branch live claims, cursors or budgets. Start with a single local scheduler. |
| Git | Immutable source baselines and candidate revisions | A branch name or a dirty checkout is not a checkpoint. No automatic push or merge. |
| Native Git / optional Worktrunk (`wt`) | Provision, inspect and retire isolated worktrees | Mola owns retention and promotion. Worktrees separate files, not credentials, processes or hardware. |
| Pi, OpenCode, Claude Code, Codex, echo, custom commands | Replaceable workers with per-member model, flags, environment, timeout and tool policy | No implicit fallback that could repeat side effects. Keep prompts and artifacts portable. |
| Optional Beads | Ready issues, dependencies, blockers, durable handoffs and discovered work | Use the CLI/API, not Beads' internal tables. Mola owns execution and verification. |
| Optional Dolt | Versioned datasets and policy comparisons if needed | Defer until SQL snapshots + Git cannot meet a concrete branch/merge requirement. |
| Future Charm/Bubble Tea TUI | Observe and control runs, inspired by Crush | Use the same engine as the CLI, not a second agent loop. |

## Feedback loops and failure modes

| Loop | Existing behavior | Next invariant |
|---|---|---|
| Events | Poll and mark events seen before running | Acknowledging a cursor must not lose unstarted work after interruption. |
| Review → fix → verify | Gate and visit limits within a run | Validate structured output, use named artifacts and isolate edits. Bound self-triggering pushes across runs. |
| Hill climbing | Goals, minimize, patience, regression and plateau | Keep independent objective histories. Restore the best verified **revision**, not just a number. |
| Parallel competition | `all`, `best`, `vote`, `judge` | Record every candidate, including losers and failures. Allow rejection of all candidates. |
| Agent routing | Thompson, UCB, epsilon, round robin, sticky pools | Reward attributable outcomes, not the success of an unrelated branch. Normalize direction and scale. |
| Workflow optimization | Not yet automated | Compare prompt, harness, tools, model, context and workflow variants on controlled tasks with held-out verification. |

## Implementation milestones

### 0. Harness interchangeability (implemented)

- [x] Add Pi JSON and OpenCode standalone JSON adapters. Parse final answers, costs and session identifiers. Keep CLI-specific flags on members.
- [x] Allow `mola run ask -pin assistant=pi` or `-pin assistant=opencode` for a single run; otherwise use the configured pool. Include pinned results in history.
- [ ] Persist comparable usage, timing, model/config fingerprints and failure categories. Distinguish unknown from zero cost. Add Pi RPC only for explicit session continuity or steering. Reviewers should normally get fresh contexts.

### 1. Recoverable parallel experiments (first implementation slice)

- [x] Give each parallel candidate a durable identity `(run, step sequence, branch index)` in SQLite. Record agent, harness, model, output, score, cost, error, selection and workspace provenance. Inspect past attempts from the CLI without relying on a live worktree.
- [x] Extract native Git workspace operations. Pin one starting commit per source checkout for a competition. Keep the current Git default, subdirectory behavior and per-visit names.
- [x] Prevent destructive cleanup of unrecorded edits. Keep dirty worktrees for inspection until a recoverable checkpoint exists; never force-delete on failure. Preserve winners and `all` mode. Verify this with real local Git repositories.
- [x] Add opt-in Worktrunk creation and removal, using explicit base and path, no shell directory changes, no blanket hook approval, and foreground cleanup. Test command contracts with a stub.
- [ ] Verify Worktrunk with a real installed version before recommending it for unattended use. The local environment has Git but no `wt`.

### 2. Checkpoints, ancestry and promotion

- [ ] Introduce named experiments spanning runs. Link parent attempt, immutable base, candidate commit or patch, evaluator version, task, prompt hash, parameters and environment. Capture what was evaluated, not modifications made by the evaluator.
- [ ] Define a policy for tracked, new, ignored, binary and sensitive files. Verify restoration in a clean checkout before retiring a dirty workspace. Keep failed evidence; garbage-collect only owned, recoverable candidates using explicit retention rules.
- [ ] Start each round from a pinned accepted baseline. Require constraints and independent tests before promotion. Reject stale promotions if the baseline moved. Never confuse winning a round with permission to publish.
- [ ] Project IDs and summaries into Worktrunk branch variables and `wt list` for inspection. Use trusted blocking setup hooks for prerequisites; keep background hooks out of timed measurements. Do not copy credentials or mutable state into candidates.

### 3. Reliability before unattended use

- [ ] Atomically persist event payloads, deduplication keys and next cursor. Add claims, leases, recovery, bounded retries and a manual reconciliation state for ambiguous external side effects. Page GitHub results and handle equal timestamps.
- [ ] Bind work and spend to a logical objective across retries, PR updates and spawned issues. Document soft limits, flag final-step overruns, reserve parallel budgets when possible, and fail closed when a hard limit cannot be enforced.
- [ ] Save the PR review from the review step, not the empty gate output. Validate its schema. Pass untrusted text via data files rather than shell source. Separate testing from privileged publishing, require explicit approval and suppress self-trigger loops.
- [ ] Reconcile interrupted runs, worktrees and unsettled rewards at startup. Keep run finalization and reward settlement consistent.

### 4. Evaluation and learning

- [ ] Separate objective histories and normalization. Record repeated measurements and noise, trade off cost only when known, and serialize measurements that compete for the same hardware.
- [ ] Add opt-in branch winner, verified score and improvement rewards alongside run-level rewards. Attribute costs to the actual invocation; don't reward losing candidates just because the overall run succeeded. Track task categories before adopting contextual bandits.
- [ ] Support blinded judging, deterministic tie rules, judge evidence and acceptance thresholds. Compare Pi and OpenCode on the same task, base, model and tool permissions, measuring completion, quality, time, tokens and cost. Keep exploration and holdout tasks distinct.

### 5. Portable memory and operator experience

- [ ] Prototype Beads via the existing script trigger, then add explicit claim/release, updates, dependencies and completion. Cap duplicate follow-ups, task depth and total spend. Test that two workers cannot both claim the same task.
- [ ] Generate compact handoffs with objective, constraints, accepted baseline, failed attempts, decisions, artifact references and remaining budget. Resume Pi work with OpenCode without requiring Pi's transcript.
- [ ] Add a Go TUI for queues, flow graphs, live events, diffs, experiments, approvals, model costs and pool statistics. Prefer Worktrunk's existing picker for workspace browsing.
- [ ] Evaluate Dolt only against a real dataset-versioning need. Consider containers/remote workers and additional harnesses only behind demonstrated interfaces.

## Verification and release criteria

Use temporary projects, local Git repos and simulated CLIs by default. Run `go test ./...`, `go test -race ./...`, `go vet ./...` and validate `examples/starter`. Keep existing YAML working without optional binaries. Each milestone needs negative tests (interruption, malformed output, dirty checkout, failed evaluation or missing tool) and a documented way to inspect the result. Live model calls, pushes, merges and deleting user work are never prerequisites for CI.

References: [Worktrunk switch](https://worktrunk.dev/switch/), [remove](https://worktrunk.dev/remove/), [hooks](https://worktrunk.dev/hook/), [branch variables](https://worktrunk.dev/config/#wt-config-state-vars), [Beads](https://github.com/steveyegge/beads), [Dolt](https://github.com/dolthub/dolt).
