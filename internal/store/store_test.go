package store

import (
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
