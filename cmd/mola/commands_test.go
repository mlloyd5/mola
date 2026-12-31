package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// flowProject is a project with a flow that works and one that fails.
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

func missing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created %s: %v", path, err)
	}
}

// reading are commands that must work before the first run.
var reading = [][]string{{"runs"}, {"status"}, {"experiments"}, {"inbox"}, {"arms"}, {"flows"}, {"validate"}, {"agents"}, {"route"}, {"findings"}}

func TestMissingDirectory(t *testing.T) {
	ticketEnv(t)
	dir := filepath.Join(t.TempDir(), "typo")
	for _, args := range append([][]string{{"ui"}, {"serve"}, {"run", "f"}, {"poll", "f"}, {"scan"}, {"doctor"}, {"ticket", "list"}}, reading...) {
		if _, err := mola(t, "", append([]string{"-C", dir}, args...)...); err == nil || !strings.Contains(err.Error(), dir) {
			t.Errorf("%v: %v", args, err)
		}
		missing(t, dir)
	}
}

func TestReadingCreatesNoState(t *testing.T) {
	dir := flowProject(t)
	for _, args := range append([][]string{{"run", "-h"}, {"serve", "-h"}}, reading...) {
		if _, err := mola(t, "", append([]string{"-C", dir}, args...)...); err != nil && args[0] != "findings" {
			t.Errorf("%v: %v", args, err)
		}
		missing(t, filepath.Join(dir, ".mola"))
	}
	empty := t.TempDir()
	for _, args := range [][]string{{"runs"}, {"run", "f"}, {"serve"}} {
		mola(t, "", append([]string{"-C", empty}, args...)...)
		missing(t, filepath.Join(empty, ".mola"))
	}
	// Runs still get their database.
	if _, err := mola(t, "", "-C", dir, "run", "good"); err != nil {
		t.Fatal(err)
	}
	if out, err := mola(t, "", "-C", dir, "runs"); err != nil || !strings.Contains(out, "succeeded") {
		t.Fatal(out, err)
	}
}

func TestHelpSucceeds(t *testing.T) {
	dir := flowProject(t)
	broken := ticketProject(t, "agents: 1\n") // also of a project that doesn't load
	commands := strings.Fields("validate scan flows agents doctor route ticket plan advance projects run poll serve triage ui " +
		"status stop runs show experiments reconcile cleanup handoff calls memory findings finding purge inbox rollback promote arms version")
	for _, cmd := range commands {
		for _, h := range []string{"-h", "--help"} {
			for _, dir := range []string{dir, broken, t.TempDir()} {
				if _, err := mola(t, "", "-C", dir, cmd, h); err != nil {
					t.Errorf("mola %s %s: %v", cmd, h, err)
				}
				missing(t, filepath.Join(dir, ".mola"))
			}
		}
	}
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"-C", dir, "finding", "reproduce", "-h"}, {"-C", dir, "ticket", "new", "-h"}, {"projects", "remove", "-h"}} {
		if _, err := mola(t, "", args...); err != nil {
			t.Errorf("mola %v: %v", args, err)
		}
	}
}

func TestUnexpectedArguments(t *testing.T) {
	dir := flowProject(t)
	for _, cmd := range []string{"validate", "scan", "flows", "runs", "run good", "poll good", "serve", "ui", "status", "show x", "stop x",
		"calls x", "handoff x", "reconcile x", "cleanup x", "inbox ack 1", "rollback a seed", "promote x 1", "arms a", "route t", "triage t",
		"experiments x", "purge -prompts", "version"} {
		args := append([]string{"-C", dir}, strings.Fields(cmd)...)
		if _, err := mola(t, "", append(args, "stray")...); err == nil || !strings.Contains(err.Error(), `"stray"`) {
			t.Errorf("mola %s stray: %v", cmd, err)
		}
	}
	if _, err := mola(t, "", "-C", dir, "flows", "-C", "/other"); err == nil || !strings.Contains(err.Error(), "-C") {
		t.Error(err)
	}
}

func TestVersion(t *testing.T) {
	ticketEnv(t)
	t.Chdir(t.TempDir())
	for _, arg := range []string{"version", "--version"} {
		if out, err := mola(t, "", arg); err != nil || !strings.HasPrefix(out, "mola") {
			t.Errorf("%s: %q %v", arg, out, err)
		}
	}
	if _, err := mola(t, "", "--version", "stray"); err == nil {
		t.Error("ignored an argument")
	}
	info := &debug.BuildInfo{Main: debug.Module{Version: "v1.2.3"}}
	if got := versionText(info, true); got != "mola v1.2.3" {
		t.Error(got)
	}
	info = &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "true"}}}
	if got := versionText(info, true); got != "mola commit abc123, modified" {
		t.Error(got)
	}
}

// An agent must not accept its own work, or clear away what it did.
func TestOperatorCommandsRefuseARun(t *testing.T) {
	dir := flowProject(t)
	t.Setenv("MOLA_RUN_ID", "r1")
	for _, cmd := range []string{"promote x 1", "rollback a seed", "cleanup x --apply", "reconcile x", "inbox ack 1", "inbox retry 1", "stop x"} {
		if _, err := mola(t, "", append([]string{"-C", dir}, strings.Fields(cmd)...)...); err == nil || !strings.Contains(err.Error(), "is for the operator") {
			t.Errorf("mola %s: %v", cmd, err)
		}
	}
	for _, args := range [][]string{{"inbox"}, {"run", "good"}} {
		if _, err := mola(t, "", append([]string{"-C", dir}, args...)...); err != nil {
			t.Errorf("mola %v: %v", args, err)
		}
	}
	if _, err := mola(t, "", "-C", dir, "cleanup", "x"); err == nil || strings.Contains(err.Error(), "operator") {
		t.Error("preview:", err)
	}
}

