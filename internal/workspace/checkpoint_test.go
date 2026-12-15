package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoCredentialPatch(t *testing.T) {
	repo := repository(t)
	ctx := t.Context()
	batch := Batch{Backend: Git}
	w, err := batch.Create(ctx, repo, t.TempDir(), "run", "branch")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "candidate.patch")
	if err = os.WriteFile(filepath.Join(w.Root, "sub", ".env.production"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = command(ctx, w.Root, Git, "add", "-f", "sub/.env.production"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Checkpoint(ctx, path, nil); err == nil || !strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("wrote rejected patch")
	}
	for _, name := range []string{"id_rsa", "sub/a.KEY", ".ssh/config", "sub/.mola/data", "sub/.env"} {
		if !sensitive(name) {
			t.Errorf("accepted %s", name)
		}
	}
}
