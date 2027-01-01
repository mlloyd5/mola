package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
)

// launch starts mola in its own session so the work outlives the dashboard or
// command that from names.
// Tests replace it.
var launch = startDetached

// launchWait is how long to wait for workers that stop at once, for example
// because mola.yaml no longer loads. They leave no run, so nothing else on
// the dashboard would show why.
var launchWait = time.Second

// worker is a mola process that the dashboard or a kickoff started.
type worker struct {
	project *config.Project
	pid     int
	log     string
	done    chan error // gets its exit once
}

// logHeader starts the first line of a worker's log, which goes on with where
// it was started from: the dashboard or the command line.
const logHeader = "Started from "

const onDashboard = "the dashboard"

func startDetached(p *config.Project, from string, args ...string) (*worker, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	logs := filepath.Join(p.Settings.StateDir, "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		return nil, err
	}
	what := strings.Join(args[:min(2, len(args))], " ")
	path := filepath.Join(logs, time.Now().Format("20060102-150405.000")+"-"+unsafeName.ReplaceAllString(what, "-")+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cmd := exec.Command(exe, append([]string{"-C", p.Dir}, args...)...)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	w := &worker{project: p, pid: cmd.Process.Pid, log: path, done: make(chan error, 1)}
	fmt.Fprintf(f, "%s%s: mola %s, pid %d\n", logHeader, from, what, w.pid)
	go func() { w.done <- cmd.Wait() }() // also reaps it
	return w, nil
}

// fresh refuses to start flows whose files changed since p was read, by the
// dashboard or the command that from names. A worker reads them again, so it
// would do something else than the operator was shown.
//
// It also refuses all work if settings.yaml has a mistake, before anything is
// approved.
func fresh(p *config.Project, from string, flows ...string) error {
	if err := p.CheckSettings(); err != nil {
		return err
	}
	for _, name := range flows {
		fl := p.Flows[name]
		if fl == nil {
			continue
		}
		if changed := p.Stale(fl); len(changed) > 0 {
			again := "run the command again"
			if from == onDashboard {
				again = "quit and start mola ui again"
			}
			return fmt.Errorf("%s changed since it was read here; %s to see what would run now", strings.Join(changed, ", "), again)
		}
	}
	return nil
}

// launchFlow is launch from the dashboard for one flow, if what the question
// said about it still holds.
func launchFlow(p *config.Project, flow string, args ...string) (*worker, error) {
	if err := fresh(p, onDashboard, flow); err != nil {
		return nil, err
	}
	return launch(p, onDashboard, args...)
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// shownLog names the log relative to the project, if it is inside it.
func (w *worker) shownLog() string {
	if rel, err := filepath.Rel(w.project.Dir, w.log); err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return w.log
}

// lastLine is the end of the log, where mola says how it went.
func (w *worker) lastLine() string {
	f, err := os.Open(w.log)
	if err != nil {
		return ""
	}
	defer f.Close()
	const most = 64 << 10
	if st, err := f.Stat(); err == nil && st.Size() > most {
		f.Seek(-most, io.SeekEnd)
	}
	data, _ := io.ReadAll(f)
	last := ""
	for _, line := range strings.Split(string(data), "\n") {
		// A quick worker can write before the header does.
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, logHeader) {
			last = line
		}
	}
	return w.project.Secrets().Redact(last)
}

// job is a worker started for one or more items.
type job struct {
	item
	*worker       // nil if it could not start
	stopped bool  // at once
	err     error // why it could not start, or how it stopped
}

// start launches each worker once, however many items share it, and reports
// how that went. Items whose worker failed keep their mark.
func (p prompt) start() decision {
	var jobs []*job
	byWorker := map[string]*job{}
	for _, it := range p.items {
		if byWorker[it.worker] == nil {
			w, err := it.start(p.text)
			byWorker[it.worker] = &job{item: it, worker: w, err: err}
			jobs = append(jobs, byWorker[it.worker])
		}
	}
	await(jobs)
	d := decision{message: startMessage(jobs), failed: map[string]mark{}}
	for _, it := range p.items {
		if byWorker[it.worker].err != nil && p.marks {
			d.failed[it.key] = it.mark
		}
	}
	return d
}

// await waits once for the jobs that stop at once, so that many take no
// longer than one.
func await(jobs []*job) {
	wait, cancel := context.WithTimeout(context.Background(), launchWait)
	defer cancel()
	for _, j := range jobs {
		if j.worker == nil {
			continue
		}
		select {
		case j.err = <-j.done:
			j.stopped = true
		case <-wait.Done():
			select { // it may have stopped while others were waited for
			case j.err = <-j.done:
				j.stopped = true
			default:
			}
		}
	}
}

// failure says why the worker failed: the end of its log, or how it exited.
func (j *job) failure() string {
	why := j.err.Error()
	if j.worker != nil {
		why = cmp.Or(j.lastLine(), why)
	}
	return j.to + " failed: " + why
}

// startMessage says how each job began.
func startMessage(jobs []*job) string {
	if len(jobs) > 1 {
		return startCounts(jobs)
	}
	j := jobs[0]
	var msg string
	switch {
	case j.err != nil:
		msg = capitalize(j.failure())
	case j.stopped:
		msg = capitalize(j.to) + " finished: " + cmp.Or(j.lastLine(), "it printed nothing")
	default:
		msg = fmt.Sprintf("Started %s · pid %d", j.to, j.pid)
	}
	if j.worker != nil {
		msg += " · log " + j.shownLog()
	}
	return msg
}

// startCounts puts failures first, since a long message can be cut off.
func startCounts(jobs []*job) string {
	var failed, bad, running, ended, logs []string
	projects := map[*config.Project]bool{}
	for _, j := range jobs {
		switch {
		case j.err != nil:
			failed = append(failed, j.failure())
		case j.stopped:
			what, line := j.to, j.lastLine()
			if line == noEvents || tallied.MatchString(line) {
				what += " (" + line + ")"
			}
			if badTally.MatchString(line) {
				bad = append(bad, what)
			} else {
				ended = append(ended, what)
			}
		default:
			running = append(running, fmt.Sprintf("%s · pid %d", j.to, j.pid))
		}
		if j.worker != nil {
			projects[j.project] = true
			if dir := filepath.Dir(j.shownLog()); !slices.Contains(logs, dir) {
				logs = append(logs, dir)
			}
		}
	}
	var parts []string
	if len(failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d failed. First: %s", len(failed), failed[0]))
	}
	if len(bad) > 0 {
		parts = append(parts, fmt.Sprintf("%d had failed runs: %s", len(bad), some(bad)))
	}
	if len(running) > 0 {
		parts = append(parts, fmt.Sprintf("Started %d: %s", len(running), some(running)))
	}
	if len(ended) > 0 {
		parts = append(parts, fmt.Sprintf("Finished %d: %s", len(ended), some(ended)))
	}
	if len(logs) > 0 {
		at := "logs in " + strings.Join(logs, ", ")
		if len(projects) > 1 {
			at += " of each project"
		}
		parts = append(parts, at)
	}
	return strings.Join(parts, " · ")
}

// tally sums up how runs ended. It is the last line mola poll prints, and all
// that the dashboard shows of a worker that stops at once: poll itself
// succeeds even when its runs fail.
func tally(runs []*store.Run) string {
	n := map[string]int{}
	for _, r := range runs {
		n[r.Status]++
	}
	var parts []string
	for _, s := range []struct{ status, said string }{
		{store.StatusSucceeded, "succeeded"}, {store.StatusPlateau, "reached a plateau"},
		{store.StatusLimit, "hit a limit"}, {store.StatusFailed, "failed"},
	} {
		if n[s.status] == len(runs) {
			return plural(len(runs), "run") + " " + s.said
		}
		if n[s.status] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[s.status], s.said))
		}
	}
	return plural(len(runs), "run") + ", " + strings.Join(parts, ", ")
}

