package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/secret"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

// ownSettings writes a settings.yaml for the test and returns its path.
func ownSettings(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.yaml")
	t.Setenv("MOLA_SETTINGS", path)
	t.Setenv("MOLA_PROJECTS", filepath.Join(filepath.Dir(path), "projects.yaml"))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// spendToday records a finished call of a project that cost usd today.
func spendToday(t *testing.T, dir string, usd float64) {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	call := store.Invocation{RunID: "r", Seq: 1, Branch: -1, Step: "s", Agent: "x", Harness: "x", Outcome: "ok", Cost: usd, Known: true}
	unknown := call
	unknown.Seq, unknown.Agent, unknown.Cost, unknown.Known = 2, "y", 0, false
	err = st.CreateRun(ctx, &store.Run{ID: "r", Flow: "f", Event: "{}", Status: store.StatusRunning})
	for _, c := range []store.Invocation{call, unknown} {
		if err == nil {
			err = st.StartInvocation(ctx, c)
		}
		if err == nil {
			err = st.EndInvocation(ctx, c)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestSettingsCommand(t *testing.T) {
	dir := flowProject(t)
	path := ownSettings(t, "")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := mola(t, "", "-C", dir, "settings"); err == nil || !strings.Contains(err.Error(), "$MOLA_SETTINGS names") {
		t.Error(err)
	}
	t.Setenv("MOLA_SETTINGS", "") // the same file, in its usual place
	out, err := mola(t, "", "-C", dir, "settings")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, strings.Join(strings.Fields(out), " "), "settings.yaml (there is none)", "project_usd_per_day no cap default", "autonomy.findings record default", "autonomy.violations stop default", "autonomy.deliver never default", "Today: $0.00 spent")
	if strings.Contains(out, "left") || strings.Contains(out, "listed") {
		t.Error(out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !os.IsNotExist(err) {
		t.Fatal("reading the settings created .mola:", err)
	}

	other, broken := t.TempDir(), t.TempDir()
	for file, text := range map[string]string{
		filepath.Join(other, "mola.yaml"):  "settings: {project_usd_per_day: 3}\n",
		filepath.Join(broken, "mola.yaml"): "{}\n",
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, dir := range map[string]string{"this": dir, "other": other, "broken": broken} {
		if _, err := mola(t, "", "projects", "add", "-name", name, dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(broken, "mola.yaml"), []byte("nonsense: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spendToday(t, dir, 1.25)
	if err := os.WriteFile(path, []byte("projects: {"+dir+": {project_usd_per_day: 5}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err = mola(t, "", "-C", dir, "settings"); err != nil {
		t.Fatal(err)
	}
	contains(t, strings.Join(strings.Fields(out), " "), "project_usd_per_day $5.00 settings.yaml, "+dir, "$1.25 spent, $1.00 reserved", "$2.75 left",
		"2 listed projects may spend up to $8.00 a day together", "don't load: broken")

	// A run reads its own project's settings from wherever it works.
	t.Setenv("MOLA_PROJECT", dir)
	t.Chdir(other)
	if out, err = mola(t, "", "settings", "-json"); err != nil {
		t.Fatal(err)
	}
	var got struct {
		File     string `json:"settings_file"`
		Settings []struct {
			Key, From string
			Value     any
		}
		Today struct {
			Spent    float64  `json:"spent_usd"`
			Reserved float64  `json:"reserved_usd"`
			Left     *float64 `json:"left_usd"`
		}
		Listed struct {
			Capped int
			USD    float64  `json:"usd_per_day"`
			Open   []string `json:"without_cap"`
			Broken []string `json:"unreadable"`
		} `json:"listed_projects"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(out, err)
	}
	if got.File != path || len(got.Settings) == 0 || got.Settings[0].Key != "project_usd_per_day" || got.Settings[0].Value != 5.0 || got.Settings[3].Value != "record" || !strings.HasPrefix(got.Settings[0].From, "settings.yaml, ") ||
		got.Today.Spent != 1.25 || got.Today.Reserved != 1 || *got.Today.Left != 2.75 || got.Listed.Capped != 2 || got.Listed.USD != 8 || len(got.Listed.Open) != 0 || len(got.Listed.Broken) != 1 {
		t.Fatal(out)
	}
}

// A mistake stops what starts work or is about the settings. Whoever wants to
// look around still can.
func TestMistakeInSettings(t *testing.T) {
	dir := flowProject(t)
	path := ownSettings(t, "autonomy: {}\nproject_usd: 5\n")
	want := path + ":2: unknown key project_usd"
	for _, args := range [][]string{{"run", "good"}, {"poll", "good"}, {"serve"}, {"triage"}, {"ticket", "start", "t-1"}, {"plan", "start", "x"}, {"validate"}, {"settings"}, {"settings", "-json"}} {
		if _, err := mola(t, "", append([]string{"-C", dir}, args...)...); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola", "mola.db")); !os.IsNotExist(err) {
		t.Error("a refused command left a database:", err)
	}
	for _, args := range [][]string{{"status"}, {"runs"}, {"flows"}, {"agents"}, {"route"}, {"inbox"}, {"ticket", "list"}, {"ticket", "new", "Something"}, {"plan", "status"}} {
		var err error
		stderr := captureStderr(t, func() { _, err = mola(t, "", append([]string{"-C", dir}, args...)...) })
		if err != nil || strings.Count(stderr, "warning: "+want) != 1 {
			t.Errorf("%v: %v %q", args, err, stderr)
		}
	}
	// Help is neither.
	for _, args := range [][]string{{"run", "-h"}, {"settings", "-h"}, {"status", "-h"}} {
		var err error
		if stderr := captureStderr(t, func() { _, err = mola(t, "", append([]string{"-C", dir}, args...)...) }); err != nil || strings.Contains(stderr, "unknown key") {
			t.Errorf("%v: %v %q", args, err, stderr)
		}
	}
}

func TestValidateWarnsAboutFixesAndRetries(t *testing.T) {
	dir := ticketProject(t, "agents: {a: {harness: echo}, f: {harness: claude-code, access: full}}\n")
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0o700); err != nil {
		t.Fatal(err)
	}
	const flow = `limits: {max_steps: 3}
steps:
  look: {agent: a, prompt: x, output: review, review_input: d, fix: mend}
  mend: {agent: a, prompt: x, next: look}
  try: {parallel: {agent: f, prompt: x, count: 2, worktree: true}}
`
	if err := os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(flow), 0o600); err != nil {
		t.Fatal(err)
	}
	validate := func() string {
		t.Helper()
		var err error
		stderr := captureStderr(t, func() { _, err = mola(t, "", "-C", dir, "validate") })
		if err != nil {
			t.Fatal(err)
		}
		return stderr
	}
	const retry = "f: step try: autonomy.violations: retry has no effect for agent f"
	path := ownSettings(t, "autonomy: {violations: retry}\n")
	contains(t, validate(), retry)
	if err := os.WriteFile(path, []byte("autonomy: {violations: stop}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := validate(); strings.Contains(got, "autonomy") || strings.Contains(got, "max_steps") {
		t.Error(got)
	}
	if err := os.WriteFile(filepath.Join(dir, "flows", "f.yaml"), []byte(strings.Replace(flow, "max_steps: 3", "max_steps: 2", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	contains(t, validate(), "f: step look: max_steps 2 leaves no room for the fix")
}

func TestFlowsScreenShowsTheFix(t *testing.T) {
	c := newConsole(t)
	c.write("api/mola.yaml", "agents: {a: {harness: echo}}\nroutes: [{match: {type: bug}, flow: fix}]\n")
	c.write("api/flows/review.yaml", "steps:\n  look: {agent: a, prompt: x, output: review, review_input: d, fix: mend}\n  mend: {agent: a, prompt: x, next: look}\n")
	p, err := config.Load(filepath.Join(c.root, "api"))
	c.check(err)
	c.m.eng.Project, c.m.tab, c.m.height = p, tabFlows, 40
	if got := c.refresh(); !strings.Contains(got, "→ done  /  fix mend") {
		t.Fatal(got)
	}
}

// A service can lack a home directory. Then nobody else would notice that the
// cap is gone.
func TestWithoutHomeStartingWorkWarns(t *testing.T) {
	dir := flowProject(t)
	t.Setenv("MOLA_SETTINGS", "")
	t.Setenv("MOLA_PROJECTS", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "")
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	scan := secret.New(nil, nil)
	for cmd, want := range map[string]bool{"run": true, "poll": true, "serve": true, "triage": true, "validate": false, "runs": false} {
		out := captureStderr(t, func() {
			if err := checkSettings(p, scan, cmd, nil); err != nil {
				t.Error(cmd, err)
			}
		})
		if strings.Contains(out, "knows no daily cap") != want {
			t.Errorf("%s: %q", cmd, out)
		}
	}
}

func TestDashboardStartsNothingWithAMistakeInSettings(t *testing.T) {
	path := ownSettings(t, "")
	c := newConsole(t)
	launched := 0
	fakeLaunch(t, func(*config.Project, []string) *worker { launched++; return &worker{pid: 7} })
	tk := c.create("web", ticketdb.New{Title: "one", Type: "bug"})
	c.m.tab = tabWork
	c.refresh()
	c.choose(tk.ID)
	// The mistake can come while the question is open, and before it is asked.
	c.ask("n")
	if c.m.confirm == nil {
		t.Fatal(c.text())
	}
	c.check(os.WriteFile(path, []byte("project_usd: 5\n"), 0o600))
	c.update(c.press("y")())
	refused := func() {
		t.Helper()
		if launched != 0 || !strings.Contains(c.m.message, "unknown key project_usd") {
			t.Fatal(launched, c.m.message)
		}
	}
	refused()
	c.m.message = ""
	c.refresh()
	c.choose(tk.ID)
	if c.ask("n"); c.m.confirm != nil {
		t.Fatal(c.text())
	}
	refused()
	for _, l := range c.get("web", tk.ID).Labels {
		if l == "approved" {
			t.Fatal("approved although it can't start")
		}
	}
	// Looking around still works.
	if got := c.refresh(); !strings.Contains(got, tk.ID) {
		t.Fatal(got)
	}
}

// A worktree has a copy of mola.yaml, and its own database: a run that starts
// work there would get around the cap.
func TestRunStaysInItsProject(t *testing.T) {
	dir := flowProject(t)
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "init")
	tree := filepath.Join(t.TempDir(), "tree")
	git("worktree", "add", "-q", tree)
	elsewhere := flowProject(t)

	inside := func(on bool) {
		run, project := "", ""
		if on {
			run, project = "r1", dir
		}
		t.Setenv("MOLA_RUN_ID", run)
		t.Setenv("MOLA_PROJECT", project)
	}
	works := func(dir string) {
		t.Helper()
		if _, err := mola(t, "", "-C", dir, "run", "good"); err != nil {
			t.Error(dir, err)
		}
	}
	inside(true)
	works(tree) // there is no cap to get around
	path := ownSettings(t, "project_usd_per_day: 5\n")
	for _, args := range [][]string{{"run", "good"}, {"poll", "good"}, {"serve"}, {"triage"}} {
		if _, err := mola(t, "", append([]string{"-C", tree}, args...)...); err == nil || !strings.Contains(err.Error(), "another project directory of the same Git repository") {
			t.Errorf("%v: %v", args, err)
		}
	}
	works(dir)
	works(elsewhere)
	// Another project of the same repository isn't a copy, so the words must fit
	// it too.
	second := filepath.Join(dir, "second")
	if err := os.CopyFS(second, os.DirFS(tree)); err != nil {
		t.Fatal(err)
	}
	if _, err := mola(t, "", "-C", second, "run", "good"); err == nil || strings.Contains(err.Error(), "copy") || !strings.Contains(err.Error(), "start this outside the run") {
		t.Error(err)
	}
	if _, err := mola(t, "", "-C", tree, "runs"); err != nil {
		t.Error(err)
	}
	inside(false)
	works(tree)

	// The cap can also be only for the run's own project.
	inside(true)
	if err := os.WriteFile(path, []byte("projects: {"+dir+": {project_usd_per_day: 5}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mola(t, "", "-C", tree, "run", "good"); err == nil || !strings.Contains(err.Error(), "another project directory") {
		t.Error(err)
	}
	// That holds even while its mola.yaml is broken. Without a cap, a broken one
	// is no reason to refuse work elsewhere.
	if err := os.WriteFile(filepath.Join(dir, "mola.yaml"), []byte("nonsense: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mola(t, "", "-C", tree, "run", "good"); err == nil || !strings.Contains(err.Error(), "there is a daily cap") {
		t.Error(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	works(tree)
}

func TestValidateWarnsAboutSettings(t *testing.T) {
	dir := flowProject(t)
	for name, text := range map[string]string{
		"mola.yaml":        "agents: {open: {harness: claude-code}, free: {harness: echo, env: {MOLA_PROJECT: /x}}}\nsettings: {project_usd_per_day: 50}\n",
		"flows/daily.yaml": "trigger: {type: cron, schedule: '@daily'}\nlimits: {max_cost_usd: 5}\nsteps:\n  s: {agent: open, prompt: hi, next: t}\n  t: {agent: free, prompt: hi}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	validate := func() string {
		t.Helper()
		var err error
		stderr := captureStderr(t, func() { _, err = mola(t, "", "-C", dir, "validate") })
		if err != nil {
			t.Fatal(err)
		}
		return stderr
	}
	ownSettings(t, "project_usd_per_day: 4\nprojects: {~/no-such-project: {}}\n")
	contains(t, validate(), "agent free: env: MOLA_PROJECT has no effect", "$50.00 has no effect", "no-such-project has no mola.yaml", "agents without limits.usd: open.", "flow daily: max_cost_usd 5 is all of the daily cap")
	ownSettings(t, "project_usd_per_day: 60\n")
	if got := validate(); strings.Contains(got, "$50.00 has no effect") || strings.Contains(got, "flow daily") || !strings.Contains(got, "open.") {
		t.Error(got)
	}
}

// The end of a poll that has no room says so, and exits with an error.
func TestPollWithoutRoom(t *testing.T) {
	dir := flowProject(t)
	for name, text := range map[string]string{
		"mola.yaml":        "agents: {a: {harness: h}}\nharnesses: {h: {command: [cat]}}\n",
		"items":            `[{"id": "one"}, {"id": "two"}]`,
		"flows/watch.yaml": "trigger:\n  type: script\n  command: 'cat items'\nsteps:\n  s: {agent: a, prompt: hi}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ownSettings(t, "project_usd_per_day: 1\n")
	out, err := mola(t, "", "-C", dir, "poll", "watch")
	if err == nil || !strings.HasPrefix(err.Error(), "daily cap: $1.00 of $1.00") || !strings.Contains(out, "1 run succeeded") {
		t.Fatal(out, err)
	}
	if out, err = mola(t, "", "-C", dir, "inbox"); err != nil || !strings.Contains(out, `"state":"queued"`) {
		t.Fatal(out, err)
	}
}

// Whoever looks in a terminal sees why serve stands still.
func TestStatusSaysWhatServeCannotRun(t *testing.T) {
	dir := flowProject(t)
	st, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PollFailed(t.Context(), "nightly", "daily cap: $3.00 of $2.00 is spent\nor reserved today", time.Minute); err != nil {
		t.Fatal(err)
	}
	out, err := mola(t, "", "-C", dir, "status")
	if err != nil || !strings.HasSuffix(out, "0 unfinished runs\nmola serve can't run nightly: daily cap: $3.00 of $2.00 is spent or reserved today\n") {
		t.Fatal(out, err)
	}
	if out, err = mola(t, "", "-C", dir, "status", "-json"); err != nil || out != "[]\n" {
		t.Fatal(out, err)
	}
	if err := st.PollWorked(t.Context(), "nightly"); err != nil {
		t.Fatal(err)
	}
	if out, err = mola(t, "", "-C", dir, "status"); err != nil || strings.Contains(out, "nightly") {
		t.Fatal(out, err)
	}
}
