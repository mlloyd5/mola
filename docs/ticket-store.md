---
title: Ticket store design
parent: Reference
nav_order: 7
---

# Ticket store design

**This is a design document, for people who change Mola.** To use tickets, read [Tickets and routing](tickets.md) and [Moving a project from Beads](moving-from-beads.md).

Mola keeps a project's tickets in SQLite, read and written by Mola itself
(`internal/ticketdb`, `mola ticket`). It is the only ticket source. Until
phase 7 Beads was an optional adapter (`tickets.source: beads`), which read
and changed tickets by running `bd`; it was removed, and a Beads project moves
with a one-way import (`mola ticket import -from-beads`, under Moving a
project from Beads). This document describes the store as built: phases 1 to
7 of the plan (under History) are done. `bd` behavior was checked against
1.4.0.

## Why

The Beads adapter worked around several Beads behaviors; the native store
doesn't need to:

| With Beads | With the native store |
|---|---|
| Label edits don't change the revision, so approval is rechecked before a run and a short race remains. | Every change, labels included, increases the revision in the same transaction. Approval is a compare-and-set. |
| `EventID` hashes ticket fields because only `bd show` reports the revision. | `EventID` is `<id>@<revision>`. |
| `bd show` costs ~0.2 s per ticket; the dashboard shares one reading per 30 s. | A read is a local query. The dashboard can read on each redraw. |
| Text must pass `mola scan` before `bd`, because Beads commits each write to its history. | Every write goes through `internal/secret` in-process and is refused before it is stored. |
| Metrics and OTEL must be forced off; Dolt comes along. | No extra process, network or dependency. |