var (
	// How mola poll and mola triage say how much they did.
	tallied = regexp.MustCompile(`^(\d+ runs?|judged \d+ tickets?)\b`)
	// Attention lists runs that hit a limit as failed too.
	badTally = regexp.MustCompile(`^\d+ runs?\b.*(failed|hit a limit)`)
)

// willRun is what a question about flow shows: what a run of it does, and the
// tickets that are ready for it. The worker runs all of those.
func willRun(p *config.Project, flow string, rows []routeRow) []string {
	const most = 10 // y waits for the last line
	out := preview(p, flow)
	if p.Flows[flow].Trigger.Type != config.TriggerTicket || rows == nil {
		return out
	}
	var ready []string
	for _, r := range rows {
		if st := r.state(); r.flow() == flow && (st == workRouted || st == workQueued) {
			ready = append(ready, "  "+r.Ticket+"  "+r.Title)
		}
	}
	if len(ready) == 0 {
		return append(out, "", "No approved ticket is ready for it.")
	}
	out = append(out, "", "Runs "+countTickets(len(ready))+":")
	out = append(out, ready[:min(most, len(ready))]...)
	if n := len(ready) - most; n > 0 {
		out = append(out, fmt.Sprintf("  and %d more", n))
	}
	return out
}

// pollNow runs a triggered flow once in the background, like mola poll.
func pollNow(e *engine.Engine, project, flow string, rows []routeRow) action {
	p, to := e.Project, "poll "+flow+" in "+project
	verb, runs := "poll now", "It polls once, runs whatever is new, and keeps going if you quit."
	does, also := to, ""
	switch p.Flows[flow].Trigger.Type {
	case config.TriggerTicket:
		verb, runs = "run now", "It polls once, runs everything ready for that flow, and keeps going if you quit."
		also = "A ticket flow's worker runs everything ready for it, not only what is marked."
	case "cron":
		const only = "only if a scheduled time has passed since the last poll; the first poll only starts counting"
		runs = "It runs " + only + ". It keeps going if you quit."
		does += ", which runs " + only
	}
	return action{key: "n", verb: verb, about: "start a worker for this flow", worker: p.Dir + "\x00" + flow, does: does, also: also, to: to, list: willRun(p, flow, rows),
		ask:   fmt.Sprintf("Start a worker for %s in %s now? %s", flow, project, runs),
		start: func(string) (*worker, error) { return launchFlow(p, flow, "poll", flow) }}
}

