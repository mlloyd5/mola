package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenPathCharacters opens databases in directories whose names SQLite
// would otherwise read as URI syntax, and checks the data lands in the file
// asked for.
func TestOpenPathCharacters(t *testing.T) {
	for _, name := range []string{"proj #2", "what?", "100%41", "a%3fb"} {
		dir := filepath.Join(t.TempDir(), name)
		path := filepath.Join(dir, "mola.db")
		db, err := Open(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := db.SetCursor(t.Context(), "f", "c"); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 {
			t.Errorf("%s: stray files beside the project: %v", name, entries)
		}
		if fi, err := os.Stat(path); err != nil || fi.Size() == 0 || fi.Mode() != 0o600 {
			t.Errorf("%s: %v %v", name, fi, err)
		}
	}
}

// Several workers can start at once in a project that has never run. SQLite
// fails the switch to WAL while another process makes it, without waiting.
func TestOpenNewDatabaseConcurrently(t *testing.T) {
	for range 20 {
		path := filepath.Join(t.TempDir(), "mola.db")
		start := make(chan struct{})
		errs := make(chan error)
		const workers = 4
		for range workers {
			go func() {
				<-start
				s, err := Open(path)
				if err == nil {
					// The council's table is the last one created.
					_, _, err = s.Council(context.Background(), "t-1@x")
					err = errors.Join(err, s.Close())
				}
				errs <- err
			}()
		}
		close(start)
		for range workers {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
	}
}
