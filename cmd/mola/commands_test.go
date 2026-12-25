package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/store"
)

func flowProject(t *testing.T) string {
	t.Helper()
	ticketEnv(t)
	dir := ticketProject(t, "agents: {a: {harness: echo}}\n")
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"good": "steps:\n  s: {shell: 'true'}\n",
		"bad":  "steps:\n  s: {shell: 'exit 3', next: t}\n  t: {shell: 'true'}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "flows", name+".yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestShowEndsAtTheError(t *testing.T) {
	dir := flowProject(t)
	out, err := mola(t, "", "-C", dir, "run", "bad")
	if err == nil {
		t.Fatal("succeeded")
	}
	out, err = mola(t, "", "-C", dir, "show", strings.Fields(out)[0])
	if err != nil || !strings.Contains(out, "s (shell) error  [") {
		t.Fatal(out, err)
	}
	var b strings.Builder
	showStep(&store.Store{}, store.StepRecord{Seq: 1, Step: "s", Kind: "parallel", Status: "ok", Judgment: "{\n  \"winner\": 1\n}\n"}, work{}, &b)
	if !strings.Contains(b.String(), "s (parallel) ok → done") || !strings.Contains(b.String(), "judge: { \"winner\": 1 }\n") {
		t.Fatal(b.String())
	}
}

func TestCountsInWords(t *testing.T) {
	var b strings.Builder
	if err := printActivity(&b, make([]store.Activity, 1), time.Now()); err != nil || !strings.Contains(b.String(), "1 unfinished run\n") {
		t.Fatal(b.String(), err)
	}
	dir := flowProject(t)
	if out, err := mola(t, "", "-C", dir, "validate"); err != nil || out != "ok: 1 agent, 2 flows\n" {
		t.Fatal(out, err)
	}
}

func TestReadOnlyStateDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := flowProject(t)
	if _, err := mola(t, "", "-C", dir, "run", "good"); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, ".mola")
	if err := os.Chmod(filepath.Join(state, "mola.db"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(state, 0o700)
	for _, cmd := range []string{"route", "runs"} {
		if _, err := mola(t, "", "-C", dir, cmd); err == nil || !strings.Contains(err.Error(), "needs write access to the state directory") {
			t.Errorf("%s: %v", cmd, err)
		}
	}
}