// runNow asks for a manual flow's inputs, then runs it in the background.
func runNow(e *engine.Engine, project, flow string) action {
	p, to := e.Project, "run "+flow+" in "+project
	return action{key: "n", verb: "run", about: "start it in the background", worker: p.Dir + "\x00" + flow, does: to, to: to, list: willRun(p, flow, nil),
		ask:   "Run " + flow + " now in the background? It keeps going if you quit.",
		input: "inputs as key=value, or blank",
		check: func(text string) (string, error) {
			if f := p.Secrets().First(text); f != nil {
				return "", fmt.Errorf("this looks like it contains a secret (%s); export it before starting mola instead", f.Kind)
			}
			sets, err := parseSets(text)
			var keys []string
			for _, s := range sets {
				key, _, _ := strings.Cut(s, "=")
				keys = append(keys, key)
			}
			return "fields: " + cmp.Or(strings.Join(keys, ", "), "none"), err
		},
		start: func(text string) (*worker, error) {
			sets, err := parseSets(text)
			if err != nil {
				return nil, err
			}
			args := []string{"run", flow}
			for _, s := range sets {
				args = append(args, "-set", s)
			}
			return launchFlow(p, flow, args...)
		}}
}

var (
	setKey   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*=`)
	setQuote = regexp.MustCompile(`^"((?:[^"\\]|\\.)*)"(?:\s+|$)`)
	setWord  = regexp.MustCompile(`^\S+\s*`)
	unquote  = strings.NewReplacer(`\"`, `"`, `\\`, `\`)
)

// parseSets splits "a=1 question=why is it slow" into a=1 and
// "question=why is it slow": words without a key continue the last value.
// A value in double quotes is kept as typed, so it can contain a word like
// b=2; in it, \" is a quote and \\ a backslash.
func parseSets(text string) ([]string, error) {
	var out []string
	quoted := false // the last value was
	for text = strings.TrimSpace(text); text != ""; {
		key := setKey.FindString(text)
		text = text[len(key):]
		if key != "" && strings.HasPrefix(text, `"`) {
			m := setQuote.FindStringSubmatch(text)
			if m == nil {
				return out, fmt.Errorf(`end %s with a quote and a space, and write \" for a quote inside it`, key)
			}
			out, quoted = append(out, key+unquote.Replace(m[1])), true
			text = text[len(m[0]):]
			continue
		}
		// After a key this may be empty or a space: "a= b=2".
		word := setWord.FindString(text)
		text = strings.TrimSpace(text[len(word):])
		word = strings.TrimSpace(word)
		switch {
		case key != "":
			out, quoted = append(out, key+word), false
		case len(out) == 0:
			return nil, fmt.Errorf("inputs start with key=value, not %q", word)
		case quoted:
			return out, fmt.Errorf("put %q inside the quotes, or give it a key", word)
		default:
			out[len(out)-1] += " " + word
		}
	}
	return out, nil
}

// triageNow runs the council in the background, like mola triage. Its flow has
// nothing to poll.
func triageNow(e *engine.Engine, project, flow string) action {
	p, to := e.Project, "triage in "+project
	return action{key: "n", verb: "triage now", about: "let the council judge the tickets that need it", worker: p.Dir + "\x00" + flow, to: to, list: willRun(p, flow, nil),
		does:  to + ", which judges every ticket waiting for the council",
		ask:   "Run the council in " + project + " now? It judges every ticket waiting for it, one at a time, also those Mola stopped trying, and keeps going if you quit.",
		start: func(string) (*worker, error) { return launchFlow(p, flow, "triage") }}
}

// flowAction is what n does on a flow's row: poll it, run it by hand, or
// have the council judge tickets. rows are the project's tickets, if they have
// been read.
func flowAction(e *engine.Engine, project, name string, rows []routeRow) []action {
	switch e.Project.Flows[name].Trigger.Type {
	case "manual":
		return []action{runNow(e, project, name)}
	case config.TriggerCouncil:
		return []action{triageNow(e, project, name)}
	}
	return []action{pollNow(e, project, name, rows)}
}
