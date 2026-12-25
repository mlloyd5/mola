// Package memory lets agents and people read what Mola recorded with their
// own SQL and full-text searches. It keeps no summary of its own: the runs,
// steps, prompts and tickets are the memory.
//
// Nothing read through it can change a database, and a query reaches only the
// views in views.go and the two search indexes.
package memory

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Limits end a query, so that one mistake doesn't fill an agent's context.
type Limits struct {
	Rows  int
	Bytes int
	Time  time.Duration
}

// DefaultLimits are what mola memory query uses.
var DefaultLimits = Limits{Rows: 500, Bytes: 256 << 10, Time: 5 * time.Second}

// maxValue bounds one value SQLite builds, which Limits.Bytes sees too late.
const maxValue = 64 << 20

// Options say what to read. A path is empty when the file doesn't exist.
type Options struct {
	Runs, Tickets string // paths of mola.db and tickets.db
	InRun         bool   // leave holdout runs out
	Limits        Limits
}

// Memory is one read-only connection to both databases.
type Memory struct {
	db     *sql.DB
	conn   *sql.Conn
	guard  guard
	limits Limits
}

// Open attaches the databases read-only, creates the views and then locks the
// connection down. The caller has opened both files with their own packages,
// which upgrade them, and keeps them open: a read-only connection can't create
// the files a WAL database needs.
func Open(ctx context.Context, o Options) (*Memory, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	m := &Memory{db: db, conn: conn, limits: o.Limits}
	if err := m.setUp(ctx, o); err != nil {
		m.Close()
		return nil, fmt.Errorf("open memory: %w", err)
	}
	return m, nil
}

func (m *Memory) Close() error { return errors.Join(m.conn.Close(), m.db.Close()) }

func (m *Memory) setUp(ctx context.Context, o Options) error {
	secret := func() string { return "m" + strings.ToLower(rand.Text()) }
	m.guard = guard{prefix: secret(), runs: secret(), tickets: secret(), tables: map[string]bool{}}
	// Set before attaching. Sorting in memory keeps text out of temporary files.
	if err := m.exec(ctx, "PRAGMA busy_timeout=5000; PRAGMA temp_store=MEMORY"); err != nil {
		return err
	}
	for _, f := range []struct{ path, schema string }{{o.Runs, m.guard.runs}, {o.Tickets, m.guard.tickets}} {
		if f.path == "" {
			continue
		}
		if _, err := m.conn.ExecContext(ctx, "ATTACH ? AS "+f.schema, "file:"+(&url.URL{Path: f.path}).EscapedPath()+"?mode=ro"); err != nil {
			return err
		}
		if err := m.listTables(ctx, f.schema); err != nil {
			return err
		}
	}
	holdout := "1"
	if o.InRun {
		holdout = "coalesce(p.holdout,0)=0"
	}
	names := strings.NewReplacer("{runs}", m.guard.runs, "{tickets}", m.guard.tickets, "{views}", m.guard.prefix, "{holdout}", holdout)
	for _, v := range views {
		if err := m.exec(ctx, v.create(m.guard.prefix, names, v.tickets && o.Tickets == "" || !v.tickets && o.Runs == "")); err != nil {
			return fmt.Errorf("view %s: %w", v.name, err)
		}
	}
	for i, missing := range []bool{o.Runs == "", o.Tickets == ""} {
		if missing {
			if err := m.exec(ctx, indexes[i].empty); err != nil {
				return err
			}
		}
	}
	if err := m.exec(ctx, "PRAGMA query_only=ON"); err != nil {
		return err
	}
	if _, err := sqlite.Limit(m.conn, sqlite3.SQLITE_LIMIT_LENGTH, maxValue); err != nil {
		return err
	}
	return m.conn.Raw(func(c any) error {
		r, ok := c.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("the SQLite driver has no authorizer")
		}
		return r.RegisterAuthorizer(m.guard.check)
	})
}

func (m *Memory) exec(ctx context.Context, sql string) error {
	_, err := m.conn.ExecContext(ctx, sql)
	return err
}

func (m *Memory) listTables(ctx context.Context, schema string) error {
	rows, err := m.conn.QueryContext(ctx, "SELECT lower(name) FROM "+schema+".sqlite_schema WHERE type IN ('table','view')")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		m.guard.tables[name] = true
	}
	return rows.Err()
}

// guard is the connection's authorizer: SQLite asks it about everything a
// statement would do.
//
// A read of a stored table carries the name of the view it goes through, but
// SQLite gives the name of a WITH clause in the same place. A query could
// call one "runs" and read any table through it. So the views that read the
// stored tables have a random name, and so do the attached databases.
type guard struct {
	prefix, runs, tickets string
	tables                map[string]bool // stored, by lower-case name
	refused               string          // what the last refusal was about
}

func (g *guard) check(action sqlite.AuthorizerActionCode, arg1, arg2, db, through string) sqlite.AuthorizerReturnCode {
	ok := false
	switch action {
	case sqlite.AuthSelect, sqlite.AuthRecursive:
		ok = true
	case sqlite.AuthFunction:
		ok = !strings.EqualFold(arg2, "load_extension")
		arg1 = arg2
	case sqlite.AuthPragma:
		ok = arg1 == "data_version" // FTS5 asks this about its own tables
	case sqlite.AuthRead:
		ok = g.mayRead(strings.ToLower(arg1), arg2, db, through)
	}
	if ok {
		return sqlite.AuthorizerOK
	}
	g.refused = arg1
	return sqlite.AuthorizerDeny
}

