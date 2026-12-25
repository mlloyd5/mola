package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/store"
)

func TestSwapHarnesses(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(name, s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write("mola.yaml", `agents:
  p: {harness: pi, model: local/a, args: [--no-tools]}
  o: {harness: opencode, model: local/b, args: [--agent, plan]}
  assistant: {pool: [p, o], strategy: round_robin}
`)
	write("flows/ask.yaml", `steps:
  ask: {agent: assistant, prompt: "Hello {{ .Event.name }}", output: json, next: verify}
  verify:
    gate: test "{{ .Steps.ask.JSON.reply }}" = "{{ .Steps.ask.Agent }}"
    then: done
    else: fail
`)
	const check = `#!/bin/sh
set -eu
test "$(cat)" = "Hello Mola"
test -f flows/ask.yaml
echo "$MOLA_AGENT" >> visits
`
	write("pi", check+`test "$*" = "--mode json --no-session --model local/a --no-tools"
echo '{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"{\"reply\":\"p\"}"}],"usage":{"cost":{"total":0.25}}}}'
`)
	write("opencode", check+`test "$*" = "run --standalone --format json --model local/b --agent plan"
echo '{"type":"step_start"}'
echo '{"type":"text","part":{"text":"{\"reply\":\"o\"}"}}'
echo '{"type":"step_finish","part":{"reason":"stop","cost":0.5}}'
`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ask := func(args ...string) error {
		return run(append([]string{"-C", dir, "run", "ask", "-set", "name=Mola"}, args...))
	}
	for _, invalid := range []string{"assistant=missing", "p=o", "assistant"} {
		if err := ask("-pin", invalid); err == nil || !strings.Contains(err.Error(), "invalid -pin") {
			t.Fatalf("invalid pin %s: %v", invalid, err)
		}
	}
	for _, args := range [][]string{{"-pin", "assistant=o"}, nil, {"-pin", "assistant=p"}, nil} {
		if err := ask(args...); err != nil {
			t.Fatal(err)
		}
	}
	if visits, err := os.ReadFile(filepath.Join(dir, "visits")); err != nil || string(visits) != "o\np\np\no\n" {
		t.Fatalf("visits=%q err=%v", visits, err)
	}
	db, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stats, err := db.ArmStats(t.Context(), "assistant", []string{"p", "o"})
	if err != nil || stats[0].CostUSD != 0.5 || stats[1].CostUSD != 1 || stats[0].Pulls != 2 || stats[1].Pulls != 2 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
}

// Ctrl-C in an editor that shares the terminal with the dashboard is for the
// editor. Elsewhere it stops the command.
func TestCtrlCDoesNotStopTheDashboard(t *testing.T) {
	ours := make(chan os.Signal, 1) // so that it can't stop the tests either
	signal.Notify(ours, os.Interrupt)
	defer signal.Stop(ours)
	for cmd, stops := range map[string]bool{"ui": false, "serve": true} {
		ctx, stop := commandContext(cmd)
		if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		<-ours
		// Every handler gets the signal at once, but the context ends a moment
		// later.
		wait := 100 * time.Millisecond
		if stops {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		if (ctx.Err() != nil) != stops {
			t.Errorf("mola %s: %v", cmd, ctx.Err())
		}
		stop()
	}
}