What we give up: Beads' Git/Dolt sync of tickets between machines, and the
fact that agents already know `bd`. The first is out of scope while Mola has
one local scheduler. The second is covered by the agent skill
([skills/mola-tickets/SKILL.md](https://github.com/mlloyd5/mola/blob/main/docs/skills/mola-tickets/SKILL.md)).

No new dependencies. `modernc.org/sqlite` v1.64.0 is built with FTS5, JSON1
and the session extension.

## Where tickets live

A separate file, `<state_dir>/tickets.db` (default `.mola/tickets.db`), not a
table in `mola.db`:

- Tickets are planning data and outlive run state. Deleting `mola.db` to start
  over must not delete the backlog.
- Viewing a project that has never run uses an in-memory `mola.db`
  (`openState`); tickets must still be real.
- It can be backed up on its own: with `mola ticket export`, or `sqlite3
  tickets.db ".backup FILE"`. A plain copy is only safe with every Mola
  process stopped: while one is open, as `serve` is, recent writes may still
  be in `tickets.db-wal`, and the copy can open as an empty store.

Consequences to build for:

- **Reading never creates anything.** `mola route`, the dashboard and
  every `mola ticket` command but `new` open the store with
  `ticketdb.OpenExisting`, which returns an `fs.ErrNotExist` error for a
  missing file, and treat that as "no tickets". Tests assert that looking
  at a project leaves no `.mola` (`TestAttention`,
  `TestNativeLookingCreatesNothing`). The first write creates the
  file the way `store.Open` does: directory `0700`, file `0600` made before
  SQLite opens it, one connection per process.
- **The two files don't share a transaction.** The dashboard's "complete"
  closes the ticket, then dismisses the run in `mola.db`. If the second step fails the ticket is closed and the run is
  still listed.
- **Deleting `mola.db` forgets what ran.** Seen events and per-ticket run
  counts go with it, so every approved, ready ticket is new work again. A
  ticket still claimed by a forgotten run shows as "in progress", and the
  dashboard offers neither release nor complete; `mola ticket release <id>`
  frees it.
- **Tickets are per checkout.** `state_dir` is relative to the project
  directory unless set otherwise, so a second checkout of the same repository
  has its own, empty backlog (no shared `tickets.path` yet; see Decisions).

A worker can't find the store from its working directory. Steps run in the
project directory by default, but parallel branches run in worktrees under
`<state_dir>/runs/<run>/worktrees/`, and an agent's `workdir` can be
anywhere. A worktree holds its own copy of `mola.yaml`, and a
relative `state_dir` resolves inside it, so `mola ticket` there would quietly
open a new, empty store. A path to the database is not enough either: the
command needs the project's `approve_label`, `prefix` and secret settings.

So the engine sets `MOLA_PROJECT=<absolute project directory>` for every
script and agent, next to `MOLA_RUN_ID` in `engine.env`. `mola ticket` uses
`-C` if given, then `MOLA_PROJECT`, then `MOLA_DIR` or the current directory,
and loads that project's `mola.yaml`. `mola plan`, `advance`, `memory`,
`board`, `findings`, `finding` and `settings` find the project the same way. No
other command reads `MOLA_PROJECT`.
A directory with no `mola.yaml` is refused, naming the directory and `-C`:
`config.Load` would take it as an empty project, so from `<project>/src` a
read would find no tickets and `new` would start a second store. (Not to be
confused with `MOLA_PROJECTS`, the path of `projects.yaml`.)
(The first plan set `MOLA_TICKETS` to the database path, which lacks those
settings.)

Optional: `mola ticket export` writes deterministic JSONL (one ticket per
line, sorted by ID, events included) for committing or review, and `mola
ticket import` restores it into an empty store (see Export and import). Mola
writes the file and never runs Git on it. Git is a view, never the source of
truth. The file belongs outside `state_dir`, which Git normally ignores.

## Schema

Open `file:<path>?mode=rw&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate`.
SQLite leaves foreign keys off by default, and `_txlock=immediate` makes every
transaction take the write lock up front, so concurrent writers wait instead
of failing on upgrade. Checked against modernc v1.64.0: with eight goroutines
claiming the same ticket at the same revision, exactly one wins. `mode=rw`
keeps SQLite from creating the file; `Open` makes it first with mode `0600`.
SQLite reads the path as a URI path, which decodes `%XX` and ends at `?` or
`#`, so those three characters are escaped (`%25`, `%3f`, `%23`); otherwise a
project in `proj #2` would write to a file named `proj `. `store.Open` does
the same for `mola.db`.

Several processes opening a new file at once can find it locked while one of
them switches it to WAL, and SQLite fails that statement without waiting for
the busy timeout. `Open` retries creating the schema on "busy" for up to the
busy timeout.

Times are RFC 3339 UTC strings (`2026-12-18T09:30:00Z`) so they compare as
text. Always format with the fixed layout `2006-01-02T15:04:05Z`; `mola.db`
uses `time.RFC3339Nano`, which drops trailing zeros and does not sort as text.
IDs are a project prefix plus a short random base-36 suffix (`mo-3f9k`),
matching the existing `validID` pattern: four lowercase characters from
`crypto/rand`, a new suffix on a primary-key conflict. The prefix must match
`^[a-z][a-z0-9]*$`.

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

-- waits_for: ticket_id can't start until other_id is closed.
-- parent: ticket_id is part of other_id (an epic).
-- discovered_from: ticket_id was found while working on other_id.
-- related: informational only.
CREATE TABLE IF NOT EXISTS ticket_links(
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  other_id  TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  kind      TEXT NOT NULL CHECK(kind IN ('waits_for','parent','discovered_from','related')),
  PRIMARY KEY(ticket_id, other_id, kind),
  CHECK(ticket_id <> other_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ticket_links_other ON ticket_links(other_id, kind);
-- A run's claimed ticket, looked up when it files one.
CREATE INDEX IF NOT EXISTS tickets_claimed ON tickets(assignee) WHERE status = 'in_progress';
-- What a run filed, looked up on each dashboard refresh.
CREATE INDEX IF NOT EXISTS tickets_filed ON tickets(created_by);

-- Append-only history and memory. Every change writes one row in the same
-- transaction as the change. Notes are events of kind 'note'.
CREATE TABLE IF NOT EXISTS ticket_events(
  seq       INTEGER PRIMARY KEY,
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  revision  INTEGER NOT NULL,        -- the ticket's revision after the change
  at        TEXT NOT NULL,
  actor     TEXT NOT NULL,           -- 'operator', 'mola:<run-id>', 'settings', or a name
  kind      TEXT NOT NULL CHECK(kind IN
            ('create','edit','label','unlabel','link','unlink','claim',
             'release','close','reopen','defer','note')),
  data      TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(data)),
  UNIQUE(ticket_id, revision)
);
-- Whether a run has ever claimed, checked on every claim.
CREATE INDEX IF NOT EXISTS ticket_events_claims ON ticket_events(actor) WHERE kind = 'claim';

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
    WHERE l.ticket_id = t.id AND l.kind = 'waits_for' AND b.status <> 'closed');
```

`deferred` status means "not now, no date"; `defer_until` on an open ticket
means "not before". Blocked is derived from links, not stored, so it can't go
stale.

Details the SQL leaves open:

- **Schema version.** After creating the schema set `PRAGMA user_version = 1`.
  A binary that finds a higher number refuses to open the file: a long-running
  `serve` and a newer CLI can share it. Later changes are numbered steps
  keyed on `user_version`, not more `IF NOT EXISTS`. A file at version 0 that
  already has tables is some other database and is refused rather than
  given the schema beside them.
- **Reads are single statements outside a transaction**, since every
  transaction takes the write lock. In WAL they never block another
  process's writer and are never blocked by one. Within one handle they can
  wait: a handle has one connection, so a read waits for that handle's own
  write, including while the write waits up to 5 s for another process's
  lock.
- **A link belongs to `ticket_id`.** Adding or removing one increases that
  ticket's revision and writes its event; `other_id` is not touched.
- **Ready order** is `priority, created_at`, then the `seq` of the ticket's
  `create` event, since `created_at` is to the second and IDs are random. So
  tickets filed together run in the order they were filed, except after an
  export and import, which numbers events again by ID. The view has no order;
  the query adds it. Work that must run in order needs `waits_for`.
- **No delete.** Tickets are closed, never deleted, so an ID and its
  revisions are never reused. `ON DELETE CASCADE` only serves manual repair.
- **Event `data`** holds what changed, enough to rebuild the ticket from its
  events: `create` the initial fields, labels and links; `edit` the changed
  fields with their new values; `label`/`unlabel` `{"label"}`, and a `label`
  or `create` that approves the ticket also `"approved_flow"`; `link`/`unlink`
  `{"kind","other"}`; `claim` `{"owner"}`; `release` `{"from"}`; `defer`
  `{"until"}` or `{}`. Any kind may also carry `"note"`: the dashboard's
  complete is one `close` event with the note "Operator accepted Mola run
  `<id>`", and its close one with "Closed from the Mola dashboard without
  doing it" and the operator's reason, if any. Every note gets a
  `ticket_search` row with field `note`.
- **Search rows.** An edit deletes and re-inserts the rows of the fields it
  changed. A field that had no text has no row, so nothing is deleted: the
  delete scans the whole table. Note rows are only added.

## Write rules

All writes go through one function in a new package `internal/ticketdb`:

```go
// change applies fn to ticket id inside BEGIN IMMEDIATE, provided the guard
// holds. It increases the revision, sets updated_at, writes one event, and
// refreshes the search rows. A failed guard returns ticket.ErrChanged and
// writes nothing. Text is checked by the secret scanner before anything is
// written.
func (s *Store) change(ctx context.Context, id string, g ticket.Guard, by Actor,
	kind string, text []string, fn func(tx *sql.Tx, t *Ticket) (data map[string]any, err error)) (Ticket, error)

// Actor is who writes. Run is MOLA_RUN_ID, or "" for the operator. Settings is
// a third one: Mola, for the owner's settings.
type Actor struct{ Run string; settings bool }
```

In order: scan `text` (every new title, description, acceptance, note and
label) and the actor's run ID before taking the lock, refusing likely
secrets and invalid UTF-8; begin;
`UPDATE tickets SET revision = revision + 1, updated_at = max(?, updated_at) WHERE id = ? AND <guard> RETURNING ...`
(`updated_at` never goes back, even if the clock does, since import refuses
a ticket updated before it was created); run `fn`; insert the event; refresh
search; commit. The guard is part of the `UPDATE` itself, so two processes
can't both pass it. No row back means
`ticket.ErrChanged` if the ID exists and `no ticket <id>` otherwise. Creating
a ticket is the same steps around an `INSERT`. `fn` changes the ticket in
memory and may query `tx` to check a rule; `change` writes the fields, labels
and links that differ. A write that would change nothing (a label already
there, an edit to the same text, a link that exists or doesn't, a defer to
the date already set) writes nothing and keeps the revision, so it isn't new
work.

`Guard` is defined once, in `internal/ticket` (see Go interface). Its
revision is a string; one that isn't a number can't match a native ticket.

Errors and what callers do with them:

| Error | CLI exit | Meaning |
|---|---|---|
| `ticket.ErrChanged` | 13 | The guard failed; nothing was written. Read again before deciding. 13 is the code `bd` used for the same failure, which the Beads adapter mapped to this message. |
| a secret was found | 1 | Names the kind and line like `mola scan`, never the value. Nothing was written. The actor's run ID is scanned too. |
| "the ticket store is busy" | 1 | The write lock wasn't free within 5 s (`SQLITE_BUSY`). Safe to retry as is. |
| "can't use tickets.db" | 1 | The process can't write the state directory, for example in an agent's sandbox. Reading needs that too, for SQLite's `-wal` and `-shm` files. |
| a rule refused it, or no such ticket | 1 | Arguments that are never stored, and so never scanned (an ID, a type, a link kind, a date), are named only when they are a short plain word with no likely secret in them; otherwise the error says "(not shown)". |

Claiming is the important case:

```sql
UPDATE tickets
SET assignee = :owner, status = 'in_progress', revision = revision + 1, updated_at = max(:now, updated_at)
WHERE id = :id AND revision = :rev
  AND id IN (SELECT id FROM ready_tickets);
```

Zero rows changed means someone else claimed it, it was edited, or a blocker
reopened. (The code checks readiness with a query inside the same
`BEGIN IMMEDIATE` transaction as the guarded `UPDATE`, which holds the write
lock, so the effect is the same as one statement.) A ticket without the
approval label is refused too. The ticket trigger only offers approved ones,
and removing the label changes the revision, but a run whose event names no
ticket picks its own. That refusal is a plain error, not `ErrChanged`:
reading the ticket again wouldn't help.

**An approval is for one flow.** The event that approves a ticket records
where the ticket went at that moment as `approved_flow` (`""` when no route
took it). Reads take the value from the latest event that has one, so this
needs no column and no new kind of event, and an export carries it. Routing
compares it with the ticket's flow now, and a ticket that goes elsewhere is
unapproved. Nothing is written when that happens: the label stays, a poll
never edits a ticket, and an edit that sends the ticket back restores the
approval the operator gave. Labelling it again records the new flow, which
is a new event and a new revision even though the label was there. `claim`
makes the same check inside its transaction, and refuses a ticket that still
waits for the council.
Tickets approved before the flow was recorded need approving once more.

Status only changes through these commands:

| Command | Requires | Result |
|---|---|---|
| `claim` | ready, approved for the flow it goes to now, and the revision given | `in_progress`, assigned to `mola:<run-id>` |
| `release` | `in_progress`; or, by the operator, `open` or `deferred` with an assignee (as Beads allows and an import keeps) | `open`, unassigned; the status of an `open` or `deferred` ticket stays |
| `close` | not closed; no open `parent` children unless forced | `closed`, `closed_at` set, assignee kept |
| `reopen` | `closed` or `deferred`, or `open` with a `defer_until` that is still to come | `open`, unassigned, `closed_at` and `defer_until` cleared |
| `defer` | `open` | `deferred`; with `-until` it stays `open` and `defer_until` is set |

A claim never expires. A worker that crashes keeps its ticket until the
operator releases or completes it: from the failed run's row on the dashboard,
or with `mola ticket release`, which refuses while the run's worker still
renews its lease unless `-force` is given. As on the dashboard, an operator's
release or close, and `mola advance`, also take the ticket's ended runs off
Attention and out of the inbox. The claim rule matched the Beads adapter ("a failed
worker retains ownership") and follows `PLAN.md`: an old heartbeat can't tell a crash
from sleep.

Other invariants:

- Adding a `waits_for` or `parent` link refuses a cycle of links of that
  kind: tickets that wait for each other never start, and ones that are each
  other's parent each have an open child. Adding "T waits for O" is a cycle
  when T is reachable from O:

  ```sql
  WITH RECURSIVE up(id) AS (
    SELECT :other
    UNION
    SELECT l.other_id FROM ticket_links l JOIN up ON l.ticket_id = up.id
    WHERE l.kind = :kind)
  SELECT EXISTS(SELECT 1 FROM up WHERE id = :ticket);
  ```
- Closing a ticket that has open `parent` children is refused unless forced by
  the operator.
- Events are never updated or deleted.

Several changes of the operator's can share one transaction
(`ticketdb.Batch`, for `mola plan apply`). Each still moves its ticket's
revision and records its own event, as it would alone, with `plan: <name>`
in the event's data. `mola advance` is one `release` event: it takes the
ticket from the run, moves its `stage:` label and removes the approval, and
records `stage_from`, `stage_to` and `approval_removed`. With `-approve`, a
`label` event with the new flow follows in the same transaction. No event
kind or table was added for either.

### What the settings may write

With [`autonomy`](autonomy.md) in the owner's settings, Mola writes as the
actor `settings`. It is neither a run nor the operator, and may only add the
approval label, close, advance, release, and note why the daily cap ended a run.
An approval by it counts only
while the ticket still matches the settings, which `ticket.Decide` and `claim`
both check; the operator's approval replaces it. `mola.db` keeps what an accept
step accepted in the table `acceptances`, as `pending`, `done` or `left` with a
reason. The closing transaction checks again that the ticket is held by that
run and that nobody has edited, labelled or linked it since the claim, and
records the run and the commit in the event. So a second try after a crash
finds that it is done.

### What a run may write

A process started by a run has `MOLA_RUN_ID`: the engine sets it for every
shell, score and agent step. It writes as `mola:<run-id>`. Everything else is
the `operator`: a terminal, the dashboard, and also an agent the operator
started by hand.

A run may only:

- claim one approved ticket, then note and release the ticket assigned to
  it. When the event the run started for names a ticket (`.issue`), it may
  claim only that one, so it can't take a ticket routed to another flow. A
  run whose event names none (started by hand, on a schedule or by a script)
  may claim any approved, ready ticket: an operator who starts such a flow
  has to be able to give it one. The CLI checks this from
  `$MOLA_EVENT_FILE`; the store never sees the event. A run
  claims at most once, so a second claim is refused even after a release,
  and none while it is the assignee of a ticket in progress (an imported
  claim has no `claim` event);
- create tickets, never with the project's `approve_label`. Without `-from`,
  the new ticket gets a `discovered_from` link to the run's claimed ticket
  (the one in progress and assigned to it), if it has one;
- add `waits_for`, `related` or `discovered_from` links whose `ticket_id` is its
  claimed ticket or a ticket it created.

A run of the flow that `tickets.council` names may do none of this, whatever
state the ticket it judges is in. The council is run on every new ticket that
needs it, so one that filed tickets could go on without end, and one that
claimed its ticket would keep it from the flow it goes to. The CLI finds the
run's flow in `mola.db`, not in the environment.

Everything else is refused for a run: editing fields or labels, approving,
closing, reopening, deferring, unlinking, and any write to another ticket. So
a run only ever changes the revision of its own ticket and of tickets it
created. It can't start unapproved work, stop or re-route work another run
was started for, or change text the operator approved. (A run with no ticket
of its own that claims an approved one does take it from the flow it was
routed to, until it is released.) New tickets wait for approval like any other, so
agents can file follow-ups without starting work.

The rules live in `internal/ticketdb` and take the `Actor`, so every entry
point gets them. They prevent accidents; they are not a security boundary. An
agent can unset the variable or open the file directly.

## What starts a run

The ticket trigger offers a ticket when it is ready, approved and routed to
the flow. The inbox runs each `(flow, event ID)` once (`store.Enqueue`). With
`<id>@<revision>`, every change is a new event ID:

- **A claimed ticket isn't ready**, so the claim, notes and links written
  during a run start nothing.
- **Any change to an unclaimed, approved, ready ticket is new work.** A
  queued older revision is dropped just before it would run
  (`trigger.Tickets.Current`: "edited since it was queued") and the new one
  is queued. If the older revision already ran, the ticket runs again. Ticket
  flows therefore still need `limits.objective_fields: [issue]`
  (`config.validateRoutes`), and should still claim in their first step.
- **Label and link changes count**, which they didn't under Beads: `bd label add`,
  `bd label remove` and `bd dep add` change neither `revision` nor `updated_at`
  (checked on 1.4.0), so there a queued ticket ran with its current labels and
  re-approval was not a new event. Natively, a label change drops and
  re-queues the ticket, and holding then approving a ticket that already ran
  unclaimed runs it once more.
- **Readiness can change at the same revision**: a blocker closes or reopens,
  or `defer_until` passes. The same event ID becomes eligible, or is dropped
  while queued. A dropped delivery is forgotten (`store.Release` with `drop`),
  so it is offered again later. Nothing changes here.
- **A revision must never repeat for an ID**, or the new version is skipped
  as already seen. There is no delete, and import refuses a store that has
  any tickets. Restoring an older `tickets.db` or export beside a newer
  `mola.db` breaks this, and so does doing the Beads import again (see
  Decisions, Export and import, and Moving a project from Beads).

`Current` copies the revision into the event (`.revision`, a decimal
string), and the flow's claim passes it back as `-rev`.

- **An epic never starts one**, approved or not. `ticket.Decide` says
  `waiting` before it looks at any rule, so the council doesn't judge epics
  either, and `mola.yaml` doesn't load with a rule that matches `type: epic`
  (the error says to remove it; no such rule could work any more). Route an
  epic's children by their own type.
- **`mola poll FLOW -ticket ID` runs only that ticket** and leaves the rest of
  the flow's queue and of its approved tickets alone. A flow still runs one
  delivery at a time, so behind another run the ticket stays queued.

## Go interface

`internal/ticket` keeps `Ticket`, `Decision`, `Decide`, and the operator
actions, and gets its data from a `Source`:

```go
type Source interface {
	// List returns tickets in any of the given statuses, or every ticket
	// with none. A status the source doesn't have ("blocked") matches nothing.
	List(ctx context.Context, statuses ...string) ([]Ticket, error)
	Ready(ctx context.Context) ([]Ticket, error)
	// List, Ready and Show all set Revision.
	Show(ctx context.Context, id string) (Ticket, error)

	// Approve adds the approval label and records that it is for flow,
	// also when the label is already there.
	Approve(ctx context.Context, id, flow string, g Guard) error
	RemoveLabel(ctx context.Context, id, label string, g Guard) error
	Update(ctx context.Context, id string, g Guard, c Change) error

	// EventID identifies one version of t for the inbox: "<id>@<revision>".
	// It is called with tickets from List and Ready too.
	EventID(t Ticket) string
	// Close releases the database handle.
	Close() error
}

type Guard struct {
	Revision string  // "": any
	Status   *string // nil: any
	Assignee *string // nil: any; a pointer to "" means unassigned
}

// Change is what the operator actions need, not a general edit: Release
// sets Status open and Assignee "", Complete sets Status closed with a Note.
// A source may refuse any other combination; native does.
type Change struct {
	Status   *string
	Assignee *string
	Note     string // appended; "" for none
}

var ErrChanged = errors.New("the ticket changed in the meantime; nothing was written")
```

`Source` carries only what routing, the trigger and the dashboard use. The
CLI calls `internal/ticketdb` directly for everything else. `mola serve`
shares one source between its ticket flows, so a source must be safe for
concurrent use.

The operator actions `Approve`, `Hold`, `Release`, `Complete` and `Close`
take a `Source`. `Approve` also takes the council's verdicts and the decision
the operator saw. It decides the route again and refuses a ticket that now
goes to another flow, since a new verdict changes neither the ticket nor its
revision. Approving several marked tickets is one `Approve` for each, so each
records its own flow and one refusal doesn't stop the rest.

The ticket trigger (`internal/trigger/ticket.go`), `mola route`
(`cmd/mola/route.go`) and the dashboard (`cmd/mola/attention.go`) use a `Source`;
`cmd/mola/fleet.go` only uses `ClaimPrefix` and the state names.

`internal/ticketdb` imports `internal/ticket` for `Ticket`, `Guard`, `Change`
and `ErrChanged`, never the reverse, so `ticketdb.SourceFor(p)` opens a
project's source. With one source left, `Source` stays as the seam the
trigger, routing and the dashboard are tested through (`ticket`'s own tests
use a fake). Approval is always guarded by the revision it read; the
`GuardsLabels` switch that let Beads skip that went with the adapter.

Configured per project in `mola.yaml`:

```yaml
tickets:
  source: native        # optional; the default and only value
  prefix: mo            # ID prefix for new tickets
  approve_label: approved
  stages: [build, review] # optional; what mola advance moves a ticket through
```

`source` may be left out. Any value but `native` is refused when
`mola.yaml` loads; `beads` gets a message saying Beads support was removed
and how to move: remove the setting, then run `mola ticket import
-from-beads`. Removing it first is what lets the import load the project.
If the tickets are already in `tickets.db`, removing the line is all there is
to do, and the message says so.

A project with a `mola.yaml` and no `source` setting, a `.beads/`
directory, and no `tickets.db` with a ticket in it may still have its tickets
in Beads, and reading it would show an empty board and start nothing.
`ticketdb.CheckMoved` refuses it, naming the `.beads/` found, the import and
`source: native` (which says to start without those tickets).

- **Where it looks.** `bd` finds a `.beads/` in a parent directory, so the
  check looks in the project directory and each parent up to the first one
  holding `.git` (the top of the checkout), inclusive. Outside a Git
  checkout it looks only in the project directory, so a stray `~/.beads`
  can't refuse unrelated projects.
- **An empty `tickets.db` doesn't count.** An import stopped part way leaves
  one. It isn't removed: by then another process may have written to it, and
  another import fills it.
- **No `mola.yaml`, no check.** A repository that uses Beads without Mola
  has no file to fix, so `mola route -all` and the dashboard read it as
  before (it has no routes anyway).
- **Who calls it.** `SourceFor`, so `mola route`, `poll`, `serve` and the
  dashboard refuse such a project; `mola validate`, only when a flow has a
  ticket trigger, as `serve` does, since a project that uses Beads and no
  Mola tickets has nothing to move; and `mola ticket` before every command
  but `help` and `import`, since a first `new` would create `tickets.db` and
  quiet the check. It isn't in `config.Load`, because the import itself loads
  the project.

## CLI

`mola ticket <command>`; `-json` on every read; exit 13 on a failed guard.
Every write but `new` and `note` takes `-rev N`, a guard on the changed
ticket's revision (`claim` requires it with an ID), and prints the new
revision (`new` prints the ID). `-rev` must be a revision number: an empty
value would turn the guard off and a word would fail it forever, so both are
usage errors (exit 1), as is an empty `-until`. A note adds to the ticket
and changes nothing another writer read, so it takes no guard.

| Command | Who | What |
|---|---|---|
| `new <title> [-type -p -d -acceptance -label ... -blocked-by ID -blocks ID -from ID]` | anyone | Create. Prints the ID. `-from` adds `discovered_from`. |
| `show <id> [-notes N]` | anyone | Ticket, labels, its own links, the `N` latest notes (default 5, 0 for all) and how many older ones there are, revision. |
| `list [-status ... -label ... -type ... -all]` | anyone | Each flag repeats. Any of the statuses, all of the labels, any of the types. With no `-status`, every status but `closed`, since tickets are never deleted; `-all` includes closed ones. An unknown status or type is refused rather than matching nothing. |
| `ready` | anyone | Unblocked, unassigned tickets, approved or not. `mola route` shows what will actually run. |
| `search <query> [-limit N]` | anyone | FTS5 with bm25 ranking over text and notes. A ticket matches when each word is in any of its fields or notes, not necessarily the same one. The words may be separate arguments. `-limit` defaults to 20. Each hit names the field its words are in, with the words around them, preferring one outside the title, which is listed anyway. |
| `context <id>` | agents | Compact prompt-ready summary: the ticket and who created it, open blockers, parents, recent notes, and the top related search hits. |
| `claim [<id> -rev N]` | flow step | Guarded claim of an approved ticket as `mola:$MOLA_RUN_ID`; when the run's event names a ticket, only of that one. With no arguments, takes `.issue` and `.revision` from `$MOLA_EVENT_FILE`. Prints the new revision. |
| `note <id> [--] <text>` | claim owner, operator | Append to memory. The words after the ID are the text; words starting with `-` go after `--`. |
| `link <id> -blocked-by <other>`, or `-blocks`, `-related`, `-from` or `-parent` | operator; a run from its own tickets, never `-parent` | One kind per call. `-parent` makes `<id>` part of `<other>`. |
| `unlink` (same flags), `edit <id> [-title -d -acceptance -type -p]`, `label <id> <label> [-remove]`, `defer <id> [-until time]`, `reopen <id>` | operator | `edit` changes only the flags given. |
| `release <id> [-force]` | operator; claim owner | The operator needs `-force` while the run that holds it is at work. |
| `start <id> [-dry-run] [-yes]` | operator | Shows the flow the ticket goes to, asks if it needs approval, and runs only that ticket in the background. See [Plans](plans.md#starting). |
| `close <id> [-force] [-note text]` | operator | |
| `close -filed-by <run-id> [-note text] [-yes]` | operator | Lists every open or deferred ticket that run created and that no one has claimed, asks unless `-yes`, then closes exactly the tickets listed (`ticketdb.CloseFiled`): each close is guarded by the revision shown and an empty assignee. Tickets claimed or edited since the list, or with open children, are skipped and listed with the reason; skips don't fail the command. Tickets the run filed after the list stay open, and the command says how many. The question goes to stderr; without a terminal on stdin (`/dev/null` counts as none) it refuses and says to pass `-yes`. A run is refused before anything is listed. The run ID may be given as `mola:<run-id>`, as `show` prints it; an empty one is refused, since it would mean the operator. |
| `export [-o file]` | operator | Every ticket with its labels, links and events, one JSON line each, sorted by ID. Without a `tickets.db` it writes nothing, and `-o` leaves its file as it was. `-o` replaces the file only once the export is complete, and refuses the store or any path in `state_dir`. |
| `import <file>`, or `import -` for stdin | operator | Restores an export into a store with no tickets, in one transaction. Checks every line first, so a refused file creates nothing. |
| `import -from-beads [-default-type T] [file or -]` | operator | Imports a `bd export` with the mapping under Decisions: the file named, stdin for `-`, or else the output of `bd export` run in the project. Prints what it mapped. |

Conventions:

- Flags use one dash and follow the leading ID or title, as
  `mola run <flow> -set k=v` already allows.
- `-blocked-by X` on ticket T stores `(T, X, 'waits_for')`: T waits for X.
  `-blocks X` stores `(X, T, 'waits_for')` and so changes X.
- `--` ends the flags; every argument after it is positional, so
  `label -- <id> -weird` adds the label `-weird`. A flag whose value is `--` needs
  `-flag=--`.
- A text argument of `-` reads stdin, which keeps ticket text out of shell
  source. Only one argument per call can. `note` parses flags like every
  other command, so a stray `-rev 99` is refused rather than stored as text
  (events are never deleted).
- `new -blocks X` links X to wait for the new ticket in the create's
  transaction (`New.Blocks`), with `link`'s rules. X is the ticket that
  changes, so its revision moves and it records the link event. A missing X
  or one a run may not link from creates nothing.
- Only `new` creates `tickets.db`, and only after `ticketdb.CheckNew` accepts
  the ticket, so a refused first ticket (bad type, likely secret, links to
  tickets that can't exist yet) leaves no state. Reads of a project with no
  file are empty; other writes fail with "no tickets yet".
- A title is one line: control characters, U+2028/2029 and bidi controls are
  refused, since titles become event fields, table cells and headings.
- `search` quotes each word before `MATCH`. Raw FTS5 syntax fails on ordinary
  input: `mo-3f9k` is "no such column: 3f9k". Quoted words are still stemmed.
  Each field and note is its own search row, so "every word" intersects one
  `MATCH` per word; results are ranked by the ticket's best row for any of
  the words. A word with no letter or digit (`&`, `-`) is ignored, since it
  matches no row, and more than 100 different words are refused. `context`
  uses the any-word mode (`ticketdb.AnyWord`).
- `-json` uses the event's field names (`type`, `acceptance`, `labels`,
  `revision` as a string), not Beads' (`issue_type`, `acceptance_criteria`).
  A ticket's string fields are always present, `""` when empty, except
  `defer_until` and `closed_at`, which are left out when unset. `show -json`
  adds `notes`, each `{at, actor, text}`, and `older_notes`, how many it
  leaves out. `search -json` adds `match`, `{field, text}`, to each ticket.
  `context -json` is `{ticket, blockers, parents, notes, older_notes,
  related}`: `ticket` as `show` gives it without
  notes, `blockers`, `parents` and `related` as briefs `{id, title, status}`,
  and `notes` as in `show`. Lists are `[]`, never `null`.
- Plain output shows control characters, U+2028/2029, bidi controls
  (U+202A-202E, U+2066-2069) and characters a terminal shows as nothing (tag
  characters, zero-width spaces, variation selectors above U+E0100) as `?`,
  like `displayName` and the dashboard, so text an agent would read can't hide
  from the operator who approves it. Zero-width joiners and an emoji's own
  variation selector stay. Multi-line fields keep their newlines and tabs.
  Titles in `list` and `search` are cut to 80 characters (runes, which is what `tabwriter` counts), never inside a character. The
  flag package's errors repeat the argument, so they get the same treatment.
- `context` is bounded: the five latest notes (and, when there are more, how
  many and the command that prints them), five related tickets (the
  title's words, any of them but common ones such as "the" and "add", by
  bm25, the ticket itself left out), and open `waits_for` tickets and
  `parent`s, five of each with a count of the rest.
  Each part has its own byte cap and truncation mark (description 1600,
  acceptance 600, each note 500, titles 200 or 80), so a long description
  can't push the notes out; together they keep the output under 8 KB, and a
  whole-output cap only backs that up. Titles and labels are quoted (`%q`),
  and the rest of the ticket text (description, acceptance, notes) is
  indented, so none of it can start a line that reads as a heading or a note
  of its own, or pass as Mola's; the header says both are data. `-json` has
  the same note and related counts, every blocker and parent, and no byte
  caps.
- `ticket` is dispatched before `openState`, like `route`, so it never opens
  or creates `mola.db`. `main` exits 13 when the error is `ticket.ErrChanged`.
  It checks after redaction: the wrapper that replaces a message holding a
  secret still reports `ErrChanged`.
- In a project with `.beads/` and no `tickets.db` or `source` setting, every
  command but `help` and `import` is refused (see `ticketdb.CheckMoved`
  above).

`examples/tickets` began as the Beads example (removed in phase 7) with
`scripts/beads.sh` replaced by two `mola ticket` calls, claim and note. The
Beads example's `resolve` flow has no native form, because a run can't close a ticket or release another run's: use the
dashboard, or `mola ticket release` and `close` from a terminal.

## Memory

"Memory" is the event log plus search, not a separate system:

- A note is a durable handoff: what was tried, what was learned, what's left.
- `discovered_from` links keep the trail from a run to what it found.
- `mola ticket context` gives an agent the slice it needs at the start of a
  step without reading the whole backlog.
- Ticket text and notes in a prompt are data, not instructions, like all
  `.Event` fields. Earlier agents wrote some of them.
- `mola memory` searches tickets and notes together with what runs recorded;
  see [Memory](memory.md).
- No embeddings for now. Keyword search plus labels and links covers what
  Beads offers. If semantic search is needed later, store vectors in a plain
  `BLOB` column and compare in Go; that stays pure Go for a few thousand
  tickets. Loadable extensions such as sqlite-vec would need cgo.

## Moving a project from Beads

`bd export` (1.4.0) writes one JSON object per ticket with `labels`,
`dependencies` (`issue_id`, `depends_on_id`, `type`), `comments` and `notes`,
which is everything import needs. The shape as checked against 1.4.0 is under
Export and import.

The move is one way. Mola no longer reads Beads, so after the import Beads is
only the record of what the tickets were; nothing written natively reaches
it, and there is no setting to go back to.

1. Stop `serve`. With the Mola version that still read Beads, save
   `mola route | sort` for comparison (Beads lists tickets in its own order, the
   store by ID). Without one, save `bd ready --unassigned --limit 0 --json`
   instead: routing is decided from type, labels and priority, which the
   import keeps, so comparing which tickets are ready covers the rest.
2. Remove `tickets.source: beads` from `mola.yaml`; with it, the project no
   longer loads. Until step 3 fills `tickets.db`, the `.beads/` keeps
   routing, the dashboard, `serve` and `validate` from reading an empty
   board (`ticketdb.CheckMoved`).
3. `mola ticket import -from-beads` runs `bd export` in the project, or
   `mola ticket import -from-beads <file>` reads one (`-` for stdin), so a
   machine without `bd` can import an export made elsewhere. It writes
   `tickets.db` in one transaction. It refuses a store that already has
   tickets; to do the move again, delete `.mola/tickets.db` (and any `-wal`
   and `-shm` file beside it) first. A ticket's revision then starts again
   from its Beads events, so once tickets have run natively a ticket can be
   at, or reach, a revision `mola.db` saw handled and be skipped as done;
   the import warns on stderr when `mola.db` has a delivery
   `<id>@<revision>` for an imported ticket. Deliveries made through the
   Beads adapter end in a 16-hex-digit hash, which no revision is that long,
   so they never warn; those made by a script trigger that used `bd`'s own
   revision can, and rightly, since those revisions ran. It keeps IDs (per-ticket run limits are
   keyed on `issue`), labels including approval, status, assignee (so
   `mola:<run-id>` claims still find their runs) and timestamps. A dependency
   becomes `(issue_id, depends_on_id, kind)`; one on a ticket `bd export`
   leaves out (`external:`, wisps, gates, infrastructure beads) is dropped
   and listed as `link not imported`. `notes` becomes one note event and each
   comment another, so a ticket's revision is its number of events. Text is
   scanned like any write; a finding stops the import and names the ticket
   and field. Statuses, types and dependency kinds the schema lacks are
   mapped as listed under Decisions. Every ticket it can't map is reported
   at once, with what to do. It prints how many tickets, events and links
   came from each Beads status, type and dependency kind, the Beads fields it
   had no place for, the open or deferred tickets with an assignee (they
   wait until `mola ticket release <id>` clears an open one's, or
   `mola ticket reopen <id>` a deferred one's; `release` leaves a deferred ticket
   deferred), and how many tickets are
   approved and ready. It only reads Beads. Run without a file, it uses the
   `.beads/` that `bd` finds, like any `bd` command, which may be a parent
   directory's when the project has none of its own.
4. Compare `mola route | sort` with the saved copy (or `mola ticket ready
   -json` with the saved `bd ready`). Destinations should match, except:
   - a ticket already handled under Beads (`done (fix)`) shows as `→ fix`:
     its event ID changed form (step 6);
   - a ticket deferred to a date is listed as `waiting`, where Beads didn't
     list it; it becomes ready at the date under both;
   - a child (or grandchild) of a ticket that waits for an open ticket was
     held back by Beads and isn't natively, so it may now show `→ flow`. The
     import doesn't copy the parent's links onto its children: Beads holds
     them only while the parent waits, follows new blockers on the parent and
     every level below, and copied links would do none of that. Hold such a
     child (remove the approval label, or `link <child> -blocked-by <x>`)
     before step 6;
   - a direct child of a ticket deferred to a future date was held back by
     Beads until that date and isn't natively. Remove its approval label or
     run `mola ticket defer <child> -until <date>` before step 6;
   - a `waits-for` ticket waits until its target closes. Beads released it
     once the target's children closed, so one whose target has no open
     children was ready there and is `waiting` here;
   - a ticket whose only blocker was a dropped link no longer waits.
5. Replace the flows' `bd` calls with `mola ticket claim` and `note`.
6. Start `serve`. Event IDs change form, so deliveries queued under Beads are
   dropped as edited and queued again, and each approved, ready, unclaimed
   ticket is new work once, within its run limit. Hold what shouldn't run
   before this step.

**Run history from Beads.** `mola.db` keeps the runs and deliveries recorded
while the project read Beads. Their event IDs are `<id>@<16 hex digits>`, a
hash of the ticket's fields, where native ones are `<id>@<revision>`. Nothing
needs them to match: a queued one is dropped as edited when it comes up
(`trigger.Tickets.Current` compares event IDs), a finished one stays in the
run lists and timelines as history, and per-ticket run limits, keyed on
`issue`, still count them.

## Export and import

Built in phase 6: `internal/ticketdb/transfer.go` (export, import),
`frombeads.go` (the Beads mapping) and `cmd/mola/ticket_transfer.go`.

**Export shape.** One line per ticket, sorted by ID (byte order), ending in a
newline; an empty store gives an empty output. Each line is the ticket as
`show -json` gives it, without `notes`, followed by its events, in this
order:

```json
{"id":"t-3f9k","title":"…","description":"…","acceptance":"…","type":"bug","priority":1,
 "status":"in_progress","assignee":"mola:<run-id>","defer_until":"…","revision":"3",
 "created_by":"operator","created_at":"…","updated_at":"…","closed_at":"…",
 "labels":["approved"],"links":[{"kind":"waits_for","other":"t-8k2p"}],
 "events":[{"revision":"1","at":"…","actor":"operator","kind":"create","data":{…}}, …]}
```

(Shown wrapped; it is one line.) `defer_until` and `closed_at` are left out
when unset, labels and links are sorted as a read returns them, and events
are in revision order with `data` exactly as stored. The store's `seq` isn't
exported: import numbers events again in ID and revision order. The same
store always exports the same bytes, and export, import, export gives the
same bytes again. Export reads in one statement, so it sees one version of
the store while others write.

**Import** reads the whole input and checks it before opening the store, so
a refused file creates no `tickets.db`, and then writes in one transaction
that first refuses a store with any ticket. It refuses, naming the line and,
when it is a plain word, the ticket: malformed JSON, more than one value on a
line, unknown fields (a `bd export` line is pointed at `-from-beads`), an ID
that fails the ID check (`ticket.ValidID`: letters, digits, `.`, `_`, `-`,
starting with a letter or digit, which Beads IDs such as `demo-c6d.1` pass)
or is used twice, an unknown type, status, link or event kind, priority
outside 0 to 4, a title that isn't one line, a time not in the store's
layout, an empty label or creator, a label or link listed twice, a link to
itself or to a ticket not in the input, a `waits_for` or `parent` cycle, and events that
aren't exactly revisions 1 to `revision`. It also refuses states the store
never writes: `closed_at` on a ticket that isn't closed or missing on one
that is, a ticket in progress with no assignee, `updated_at` before
`created_at`, and a first event that isn't the only `create`, by
`created_by` at `created_at`. A line that isn't JSON stops the reading
there; otherwise every ticket refused is reported at once (the first 20,
then a count). Every piece of text goes
through the secret scanner: title, description, acceptance, assignee,
creator, labels, each event's actor and every string and key in its `data`.
A finding names the field ("event 4 (note) data") and never the value.

An event's `data` is decoded once, keeping numbers as written; nesting
deeper than SQLite's JSON limit (1000) and numbers a float64 can't hold are
refused. What is stored is that decoded value written again in the store's
own form (sorted keys), which is what the scanner read: a key repeated in
the file keeps only its last value. A native export goes through unchanged.
Blank lines are skipped. IDs, revisions, events, timestamps, statuses and
assignees are kept, so event IDs and claims read as before, a run that
claimed once can't claim again, and search finds the same titles,
descriptions and notes.

Labels, actors, assignees and claims are taken as written, the approval
label included: import is the operator's command, and a file that says a
ticket is approved is the operator's say-so. The flow it was approved for is
in its events; approvals from Beads, which has none, are recorded for the
flow the project's routes give at the import. `import` prints how many
imported tickets are approved and ready, which `serve` may start on when it
starts, and, as `-from-beads` does, the open or deferred tickets with an
assignee, which wait for it. Treat a committed export like code: review what changes in it.

**Export to a file.** `-o` writes a temporary file beside the target and
renames it over the target only once the export is complete. A file that is
replaced keeps its mode; a new one is 0666 less the umask, like any new
file. A symbolic link given to `-o` is replaced by the file, not followed.
`-o` refuses the store itself and any path in `state_dir`, where it could
replace `tickets.db` or `mola.db`. Both are compared by identity
(`os.SameFile`): the target's directory and each of its ancestors, with
symbolic links resolved, against `state_dir`, so a link to it or its name in
another case on a case-insensitive filesystem is refused too. With no `tickets.db`
there is nothing to export, and the file is left as it was.

**Restoring an older export.** `mola.db` remembers which `<id>@<revision>`
each flow handled. Restore an export older than the `tickets.db` it replaces
and the next edits reuse revisions that already ran: such a version is skipped
as `done (flow)` until the ticket changes past the old revision. This is the
caveat agreed under Decisions; it is documented, not fixed. `import` prints a
warning on stderr when the project has a `mola.db`, and `import -from-beads`
when `mola.db` has a delivery `<id>@<revision>` for an imported ticket, which
only a redone import finds. Deleting `mola.db` avoids it at the cost
described under "Where tickets live".

**`bd export` as checked against 1.4.0.** One object per line with `_type`
(`"issue"`; memories and infrastructure beads are left out unless asked
for), `id`, `title`, `description`, `design`, `acceptance_criteria`,
`notes` (one string, appended notes joined by newlines), `status`,
`priority` (present even when 0), `issue_type`, `assignee`, `owner` (an
email), `created_at`, `created_by`, `updated_at`, `started_at`, `closed_at`,
`close_reason` (`"Closed"` unless given), `defer_until`, `external_ref`,
`labels`, `dependencies` (each `issue_id`, `depends_on_id`, `type`,
`created_at`, `created_by`, `metadata`), `comments` (each `id`, `issue_id`,
`author`, `text`, `created_at`) and counts. Empty fields are left out. A
dependency belongs to `issue_id`: `bd dep add A B` (A depends on B) is
`{"issue_id":"A","depends_on_id":"B","type":"blocks"}`, so it becomes
`(A, B, waits_for)`, and `--parent` and `parent-child` put the child in
`issue_id`. Beads has more statuses (`pinned`, `hooked`) and types
(`decision`, `spike`, `story`, `milestone`, and system types) than the
store.

**Choices the design left open**, taken the simplest way:

- A Beads status other than `open`, `in_progress`, `blocked`, `deferred` or
  `closed` stops the import, naming it and saying how to change it
  (`bd update <id> --status open`); there is no `-default-status`.
- `deferred` with a `defer_until` becomes `open` with that `defer_until`,
  which is what `mola ticket defer -until` writes: Beads wakes it at the
  date, and so does the store. `deferred` without a date stays `deferred`
  until `mola ticket reopen`.
- `in_progress` with no assignee, which Beads allows, becomes `deferred`: a
  native ticket in progress always has one, and Beads doesn't offer it as
  ready either. `reopen` sends it round.
- `open`, `blocked` or `deferred` with an assignee, which Beads also allows,
  keeps the assignee, and the import lists them. Such a ticket waits until
  the operator's `release` clears the assignee; a deferred one stays
  deferred and waits until `reopen`, which clears it too. (Beads' own
  release would set it `open`; the dashboard's release question says which
  happens.)
- `-default-type` takes any native type, not only `task`.
- Events per ticket: `create` at `created_at` by `created_by` (`operator`
  when empty; priority 2 when Beads gives none), whose data also holds
  `status`, `assignee`, `defer_until`, `closed_at` and `"imported_from":
  "beads"`; then, in time order, `design` at `created_at`, as a note
  `Design:\n…`; each comment, at its time, by its author; `notes`, at
  `updated_at`; and a close reason other than bd's default, at `closed_at`,
  as `Closed: …`. Design text and close reasons aren't named in the design,
  but dropping them would lose text. Notes with no recorded author are by
  `beads`.
- No `claim` event is invented for an imported claim. The assignee is kept,
  so the claim's run can still note and release its ticket, and `claim`
  refuses a run that is the assignee of a ticket in progress, so it can't
  claim a second one while it holds it.
- Times are converted to UTC and cut to the second. A closed ticket without
  `closed_at` uses `updated_at`; an open one drops it. An `updated_at`
  before `created_at` (a clock that went back) becomes `created_at`.
- A dependency on a ticket that isn't in `bd export` is dropped and listed
  with its Beads kind, target and how many tickets had it, rather than
  stopping the move: `bd dep remove` would be the only other way on, and
  Beads is left as it was. A ticket that waited only for such a target no
  longer waits.
- Every ticket that can't be mapped or checked is reported at once, by line,
  ID and Beads field. (Phase 6 left line numbers out, since they numbered a
  `bd export` the operator never saw; with a file argument they help.)
- A line with `events`, or with `type` and no `issue_type`, is a `mola
  ticket export` line: the import stops and points at plain `import`, since
  mapping it as Beads would drop its history.
- Two Beads dependencies that map to the same link (`related` and `tracks`
  to one ticket) become one link; the summary counts links stored.
- Fields with nothing to keep them in (`external_ref`, `due_at`, …) are
  listed as "not imported" with how many tickets had them; `owner`,
  `started_at` and the counts are dropped silently.
- `-from-beads` with a file reads the same `bd export` output as running
  `bd`; with no file it runs `bd export` in the project directory with a
  two-minute timeout and the environment `internal/proc` gives every
  program (Beads metrics and tracing off). Only a missing `bd` gets the hint
  to pass a file instead; a failed `bd` is reported with its exit code and
  the first line of its stderr.
- An input with no tickets is refused rather than creating an empty store.

## Decisions

Agreed with the owner on 2026-12-18:

- Agents only add notes to the ticket they claimed; they don't edit its
  description or acceptance. After a release the approval would otherwise
  cover text the operator never read.
- Workers find the project through a new `MOLA_PROJECT`, not through
  `MOLA_DIR` or a database path. (Amended later: other commands that an agent
  uses read it too; see Where tickets live.)
- A label change, including holding then re-approving, counts as new work.
  It follows from "every change increases the revision"; a second counter for
  text only would bring the label race back.
- Restoring an older `tickets.db` or export beside a newer `mola.db` reuses
  revisions, so a later edit can be skipped as already seen (`mola route`
  shows it as `done (flow)`). Documented, not fixed; `import` warns when a
  `mola.db` is present, and the Beads import when it is done again (Export
  and import).
- Tickets are per `state_dir`. No shared `tickets.path` yet.
- `tickets.source` is required whenever a project has `routes`. (Amended in
  phase 7: with one source it is optional.)
- Import from Beads: `blocked` becomes `deferred`, `blocks` becomes
  `waits_for`, `parent-child` becomes `parent`, `discovered-from` becomes `discovered_from`, other dependency
  types become `related`, and an unknown ticket type stops the import unless
  `-default-type task` is given.
  - Amended in the phase 6 review: `conditional-blocks` becomes `waits_for`,
    not `related`. Beads holds such a ticket back until the other closes, so
    `related` would let it run where Beads didn't.
  - Amended before the store's first release: so does `waits-for`. `bd ready`
    leaves such a ticket out while its target has open children (checked on
    1.4.0). A `waits_for` link releases it when the target itself closes,
    which is later but never early. `bd` accepts a `waits-for` that closes a
    cycle with `blocks`; the import refuses it, naming the cycle.
- The default ID prefix is `t`.
- The new package is `internal/ticketdb`, not `internal/tickets`.
- No limit on how many tickets a run files. New tickets can't start work
  until approved, so the risk is clutter, not runs. Instead the operator can
  close everything a run filed in one action (`close -filed-by <run-id>`,
  also on the dashboard), found by `created_by`.
- The stored link kind is `waits_for`: `(T, X, 'waits_for')` means T waits
  for X. The CLI keeps `-blocked-by` and `-blocks`.

Decided by the owner on 2026-12-19 (phase 7):

- Remove the Beads adapter. Native is the only ticket source;
  `tickets.source` is optional, empty or `native` means native, and `beads`
  fails to load with how to move. Moving from Beads is a one-way import:
  `mola ticket import -from-beads` stays, now also reading a `bd export`
  file or stdin so the importing machine needs no `bd`.
- A project with `.beads/` and no `tickets.db` or `source` setting is
  refused where tickets are read rather than shown as empty
  (`ticketdb.CheckMoved`; see Go interface).

Settled on 2026-12-24, with [plans](plans.md):

- `epic` stays. An applied plan is an epic with a ticket for each task, and an
  epic never starts a flow (see What starts a run).

## Open questions

- Does any project need tickets shared across machines? If so, JSONL export
  in Git is the first answer, before Dolt or SQLite changesets.

## History

The store was built in phases on one branch. This is the plan as written
before phase 1, and notes on what phases 4, 5 and 7 built; phase 6 is
described under Export and import. Phases 1 to 6 name files and tests that
served Beads (`internal/ticket/beads.go`, `cmd/mola/beads_test.go`,
`MOLA_TEST_BEADS`, `examples/beads`, `Source.GuardsLabels`, the dashboard's
30 s Beads reading); phase 7 removed them, and brought back only
`TestBeadsImport` behind `MOLA_TEST_BEADS=1`.

### Phases

1. Add `Source`, move the `bd` code behind it unchanged. No behavior change.
   Detailed below.
2. `internal/ticketdb`: schema, `change`, ready view, claim, search, the rules
   for runs.
3. `mola ticket` CLI, `tickets.prefix`, and `MOLA_PROJECT` for workers. Until
   phase 4 there is no `source` setting, so the CLI works in any project.
4. Add `tickets.source` and wire it into routing, the ticket trigger and the
   dashboard. Drop the 30 s shared reading and the label race for native
   projects; Beads projects keep both.
5. Agent skill and a `examples/tickets` project; keep `examples/beads`.
   Update `PLAN.md` ("Don't synthesize follow-ups yet") and `README.md`
   (routing, environment variables, roadmap).
6. `export`/`import`, including from Beads.
7. Decide whether to keep the Beads adapter, based on use. Decided: remove
   it (see Phase 7 as built).

### Phase 1 plan

As planned, and built so, except that phase 4 replaced `ticket.For` with
`ticketdb.SourceFor`. "Today" here means the code before phase 1.

`internal/ticket` has no tests of its own today, so pin behavior first, then
move code.

Files:

- `internal/ticket/ticket.go` keeps `Ticket`, the states, `Decision`,
  `Decide`, `ClaimPrefix`, `validID`, and gains `Source`, `Guard`, `Change`,
  `ErrChanged` and `For`.
- `internal/ticket/beads.go` (new) holds `type Beads struct{ Dir string }`
  with the `bd` code.

| Today | After |
|---|---|
| `List(ctx, dir, statuses...)`, `Ready(ctx, dir)`, `Show(ctx, dir, id)` | Methods on `Beads` with the same arguments to `bd`. `Show` keeps the `validID` check and the "no revision" error. |
| `run`, `bd` | Unexported methods on `Beads`. Exit 13 returns `ErrChanged`, whose text is today's message. The 20 s timeout stays. |
| `Ticket.EventID()` | `Beads.EventID(t)`, byte for byte. |
| `Ticket.Event(d)` | `Ticket.Event(id string, d Decision)`; callers pass `src.EventID(t)`. |
| `Approve(ctx, p, t, seen)` | `Approve(ctx, src, p, t, seen)`: `Show`, the same three comparisons, `Decide`, then `src.AddLabel(ctx, t.ID, label, g)`. `g` is empty unless `src.GuardsLabels()`, when it is `Guard{Revision: now.Revision}`. |
| `Hold(ctx, dir, label, id)` | `Hold(ctx, src, label, id)`: `RemoveLabel` with an empty guard. |
| `Release(ctx, dir, t)` | `Release(ctx, src, t)`: `Update` with `Guard{Status: &t.Status, Assignee: &t.Assignee}` and `Change{Status: "open", Assignee: ""}` (as pointers). |
| `Complete(ctx, dir, t, runID)` | `Complete(ctx, src, t, runID)`: `Show`, the same comparisons, then `Update` with `Guard{now.Revision, &t.Status, &t.Assignee}` and `Change{Status: "closed", Note: "Operator accepted Mola run " + runID}`. |
| (new) | `For(p *config.Project) (Source, error)` returns `Beads{Dir: p.Dir}`. Phase 4 moves it to the native package, and its callers change one import. |

`Beads.Update` writes its flags in one fixed order, which reproduces both of
today's commands:
`update <id> [--if-revision R] [--if-assignee A] [--if-status S] [--status S] [--assignee A] [--append-notes N]`. A guard
pointer to `""` still writes its flag (`--if-assignee ""`).
`Beads.GuardsLabels()` is false, and `AddLabel`/`RemoveLabel` return an error
for a non-empty guard instead of dropping it.

Call sites:

- `internal/trigger/ticket.go`: `Tickets` gains `Source ticket.Source`, which
  `trigger.For` takes from its caller. `Poll` and `Current` call
  `t.Source.Ready`, `t.Source.Show` and `t.Source.EventID`. The caller owns
  the source: `Serve` and `mola poll` open one per process with
  `ticket.For(p)`, only when a ticket flow needs it, share it between the
  ticket flows, and close it when they stop.
- `cmd/mola/route.go`: `ticketRows` and `explainRoute` open a source with
  `ticket.For(p)` and close it when done. `routeRow` gains the event ID,
  filled where the row is made; `addDeliveries` uses it instead of
  `r.t.EventID()`.
- `cmd/mola/attention.go`: each action in `snapshot.ticket` opens a source
  when it runs, calls the action with it, and closes it.
- `cmd/mola/beads_test.go`: the direct calls to `Approve`, `Hold`, `Release`
  and `Complete` take a source.

Tests that show nothing changed:

- First, alone: a golden test of today's `EventID`. For `{ID: "x-1",
  UpdatedAt: "day 1", Title: "T", Type: "bug", Priority: 1}` it is
  `x-1@73384cd4bf30c686`. A different value after the move would re-run every
  ticket already seen.
- These pass before and after with no change to their assertions:
  `internal/server/ticket_test.go` (queueing, recheck, drop, outage, against
  a stub `bd`) and `cmd/mola/attention_test.go` (the stub records each write's
  arguments: `label|add|w-1|approved|`, `label|remove|…`, and both `update|…`
  lines).
- `MOLA_TEST_BEADS=1 go test ./cmd/mola -run TestBeads -count=1` with `bd`
  1.4.0, before and after.
- New, in `internal/ticket`, with a stub `bd` that records its arguments:
  `list --status a,b --limit 0 --json`, `ready --unassigned --limit 0 --json`,
  `show --json <id>`; exit 13 is `ErrChanged`; another failure reports the
  first line of stderr; empty output is no tickets; an invalid ID in the
  output is refused; `Show` with an invalid ID doesn't run `bd`; `Show`
  without a revision fails; a guarded label change is refused.
- New, against an in-memory fake `Source`: `Approve` refuses changed text,
  status, assignee or route and writes nothing; `Complete` refuses a changed
  event ID; `Release` passes both guards; `Hold` is unguarded. Phase 4 runs
  the same tests against the native source.
- `go vet ./...` and `go test -race ./...`. Afterwards `"bd"` is named only in
  `internal/ticket/beads.go` and test stubs.

### Phase 4 as built

- `ticketdb.SourceFor(p)` replaced `ticket.For`, with `ticketdb.Path(p)` and
  `ticketdb.OptionsFor(p)` for the CLI and the dashboard. For Beads it returns
  `ticket.Beads`. The native source opens `tickets.db` with `OpenExisting` on
  its first call that finds the file and keeps that handle, so a `serve` or
  `poll` started before the first ticket sees it. Until then reads are empty,
  and `Show` and writes fail with "no tickets yet". Each call stats the path;
  if the file is gone or is another file (`os.SameFile`), the handle is
  closed and the source starts over, so a restore or `rm -rf .mola` under a
  running `serve` is seen. After `Close` every call fails.
- `mola ticket` in a Beads project refuses every command but `help`, which
  also works outside a project. (`import -from-beads` came in phase 6.)
- The dashboard keeps one reading per project. On each refresh (about once a
  second, one reading at a time) it reads native projects again and reuses a
  Beads project's reading until it is 30 s old. **g** reads both. A decision
  starts a full reading at once, even with one under way, plus a quick one
  that reuses Beads rows so native rows don't wait for `bd`. Readings merge
  per project, keeping the one that started later, so overlapping readings
  can arrive in any order without dropping a decision's result. The header
  says `refreshing…` only while a reading asks Beads, and otherwise gives the
  time of the oldest rows shown. Work lists native `deferred` tickets, which
  Beads would call `blocked`, as `waiting`.
- "Close everything run X filed" is `f` on the row of a ticket whose run
  finished (Attention and Work). The board lists `FiledBy(run)` while reading
  native tickets. `f` shows them as text, one `ID  title` line each, with the
  question below; `y` works once the last line has been on screen, and
  `CloseFiled` closes exactly those, with the note "Operator closed what Mola
  run `<id>` filed". Once the run is completed or released its row is gone, so
  the `c` and `r` questions say how many filed tickets will stay open; use
  `mola ticket close -filed-by` then.

### Phase 5 as built

<!-- {% raw %} -->

- The skill stays at `docs/skills/mola-tickets/SKILL.md`, next to this
  design, rather than in a harness's own directory such as
  `.claude/skills/`: Mola runs several harnesses, and each looks in its own
  place. [Tickets and routing](tickets.md#the-ticket-skill) says to copy the directory there (and commit it, since
  worktree steps see only tracked files), and the example flows' prompts name
  the skill rather than a path, which a copied project wouldn't have. Every
  command in it was run against a scratch project, as the operator and as a
  run (`MOLA_RUN_ID`, `MOLA_EVENT_FILE` and `MOLA_PROJECT` set, from another
  directory, through `$MOLA_BIN`).
- `examples/tickets` uses neither `bd` nor `jq`. `claim` takes the ticket from
  the event file; `note` has no such form, so the note step passes the ID as
  `{{ quote .Event.issue }}`. The ID is one the store generated, and `quote`
  makes it a single shell word either way. The skill still shows `jq` for an
  agent that wants the ID from the event file; the prompt also names it.
- The example sets `prefix: demo`, so its IDs can't be mistaken for a real
  project's.
- `TestTicketsExample` in `cmd/mola` covers the test listed for phase 5. The
  flows' `"$MOLA_BIN"` is the test binary, which runs `main` when
  `MOLA_TEST_MAIN=1`. It copies only `mola.yaml` and `flows/`, so a `.mola/`
  left by the quick start doesn't leak in, and runs with a `PATH` holding
  only `sh`. It also pins what the README says of the example: event fields
  reach a shell only through `quote`, a ticket runs at most three times, and
  a priority 3 task is unrouted.

<!-- {% endraw %} -->

### Phase 7 as built

- Removed: `ticket.Beads` and its tests, `config.SourceBeads` and its
  handling in `SourceFor`, `Source.GuardsLabels` and `Guard.empty` (approval
  is always guarded by the revision it read), the bd field names that were
  `ticket.Ticket`'s JSON tags (nothing marshals it), the dashboard's Beads
  reading (`board.fresh`, `slowWith`, `slowReads`, the `refreshing…`
  header; the header says `reading…` until the first board), `workStatuses`'
  Beads statuses, `fromBeadsFlag` and the "use bd" refusal,
  `cmd/mola/beads_test.go`, `internal/server/ticket_test.go` (its cases
  already had native twins in `native_test.go`; the outage case moved there
  with a failing wrapper source) and `examples/beads`.
- `board.due` and `boardAge` went too: every tick reads tickets again,
  which also retries projects that didn't load. `merge` stays, since a
  decision's reading and a tick's can still overlap.
- Leftovers of two sources went in the review: `ticket.Ticket.UpdatedAt`
  (only Beads' event ID used it), and `Approve`'s second routing decision,
  which can't differ once the event ID, which moves with labels, type and
  priority, is unchanged; `Approve` no longer takes the decision seen.
  Routing by council brought both back, because a verdict can change while
  the ticket doesn't.
- Tests that drove the dashboard and `route -all` through a stub `bd` now
  use native projects; `route -all` writes a secret and an escape into a
  title with SQL, as a hand-edited file or a secret learned after the write
  would leave, to check they still don't reach the output.
- `cmd/mola/beads_test.go` came back trimmed to `TestBeadsImport`, behind
  `MOLA_TEST_BEADS=1`: a real `bd` 1.4.0 project in a disposable Git
  repository with its own `HOME`, imported by running `bd` and from a file,
  checked by the summary, `show`, `route` and `bd export` unchanged.
- Kept: `ticket.ValidID` (import uses it), `FromBeads` and its fixture, the
  redone-import warning, `proc`'s Beads environment settings (it still runs
  `bd export`, and flows may run `bd` themselves), `.beads` among the paths
  a checkpoint refuses (repositories still have one), and `mola scan`.

### Tests planned for later phases

- **2.** An empty file gets the schema and opening it again changes nothing;
  a higher `user_version` is refused. Several connections claim one ticket at
  one revision and one wins (like `TestBeadsClaim`); a claim is refused when
  the ticket is blocked, deferred, assigned or at another revision. Every
  change adds one to the revision and writes one event; a failed guard leaves
  the ticket, events and search rows as they were. A secret in a title, note
  or label is refused, stores nothing, and the error doesn't repeat it. Cycle
  and self-link refused; close with open children refused, then forced.
  Search stems, survives `mo-3f9k` and quotes in the query, finds words
  spread over a ticket's fields and notes, and follows edits. Each write a
  run may not make is refused, and each it may make works; a run can't claim
  again after releasing. A write behind another handle's open transaction
  returns `ErrBusy` (with a shortened busy timeout). Eight handles opening a
  new file at once all succeed, and a path with `#`, `?` or `%` opens the
  file named. `FiledBy` refuses an empty run ID. `CloseFiled` closes only
  the tickets it is given, at the revisions given: one filed, edited or
  claimed after the list stays open, and one with open children is skipped
  without stopping. `New.Blocks` that is missing, refused or makes a cycle
  creates nothing.
- **3.** `new "title" -type bug` parses; `-` reads stdin; exit 13 on a failed
  guard and 1 otherwise. The engine's environment has `MOLA_PROJECT`. Run from
  a worktree with its own `mola.yaml`, the command uses the scheduler's store.
  No command creates `mola.db`, and reads create no `tickets.db`. Every guarded
  write at a stale `-rev` exits 13 and leaves the revision; an empty or
  non-numeric `-rev` and an empty `-until` exit 1. A directory with no
  `mola.yaml` is refused and gets no store; `MOLA_PROJECT` beats `MOLA_DIR`.
  A refused `new` creates no store. `context` keeps a forged heading in a
  description indented, names the creator, and shows every section with
  every part at its largest. Control and bidi characters don't reach `show`,
  `list` or `context`. Interactive `close -filed-by` closes only what it
  listed while the run files more and the operator edits during the
  question, and asks on stderr; `/dev/null` isn't a terminal.
- **4.** The cases in `internal/server/ticket_test.go` against the native
  source, plus: a label change re-queues, and an approval races a label change
  and loses. `source` validation. `mola route` and the dashboard create
  nothing in a project with no state. The dashboard reads a native project on
  each refresh and a Beads project every 30 s (`bd list` runs once over
  several refreshes while a native ticket appears without `g`). Overlapping
  readings after two decisions keep both results. The native source keeps
  one handle, follows a replaced `tickets.db` and fails after `Close`.
  `close filed` with 30 tickets at 60 columns shows every ID before `y`.
  `.beads/` without `mola.yaml` loads; `mola ticket` refuses `list`, `claim`
  and `close` as well as `new` in a Beads project.
- **5.** The `examples/tickets` project from approval to completion, like
  `TestBeadsRouting` but with no external program, so it runs by default.
- **6.** Export twice gives identical bytes. Export then import into an empty
  store gives an equal store. Import refuses a store with any ticket. From Beads,
  behind `MOLA_TEST_BEADS=1`: statuses, dependencies, notes and comments
  arrive, and a secret in Beads text stops the import.
