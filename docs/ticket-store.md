# Native ticket store (design sketch)

Status: proposal. Nothing here is implemented yet.

Mola reads and changes Beads tickets by running `bd` (`internal/ticket`). This
sketch replaces that with tickets in SQLite, read and written by Mola itself,
and keeps Beads as an optional adapter while it is still useful.

## Why

Mola works around several Beads behaviors today (see `PLAN.md`, Beads and
Dashboard notes):

| Today with Beads | With a native store |
|---|---|
| Label edits don't change the revision, so approval is rechecked before a run and a short race remains. | Every change, labels included, increases the revision in the same transaction. Approval is a compare-and-set. |
| `EventID` hashes ticket fields because only `bd show` reports the revision. | `EventID` is `<id>@<revision>`. |
| `bd show` costs ~0.2 s per ticket; the dashboard shares one reading per 30 s. | A read is a local query. The dashboard can read on each redraw. |
| Text must pass `mola scan` before `bd`, because Beads commits each write to its history. | Every write goes through `internal/secret` in-process and is refused before it is stored. |
| Metrics and OTEL must be forced off; Dolt comes along. | No extra process, network or dependency. |

What we give up: Beads' Git/Dolt sync of tickets between machines, and the
fact that agents already know `bd`. The first is out of scope while Mola has
one local scheduler. The second is covered by the agent skill
([skills/mola-tickets/SKILL.md](skills/mola-tickets/SKILL.md)).

No new dependencies. `modernc.org/sqlite` v1.64.0 is built with FTS5, JSON1
and the session extension.

## Where tickets live

A separate file, `<state_dir>/tickets.db` (default `.mola/tickets.db`), not a
table in `mola.db`:

- Tickets are planning data and outlive run state. Deleting `mola.db` to start
  over must not delete the backlog.
- Viewing a project that has never run uses an in-memory `mola.db`
  (`openState`); tickets must still be real.
- It can be backed up, copied or exported on its own.

Workers run in worktrees under the run directory, so they can't find the
project by walking up from their working directory. Mola sets
`MOLA_TICKETS=<absolute path to tickets.db>` for every worker, and
`mola ticket` uses it before falling back to `-C <dir>`.

Optional: `mola ticket export` writes deterministic JSONL (one ticket per
line, sorted by ID, events included) for committing or review. Git is a view,
never the source of truth.

## Schema

Open with `_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate`.
SQLite leaves foreign keys off by default, and `_txlock=immediate` makes every
transaction take the write lock up front, so concurrent writers wait instead
of failing on upgrade. Checked against modernc v1.64.0: with eight goroutines
claiming the same ticket at the same revision, exactly one wins.

Times are RFC 3339 UTC strings (`2026-12-18T09:30:00Z`) so they compare as
text. IDs are a project prefix plus a short random base-36 suffix
(`mo-3f9k`), matching the existing `validID` pattern.

