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

// _txlock=immediate makes every transaction take the write lock up front, so
// concurrent writers wait for each other instead of failing on upgrade.
const pragmas = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate"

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
type Actor struct{ Run string }

// Operator is anyone not started by a run: a terminal, the dashboard, or an
// agent the operator started by hand.
var Operator = Actor{}

func (a Actor) String() string {
	if a.Run == "" {
		return "operator"
	}
	return ticket.ClaimPrefix + a.Run
}

// Options are the project settings a store needs.
type Options struct {
	Prefix       string          // for new IDs; default "t"
	ApproveLabel string          // a run may never set it; default "approved"
	Secrets      *secret.Scanner // nil: the process environment and common key formats
}

// Store is a tickets.db. It is safe for concurrent use.
type Store struct {
	db           *sql.DB
	prefix       string
	approveLabel string
	secrets      *secret.Scanner
}

// ErrBusy reports that another writer held the lock for the whole busy
// timeout. Nothing was written and the write is safe to retry as is.
var ErrBusy = errors.New("the ticket store is busy")

var validPrefix = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// Open opens the store at path, creating it if needed. Callers that only read
// check that the file exists first, so looking never creates anything.
func Open(path string, o Options) (*Store, error) {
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
	if err := create(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+pragmas)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, prefix: o.Prefix, approveLabel: o.ApproveLabel, secrets: o.Secrets}, nil
}

// create makes the file before SQLite does, which would make it 0666 minus
// the umask.
func create(path string) error {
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

// migrate creates the schema in an empty file. A current file is left alone
// without taking the write lock.
func migrate(db *sql.DB) error {
	if v, err := version(db); err != nil || v == schemaVersion {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return busy(err)
	}
	defer tx.Rollback()
	// Another process may have created it while this one waited for the lock.
	v, err := version(tx)
	if err != nil || v == schemaVersion {
		return err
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
		return 0, busy(err)
	}
	if v > schemaVersion {
		return 0, fmt.Errorf("tickets.db has schema version %d but this Mola knows only %d; use a newer Mola", v, schemaVersion)
	}
	return v, nil
}

func (s *Store) Close() error { return s.db.Close() }

func busy(err error) error {
	var e *sqlite.Error
	if errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_BUSY {
		return ErrBusy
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
		(SELECT kind, other_id FROM ticket_links WHERE ticket_id = t.id ORDER BY kind, other_id))`

func scanTicket(row interface{ Scan(...any) error }) (Ticket, error) {
	var t Ticket
	var labels, links string
	err := row.Scan(&t.ID, &t.Title, &t.Description, &t.Acceptance, &t.Type, &t.Priority, &t.Status,
		&t.Assignee, &t.DeferUntil, &t.Revision, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt,
		&labels, &links)
	if err != nil {
		return Ticket{}, err
	}
	if err := json.Unmarshal([]byte(labels), &t.Labels); err != nil {
		return Ticket{}, err
	}
	return t, json.Unmarshal([]byte(links), &t.Links)
}

func get(ctx context.Context, q querier, id string) (Ticket, error) {
	t, err := scanTicket(q.QueryRowContext(ctx, `SELECT `+columns+` FROM tickets t WHERE t.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Ticket{}, fmt.Errorf("no ticket %s", id)
	}
	return t, err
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
