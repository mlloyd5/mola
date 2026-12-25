package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// fakeLaunch replaces the real launcher. A worker with no done channel is
// one that keeps running.
func fakeLaunch(t *testing.T, start func(*config.Project, []string) *worker) {
	t.Helper()
	oldLaunch, oldWait := launch, launchWait
	t.Cleanup(func() { launch, launchWait = oldLaunch, oldWait })
	launchWait = 10 * time.Millisecond
	launch = func(p *config.Project, _ string, args ...string) (*worker, error) {
		w := start(p, args)
		if w == nil {
			return nil, errors.New("no room for a log")
		}
		w.project = p
		if w.log == "" {
			w.log = filepath.Join(p.Dir, ".mola/logs/x.log")
		}
		return w, nil
	}
}

// ended is a worker that stopped at once, leaving log behind, so fast that
// the header came last.
func ended(t *testing.T, log string, err error) *worker {
	t.Helper()
	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, []byte(log+logHeader+"the dashboard: mola x, pid 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &worker{log: path, done: make(chan error, 1)}
	w.done <- err
	return w
}

func TestRunNowStartsOneWorkerPerFlow(t *testing.T) {
	c := newConsole(t)
	var launched [][]string
	fakeLaunch(t, func(p *config.Project, args []string) *worker {
		launched = append(launched, append([]string{filepath.Base(p.Dir)}, args...))
		return &worker{pid: 7}
	})
	for _, title := range []string{"one", "two"} {
		c.create("web", ticketdb.New{Title: title, Type: "bug", Labels: []string{"approved"}})
	}
	c.m.tab = tabWork
	c.refresh()
	c.press("*")
	cmd := c.decideBatch("n")
	c.update(cmd())
	if len(launched) != 1 || strings.Join(launched[0], " ") != "web poll fix" || !strings.Contains(c.m.message, "Started poll fix") {
		t.Fatal(launched, c.m.message)
	}

	// A manual flow asks for its inputs.
	c.write("api/flows/ask.yaml", "steps:\n  s: {shell: 'true'}\n")
	c.m.sites[0].eng.Project, _ = config.Load(filepath.Join(c.root, "api"))
	c.m.tab = tabFlows
	c.m.marked = nil
	c.refresh()
	c.choose("ask   ·")
	c.press("n")
	c.typeText("q=why is it slow n=2")
	c.update(c.press("enter")())
	if got := strings.Join(launched[1], "|"); got != "api|run|ask|-set|q=why is it slow|-set|n=2" {
		t.Fatal(got, c.m.message)
	}
}

// A batch starts every worker, and the message says which failed and why,
// which are running, and where the logs are. Failed rows stay marked.
func TestStartingSeveralFlows(t *testing.T) {
	c := newConsole(t)
	flow := func(name, trigger string) {
		c.write("api/flows/"+name+".yaml", trigger+"steps:\n  s: {shell: 'true'}\n")
	}
	flow("a-cron", "trigger: {type: cron, schedule: '0 3 * * *'}\n")
	flow("b-script", "trigger: {type: script, command: 'false'}\n")
	flow("c-script", "trigger: {type: script, command: 'true'}\n")
	c.m.eng.Project, _ = config.Load(filepath.Join(c.root, "api"))
	c.m.tab = tabFlows
	token := "ghp_" + strings.Repeat("a", 36)
	quiet := true
	fakeLaunch(t, func(p *config.Project, args []string) *worker {
		switch args[1] {
		case "a-cron":
			return ended(t, "no new events\n", nil)
		case "c-script":
			if quiet {
				return ended(t, "", nil)
			}
		case "b-script":
			return ended(t, "one\nmola: trigger script exited 1: "+token+"\n", errors.New("exit status 1"))
		}
		return &worker{pid: 42}
	})
	c.refresh()
	c.choose("a-cron   ·")
	c.press("n")
	if got := c.m.confirm.ask; !strings.Contains(got, "only if a scheduled time has passed") {
		t.Fatal(got)
	}
	c.update(c.press("y")())
	if got := c.m.message; !strings.HasPrefix(got, "Poll a-cron in api finished: no new events · log ") {
		t.Fatal(got)
	}
	c.choose("b-script   ·")
	c.update(c.decideBatch("n")())
	if got := c.m.message; !strings.HasPrefix(got, "Poll b-script in api failed: mola: trigger script exited 1: [REDACTED") || strings.Contains(got, token) {
		t.Fatal(got)
	}

	c.choose("c-script   ·")
	c.update(c.decideBatch("n")())
	if got := c.m.message; !strings.HasPrefix(got, "Poll c-script in api finished: it printed nothing · log ") {
		t.Fatal(got)
	}
	quiet = false

	c.mark("a-cron   ·", "b-script   ·", "c-script   ·")
	c.press("n")
	if got := c.text(); !strings.Contains(got, "Poll now 3 marked, as listed above? Starts 3 workers, one per flow") || !strings.Contains(got, "b-script  poll b-script in api") ||
		!strings.Contains(got, "a-cron  poll a-cron in api, which runs only if a scheduled time has passed") {
		t.Fatal(got)
	}
	c.update(c.press("y")())
	got := c.m.message
	for _, want := range []string{"1 failed. First: poll b-script in api failed: ", "Started 1: poll c-script in api · pid 42", "Finished 1: poll a-cron in api (no new events)", " · logs in "} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
	if rows := c.m.markedRows(); len(rows) != 1 || rows[0].key != "b-script" {
		t.Error("marked", rows)
	}

	c.press("esc")
	fakeLaunch(t, func(*config.Project, []string) *worker { return nil })
	c.choose("a-cron   ·")
	c.update(c.decideBatch("n")())
	if got := c.m.message; got != "Poll a-cron in api failed: no room for a log" {
		t.Error(got)
	}
}

// Marking some of a flow's tickets doesn't hold back the others, so the
// question must name them. One mark is no different.
func TestRunNowNamesTheTicketsNotMarked(t *testing.T) {
	c := newConsole(t)
	var tk []ticketdb.Ticket
	for i := range 14 {
		tk = append(tk, c.create("web", ticketdb.New{Title: fmt.Sprintf("Ready %02d", i), Type: "bug", Labels: []string{"approved"}}))
	}
	c.create("web", ticketdb.New{Title: "Not approved", Type: "bug"})
	c.create("api", ticketdb.New{Title: "Elsewhere", Type: "bug", Labels: []string{"approved"}})
	c.m.tab, c.m.height = tabWork, 40
	c.refresh()
	c.choose("Ready 00")
	c.press("n")
	if got := c.m.confirm.ask; got != "Start a worker for fix in web now? It polls once, runs everything ready for that flow, and keeps going if you quit." {
		t.Fatal(got)
	}
	c.press("esc")
	for marked, want := range map[int]string{1: "It polls once, runs everything ready for that flow,",
		2: "Run now 2 marked, as listed above? Starts 1 worker, which keeps going if you quit. A ticket flow's worker runs everything ready for it, not only what is marked."} {
		for i := range marked {
			c.mark(tk[i].ID)
		}
		c.press("n")
		got := c.text()
		if !strings.Contains(strings.Join(strings.Fields(got), " "), want) || !strings.Contains(got, tk[0].ID+"  poll fix in web  ·  Ready 00") {
			t.Fatal(got)
		}
		_, rest, ok := strings.Cut(got, "Ready but not marked, and will run too:")
		if n := 14 - marked - 10; !ok || strings.Count(rest, "  poll fix in web  ·  Ready ") != 10 || !strings.Contains(rest, fmt.Sprintf("and %d more", n)) ||
			strings.Contains(rest, tk[0].ID) || strings.Contains(rest, "Not approved") || strings.Contains(rest, "Elsewhere") {
			t.Fatal(got)
		}
		c.press("esc")
		c.press("esc")
	}
}

// One line of inputs goes to every manual flow, which the question must say.
func TestSeveralManualFlowsGetTheSameInputs(t *testing.T) {
	c := newConsole(t)
	c.write("api/flows/ask.yaml", "steps:\n  s: {shell: 'true'}\n")
	c.write("api/flows/deploy.yaml", "steps:\n  s: {shell: 'true'}\n")
	c.m.eng.Project, _ = config.Load(filepath.Join(c.root, "api"))
	c.m.tab = tabFlows
	c.refresh()
	c.mark("ask   ·", "deploy   ·")
	c.press("n")
	if got := c.m.confirm.ask; !strings.HasSuffix(got, " The same inputs go to every manual flow.") {
		t.Fatal(got)
	}
}

// mola poll succeeds even when its runs fail, so the message must say so.
func TestFailedRunsAreReported(t *testing.T) {
	t.Setenv("MOLA_TEST_MAIN", "1")
	old := launchWait
	launchWait = 20 * time.Second // it returns as soon as the workers do
	t.Cleanup(func() { launchWait = old })
	c := newConsole(t)
	c.write("api/flows/fix.yaml", "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 5}\nsteps:\n"+
		"  s: {shell: 'test \"{{ .Event.title }}\" = Good'}\n")
	for _, title := range []string{"Bad", "Good"} {
		c.create("api", ticketdb.New{Title: title, Type: "bug", Labels: []string{"approved"}})
	}
	c.create("web", ticketdb.New{Title: "Fine", Type: "bug", Labels: []string{"approved"}})
	c.m.tab = tabWork
	c.refresh()
	c.choose("Bad")
	c.update(c.decideBatch("n")())
	if got := c.m.message; !strings.HasPrefix(got, "Poll fix in api finished: 2 runs, 1 succeeded, 1 failed · log ") {
		t.Fatal(got)
	}

	c.create("api", ticketdb.New{Title: "Bad too", Type: "bug", Labels: []string{"approved"}})
	c.refresh()
	c.mark("Fine", "Bad too")
	c.press("n")
	for !c.m.textEnd() {
		c.press("j")
	}
	c.update(c.press("y")())
	if got := c.m.message; !strings.HasPrefix(got, "1 had failed runs: poll fix in api (1 run failed) · Finished 1: poll fix in web (1 run succeeded) · logs in ") {
		t.Fatal(got)
	}
}

func TestTally(t *testing.T) {
	for want, statuses := range map[string][]string{
		"1 run failed":     {store.StatusFailed},
		"2 runs succeeded": {store.StatusSucceeded, store.StatusSucceeded},
		"4 runs, 1 succeeded, 1 reached a plateau, 1 hit a limit, 1 failed": {store.StatusFailed, store.StatusLimit, store.StatusPlateau, store.StatusSucceeded},
	} {
		var runs []*store.Run
		for _, s := range statuses {
			runs = append(runs, &store.Run{Status: s})
		}
		if got := tally(runs); got != want || !tallied.MatchString(got) || badTally.MatchString(got) != (len(statuses) != 2) {
			t.Error(got, "want", want)
		}
	}
}

// waitFor polls for something a detached worker does.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for", what)
		}
	}
}

