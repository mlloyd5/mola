// Package ticketdb keeps a project's tickets in their own SQLite file,
// tickets.db. Every write goes through one path that checks its guard and the
// writer's permissions, moves the revision and records one event in the same
// transaction, so a revision names exactly one version of a ticket.
package ticketdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/ticket"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// schemaVersion is stored in PRAGMA user_version. A file with a higher number
// was written by a newer Mola and is refused rather than misread.
const schemaVersion = 1

// busyTimeout is how long a write waits for another writer's lock before
// ErrBusy. Tests shorten it.
var busyTimeout = 5 * time.Second

// dsn is the SQLite URI for path. _txlock=immediate makes every transaction
// take the write lock up front, so concurrent writers wait for each other
// instead of failing on upgrade. mode=rw keeps SQLite from creating the file:
// createFile does that with the right permissions. SQLite decodes %XX in a URI's path and ends
// it at ? or #, so those three are escaped.
func dsn(path string) string {
	path = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
	return fmt.Sprintf("file:%s?mode=rw&_pragma=busy_timeout(%d)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate",
		path, busyTimeout.Milliseconds())
}

const schema = `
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

CREATE TABLE IF NOT EXISTS ticket_events(
  seq       INTEGER PRIMARY KEY,
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  revision  INTEGER NOT NULL,
  at        TEXT NOT NULL,
  actor     TEXT NOT NULL,
  kind      TEXT NOT NULL CHECK(kind IN
            ('create','edit','label','unlabel','link','unlink','claim',
             'release','close','reopen','defer','note')),
  data      TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(data)),
  UNIQUE(ticket_id, revision)
);
-- Whether a run has ever claimed, checked on every claim.
CREATE INDEX IF NOT EXISTS ticket_events_claims ON ticket_events(actor) WHERE kind = 'claim';

-- Maintained by the Go write path, not triggers, so a rejected write never
-- leaves index rows behind.
CREATE VIRTUAL TABLE IF NOT EXISTS ticket_search USING fts5(
  ticket_id UNINDEXED,
  field UNINDEXED,
  body,
  tokenize = 'porter unicode61'
);

CREATE VIEW IF NOT EXISTS ready_tickets AS
SELECT t.* FROM tickets t
WHERE t.status = 'open' AND t.assignee = ''
  AND (t.defer_until IS NULL OR t.defer_until <= strftime('%Y-%m-%dT%H:%M:%SZ','now'))
  AND NOT EXISTS (
    SELECT 1 FROM ticket_links l JOIN tickets b ON b.id = l.other_id
    WHERE l.ticket_id = t.id AND l.kind = 'waits_for' AND b.status <> 'closed');
`

// Link kinds. (T, X, WaitsFor) means T waits for X.
const (
	WaitsFor       = "waits_for"
	Parent         = "parent"
	DiscoveredFrom = "discovered_from"
	Related        = "related"
)

// Statuses.
const (
	StatusOpen       = "open"
	StatusInProgress = "in_progress"
	StatusDeferred   = "deferred"
	StatusClosed     = "closed"
)

