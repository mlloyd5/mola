package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/ticketdb"
)

// bash are the command blocks of an example's README, up to real agents.
func bash(t *testing.T, example string) (blocks []string, text string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(examplesDir, example, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme, _, _ := strings.Cut(string(b), realAgents)
	for _, m := range codeBlock.FindAllStringSubmatch(readme, -1) {
		if m[1] == "bash" {
			blocks = append(blocks, m[2])
		} else {
			text += m[2]
		}
	}
	return blocks, text
}

// The commands of examples/hands-off, with a real mola serve. After it has
// started, the test only looks.
func TestHandsOff(t *testing.T) {
	ticketEnv(t)
	run := exampleShell(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	blocks, text := bash(t, "hands-off")
	if len(blocks) != 4 || blocks[2] != "mola serve\n" {
		t.Fatalf("the README changed, so change this test: %q", blocks)
	}
	const settings = `export MOLA_SETTINGS="$PWD/settings.yaml"` + "\n"
	printed := run(root, "set -e\n"+strings.ReplaceAll(blocks[0], "$(mktemp -d)", dir))
	if printed != "" {
		t.Fatal(printed)
	}
	// The reader waits for minutes, and nobody wants to wait for this test.
	flow := filepath.Join(dir, "flows", "ticket.yaml")
	b, err := os.ReadFile(flow)
	if err == nil {
		err = os.WriteFile(flow, bytes.Replace(b, []byte("every: 1m"), []byte("every: 200ms"), 1), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	run(dir, "git commit -qam Faster && git push -q origin main")
	printed = run(dir, blocks[1])
	ageTickets(t, dir)

	log, err := os.Create(filepath.Join(t.TempDir(), "serve.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	serve := exec.Command(os.Args[0], "-C", dir, "serve")
	serve.Env = append(os.Environ(), "MOLA_TEST_MAIN=1", "MOLA_SETTINGS="+filepath.Join(dir, "settings.yaml"),
		"MOLA_PROJECTS="+filepath.Join(t.TempDir(), "projects.yaml"), "GIT_CONFIG_GLOBAL="+os.DevNull)
	serve.Stdout, serve.Stderr = log, log
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	var exit error // once ended is closed
	go func() { exit = serve.Wait(); close(ended) }()
	stop := func() {
		serve.Process.Signal(syscall.SIGINT)
		<-ended
	}
	said := func() string {
		b, _ := os.ReadFile(log.Name())
		return string(b)
	}
	b2 := &bench{t: t, dir: dir}
	t.Setenv("MOLA_SETTINGS", filepath.Join(dir, "settings.yaml"))
	ids := b2.ids("finish-items")
	tasks := []string{ids["done"], ids["left"], ids["empty"]}
	open := func(id string) bool { return show(t, dir, id).Status != ticketdb.StatusClosed }
	for deadline := time.Now().Add(4 * time.Minute); slices.ContainsFunc(tasks, open); time.Sleep(200 * time.Millisecond) {
		select {
		case <-ended:
			t.Fatalf("serve ended: %v\n%s", exit, said())
		default:
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("still open:\n%s\n%s", b2.ok("plan", "status", "finish-items"), said())
		}
	}
	stop()

	printed += run(dir, settings+blocks[3])
	origin := gitIn(t, dir, "ls-remote", "origin")
	if head := gitIn(t, dir, "rev-parse", "HEAD"); origin != head+"\tHEAD\n"+head+"\trefs/heads/main" {
		t.Errorf("origin has\n%s\nand the checkout is at %s", origin, head)
	}
	// One after the other: each began with the merge of the one before.
	base := gitIn(t, dir, "rev-parse", "HEAD~3")
	var runs string
	for i, id := range tasks {
		tk := show(t, dir, id)
		run := strings.TrimPrefix(tk.Assignee, "mola:")
		out := b2.ok("show", run)
		if i == 0 {
			runs = out
		}
		want := 1
		if i == 0 { // the fix round
			want = 2
		}
		if n := strings.Count(out, ". review ("); n != want {
			t.Errorf("%d reviews of %s:\n%s", n, id, out)
		}
		merge := gitIn(t, dir, "rev-parse", "HEAD~"+string(rune('2'-i)))
		if first := gitIn(t, dir, "rev-parse", merge+"^1"); first != base || gitIn(t, dir, "merge-base", merge+"^2", base) != base {
			t.Errorf("%s was merged into %s, not %s", id, first, base)
		}
		contains(t, out, "delivery: merged into main on origin as "+merge[:12])
		if len(tk.Notes) != 1 || tk.Notes[0].Actor != "settings" {
			t.Errorf("%+v", tk)
		}
		base = merge
	}
	contains(t, b2.ok("findings"), "A number that is not on the list is ignored")
	printed = normal(printed + runs)
	for line := range strings.Lines(text) {
		if !strings.Contains(printed, normal(line)) {
			t.Errorf("it doesn't print %q in\n%s", line, printed)
		}
	}
	if t.Failed() {
		t.Log(said())
	}
}
