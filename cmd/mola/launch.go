package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
)

// launch starts mola in its own session so the work outlives the dashboard,
// and returns the log it writes to. Tests replace it.
var launch = startDetached

func startDetached(p *config.Project, args ...string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	logs := filepath.Join(p.Settings.StateDir, "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		return "", err
	}
	name := unsafeName.ReplaceAllString(strings.Join(args[:min(2, len(args))], "-"), "_")
	path := filepath.Join(logs, time.Now().Format("20060102-150405.000")+"-"+name+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	cmd := exec.Command(exe, append([]string{"-C", p.Dir}, args...)...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go cmd.Wait() // reap it if it ends while the dashboard is open
	return path, nil
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// started reports a launch, naming the log relative to the project.
func started(p *config.Project, what, log string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(p.Dir, log); err == nil {
		log = rel
	}
	return "Started " + what + " · log " + log, nil
}

// pollNow runs a triggered flow once in the background, like mola poll.
func pollNow(e *engine.Engine, project, flow string) action {
	p := e.Project
	return action{key: "n", verb: "run now", worker: p.Dir + "\x00" + flow,
		ask:  fmt.Sprintf("Start a worker for %s in %s now? It polls once, runs everything ready for that flow, and keeps going if you quit.", flow, project),
		does: "poll " + flow + " in " + project, to: "poll " + flow + " in " + project,
		run: func(ctx context.Context) (string, error) {
			log, err := launch(p, "poll", flow)
			return started(p, "poll "+flow, log, err)
		}}
}

// runNow asks for a manual flow's inputs, then runs it in the background.
func runNow(e *engine.Engine, flow string) action {
	p := e.Project
	return action{key: "n", verb: "run", worker: p.Dir + "\x00" + flow,
		ask:   "Run " + flow + " now in the background? It keeps going if you quit.",
		does:  "run " + flow,
		input: "inputs as key=value, or blank",
		respond: func(ctx context.Context, text string) (string, error) {
			if f := p.Secrets().First(text); f != nil {
				return "", fmt.Errorf("the inputs look like they contain a secret (%s); nothing was started. Export it before starting mola instead", f.Kind)
			}
			sets, err := parseSets(text)
			if err != nil {
				return "", err
			}
			args := []string{"run", flow}
			for _, s := range sets {
				args = append(args, "-set", s)
			}
			log, err := launch(p, args...)
			return started(p, "run "+flow, log, err)
		}}
}

var setKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*=`)

// parseSets splits "a=1 question=why is it slow" into a=1 and
// "question=why is it slow": words without a key continue the last value.
func parseSets(text string) ([]string, error) {
	var out []string
	for _, word := range strings.Fields(text) {
		switch {
		case setKey.MatchString(word):
			out = append(out, word)
		case len(out) == 0:
			return nil, fmt.Errorf("inputs must start with key=value, not %q", word)
		default:
			out[len(out)-1] += " " + word
		}
	}
	return out, nil
}

// flowAction is what n does on a flow's row: poll it, or run it by hand.
func flowAction(e *engine.Engine, project, name string) []action {
	fl := e.Project.Flows[name]
	if fl.Trigger.Type == "manual" {
		return []action{runNow(e, name)}
	}
	return []action{pollNow(e, project, name)}
}