// The real launcher, with this test binary as mola: the worker leads its own
// session, so closing the dashboard's terminal doesn't reach it, and its log
// says which process to stop.
func TestStartDetached(t *testing.T) {
	t.Setenv("MOLA_TEST_MAIN", "1")
	c := newConsole(t)
	c.write("api/flows/slow.yaml", "steps:\n  s: {shell: 'echo up > started; sleep 60'}\n")
	p, err := config.Load(filepath.Join(c.root, "api"))
	c.check(err)
	w, err := startDetached(p, onDashboard, "run", "slow")
	c.check(err)
	t.Cleanup(func() { syscall.Kill(w.pid, syscall.SIGKILL) })
	if pgid, err := syscall.Getpgid(w.pid); err != nil || pgid != w.pid {
		t.Fatal("not in its own session:", pgid, w.pid, err)
	}
	waitFor(t, "the run to start", func() bool {
		_, err := os.Stat(filepath.Join(p.Dir, "started"))
		return err == nil
	})
	log, err := os.ReadFile(w.log)
	c.check(err)
	if !regexp.MustCompile(`(?m)^Started from the dashboard: mola run slow, pid \d+$`).Match(log) || !strings.Contains(string(log), "run started") {
		t.Fatal(string(log))
	}
	if fi, err := os.Stat(w.log); err != nil || fi.Mode().Perm() != 0o600 || !strings.HasPrefix(w.shownLog(), ".mola/logs/") {
		t.Fatal(fi.Mode(), w.shownLog(), err)
	}
	c.check(syscall.Kill(w.pid, syscall.SIGTERM))
	select {
	case <-w.done:
	case <-time.After(20 * time.Second):
		t.Fatal("SIGTERM did not stop the worker")
	}
}

