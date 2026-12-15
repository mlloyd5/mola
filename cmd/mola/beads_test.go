package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise real embedded Beads only in a disposable Git repo. Two workers
// share one ready snapshot; only the guarded update may start work.
func TestBeadsClaim(t *testing.T) {
	if os.Getenv("MOLA_TEST_BEADS") != "1" {
		t.Skip("set MOLA_TEST_BEADS=1 for installed bd integration")
	}
	dir := t.TempDir()
	script, err := filepath.Abs("../../examples/beads/scripts/beads.sh")
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "work")
	if err = os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	command := func(name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "XDG_CACHE_HOME=" + dir, "BD_DISABLE_METRICS=1", "BD_OTEL_ENABLED=false", "DOLT_DISABLE_EVENT_FLUSH=1", "OTEL_SDK_DISABLED=true", "MOLA_EVENT_FILE=" + filepath.Join(dir, "event.json")}
		return cmd
	}
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := command(name, args...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s %v: %v %s", name, args, err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}
	run("git", "init", "-q")
	run("git", "config", "user.name", "test")
	run("git", "config", "user.email", "test@example.invalid")
	run("bd", "init", "-q", "--skip-hooks", "--stealth", "-p", "demo")
	id := run("bd", "create", "check", "--silent")
	other := run("bd", "create", "dependent", "--silent")
	run("bd", "dep", "add", other, id)
	save := func(v string) {
		if err := os.WriteFile(filepath.Join(dir, "event.json"), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ready := run("sh", script, "ready")
	if !strings.Contains(ready, id) {
		t.Fatalf("ready: %s", ready)
	}
	save(ready)
	results := make(chan string, 2)
	for _, owner := range []string{"a", "b"} {
		go func() {
			cmd := command("sh", script, "claim")
			cmd.Env = append(cmd.Env, "MOLA_RUN_ID="+owner)
			if err := cmd.Run(); err != nil {
				results <- ""
			} else {
				results <- owner
			}
		}()
	}
	owner := <-results + <-results
	if len(owner) != 1 {
		t.Fatal("expected exactly one owner, got", owner)
	}
	if out := run("sh", script, "ready"); out != "" {
		t.Fatal("blocked task offered", out)
	}
	resolve := func(who, action string) *exec.Cmd {
		packet, _ := json.Marshal(map[string]string{"issue": id, "run": who, "action": action})
		save(string(packet))
		cmd := command("sh", script, "resolve")
		cmd.Env = append(cmd.Env, "MOLA_RUN_ID=operator")
		return cmd
	}
	if resolve("wrong", "release").Run() == nil {
		t.Fatal("released another worker's claim")
	}
	if out, err := resolve(owner, "release").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	save(run("sh", script, "ready"))
	cmd := command("sh", script, "claim")
	cmd.Env = append(cmd.Env, "MOLA_RUN_ID=c")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if out, err := resolve("c", "complete").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if out := run("sh", script, "ready"); !strings.Contains(out, other) {
		t.Fatal("dependent not released", out)
	}
}
