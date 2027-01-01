# Mola implementation plan

Mola should be able to answer three questions after a run: **What did we try? Did it work? Can we reproduce or continue it with another agent?** This plan distinguishes the existing engine from proposed work. The [documentation](docs/index.md) describes the features available today.

## Product and architecture

Keep the orchestration engine in Go. Mola owns the outer loop: acquire work, select a strategy, isolate the attempt, measure it, decide whether to retry or promote, and record the evidence. A harness owns the inner loop: model requests, context, tools and immediate reasoning. A successful CLI exit is not evidence of a successful change.

```text
manual / cron / GitHub / script / tickets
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
| Git | Immutable source baselines and candidate revisions | A branch name or a dirty checkout is not a checkpoint. No automatic push or merge unless the owner's settings allow it. |
| Native Git / optional Worktrunk (`wt`) | Provision, inspect and retire isolated worktrees | Mola owns retention and promotion. Worktrees separate files, not credentials, processes or hardware. |
| Pi, OpenCode, Claude Code, Codex, Antigravity (read only), echo, custom commands | Replaceable workers with per-member model, flags, environment, timeout and tool policy | No implicit fallback that could repeat side effects. Keep prompts and artifacts portable. |
| Native tickets (`tickets.db`) | Ready issues, dependencies, blockers, approval, durable handoffs and discovered work | Every change moves the revision; writes go through `internal/ticketdb` and the secret scanner. Runs note their own ticket and file new ones; the operator approves and closes. One local store per state directory, no sync. |
| Import from Beads | A one-way move of a Beads project's tickets into the native store (`mola ticket import -from-beads`) | Reads `bd export` output, from a file or by running `bd`; Mola doesn't otherwise read or write Beads. The Beads adapter was removed once the native store covered its use. |
| Optional Dolt | Versioned datasets and policy comparisons if needed | Defer until SQL snapshots + Git cannot meet a concrete branch/merge requirement. |
| Charm/Bubble Tea TUI | Observe and control runs, inspired by Crush | Use the same engine as the CLI, not a second agent loop. |

## Feedback loops and failure modes

| Loop | Existing behavior | Next invariant |
|---|---|---|
| Events | Durable inbox with fenced delivery claims | Acknowledging a cursor must not lose unstarted work after interruption. |
| Review → fix → verify | Validated local review; push or merge only if the owner's settings allow it | Validate structured output, use named artifacts and isolate edits. Bound self-triggering pushes across runs. |
| Hill climbing | Goals, minimize, patience, regression and plateau | Keep independent objective histories. Restore the best verified **revision**, not just a number. |
| Parallel competition | `all`, `best`, `vote`, `judge` | Record every candidate, including losers and failures. Allow rejection of all candidates. |
| Agent routing | Thompson, UCB, epsilon, round robin, sticky pools | Reward attributable outcomes, not the success of an unrelated branch. Normalize direction and scale. |
| Workflow optimization | Not yet automated | Compare prompt, harness, tools, model, context and workflow variants on controlled tasks with held-out verification. |

## Implementation milestones

### 0. Harness interchangeability (implemented)

- [x] Add Pi JSON and OpenCode standalone JSON adapters. Parse final answers, costs and session identifiers. Keep CLI-specific flags on members.
- [x] Allow `mola run ask -pin assistant=pi` or `-pin assistant=opencode` for a single run; otherwise use the configured pool. Include pinned results in history.
- [x] Persist per-invocation timing, agent/config and prompt fingerprints, reported Pi/OpenCode input/output tokens, failure categories and explicit cost coverage. Inspect via `mola calls`.
- [ ] Add Pi RPC only for explicit session continuity or steering. Reviewers should normally get fresh contexts.

### 1. Recoverable parallel experiments (first implementation slice)

- [x] Give each parallel candidate a durable identity `(run, step sequence, branch index)` in SQLite. Record agent, harness, model, output, score, cost, error, selection and workspace provenance. Inspect past attempts from the CLI without relying on a live worktree.
- [x] Extract native Git workspace operations. Pin one starting commit per source checkout for a competition. Keep the current Git default, subdirectory behavior and per-visit names.
- [x] Prevent destructive cleanup of unrecorded edits. Keep dirty worktrees for inspection until a recoverable checkpoint exists; never force-delete on failure. Preserve winners and `all` mode. Verify this with real local Git repositories.
- [x] Add opt-in Worktrunk creation and removal, using explicit base and path, no shell directory changes, no blanket hook approval, and foreground cleanup. Test command contracts with a stub.
- [x] Test creation and foreground removal with the real Worktrunk CLI (v0.85.1), verifying branch retention. Keep the stub test for hosts without `wt`.

### 2. Checkpoints, ancestry and promotion

- [x] Opt-in tracked patches before scoring, SHA-256 metadata and replay test with a staged binary. Reject untracked additions instead of implicitly staging files.

- [x] Named experiments spanning runs. Link parent attempt, pinned base, cumulative patch, run/event, prompt and worker hashes and evaluator command fingerprint. See `examples/experiment`.
- [x] Fingerprint a declared task/dependency/environment version and measure the untouched seed before automatic decisions.
- [x] Protect declared evaluation files/directories against the pinned Git tree at selection and replay. Record automatic and manual review outcomes and rejection stages.
- [x] Hash declared external evaluation files (including fixture or dependency manifests) and recheck those fingerprints before promotion.
- [x] Refuse common credential paths, keep ignored and dirty files, verify checkpoint recovery before removing clean checkouts. Explicit `keep-dirty` or `all` retention and previewable `cleanup` for owned successful losers.
- [ ] Only consider retiring dirty trees with complete, independently restorable contents and explicit consent; tracked patches alone do not qualify.
- [x] Start each round from the pinned base plus accepted patch. Manual `mola promote` requires independent verification on replay, strict improvement over prior accepted scores and an atomic parent check. No automatic merge or push.
- [x] Rollback as a new, audited generation (including A→B→A protection). Optional automatic promotion after success requires a measured seed, evaluator version, independent verification and strict improvement on replay.
- [x] Record three samples and median for measured seeds and replayed winners, serialized across Mola processes sharing a state directory.
- [x] Opt-in ID and summary projection into Worktrunk branch variables usable in `wt list`. Verified on installed CLI.
- [ ] Add allowlisted blocking setup hooks only when prerequisites need them. Keep hook approval off by default.

### 3. Reliability before unattended use

- [x] Apply shared subprocess telemetry opt-outs, strip exporter settings and disable known background update requests. Preserve intentional provider access. Recheck telemetry defaults whenever adding or upgrading dependencies.
- [x] Add fail-closed `scripts/offline` launcher; test denial against a real loopback listener on macOS. Linux requires working unprivileged network namespaces.
- [ ] Exercise Linux namespace enforcement in CI and qualify stricter deployments that also isolate filesystem, brokers and inherited capabilities.

- [x] Atomically persist event payloads, deduplication keys and next cursor. Add claims, leases, recovery, bounded retries and a manual reconciliation state for ambiguous external side effects. Page GitHub results and handle equal timestamps.
- [x] Bound work per flow and stable objective fields across runs, including PR updates. Flag final-step overruns, reserve parallel estimates atomically and reject unpriced work under an objective spend policy.
- [x] Share admissions and reservations using an explicit objective group and stable root identifiers across flows. Require provider enforcement for hard caps; local limits are soft.
- [x] Save and validate the PR review directly, never injecting its content into shell source. No privileged publisher in the starter.
- [x] Redact likely credentials before SQLite, run files and logs; refuse patches containing them. Native ticket writes are scanned in-process, `mola scan` checks text bound for other versioned stores, and `validate` warns about literals in project YAML. Accident prevention, not a barrier against a worker that hides or encodes a secret.
- [ ] Build an isolated opt-in repair/test flow and a separate operator-approved publisher with idempotency keys.
- [x] Share structured credential detection across scans, saved data and patch refusal. Quarantine unusable deliveries without blocking subsequent work or advancing the cursor separately.
- [x] Finalize status, ordinary rewards and inbox state in one transaction. Recover expired delivery leases on poll. Ambiguous effects require operator review.
- [x] Operator-confirmed stale manual run reconciliation, interrupted invocation accounting and non-destructive inspection of retained worktrees.

### 4. Evaluation and learning

- [x] Per-step score histories and direction-aware normalization with optional ranges. Skip cost-weighted learning on incomplete pricing.
- [x] Add minimum median improvement and optional strict sample-range separation.
- [x] Allow cooperating projects to share a measurement lock per device. Scope: controlled replays, not other processes or initial branch-selection timings.
- [x] Per-invocation cost attribution, opt-in candidate winner, normalized branch score and promotion rewards. Keep legacy run-level policy selectable.
- [x] Capture task class, original reward bounds and normalized verified or improvement rewards. Keep holdouts out of pool learning.
- [x] Optional pool routing by declared task class and `arms -class` inspection. No contextual model dependency.
- [x] Optional metadata-blind judge prompts, deterministic ties, persisted judge output and absolute score thresholds.
- [x] Offline paired Pi/OpenCode holdout fixture checks identical prompts, model, pinned checkout, scoring, timings, token counts, known zero and unknown pricing with simulated text-only CLIs.
- [ ] Qualify real harness comparisons with equivalent permissions, identical model and representative held-out tasks. A simulated fixture isn't model-performance evidence.

### 5. Portable memory and operator experience

- [x] Optional Beads script project: dependency-aware ready work, revision-guarded claims, status/owner-guarded notes, release and completion. Test competing workers with installed Beads 1.4.0. No follow-up creation. (Removed with the Beads adapter.)
- [x] Native ticket store in SQLite (`internal/ticketdb`) behind a `Source` interface, with `mola ticket`, `tickets.source` routing, rules for what a run may write, and follow-up tickets filed by runs that wait for approval. See [docs/ticket-store.md](docs/ticket-store.md).
- [x] `examples/tickets` (offline, claimed and noted with `mola ticket`) and the `mola-tickets` agent skill.
- [x] Ticket export and import (`mola ticket export`, `import`), including `import -from-beads` with the agreed mapping. Verified against `bd` 1.4.0.
- [x] Decide whether to keep the Beads adapter: removed. Native is the only ticket source, `tickets.source: beads` fails to load with how to move, and `mola ticket import -from-beads [file|-]` stays as a one-way move. See [docs/ticket-store.md](docs/ticket-store.md#decisions).
- [x] Ordered routes from approved tickets to flows, with a read-only dry run per ticket, project or list of projects. Recheck approval, revision and destination before starting queued work.
- [x] Routes on a council's verdict, judged before approval, keyed by what was judged and held when the council can't run. An approval covers the flow the operator saw.
- [x] Attention and Work screens across listed projects, with confirmed operator decisions that act on the item as it was shown.
- [ ] Herdr plugin that opens the dashboard and planning chats.
- [ ] Reload and pause flows without restarting `serve`.
- [ ] Idea, not planned: a native Slack trigger that watches a channel or a thread.
- [ ] Idea, not planned: explicit session resumption when a handoff isn't enough.
- [x] Compact JSON handoffs with flow description, candidate outcomes and digests, current baselines and objective budget. Consume as an event without requiring a harness transcript.
- [x] Include declared task constraints and decision stages in handoffs. Do not export raw events, transcripts, verifier errors or free-text judge rationales.
- [x] Show unfinished flows, steps, visits, elapsed time, completed costs and stale heartbeats in `mola status -watch` or JSON.
- [x] Bubble Tea v2 TUI for live worker calls and costs, flow edges, recent runs, queue review, candidate diffs, approval and pool statistics.
- [x] Per-run timeline with metadata-only step and call details, measured scores, winners, cost coverage and timings. Leave workspace browsing to Git/Worktrunk.
- [ ] Evaluate Dolt only against a real dataset-versioning need. Consider containers/remote workers and additional harnesses only behind demonstrated interfaces.

### 6. Plans carried out by limited agents

The [decisions](docs/decisions/2026-12-24-agent-flows.md) behind this round are recorded. So are the later ones on [what the owner's settings let Mola decide](docs/decisions/2026-12-31-autonomy.md).

- [x] Record how each agent call ended, with refused tools and turns, and save its prompt with likely secrets replaced. See [docs/calls.md](docs/calls.md).
- [x] Search and query past runs with `mola memory`, with no summarizing model in between. See [docs/memory.md](docs/memory.md).
- [x] Limit what an agent may do (`access`, `commands`, `protect`, `limits`) and compare the workspace after every call. See [docs/agent-limits.md](docs/agent-limits.md).
- [x] Turn a plan file into an epic with a ticket for each task, start what is ready and move it through its stages. See [docs/plans.md](docs/plans.md).
- [x] A list of vendors that may receive the project's code, adapters for Codex and Antigravity, and `mola doctor`. See [docs/vendors.md](docs/vendors.md).
- [x] Hooks and named checks around agent calls, with retries. See [docs/hooks.md](docs/hooks.md).
- [x] Keep what reviewers find as findings that a command can prove, and never count an incomplete review as a clean one. See [docs/reviews.md](docs/reviews.md).
- [x] Carry a plan from file to closed tickets in the dashboard. See [docs/tui.md](docs/tui.md).
- [x] Documentation as one set of pages in `docs/`, for github.com and GitHub Pages: a first run, a tutorial, guides, a reference and troubleshooting. Tests check its links, that the reference has every command and YAML key, and that the project files shown in full load.
- [x] A message board on which agents talk to each other, claim pieces of a job and reopen them. See [docs/board.md](docs/board.md).
- [x] An example for each main use that runs offline, and a block in its README for real agents. Tests run the commands of the README and load both versions.
- [ ] Check the Claude Code, Codex and Antigravity limits with real calls (`mola doctor -live`). The Codex and Antigravity adapters have only run against stand-ins.
- [ ] Isolate an agent from the settings of an attached outside repository when its workdir is in there.

## Implementation decisions and deviations

- **Operator controls:** reconcile manually after stopping the worker. Do not clean up on startup: an old heartbeat cannot distinguish a crash from sleep. Never force-delete evidence. Worktrunk labels are opt-in and exclude outputs. The TUI refreshes SQLite snapshots rather than opening a network service. Bubble Tea and Lip Gloss v2 replace the deprecated v1 APIs. No analytics or HTTP client appeared in the CLI dependency scan.
- **Budgets:** estimates reduce concurrent overcommit, but a single call can overrun them. An unpriced call blocks objective spending; it does not prove the call was free. Keys are typed and flow-scoped unless an objective group is configured; select stable identifiers rather than arbitrary model output.
- **Tickets:** keep writes out of the trigger itself. Flows claim with a guarded write in their first step instead of claiming during discovery; only explicit operator actions release or complete. Runs may file follow-ups natively: they wait for approval like any ticket, link back to the run's ticket, and the operator can close everything one run filed at once. The demonstrations plan with echo to avoid unintended inference costs.
- **Routing:** rules live in each project's `mola.yaml`, not in the project list, so a project's behavior is reviewable in its own Git history. Every ticket flow evaluates the whole table, which gives each ticket one owner without a separate router process. Native tickets move their revision on every change, labels included, so approval is a compare-and-set. Mola also rechecks a queued ticket before starting it. A dropped delivery is forgotten so restored approval works at the same revision. Ticket flows must bound runs per ticket because any edit is a new event.
- **Dashboard:** tickets are read on each refresh, since a read is a local query; approval compares the ticket with what was displayed and is guarded by the revision it read. (While Mola also read Beads, Beads projects shared one reading per 30 seconds and kept a short approval race.) Dismissals only hide items.
- **Trigger safety:** only pre-start leases retry automatically (three claims). A started run may already have affected a remote service, so a timeout/cancellation or expired lease goes to manual review, not automatic replay. Recovery happens during polling, not by watching status. A subsequent queued event may proceed. No exactly-once claim for external systems.
- **PR automation:** removed the starter's autonomous checkout/fix/push loop rather than giving a model write access to a developer checkout. Save one local schema-checked report per run; publication and fixes remain human decisions. GitHub PR trigger uses paginated GraphQL; equal times use a boundary ID set. The separate digest search script is still bounded.
- **Learning:** keep `reward: run` for compatibility. Winner and promoted modes are opt-in, count individual branch pulls and avoid assigning the full successful run to every arm. An unpromoted winner in promoted mode has no positive reward; only a recorded decision can grant it.
- **Redaction:** preserve field context when scanning structured evidence; numeric matches become JSON strings, not invalid bare markers. Redact verifier diagnostics before truncation and cover errors outside the structured logger. Cap each new checkpoint diff and preflight file listing at 16 MiB per candidate rather than splitting multiline matches or spilling unscanned data to disk. This is not a process-wide memory limit or a migration of earlier artifacts.
- **Credential documents:** index configured JSON credentials by token count. Normalize only candidate spans with a matching count, not every subtree. For Git, inspect old and new lines with context within each hunk, never rewrite a patch or concatenate unrelated hunks. Treat a fully redacted event or malformed queued payload as `quarantined`, not a worker failure: keep deduplication, allow `ack` but not `retry`, and continue draining valid events.
- **Review evidence:** the review journal records pending, rejected (stage only) and accepted outcomes. Accepting the baseline, recording acceptance and settling decision rewards share a transaction. A pending record isn't permission to re-run a verifier. Handoffs reference immutable run metadata and the current accepted baseline, not full database snapshots.
- **Reproducibility:** use an operator-declared `evaluation_version` in the fingerprint, not a dump of environment variables, tool paths or secrets. Declared extra scripts/manifests can be hashed, but a version is not proof the environment was identical. Median-of-three is a starting policy, not a significance test. Only controlled replays are serialized; initial selection remains parallel. Shared hardware requires a configured lock file on a filesystem supporting advisory locks.
- **Promotion:** success and promotion are separate decisions. A failed or interrupted post-run promotion leaves the prior baseline intact; review logs/history and explicitly retry. Rollback verifies the target under the same constraints, even for the seed. No automatic Git publication, dirty-worktree deletion or change to global tool settings.

## Verification and release criteria

Use temporary projects, local Git repos and simulated CLIs by default. Run `go test ./...`, `go test -race ./...` and `go vet ./...`. The tests also load every project in `examples/`, run the commands of the READMEs there that start in a copy, and check the documentation. Keep existing YAML working without optional binaries. Each milestone needs negative tests (interruption, malformed output, dirty checkout, failed evaluation or missing tool) and a documented way to inspect the result. Live model calls, pushes, merges and deleting user work are never prerequisites for CI.

### Offline verification record

- `go test ./internal/secret -run '^$' -bench BenchmarkNestedJSON -benchmem` checks the 1,600-level nested array case. Synthetic regressions cover reformatted and quoted credentials, AWS field casing, multiline diff sides, an unusable head delivery followed by valid work, restart and acknowledgement without retry.
- Synthetic credentials exercise nested JSON in the inbox, SQLite/WAL, step and branch files, CLI poll and verification failures, dashboard errors and webhook/signed URLs. A temporary Git test checks that an oversized diff leaves the worker's changes intact without writing a patch.
- A process-level interruption probe killed a poller after the first of two events started. After simulated lease expiry the next process ran the second exactly once, left the first in review, and accepted an operator acknowledgement. In-tree tests cover transaction rollback, duplicate claims from two connections, lease fencing, restart with an unavailable trigger, timeout review, retries and late settlement.
- The installed Worktrunk backend ran two measured automatic rounds in a disposable Git repository (seed 0 → 2 → 4), projected the winning branch label and rolled back to 2 at generation 3. The original checkout stayed unchanged. Tests also exercise invalid digests, generation reuse, incomplete measurements, changed manifests and advisory-lock contention.
- A pseudo-terminal smoke test opened the dashboard, browsed experiments, inspected a verified diff and quit. In-tree UI tests exercise live calls, timeline, tab data, escaping, digest mismatch and explicit approval.
- `go test ./cmd/mola -run TestTicketsExample` drives `examples/tickets` from creation and approval through claim, note, release, completion and the Work screen, with no program outside the test binary but `sh`.
- Before the Beads adapter was removed, `MOLA_TEST_BEADS=1 go test ./cmd/mola -run TestBeadsClaim -count=1` exercised the Beads example's dependency ordering, a two-worker race and guarded release/completion with an embedded database, temporary HOME and no model. The native store's equivalents run by default.
- `MOLA_TEST_BEADS=1 go test ./cmd/mola -run TestBeadsImport -count=1` imports a real `bd` 1.4.0 project, by running `bd` and from a file, in a disposable repository with its own HOME, and checks that `bd export` is unchanged.
- `scripts/offline` ran the offline Git example on macOS; a separate test used a real listening loopback socket to distinguish enforced denial from an unreachable server. No claim about Linux without a successful namespace test. New Bubble Tea/Lip Gloss dependencies were checked with `go mod verify` and a dependency scan, not a proof that arbitrary subprocesses are safe.

References: [Worktrunk switch](https://worktrunk.dev/switch/), [remove](https://worktrunk.dev/remove/), [hooks](https://worktrunk.dev/hook/), [branch variables](https://worktrunk.dev/config/#wt-config-state-vars), [Beads](https://github.com/steveyegge/beads), [Dolt](https://github.com/dolthub/dolt).