// A project that broke after the dashboard opened stops its worker before it
// has a run, so only the message can say so.
func TestWorkerThatStopsAtOnceIsReported(t *testing.T) {
	t.Setenv("MOLA_TEST_MAIN", "1")
	old := launchWait
	launchWait = 20 * time.Second // it returns as soon as the worker does
	t.Cleanup(func() { launchWait = old })
	c := newConsole(t)
	c.create("api", ticketdb.New{Title: "Ready", Type: "bug", Labels: []string{"approved"}})
	c.m.tab = tabWork
	c.refresh()
	c.choose("Ready")
	c.write("api/mola.yaml", "nonsense: true\n")
	c.update(c.decideBatch("n")())
	if got := c.m.message; !strings.HasPrefix(got, "Poll fix in api failed: ") || !strings.Contains(got, "nonsense") || !strings.Contains(got, " · log .mola/logs/") {
		t.Fatal(got)
	}
}

func TestParseSets(t *testing.T) {
	for text, want := range map[string][]string{
		"":     nil,
		"a= b": {"a= b"},
		"  issue=a-1 question=why is  it slow n=2 ":          {"issue=a-1", "question=why is it slow", "n=2"},
		`task="fix the case where  retries=3 fails" n=2`:     {"task=fix the case where  retries=3 fails", "n=2"},
		`task="say \"hi\" to C:\\x" n=""`:                    {`task=say "hi" to C:\x`, "n="},
		`q=why is "x" here url=https://example.com/?a=1&b=2`: {`q=why is "x" here`, "url=https://example.com/?a=1&b=2"},
	} {
		if got, err := parseSets(text); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q %v", text, got, err)
		}
	}
	for text, want := range map[string]string{
		"hello a=1":          `not "hello"`,
		`task="never closed`: "end task= with a quote",
		`task="a"b`:          "end task= with a quote",
		`task="a b" more`:    `put "more" inside the quotes`,
	} {
		if _, err := parseSets(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// How the inputs were split is on screen before a run starts, and Enter does
// nothing while they can't be read.
func TestInputsShowTheirFields(t *testing.T) {
	c := newConsole(t)
	c.write("api/flows/ask.yaml", "steps:\n  s: {shell: 'true'}\n")
	c.m.eng.Project, _ = config.Load(filepath.Join(c.root, "api"))
	c.m.tab = tabFlows
	var args []string
	fakeLaunch(t, func(_ *config.Project, a []string) *worker { args = a; return &worker{pid: 7} })
	c.refresh()
	c.choose("ask   ·")
	c.press("n")
	if got := c.text(); !strings.Contains(got, "Fields: none") {
		t.Fatal(got)
	}
	c.typeText("task=fix where retries=3 fails")
	if got := c.text(); !strings.Contains(got, "Fields: task, retries") {
		t.Fatal(got)
	}
	c.update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	c.typeText(`task="fix where retries=3 fails`)
	if c.press("enter") != nil || c.m.confirm == nil || !strings.Contains(c.text(), "End task= with a quote") {
		t.Fatal(c.text())
	}
	c.typeText(`"`)
	if got := c.text(); !strings.Contains(got, "Fields: task\n") {
		t.Fatal(got)
	}
	c.update(c.press("enter")())
	if got := strings.Join(args, "|"); got != "run|ask|-set|task=fix where retries=3 fails" {
		t.Fatal(got)
	}
}
