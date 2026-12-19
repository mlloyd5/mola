//go:build unix

package main

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A new export file is 0666 less the umask, like any other new file.
func TestWriteFileAtomicUmask(t *testing.T) {
	for _, c := range []struct{ umask, want os.FileMode }{{0o077, 0o600}, {0o022, 0o644}} {
		old := syscall.Umask(int(c.umask))
		path := filepath.Join(t.TempDir(), "tickets.jsonl")
		_, err := writeFileAtomic(path, func(w io.Writer) (int, error) { return 0, nil })
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != c.want {
			t.Errorf("umask %o: %v %v", c.umask, fi.Mode(), err)
		}
	}
}
