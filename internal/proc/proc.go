// Package proc runs subprocesses in their own process group so a timeout or
// cancellation ends the whole tree (agents like to spawn children).
package proc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

type Cmd struct {
	Name    string
	Args    []string
	Dir     string
	Env     []string // overrides inherited environment before telemetry opt-outs
	Unset   []string // variables not to inherit; Env can still set them
	Stdin   io.Reader
	Timeout time.Duration
	Stdout  io.Writer // optional streaming destination instead of buffering Result.Stdout
	Stderr  io.Writer // optional tee for stderr (e.g. logs)
	Whole   bool      // once it exits, end what it left running in its process group
	Alone   bool      // without a terminal, so that nothing can wait for an answer there
}

type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// ErrTimeout is returned (wrapped) when the command exceeded its timeout.
var ErrTimeout = errors.New("timed out")

// stopGrace is how long a stopped command has to save its work and exit.
var stopGrace = 5 * time.Second

// Run executes c. A non-zero exit is reported via Result.ExitCode, not err;
// err is reserved for failures to start, timeouts and cancellation.
//
// A command that Mola stops gets SIGTERM, then SIGKILL after stopGrace. The
// error is Mola's own reason, ErrTimeout or the cause of ctx, whatever the
// command printed or exited with on its way out.
//
// What a command leaves running in the background goes on, unless c.Whole.
func Run(ctx context.Context, c Cmd) (Result, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, c.Timeout, ErrTimeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = childEnv(c.Env, c.Unset)
	cmd.Stdin = c.Stdin
	// The leader of a new session leads a new process group as well.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: !c.Alone, Setsid: c.Alone}
	var stopped time.Time
	var kill *time.Timer
	cmd.Cancel = func() error {
		group := -cmd.Process.Pid
		if syscall.Kill(group, syscall.SIGTERM) != nil {
			return os.ErrProcessDone // it beat the signal, so its result stands
		}
		stopped = time.Now()
		kill = time.AfterFunc(stopGrace, func() { syscall.Kill(group, syscall.SIGKILL) })
		return nil
	}
	// A backstop for a child that left the group but still holds a pipe. On
	// its own this would only kill the leader.
	cmd.WaitDelay = stopGrace + time.Second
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
	if !stopped.IsZero() {
		kill.Stop()
		endGroup(cmd.Process.Pid, stopped.Add(stopGrace))
		return res, context.Cause(ctx)
	}
	if c.Whole && cmd.Process != nil && syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) == nil {
		endGroup(cmd.Process.Pid, time.Now().Add(stopGrace))
	}
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return res, context.Cause(ctx) // cancelled before it started
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		return res, nil
	}
	if err != nil && cmd.Process == nil && c.Dir != "" {
		// The system's error would blame the program.
		if info, statErr := os.Stat(c.Dir); errors.Is(statErr, os.ErrNotExist) {
			return res, fmt.Errorf("the directory %s doesn't exist", c.Dir)
		} else if statErr == nil && !info.IsDir() {
			return res, fmt.Errorf("%s is not a directory", c.Dir)
		}
	}
	return res, err
}

// endGroup waits for what a leader that is gone left behind and kills it at the
// deadline. The leader's ID can't be reused while its group has members.
func endGroup(pid int, deadline time.Time) {
	for syscall.Kill(-pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(-pid, syscall.SIGKILL)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}
