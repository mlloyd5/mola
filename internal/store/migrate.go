package store

import (
	"context"
	"database/sql"
	"fmt"
)

// migrations change a mola.db that already exists. The schema constants create
// tables in their first shape, and each step here runs once, in order, on new
// and old databases alike. PRAGMA user_version counts the steps applied.
//
// To change the schema, append a step. Never edit or reorder one that has
// shipped. An older Mola can still open the file afterwards, so a new column
// needs a DEFAULT and can't go in a table written without a column list:
// cursors, seen, run_profiles, judgments, dismissals, objective_runs,
// reward_ranges, measurements, baseline_history or attempt_generation.
var migrations = []string{
	callLogMigration,
	searchMigration,
	hookMigration,
	findingMigration,
	pollMigration,
	candidateFilterMigration,
	capMigration,
	acceptanceMigration,
	mergedMigration,
	boardMigration,
}

// migrate applies the steps db lacks, all or none. Another process may be
// opening the same file, so the version is read again under the write lock.
func migrate(db *sql.DB, steps []string) (err error) {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	version := func() (v int, err error) {
		err = conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v)
		return v, err
	}
	// Opening an up-to-date database must not wait for a writer.
	if v, err := version(); err != nil || v >= len(steps) {
		return err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("upgrade mola.db: %w", err)
	}
	defer func() {
		if err != nil {
			conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	v, err := version()
	if err != nil {
		return err
	}
	for ; v < len(steps); v++ {
		if _, err := conn.ExecContext(ctx, steps[v]); err != nil {
			return fmt.Errorf("upgrade mola.db to version %d: %w", v+1, err)
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", v+1)); err != nil {
			return err
		}
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}