```sql
CREATE TABLE IF NOT EXISTS tickets(
  id          TEXT PRIMARY KEY,
  title       TEXT NOT NULL CHECK(title <> ''),
  description TEXT NOT NULL DEFAULT '',
  acceptance  TEXT NOT NULL DEFAULT '',
  type        TEXT NOT NULL DEFAULT 'task'
              CHECK(type IN ('bug','feature','task','chore','epic')),
  priority    INTEGER NOT NULL DEFAULT 2 CHECK(priority BETWEEN 0 AND 4),
  status      TEXT NOT NULL DEFAULT 'open'
              CHECK(status IN ('open','in_progress','deferred','closed')),
  assignee    TEXT NOT NULL DEFAULT '',
  defer_until TEXT,
  revision    INTEGER NOT NULL DEFAULT 1,
  created_by  TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  updated_at  TEXT NOT NULL,
  closed_at   TEXT
);

CREATE TABLE IF NOT EXISTS ticket_labels(
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  label     TEXT NOT NULL CHECK(label <> ''),
  PRIMARY KEY(ticket_id, label)
) WITHOUT ROWID;

-- blocks: ticket_id can't start until other_id is closed.
-- parent: ticket_id is part of other_id (an epic).
-- discovered_from: ticket_id was found while working on other_id.
-- related: informational only.
CREATE TABLE IF NOT EXISTS ticket_links(
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  other_id  TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  kind      TEXT NOT NULL CHECK(kind IN ('blocks','parent','discovered_from','related')),
  PRIMARY KEY(ticket_id, other_id, kind),
  CHECK(ticket_id <> other_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ticket_links_other ON ticket_links(other_id, kind);

-- Append-only history and memory. Every change writes one row in the same
-- transaction as the change. Notes are events of kind 'note'.
CREATE TABLE IF NOT EXISTS ticket_events(
  seq       INTEGER PRIMARY KEY,
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  revision  INTEGER NOT NULL,        -- the ticket's revision after the change
  at        TEXT NOT NULL,
  actor     TEXT NOT NULL,           -- 'operator', 'mola:<run-id>', or a name
  kind      TEXT NOT NULL CHECK(kind IN
            ('create','edit','label','unlabel','link','unlink','claim',
             'release','close','reopen','defer','note')),
  data      TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(data)),
  UNIQUE(ticket_id, revision)
);

-- Full-text search over ticket text and notes. Maintained by the Go write
-- path in the same transaction, not by triggers, so a rejected write never
-- leaves index rows behind.
CREATE VIRTUAL TABLE IF NOT EXISTS ticket_search USING fts5(
  ticket_id UNINDEXED,
  field UNINDEXED,                   -- title, description, acceptance, note
  body,
  tokenize = 'porter unicode61'
);

-- Unassigned open tickets whose blockers are all closed and that aren't
-- deferred into the future. Same meaning as `bd ready --unassigned`.
CREATE VIEW IF NOT EXISTS ready_tickets AS
SELECT t.* FROM tickets t
WHERE t.status = 'open' AND t.assignee = ''
  AND (t.defer_until IS NULL OR t.defer_until <= strftime('%Y-%m-%dT%H:%M:%SZ','now'))
  AND NOT EXISTS (
    SELECT 1 FROM ticket_links l JOIN tickets b ON b.id = l.other_id
    WHERE l.ticket_id = t.id AND l.kind = 'blocks' AND b.status <> 'closed');
```

`deferred` status means "not now, no date"; `defer_until` on an open ticket
means "not before". Blocked is derived from links, not stored, so it can't go
stale.

## Write rules

All writes go through one function in a new package `internal/tickets`:

```go
// change applies fn to ticket id inside BEGIN IMMEDIATE, provided the guard
// holds. It increases the revision, sets updated_at, writes one event, and
// refreshes the search rows. A failed guard returns ErrChanged and writes
// nothing. Text is checked by the secret scanner before anything is written.
func (s *Store) change(ctx context.Context, id string, g Guard, actor string,
	kind string, fn func(tx *sql.Tx, t *Ticket) (data any, err error)) (Ticket, error)

type Guard struct {
	Revision int64   // 0: any
	Status   *string // nil: any
	Assignee *string // nil: any
}
```

The guard is checked by the `UPDATE ... WHERE id=? AND revision=? AND ...`
itself, so two processes can't both pass it. `ErrChanged` maps to exit
code 13, which `internal/ticket.run` already treats as "the ticket changed in
the meantime; nothing was written".

Claiming is the important case:

```sql
UPDATE tickets
SET assignee = :owner, status = 'in_progress', revision = revision + 1, updated_at = :now
WHERE id = :id AND revision = :rev
  AND id IN (SELECT id FROM ready_tickets);
```

Zero rows changed means someone else claimed it, it was edited, or a blocker
reopened.

Other invariants:

- Adding a `blocks` link refuses a cycle (recursive CTE over `ticket_links`).
- Closing a ticket that has open `parent` children is refused unless forced by
  the operator.
- Events are never updated or deleted, except by deleting the ticket.
- Writers made by an agent (`MOLA_RUN_ID` set) can't add or remove the
  project's `approve_label`, can't close tickets, and can only release or note
  tickets claimed by their own run. This prevents accidents; it is not a
  security boundary, since an agent can open the file directly.
- Tickets created by an agent get a `discovered_from` link to the ticket its
  run claimed and are never approved. Routing ignores them until an operator
  approves them, so agents can file follow-ups without starting work.

## Go interface

`internal/ticket` keeps `Ticket`, `Decision`, `Decide`, and the operator
actions, and gets its data from a `Source`:

