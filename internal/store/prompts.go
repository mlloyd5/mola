package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// callLogMigration records why a call ended and what it was asked. Prompt text
// is stored once per hash: loops and parallel branches often repeat it. The
// hash is of the original text, and the text is redacted.
const callLogMigration = `
ALTER TABLE invocations ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE invocations ADD COLUMN detail TEXT NOT NULL DEFAULT '';
ALTER TABLE invocations ADD COLUMN turns INTEGER NOT NULL DEFAULT 0;
ALTER TABLE invocations ADD COLUMN denials TEXT NOT NULL DEFAULT '';
ALTER TABLE invocations ADD COLUMN cache_read INTEGER NOT NULL DEFAULT 0;
ALTER TABLE invocations ADD COLUMN cost_estimated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run_activity ADD COLUMN stop_requested INTEGER NOT NULL DEFAULT 0;
CREATE TABLE prompts(hash TEXT PRIMARY KEY, text TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE INDEX invocation_prompt ON invocations(prompt_sha256);
`

// savePrompt adds a prompt, or hides in the saved copy any secret that wasn't
// known when it was saved. It never replaces that copy with this run's own
// version, which may show a secret that only an earlier run knew.
func (s *Store) savePrompt(ctx context.Context, tx *sql.Tx, hash, text string) error {
	var saved string
	err := tx.QueryRowContext(ctx, "SELECT text FROM prompts WHERE hash=?", hash).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, "INSERT INTO prompts(hash,text,created_at) VALUES(?,?,?)", hash, s.Secrets.RedactJSON(text), now())
		return err
	}
	if err != nil {
		return err
	}
	if clean := s.Secrets.RedactJSON(saved); clean != saved {
		if _, err = tx.ExecContext(ctx, "UPDATE prompts SET text=? WHERE hash=?", clean, hash); err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE run_search SET body=(SELECT "+indexBody+" FROM (SELECT text body FROM prompts WHERE hash=?1)) WHERE rowid=(SELECT search_id FROM prompts WHERE hash=?1)", hash)
		}
	}
	return err
}

// Prompts returns the saved prompts of a run's calls by hash. One is missing
// if saving was off or it was purged.
func (s *Store) Prompts(ctx context.Context, run string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT hash,text FROM prompts WHERE hash IN (SELECT prompt_sha256 FROM invocations WHERE run_id=?)", run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var hash, text string
		if err := rows.Scan(&hash, &text); err != nil {
			return nil, err
		}
		out[hash] = text
	}
	return out, rows.Err()
}

// purgeable selects prompts that no call used at or after a time, or all of
// them when the time is empty.
const purgeable = " FROM prompts WHERE ?='' OR NOT EXISTS(SELECT 1 FROM invocations WHERE prompt_sha256=hash AND started_at>=?)"

// purgeBound has no time zone suffix: saved times have fractions of a second
// or none, and as text both sort after it.
func purgeBound(before time.Time) string {
	if before.IsZero() {
		return ""
	}
	return before.UTC().Format("2006-01-02T15:04:05")
}

// CountPrompts returns how many prompts PurgePrompts would delete and the size
// of their text.
func (s *Store) CountPrompts(ctx context.Context, before time.Time) (n int, bytes int64, err error) {
	bound := purgeBound(before)
	err = s.db.QueryRowContext(ctx, "SELECT count(*),coalesce(sum(length(CAST(text AS BLOB))),0)"+purgeable, bound, bound).Scan(&n, &bytes)
	return n, bytes, err
}

func deletePrompts(ctx context.Context, conn *sql.Conn, bound string) (int64, error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "DELETE"+purgeable, bound, bound)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := purgeIndex(ctx, tx); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// PurgePrompts deletes the text of prompts last used before the given time, or
// of all prompts if it is zero, and takes them out of the search index. Calls
// keep their hashes. No copy of the text stays in the file, where SQLite
// otherwise only marks its space as free.
func (s *Store) PurgePrompts(ctx context.Context, before time.Time) (int64, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA secure_delete=ON"); err != nil {
		return 0, err
	}
	n, err := deletePrompts(ctx, conn, purgeBound(before))
	if err != nil {
		return 0, err
	}
	// secure_delete clears only the rows themselves. While prompts were being
	// saved, SQLite also left old copies in the unused parts of pages. VACUUM
	// writes the file again from its rows. It keeps their order, but SQLite
	// doesn't promise to keep the rowid of a table without an INTEGER PRIMARY
	// KEY, so nothing may store one.
	if _, err := conn.ExecContext(ctx, "VACUUM"); err != nil {
		return n, fmt.Errorf("deleted the text of %d prompts, but mola.db could not be rewritten and may still hold a copy; purge again: %w", n, err)
	}
	// The write-ahead log still holds the old pages until it is emptied.
	var busy, frames, moved int
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &moved); err != nil {
		return n, err
	}
	if busy != 0 {
		return n, fmt.Errorf("deleted the text of %d prompts, but another Mola process is using the database, so mola.db or mola.db-wal may still hold a copy; stop it and purge again", n)
	}
	return n, nil
}
