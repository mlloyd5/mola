package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/secret"
)

func TestStructuredCredentialPatch(t *testing.T) {
	ctx := t.Context()
	w, err := (&Batch{Backend: Git}).Create(ctx, repository(t), t.TempDir(), "run", "structured")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(w.Root, "config.json")
	path := filepath.Join(t.TempDir(), "candidate.patch")
	scan := secret.New([]string{`APP_CREDENTIALS={"b":"fictional-canary","a":1}`}, nil)
	for _, content := range []string{
		`{"a":1, "b":"fictional-canary"}`,
		"{\n  \"a\":1,\n  \"b\":\"fictional-canary\"\n}\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := command(ctx, w.Root, Git, "add", "config.json"); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Checkpoint(ctx, path, scan); err == nil || !strings.Contains(err.Error(), "env APP_CREDENTIALS in a/config.json") || strings.Contains(err.Error(), "fictional-canary") {
			t.Fatalf("expected structured rejection, got %v", err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("wrote credential patch")
		}
	}
}

func TestPatchHunkSides(t *testing.T) {
	scan := secret.New([]string{`APP_CREDENTIALS={"b":"fictional-canary","a":1}`}, nil)
	const header = "diff --git a/data b/data\n--- a/data\n+++ b/data\n@@ -1,4 +1,4 @@\n"
	for _, change := range []string{
		"- \"b\": \"fictional-canary\"\n+ \"b\": \"safe\"\n",
		"- \"b\": \"safe\"\n+ \"b\": \"fictional-canary\"\n",
	} {
		patch := header + " {\n  \"a\": 1,\n" + change + " }\n"
		if err := checkPatch(patch, scan); err == nil || !strings.Contains(err.Error(), "env APP_CREDENTIALS in a/data b/data") {
			t.Fatal("missed changed side", err)
		}
	}
	if err := checkPatch(header+"+{\"a\":1,\n@@ -20 +20 @@\n+\"b\":\"fictional-canary\"}\n", scan); err != nil {
		t.Fatal("combined unrelated hunks", err)
	}
}

func TestOversizedCheckpoint(t *testing.T) {
	repo := repository(t)
	w, err := (&Batch{Backend: Git}).Create(t.Context(), repo, t.TempDir(), "run", "large")
	if err != nil {
		t.Fatal(err)
	}
	// The tracked content alone fills the limit; the diff header takes it over.
	file := filepath.Join(w.Root, "sub", ".gitignore")
	if err := os.WriteFile(file, []byte(strings.Repeat("x", maxCheckpointBytes)), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "candidate.patch")
	if digest, err := w.Checkpoint(t.Context(), path, nil); !errors.Is(err, errCheckpointSize) || digest != "" {
		t.Fatalf("got digest %q, error %v", digest, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("wrote a partial patch")
	}
	if info, err := os.Stat(file); err != nil || info.Size() != maxCheckpointBytes {
		t.Fatal("lost worker changes")
	}
}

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