func (g *guard) mayRead(table, column, db, through string) bool {
	name, hidden := strings.CutPrefix(through, g.prefix)
	switch {
	case hidden && isView(name):
		return true
	case strings.HasPrefix(table, "sqlite_") || strings.HasPrefix(table, "pragma_"):
		return false
	case table == "json_each" || table == "json_tree":
		return true
	case isIndex(table):
		return true
	case db == "temp":
		return isView(strings.TrimPrefix(table, g.prefix))
	case column == "":
		// The table is used but none of its columns are, as in count(*). It
		// comes from a view if its database is named, since a query can't.
		// With none it is as the query wrote it: a view, a WITH, or a table.
		return db == g.runs || db == g.tickets || db == "" && (isView(table) || !g.tables[table])
	}
	return false
}

func isView(name string) bool {
	return slices.ContainsFunc(views, func(v view) bool { return v.name == name })
}

// isIndex reports a search index or one of its tables, which FTS5 reads with
// statements of its own.
func isIndex(table string) bool {
	for _, x := range indexes {
		if table == x.name || strings.HasPrefix(table, x.name+"_") {
			return true
		}
	}
	return false
}

// Result is what a query found.
type Result struct {
	Columns []string
	Rows    [][]any
	Stopped string // the limit that ended it early, if one did
}

// ErrTime reports a query that ran out of time. Its Result has the rows found
// until then.
var ErrTime = errors.New("the query ran out of time")

// Query runs one SELECT.
func (m *Memory) Query(ctx context.Context, query string) (Result, error) {
	query, err := single(query)
	if err != nil {
		return Result{}, err
	}
	timed, cancel := context.WithTimeout(ctx, m.limits.Time)
	defer cancel()
	res, err := m.read(timed, query)
	if err != nil && ctx.Err() == nil && timed.Err() != nil {
		res.Stopped = fmt.Sprintf("stopped after %s: the rows are incomplete. Filter on run_id, flow or a time, or search first", m.limits.Time)
		return res, ErrTime
	}
	return res, err
}

// single refuses anything but one SELECT. The driver would run several
// statements and show the last. The authorizer is what stops a write.
func single(query string) (string, error) {
	query = strings.TrimSpace(query)
	query = strings.TrimSpace(strings.TrimSuffix(query, ";"))
	if strings.Contains(query, ";") {
		return "", errors.New("one statement at a time: a ; may only end the query (in a string, write char(59))")
	}
	word := strings.ToLower(query)
	if i := strings.IndexFunc(word, func(r rune) bool { return r < 'a' || r > 'z' }); i >= 0 {
		word = word[:i]
	}
	if word != "select" && word != "with" {
		return "", errors.New("a query must start with SELECT or WITH")
	}
	return query, nil
}

func (m *Memory) read(ctx context.Context, query string) (res Result, err error) {
	rows, err := m.conn.QueryContext(ctx, query)
	if err != nil {
		return res, m.explain(err)
	}
	defer rows.Close()
	if res.Columns, err = rows.Columns(); err != nil {
		return res, err
	}
	size := 0
	for rows.Next() {
		if len(res.Rows) == m.limits.Rows {
			res.Stopped = fmt.Sprintf("stopped at %d rows; there are more. Narrow the WHERE, or add ORDER BY and LIMIT", m.limits.Rows)
			return res, nil
		}
		row := make([]any, len(res.Columns))
		to := make([]any, len(row))
		for i := range row {
			to[i] = &row[i]
		}
		if err := rows.Scan(to...); err != nil {
			return res, err
		}
		full := false
		for i := range row {
			row[i], full = cut(row[i], m.limits.Bytes-size)
			size += length(row[i])
			if full {
				clear(row[i+1:])
				break
			}
		}
		res.Rows = append(res.Rows, row)
		if full {
			res.Stopped = fmt.Sprintf("stopped at %d KB, inside the last row. Select fewer columns, or part of one: substr(output,1,4000)", m.limits.Bytes>>10)
			return res, nil
		}
	}
	return res, m.explain(rows.Err())
}

// cut shortens text to at most n bytes and reports whether it had to.
func cut(v any, n int) (any, bool) {
	switch v := v.(type) {
	case string:
		if len(v) > n {
			for n > 0 && !utf8.RuneStart(v[n]) {
				n--
			}
			return v[:n], true
		}
	case []byte:
		if len(v) > n {
			return v[:n], true
		}
	}
	return v, false
}

func length(v any) int {
	switch v := v.(type) {
	case string:
		return len(v)
	case []byte:
		return len(v)
	}
	return 8
}

// explain says what a refused or misspelled query can use instead.
func (m *Memory) explain(err error) error {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return err
	}
	msg := err.Error()
	// A refused function is an ordinary error with its own text.
	if e.Code()&0xff == sqlite3.SQLITE_AUTH || strings.Contains(msg, "not authorized") {
		return fmt.Errorf("query refused: %q can't be used here. A query can only read %s, %s and %s", m.guard.refused, viewNames(), indexes[0].name, indexes[1].name)
	}
	if strings.Contains(msg, "no such column") || strings.Contains(msg, "no such table") {
		return fmt.Errorf("%w; mola memory describe lists the tables and columns", err)
	}
	return err
}

func viewNames() string {
	var names []string
	for _, v := range views {
		names = append(names, v.name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}