func TestStop(t *testing.T) {
	dir := flowProject(t)
	st, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	start := func(id string, at time.Time, step bool) {
		t.Helper()
		if err := st.CreateRun(ctx, &store.Run{ID: id, Flow: "good", EventID: id, Event: "{}", Status: store.StatusRunning, StartedAt: at}); err != nil {
			t.Fatal(err)
		}
		if step {
			if err := st.StartStep(ctx, id, 1, "s", config.KindShell, 1, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	start("working-1", time.Now(), true)
	start("new-1", time.Now(), false)
	start("lost-1", time.Now().Add(-time.Hour), true)
	start("ended-1", time.Now(), true)
	done := time.Now()
	if err := st.FinishRun(ctx, &store.Run{ID: "ended-1", Status: store.StatusSucceeded, FinishedAt: &done}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"new": "first step", "lost": "mola reconcile lost-1", "ended": "isn't running", "none": "not found", "": "is empty"} {
		if _, err := mola(t, "", "-C", dir, "stop", id); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", id, err)
		}
	}
	for _, want := range []string{"asked run working-1 to stop", "already"} {
		if out, err := mola(t, "", "-C", dir, "stop", "work"); err != nil || !strings.Contains(out, want) {
			t.Errorf("%q: %q %v", want, out, err)
		}
	}
	if stop, err := st.Heartbeat(ctx, "working-1"); err != nil || !stop {
		t.Errorf("its worker doesn't hear of it: %v", err)
	}
	if stop, err := st.Heartbeat(ctx, "lost-1"); err != nil || stop {
		t.Errorf("asked a silent worker: %v", err)
	}
}

func TestFlagsOnEitherSide(t *testing.T) {
	dir := flowProject(t)
	out, err := mola(t, "", "-C", dir, "run", "-set", "a=b", "good", "-id", "x")
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Fields(out)[0]
	for _, args := range [][]string{{id, "--apply"}, {"--apply", id}, {"-apply", id}, {id}} {
		if out, err := mola(t, "", append([]string{"-C", dir, "cleanup"}, args...)...); err != nil || strings.TrimSpace(out) != "[]" {
			t.Errorf("cleanup %v: %q %v", args, out, err)
		}
	}
	for _, args := range [][]string{{"-name=x"}, {"--name", "x"}, {"-name", "x"}} {
		if _, err := mola(t, "", append([]string{"-C", dir, "experiments"}, args...)...); err == nil || strings.Contains(err.Error(), "usage") {
			t.Errorf("experiments %v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"-name=x", "-history=x"}, {id, "-name=x"}} {
		if _, err := mola(t, "", append([]string{"-C", dir, "experiments"}, args...)...); err == nil || !strings.Contains(err.Error(), "-history NAME") {
			t.Errorf("experiments %v: %v", args, err)
		}
	}
}

// A step with an error ends the run, also if it has an edge.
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
	if err := printActivity(&b, make([]store.Activity, 1), nil, time.Now()); err != nil || !strings.Contains(b.String(), "1 unfinished run\n") {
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

func TestRemoveProjectWithADash(t *testing.T) {
	ticketEnv(t)
	t.Setenv("MOLA_PROJECTS", filepath.Join(t.TempDir(), "projects.yaml"))
	dir := ticketProject(t, "{}\n")
	for _, remove := range [][]string{{"-weird"}, {"--", "-weird"}} {
		if _, err := mola(t, "", "projects", "add", "-name", "-weird", dir); err != nil {
			t.Fatal(err)
		}
		if _, err := mola(t, "", append([]string{"projects", "remove"}, remove...)...); err != nil {
			t.Error(remove, err)
		}
		if out, err := mola(t, "", "projects"); err != nil || strings.Contains(out, "weird") {
			t.Error(remove, out, err)
		}
	}
}

// status starts without a database, and has to notice the first run.
func TestStatusWatchSeesTheFirstRun(t *testing.T) {
	dir := flowProject(t)
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, temp, err := openState(p, true)
	if err != nil || !temp {
		t.Fatal(temp, err)
	}
	defer st.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stdout
	os.Stdout = w
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := cmdStatus(ctx, p, st, temp, []string{"-watch", "-json"})
		w.Close()
		done <- err
	}()
	lines := bufio.NewScanner(r)
	first := lines.Scan() && !strings.Contains(lines.Text(), "r1")
	db, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err == nil {
		defer db.Close()
		err = db.CreateRun(ctx, &store.Run{ID: "r1", Flow: "good", EventID: "e", Event: "{}", Status: store.StatusRunning, StartedAt: time.Now()})
	}
	seen := false
	for err == nil && !seen && lines.Scan() {
		seen = strings.Contains(lines.Text(), "r1")
	}
	cancel()
	for lines.Scan() { // so that it can end
	}
	ended := <-done
	os.Stdout = old
	if !first || !seen || err != nil || ended != nil {
		t.Error(first, seen, err, ended)
	}
}