```go
type Source interface {
	List(ctx context.Context, statuses ...string) ([]Ticket, error)
	Ready(ctx context.Context) ([]Ticket, error)
	Show(ctx context.Context, id string) (Ticket, error)

	AddLabel(ctx context.Context, id, label string, g Guard) error
	RemoveLabel(ctx context.Context, id, label string, g Guard) error
	Update(ctx context.Context, id string, g Guard, c Change) error

	// EventID identifies one version of t for the inbox. Native:
	// "<id>@<revision>". Beads: today's field hash.
	EventID(t Ticket) string
	// GuardsLabels reports whether a label change moves the revision.
	// When false, Approve keeps today's recheck and its documented race.
	GuardsLabels() bool
}
```

`Ticket.EventID()` and the package functions `List`, `Ready`, `Show`,
`Approve`, `Hold`, `Release`, `Complete` become methods or take a `Source`.
Callers today are `internal/trigger/ticket.go`, `cmd/mola/route.go` and
`cmd/mola/attention.go`.

Configured per project in `mola.yaml`:

```yaml
tickets:
  source: native        # or beads
  prefix: mo            # ID prefix for new tickets
  approve_label: approved
```

Default `native` for new projects. A project with `.beads/` and no `source`
setting fails validation with a message asking which to use, rather than
silently switching.

## CLI

`mola ticket <command>`; `--json` on every read; exit 13 on a failed guard.

| Command | Who | What |
|---|---|---|
| `new <title> [-type -p -d -acceptance -label ... -blocks ID -from ID]` | anyone | Create. Prints the ID. `-from` adds `discovered_from`. |
| `show <id>` | anyone | Ticket, labels, links, last notes, revision. |
| `list [-status ... -label ... -type ...]` | anyone | |
| `ready` | anyone | Same rows the scheduler sees. |
| `search <query>` | anyone | FTS5 with bm25 ranking over text and notes. |
| `context <id>` | agents | Compact prompt-ready summary: the ticket, open blockers, parent, recent notes, and the top related search hits. |
| `claim <id> -rev N` | flow step | Guarded claim as `mola:$MOLA_RUN_ID`. |
| `note <id> <text>` | claim owner, operator | Append to memory. |
| `edit`, `label`, `link`, `unlink`, `defer` | operator; agents for unprotected fields | |
| `release <id>`, `close <id>` | operator via dashboard; `release` also by claim owner | |
| `export`, `import` | operator | JSONL; `import -from-beads` for migration. |

The Beads example's `scripts/beads.sh` becomes three `mola ticket` calls.

## Memory

"Memory" is the event log plus search, not a separate system:

- A note is a durable handoff: what was tried, what was learned, what's left.
- `discovered_from` links keep the trail from a run to what it found.
- `mola ticket context` gives an agent the slice it needs at the start of a
  step without reading the whole backlog.
- No embeddings for now. Keyword search plus labels and links covers what
  Beads offers. If semantic search is needed later, store vectors in a plain
  `BLOB` column and compare in Go; that stays pure Go for a few thousand
  tickets. Loadable extensions such as sqlite-vec would need cgo.

## Phases

1. Add `Source`, move the `bd` code behind it unchanged. No behavior change.
2. `internal/tickets`: schema, `change`, ready view, claim, search, tests
   including two concurrent claimers (like `TestBeadsClaim`), cycle refusal
   and secret refusal.
3. `mola ticket` CLI and `MOLA_TICKETS` for workers.
4. Wire `source:` into routing, the ticket trigger and the dashboard. Drop the
   30 s shared reading and the label race for native projects.
5. Agent skill and a `examples/tickets` project; keep `examples/beads`.
6. `export`/`import`, including from Beads.
7. Decide whether to keep the Beads adapter, based on use.

## Open questions

- Does any project need tickets shared across machines? If so, JSONL export
  in Git is the first answer, before Dolt or SQLite changesets.
- Should agents be allowed to edit description and acceptance of the ticket
  they claimed, or only add notes? Editing changes the revision and so the
  event, which counts as new work for routing.
- Migration from Beads: which `bd` commands give dependencies and notes in
  JSON for 1.4.0. Needs checking against the installed version.
- Is `epic` worth keeping, or are `parent` links enough?