// Ticket is a stored ticket with its labels and its own links.
type Ticket struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Acceptance  string   `json:"acceptance"`
	Type        string   `json:"type"`
	Priority    int      `json:"priority"`
	Status      string   `json:"status"`
	Assignee    string   `json:"assignee"`
	DeferUntil  string   `json:"defer_until,omitempty"`
	Revision    int64    `json:"revision,string"`
	CreatedBy   string   `json:"created_by"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
	ClosedAt    string   `json:"closed_at,omitempty"`
	Labels      []string `json:"labels"`
	Links       []Link   `json:"links"` // links whose ticket_id is this ticket

	// ApprovedFlow is the flow the last approval was for, read from the
	// event that recorded it: "" if there was no route then, or if nothing
	// was recorded. An export has it in that event.
	ApprovedFlow string `json:"-"`
	// ApprovedBy is the actor of that event.
	ApprovedBy string `json:"-"`
}

// Link is one of a ticket's links to another ticket.
type Link struct {
	Kind  string `json:"kind"`
	Other string `json:"other"`
}

// Event is one change in a ticket's history.
type Event struct {
	Seq      int64           `json:"seq"`
	TicketID string          `json:"ticket_id"`
	Revision int64           `json:"revision,string"`
	At       string          `json:"at"`
	Actor    string          `json:"actor"`
	Kind     string          `json:"kind"`
	Data     json.RawMessage `json:"data"`
}

// Actor is who writes. Run is MOLA_RUN_ID, or "" for the operator.
type Actor struct {
	Run      string
	settings bool
}

// Operator is anyone not started by a run: a terminal, the dashboard, or an
// agent the operator started by hand.
var Operator = Actor{}

// Settings is Mola itself, when it does what the owner's settings.yaml allows.
// It is neither a run nor the operator, so a ticket's history can tell.
var Settings = Actor{settings: true}

func (a Actor) String() string {
	switch {
	case a.settings:
		return "settings"
	case a.Run == "":
		return "operator"
	}
	return ticket.ClaimPrefix + a.Run
}

// Options are the project settings a store needs.
type Options struct {
	Prefix       string          // for new IDs; default "t"
	ApproveLabel string          // a run may never set it; default "approved"
	Secrets      *secret.Scanner // nil: the process environment and common key formats
	// Decide says where a ticket goes now, so that an approval records the
	// flow it is for and a claim can tell that it no longer holds. nil: no
	// ticket has a route.
	Decide func(context.Context, ticket.Ticket) (ticket.Decision, error)
	// Council reports whether run belongs to the council's flow, which only
	// votes: it may claim and create nothing. nil: no run does.
	Council func(ctx context.Context, run string) (bool, error)
}

// Store is a tickets.db. It is safe for concurrent use.
type Store struct {
	db           *sql.DB
	prefix       string
	approveLabel string
	secrets      *secret.Scanner
	decide       func(context.Context, ticket.Ticket) (ticket.Decision, error)
	council      func(ctx context.Context, run string) (bool, error)
}

// ErrBusy reports that another writer held the lock for the whole busy
// timeout. Nothing was written and the write is safe to retry as is.
var ErrBusy = errors.New("the ticket store is busy")

var validPrefix = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// Open opens the store at path, creating it if needed.
func Open(path string, o Options) (*Store, error) {
	return open(path, o, true)
}

// OpenExisting opens the store at path and returns an error satisfying
// errors.Is(err, fs.ErrNotExist) when there is none, so looking never
// creates anything.
func OpenExisting(path string, o Options) (*Store, error) {
	return open(path, o, false)
}

func open(path string, o Options, create bool) (*Store, error) {
	s, err := settings(o)
	if err != nil {
		return nil, err
	}
	if create {
		if err := createFile(path); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := migrateRetry(db); err != nil {
		db.Close()
		return nil, err
	}
	s.db = db
	return s, nil
}

// settings is a Store with o's defaults and no database yet.
func settings(o Options) (*Store, error) {
	if o.Prefix == "" {
		o.Prefix = "t"
	}
	if !validPrefix.MatchString(o.Prefix) {
		return nil, fmt.Errorf("ticket prefix %q must be a lowercase letter followed by lowercase letters or digits", o.Prefix)
	}
	if o.ApproveLabel == "" {
		o.ApproveLabel = "approved"
	}
	if o.Secrets == nil {
		o.Secrets = secret.New(os.Environ(), nil)
	}
	if o.Decide == nil {
		o.Decide = func(context.Context, ticket.Ticket) (ticket.Decision, error) {
			return ticket.Decision{State: ticket.Unrouted}, nil
		}
	}
	if o.Council == nil {
		o.Council = func(context.Context, string) (bool, error) { return false, nil }
	}
	return &Store{prefix: o.Prefix, approveLabel: o.ApproveLabel, secrets: o.Secrets, decide: o.Decide, council: o.Council}, nil
}

// createFile makes the file before SQLite does, which would make it 0666
// minus the umask.
func createFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// migrateRetry retries migrate while it is busy, for up to the busy timeout.
// Several processes opening a new file at once can find it locked while one
// of them switches it to WAL, and SQLite fails that without waiting.
func migrateRetry(db *sql.DB) error {
	deadline := time.Now().Add(busyTimeout)
	for {
		err := migrate(db)
		if !errors.Is(err, ErrBusy) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// migrate creates the schema in an empty file. A current file is left alone
// without taking the write lock.
func migrate(db *sql.DB) error {
	if v, err := version(db); err != nil || v == schemaVersion {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return dbError(err)
	}
	defer tx.Rollback()
	// Another process may have created it while this one waited for the lock.
	v, err := version(tx)
	if err != nil || v == schemaVersion {
		return err
	}
	// Version 0 with tables is some other database; IF NOT EXISTS would keep
	// its tables and the first write would fail.
	var tables int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&tables); err != nil {
		return err
	}
	if tables > 0 {
		return errors.New("tickets.db already has tables but no ticket schema version; it isn't a ticket store")
	}
	if _, err := tx.Exec(schema); err != nil {
		return fmt.Errorf("create ticket schema: %w", err)
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

func version(q interface{ QueryRow(string, ...any) *sql.Row }) (int, error) {
	var v int
	if err := q.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return 0, dbError(err)
	}
	if v > schemaVersion {
		return 0, fmt.Errorf("tickets.db has schema version %d but this Mola knows only %d; use a newer Mola", v, schemaVersion)
	}
	return v, nil
}

func (s *Store) Close() error { return s.db.Close() }

// dbError says what to do about the SQLite errors a caller can meet on its
// first use of the file or with the first change it writes.
func dbError(err error) error {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code() & 0xff {
	case sqlite3.SQLITE_BUSY:
		return ErrBusy
	case sqlite3.SQLITE_CANTOPEN, sqlite3.SQLITE_READONLY:
		// Reading needs it too, for the -wal and -shm files.
		return fmt.Errorf("can't use tickets.db: this process needs write access to the state directory, which an agent's sandbox may block: %w", err)
	}
	return err
}

// Times are stored in one fixed-width layout so they compare as text.
const layout = "2006-01-02T15:04:05Z"

func now() string { return time.Now().UTC().Format(layout) }

// querier is a *sql.DB or a *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// columns reads a ticket with its labels and links in one statement, so a
// read never sees half of a change.
const columns = `t.id, t.title, t.description, t.acceptance, t.type, t.priority, t.status,
	t.assignee, coalesce(t.defer_until, ''), t.revision, t.created_by, t.created_at, t.updated_at,
	coalesce(t.closed_at, ''),
	(SELECT json_group_array(label) FROM
		(SELECT label FROM ticket_labels WHERE ticket_id = t.id ORDER BY label)),
	(SELECT json_group_array(json_object('kind', kind, 'other', other_id)) FROM
		(SELECT kind, other_id FROM ticket_links WHERE ticket_id = t.id ORDER BY kind, other_id)),
	coalesce((SELECT json_extract(data, '$.approved_flow')` + lastApproval + `), ''),
	coalesce((SELECT actor` + lastApproval + `), '')`

const lastApproval = ` FROM ticket_events
		WHERE ticket_id = t.id AND json_type(data, '$.approved_flow') = 'text' ORDER BY revision DESC LIMIT 1`

// scanTicket reads the columns, then any extra ones the query added.
func scanTicket(row interface{ Scan(...any) error }, extra ...any) (Ticket, error) {
	var t Ticket
	var labels, links string
	err := row.Scan(append([]any{&t.ID, &t.Title, &t.Description, &t.Acceptance, &t.Type, &t.Priority, &t.Status,
		&t.Assignee, &t.DeferUntil, &t.Revision, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt,
		&labels, &links, &t.ApprovedFlow, &t.ApprovedBy}, extra...)...)
	if err != nil {
		return Ticket{}, err
	}
	if err := json.Unmarshal([]byte(labels), &t.Labels); err != nil {
		return Ticket{}, err
	}
	return t, json.Unmarshal([]byte(links), &t.Links)
}

func (s *Store) get(ctx context.Context, q querier, id string) (Ticket, error) {
	t, err := scanTicket(q.QueryRowContext(ctx, `SELECT `+columns+` FROM tickets t WHERE t.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Ticket{}, s.noTicket(id)
	}
	return t, err
}

func (s *Store) noTicket(id string) error { return fmt.Errorf("no ticket %s", s.shown(id)) }

var plain = regexp.MustCompile(`^[\pL\pN._:+-]{1,64}$`)

// shown is v for an error message, or a placeholder when v isn't a short
// plain word or holds a likely secret. Arguments reach errors before any
// scan, and errors reach logs and the dashboard unredacted.
func (s *Store) shown(v string) string {
	if !plain.MatchString(v) || s.secrets.First(v) != nil {
		return "(not shown)"
	}
	return v
}

func list(ctx context.Context, q querier, query string, args ...any) ([]Ticket, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Ticket
	for rows.Next() {
		t, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// placeholders returns "?, ?, ?" for n values.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}
