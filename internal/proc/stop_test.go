package proc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func shortGrace(t *testing.T, d time.Duration) {
	old := stopGrace
	stopGrace = d
	t.Cleanup(func() { stopGrace = old })
}

// waitFor polls because a signal is delivered some time after it is sent.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("gave up waiting: " + what)
		}
	}
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	var pid int
	waitFor(t, path, func() bool {
		b, _ := os.ReadFile(path)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid != 0
	})
	return pid
}

func gone(pid int) bool { return syscall.Kill(pid, 0) != nil }

func TestTimeoutLetsTheCommandCleanUp(t *testing.T) {
	// The trap exits 0: only Mola knows why the command ended.
	r, err := Run(t.Context(), Cmd{Name: "sh", Timeout: time.Second,
		Args: []string{"-c", `trap 'echo cleaned; exit 0' TERM; echo started; while :; do sleep .05; done`}})
	if !errors.Is(err, ErrTimeout) || r.Stdout != "started\ncleaned\n" {
		t.Fatalf("%q %v", r.Stdout, err)
	}
}

func TestStopKillsWhatIgnoresTERM(t *testing.T) {
	shortGrace(t, 300*time.Millisecond)
	dir := t.TempDir()
	for name, script := range map[string]string{
		"leader": `trap '' TERM; echo $$ > "$0"; while :; do sleep .05; done`,
		// The leader exits at once, but a child it left behind doesn't, and it
		// holds none of the pipes that would keep Run waiting.
		"child": `(trap '' TERM; while :; do sleep .05; done) >/dev/null 2>&1 & echo $! > "$0"; wait`,
	} {
		pidFile := filepath.Join(dir, name)
		start := time.Now()
		_, err := Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", script, pidFile}, Timeout: time.Second})
		if !errors.Is(err, ErrTimeout) {
			t.Errorf("%s: %v", name, err)
		}
		if d := time.Since(start); d > 4*time.Second {
			t.Errorf("%s: took %s", name, d)
		}
		pid := readPID(t, pidFile)
		waitFor(t, name+" to die", func() bool { return gone(pid) })
	}
}

func TestCallersReasonIsReported(t *testing.T) {
	reason := errors.New("stopped by operator")
	ctx, cancel := context.WithCancelCause(t.Context())
	time.AfterFunc(200*time.Millisecond, func() { cancel(reason) })
	if _, err := Run(ctx, Cmd{Name: "sleep", Args: []string{"30"}, Timeout: time.Minute}); !errors.Is(err, reason) || errors.Is(err, ErrTimeout) {
		t.Fatal(err)
	}
	// It never started, so there is nothing else to report.
	if _, err := Run(ctx, Cmd{Name: "sleep", Args: []string{"30"}}); !errors.Is(err, reason) {
		t.Fatal(err)
	}
	// The caller's own deadline isn't this command's timeout.
	ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	if _, err := Run(ctx, Cmd{Name: "sleep", Args: []string{"30"}, Timeout: time.Minute}); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout) {
		t.Fatal(err)
	}
}

// A command can exit and leave something behind, which only goes with it if the
// caller says so.
func TestWholeEndsWhatACommandLeft(t *testing.T) {
	shortGrace(t, 300*time.Millisecond)
	dir := t.TempDir()
	for name, script := range map[string]string{
		"polite": `sleep 30 >/dev/null 2>&1 & echo $! > "$0"; echo done; exit 3`,
		"deaf":   `(trap '' TERM; echo ready > "$0.ready"; while :; do sleep .05; done) >/dev/null 2>&1 & echo $! > "$0"; until [ -e "$0.ready" ]; do sleep .05; done; echo done; exit 3`,
	} {
		for _, whole := range []bool{true, false} {
			pidFile := filepath.Join(dir, name+strconv.FormatBool(whole))
			r, err := Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", script, pidFile}, Whole: whole})
			if err != nil || r.ExitCode != 3 || r.Stdout != "done\n" {
				t.Errorf("%s: %+v %v", name, r, err)
			}
			pid := readPID(t, pidFile)
			if whole {
				waitFor(t, name+" to end", func() bool { return gone(pid) })
				continue
			}
			if gone(pid) {
				t.Errorf("%s: ended without being asked to", name)
			}
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}
