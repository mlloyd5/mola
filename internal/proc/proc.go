// Package proc runs subprocesses in their own process group so a timeout or
// cancellation kills the whole tree (agents like to spawn children).
package proc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"syscall"
	"time"
)

type Cmd struct {
	Name    string
	Args    []string
	Dir     string
	Env     []string // overrides inherited environment before telemetry opt-outs
	Stdin   io.Reader
	Timeout time.Duration
	Stdout  io.Writer // optional streaming destination instead of buffering Result.Stdout
	Stderr  io.Writer // optional tee for stderr (e.g. logs)
}

type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// ErrTimeout is returned (wrapped) when the command exceeded its timeout.
var ErrTimeout = errors.New("timed out")

// Run executes c. A non-zero exit is reported via Result.ExitCode, not err;
// err is reserved for failures to start, timeouts and cancellation.
func Run(ctx context.Context, c Cmd) (Result, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = childEnv(c.Env)
	cmd.Stdin = c.Stdin
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout = c.Stdout
	if cmd.Stdout == nil {
		cmd.Stdout = &out
	}
	if c.Stderr != nil {
		cmd.Stderr = io.MultiWriter(&errb, c.Stderr)
	} else {
		cmd.Stderr = &errb
	}
	err := cmd.Run()
	res := Result{Stdout: out.String(), Stderr: errb.String()}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return res, ErrTimeout
		}
		return res, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	return res, err
}
