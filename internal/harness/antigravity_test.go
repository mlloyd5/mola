package harness

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeAgy puts an agy on PATH that saves its arguments, prints out in the
// format of `agy -p --output-format json`, and runs script. It returns the
// file with the arguments, which doesn't exist until agy has started.
func fakeAgy(t *testing.T, out, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "out"), []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\nfor a in \"$@\"; do printf '<%s>' \"$a\"; done >'" + dir + "/args'\ncat '" + dir + "/out'\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return filepath.Join(dir, "args")
}

// The samples are those of Google's headless page and of issue 794.
const (
	agyDone = `{"conversation_id":"055a398f","status":"SUCCESS","response":"A git rebase rewrites history.\n","duration_seconds":7.16,"num_turns":1,` +
		`"usage":{"input_tokens":10415,"output_tokens":657,"thinking_tokens":616,"cache_read_tokens":8113,"total_tokens":11072}}`
	agyBadModel = `{"conversation_id":"","status":"ERROR","response":"","error":"invalid model selection","duration_seconds":0,"num_turns":0,` +
		`"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0}}`
	agyRefused = `{"status":"SUCCESS","denied_actions":[{"action":"command","display_name":"RunCommand"}],"response":""}`
)

func TestAgyOutcomes(t *testing.T) {
	const notice = `echo 'jetski: no output produced — a tool required the "command" permission' >&2`
	for _, c := range []struct {
		name, out, script string
		want              Outcome
		err               string // "" means the call succeeded
	}{
		{"ok", agyDone, "", OK, ""},
		{"notice on stderr", agyDone, "echo careful >&2", OK, ""},
		{"explicit nothing", `{"status":"SUCCESS","response":"x","error":"","finished_reason":"","denied_actions":[]}`, "", OK, ""},
		{"nulls", `{"status":"SUCCESS","response":"x","error":null,"finished_reason":null,"denied_actions":null}`, "", OK, ""},
		{"unknown fields of other types", `{"status":"SUCCESS","response":"x","usage":3,"num_turns":"one","later":[1]}`, "", OK, ""},
		// Issue 794: exit 0 and SUCCESS, but no answer.
		{"refused", agyRefused, notice, Denied, "only read files"},
		{"refused, with an answer", `{"status":"SUCCESS","denied_actions":[{"action":"command"}],"response":"Looks fine."}`, "", Denied, "doesn't count"},
		{"refused in another form", `{"status":"SUCCESS","denied_actions":{"command":1},"response":"Looks fine."}`, "", Denied, `{"command":1}`},
		{"empty", `{"status":"SUCCESS","response":""}`, notice, Incomplete, "the response is empty: jetski: no output produced"},
		{"blank", `{"status":"SUCCESS","response":" \n"}`, "", Incomplete, "the response is empty"},
		{"print timeout", `{"status":"SUCCESS","response":"half","finished_reason":"print_timeout"}`, "exit 3", Incomplete, "status SUCCESS, exit 3, finished_reason print_timeout"},
		{"finished early, exit 0", `{"status":"SUCCESS","response":"half","finished_reason":"interrupted"}`, "", Incomplete, "finished_reason interrupted"},
		{"finished_reason in another form", `{"status":"SUCCESS","response":"half","finished_reason":{"kind":"error"}}`, "", Incomplete, "finished_reason"},
		{"partial answer, then an error", `{"status":"ERROR","response":"half","error":"stream reset"}`, "exit 3", Incomplete, "exit 3: stream reset"},
		{"error before a long stderr", `{"status":"ERROR","response":"","error":"boom"}`, "head -c 5000 /dev/zero | tr '\\0' b >&2; exit 3", Incomplete, "exit 3: boom: bbb"},
		{"error beside SUCCESS", `{"status":"SUCCESS","response":"x","error":"stream reset"}`, "", Failed, "stream reset"},
		{"exit 3 beside SUCCESS", agyDone, "exit 3", Incomplete, "exit 3"},
		{"exit 1 beside SUCCESS", agyDone, "exit 1", Failed, "status SUCCESS, exit 1"},
		{"bad model", agyBadModel, "exit 1", Failed, "status ERROR, exit 1: invalid model selection"},
		{"canceled", `{"status":"CANCELED","response":"x"}`, "", Incomplete, "status CANCELED"},
		{"waiting", `{"status":"WAITING","response":"x"}`, "", Incomplete, "status WAITING"},
		{"running", `{"status":"RUNNING","response":"x"}`, "", Incomplete, "status RUNNING"},
		{"invalid", `{"status":"INVALID","response":"x"}`, "", Failed, "status INVALID"},
		{"later status", `{"status":"PAUSED","response":"x"}`, "", Failed, "status PAUSED"},
		{"no status", `{"response":"x"}`, "", Failed, "it has no status"},
		{"quota", `{"status":"ERROR","response":"","error":"quota"}`, `echo 'AGY_ERROR: {"status":"RESOURCE_EXHAUSTED"}' >&2; exit 3`, RateLimited, "wait before running it again"},
		{"quota by status", `{"status":"ERROR","response":"","error":"{\"error\":{\"code\":429}}"}`, "exit 1", RateLimited, "wait before running it again"},
		{"quota by HTTP", `{"status":"ERROR","response":"","error":"server said 429 Too Many Requests"}`, "exit 1", RateLimited, "wait before running it again"},
		{"429 in a stack", `{"status":"ERROR","response":"","error":"TypeError: x is undefined"}`, "echo '  at cli.js:429:13' >&2; exit 1", Failed, "x is undefined"},
		{"429 as an offset", `{"status":"ERROR","response":"","error":"schema invalid at offset 429"}`, "exit 1", Failed, "offset 429"},
		{"signed out", "", "echo 'Error: authentication required' >&2; exit 1", Auth, "run agy login"},
		{"bad flag", "", "echo 'flag provided but not defined: -x' >&2; exit 2", Failed, "exited 2"},
		{"no output", "", "", Failed, "exited 0, and its JSON output could not be read"},
		{"not JSON", "hello", "", Failed, "could not be read"},
		{"two results", agyDone + agyDone, "", Failed, "could not be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeAgy(t, c.out, c.script)
			r, err := (Antigravity{}).Run(t.Context(), Request{Workdir: t.TempDir()})
			if r.Outcome != c.want || (r.Outcome == OK) != (r.Detail == "") {
				t.Errorf("got %q %q", r.Outcome, r.Detail)
			}
			if (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Errorf("error: %v", err)
			}
		})
	}
}

func TestAgyResult(t *testing.T) {
	run := func(out string, price *Price) Result {
		t.Helper()
		fakeAgy(t, out, "")
		r, _ := (Antigravity{}).Run(t.Context(), Request{Workdir: t.TempDir(), Price: price,
			Redact: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[X]") }})
		return r
	}
	r := run(agyDone, nil)
	if r.InputTokens != 10415-8113 || r.CacheReadTokens != 8113 || r.OutputTokens != 657 || r.Turns != 0 || r.SessionID != "055a398f" || r.CostKnown {
		t.Errorf("%+v", r)
	}
	// Thinking tokens are in the output already.
	price := &Price{In: 3, Out: 15, CacheRead: 0.3}
	want := (float64(10415-8113)*3 + 8113*0.3 + 657*15) / 1e6
	if r = run(agyDone, price); !r.CostKnown || !r.CostEstimated || math.Abs(r.CostUSD-want) > 1e-12 {
		t.Errorf("%+v, want $%f", r, want)
	}
	// One report has no input tokens, only the total.
	if r = run(`{"status":"SUCCESS","response":"x","usage":{"output_tokens":1054,"total_tokens":29525}}`, price); r.CostKnown || !r.CostEstimated {
		t.Errorf("%+v", r)
	}
	if r = run(`{"status":"SUCCESS","response":"x"}`, price); r.CostKnown || r.CostEstimated {
		t.Errorf("%+v", r)
	}
	r = run(`{"status":"SUCCESS","response":"","denied_actions":[{"action":"command","display_name":"hunter2"}]}`, nil)
	if !slices.Equal(r.Denials, []string{"command: [X]"}) || strings.Contains(r.Detail, "hunter2") {
		t.Errorf("%+v", r)
	}
}

func TestAgySchema(t *testing.T) {
	schema := []byte(`{"type":"object"}`)
	for _, c := range []struct {
		name, out  string
		want       Outcome
		structured string
	}{
		{"answer", `{"status":"SUCCESS","response":"{\"ok\":true}","structured_output":{"ok":true},"json_schema":{"type":"object"}}`, OK, `{"ok":true}`},
		{"none", `{"status":"SUCCESS","response":"{\"ok\":true}"}`, Incomplete, ""},
		{"null", `{"status":"SUCCESS","response":"x","structured_output":null}`, Incomplete, ""},
		{"empty response", `{"status":"SUCCESS","response":"","structured_output":{"ok":true}}`, Incomplete, `{"ok":true}`},
		{"refused", `{"status":"SUCCESS","response":"x","structured_output":{"ok":true},"denied_actions":[{"action":"command"}]}`, Denied, `{"ok":true}`},
	} {
		args := fakeAgy(t, c.out, "")
		r, err := (Antigravity{}).Run(t.Context(), Request{Workdir: t.TempDir(), Schema: schema})
		if r.Outcome != c.want || (err == nil) != (c.want == OK) || string(r.Structured) != c.structured {
			t.Errorf("%s: %+v: %v", c.name, r, err)
		}
		if b, _ := os.ReadFile(args); !strings.Contains(string(b), `<--json-schema><{"type":"object"}>`) {
			t.Errorf("%s: %s", c.name, b)
		}
	}
}

func TestAgyCommandLine(t *testing.T) {
	const flags = "<--settings><" + agySettings + "><--sandbox><--disable-slash-commands><--no-server>"
	for _, c := range []struct {
		name string
		req  Request
		want string
	}{
		{"plain", Request{Prompt: "hi", Model: "gemini-4-neon-high"}, "<-p><hi><--output-format><json><--model><gemini-4-neon-high>" + flags},
		{"all", Request{Prompt: "hi", Timeout: 15 * time.Minute, Dirs: []string{"/a", "/b"}, WriteDirs: []string{"/b"}, Args: []string{"--log-file", "x"}},
			"<-p><hi><--output-format><json><--print-timeout><15m10s>" + flags + "<--add-dir></a><--add-dir></b><--log-file><x>"},
		{"prompt like a flag", Request{Prompt: "--dangerously-skip-permissions"}, "<-p><\n--dangerously-skip-permissions><--output-format><json>" + flags},
	} {
		args := fakeAgy(t, agyDone, "")
		c.req.Workdir = t.TempDir()
		if _, err := (Antigravity{}).Run(t.Context(), c.req); err != nil {
			t.Fatal(c.name, err)
		}
		if b, _ := os.ReadFile(args); string(b) != c.want {
			t.Errorf("%s: %s", c.name, b)
		}
	}
	if got := (Antigravity{}).Argv(Request{}); !slices.Equal(got[:3], []string{"agy", "-p", "PROMPT"}) {
		t.Error(got)
	}
}

func TestAgyRefusesBadPrompts(t *testing.T) {
	for _, c := range []struct {
		prompt, want string
	}{
		{strings.Repeat("x", 128<<10-1), ""},
		{strings.Repeat("x", 128<<10), "pass large inputs as files"},
		{"-" + strings.Repeat("x", 128<<10-2), "pass large inputs as files"}, // with the newline it gets
		{strings.Repeat("x", 300<<10), "the prompt has 300 KB"},
		{"a\x00b", "NUL"},
	} {
		args := fakeAgy(t, agyDone, "")
		r, err := (Antigravity{}).Run(t.Context(), Request{Workdir: t.TempDir(), Prompt: c.prompt})
		_, notStarted := os.Stat(args)
		if (err == nil) != (c.want == "") || (notStarted == nil) != (c.want == "") {
			t.Errorf("%d bytes: %v, %v", len(c.prompt), err, notStarted)
		}
		// Nothing was spent, and a limit on cost must not take it for unknown.
		if err != nil && (!strings.Contains(err.Error(), c.want) || r.Outcome != Failed || !r.CostKnown || r.CostUSD != 0) {
			t.Errorf("%d bytes: %+v %v", len(c.prompt), r, err)
		}
	}
}

func TestAgyRefusesFoldersWithHooks(t *testing.T) {
	mkdir := func(path ...string) string {
		t.Helper()
		dir := filepath.Join(path...)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	link := func(to string, path ...string) string {
		t.Helper()
		at := filepath.Join(path...)
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	repo := func() string {
		t.Helper()
		dir := t.TempDir()
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return dir
	}
	// config writes the file that names another folder for agy to load.
	config := func(path ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(mkdir(append(path, ".gemini")...), "config.json"), []byte(`{"personal_customization_dir":"tools/x"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	mkdir(home, ".agents")
	config(home)

	for _, c := range []struct {
		name  string
		dir   func() (workdir string, dirs []string)
		found string // "" means that it starts
	}{
		{"clean", func() (string, []string) { return mkdir(repo(), "a", "b"), nil }, ""},
		{"in the workdir", func() (string, []string) { d := repo(); mkdir(d, ".agents"); return d, nil }, ".agents"},
		{"at the top", func() (string, []string) { d := repo(); mkdir(d, "_agent"); return mkdir(d, "a", "b"), nil }, "_agent"},
		{"in between", func() (string, []string) { d := repo(); mkdir(d, "a", ".agent"); return mkdir(d, "a", "b"), nil }, "a/.agent"},
		{"above the repository", func() (string, []string) {
			d := t.TempDir()
			mkdir(d, "_agents")
			if out, err := exec.Command("git", "init", "-q", filepath.Join(d, "r")).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			return filepath.Join(d, "r"), nil
		}, ""},
		{"past a stray .git", func() (string, []string) {
			d := repo()
			mkdir(d, "_agents")
			mkdir(d, "a", ".git")
			return mkdir(d, "a"), nil
		}, "_agents"},
		{"a link", func() (string, []string) { d := repo(); link(t.TempDir(), d, ".agents"); return d, nil }, ".agents"},
		{"a link to nothing", func() (string, []string) { d := repo(); link("/no/such", d, ".agents"); return d, nil }, ".agents"},
		{"workdir through a link", func() (string, []string) {
			d := repo()
			mkdir(d, ".agents")
			return link(mkdir(d, "a"), t.TempDir(), "w"), nil
		}, ".agents"},
		{"beside the link", func() (string, []string) {
			d := t.TempDir()
			mkdir(d, ".agents")
			return link(mkdir(repo(), "a"), d, "w"), nil
		}, ".agents"},
		{"attached repo", func() (string, []string) { d := repo(); mkdir(d, ".agents"); return repo(), []string{mkdir(d, "lib")} }, ".agents"},
		{"outside Git", func() (string, []string) { d := t.TempDir(); mkdir(d, ".agents"); return mkdir(d, "a"), nil }, ".agents"},
		{"config at the top", func() (string, []string) { d := repo(); config(d); return mkdir(d, "a", "b"), nil }, ".gemini/config.json"},
		{"config in between", func() (string, []string) { d := repo(); config(d, "a"); return mkdir(d, "a", "b"), nil }, "a/.gemini/config.json"},
		{"config in an attached repo", func() (string, []string) { d := repo(); config(d); return repo(), []string{mkdir(d, "lib")} }, ".gemini/config.json"},
		{"config is a link to nothing", func() (string, []string) {
			d := repo()
			link("/no/such", mkdir(d, ".gemini"), "config.json")
			return d, nil
		}, ".gemini/config.json"},
		{"config through a linked folder", func() (string, []string) {
			d, other := repo(), t.TempDir()
			config(other)
			link(filepath.Join(other, ".gemini"), d, ".gemini")
			return d, nil
		}, ".gemini/config.json"},
		// Gemini CLI's own settings, which agy doesn't read.
		{"other files in .gemini", func() (string, []string) {
			d := repo()
			if err := os.WriteFile(filepath.Join(mkdir(d, ".gemini"), "settings.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			return d, nil
		}, ""},
		{".gemini is a file", func() (string, []string) {
			d := repo()
			if err := os.WriteFile(filepath.Join(d, ".gemini"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return d, nil
		}, ""},
		{"the user's own", func() (string, []string) { return mkdir(home, "notes"), nil }, ""},
		{"the home directory itself", func() (string, []string) { return home, nil }, ".agents"},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := fakeAgy(t, agyDone, "")
			workdir, dirs := c.dir()
			req := Request{Workdir: workdir, Dirs: dirs, Policy: Policy{Access: AccessRead, Isolate: true}}
			r, err := (Antigravity{}).Run(t.Context(), req)
			_, notStarted := os.Stat(args)
			if c.found == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || notStarted == nil || r.Outcome != Failed || !strings.Contains(err.Error(), "/"+c.found+" without asking") || !strings.Contains(err.Error(), "isolate: false") {
				t.Fatalf("%+v %v", r, err)
			}
			req.Policy.Isolate = false
			if _, err := (Antigravity{}).Run(t.Context(), req); err != nil {
				t.Fatal("isolate: false:", err)
			}
		})
	}

	t.Run("letter case", func(t *testing.T) {
		d := repo()
		mkdir(d, ".AGENTS")
		_, err := os.Stat(filepath.Join(d, ".agents"))
		ignoresCase := err == nil
		err = (Antigravity{}).CheckDirs(t.Context(), Request{Workdir: d, Policy: Policy{Isolate: true}})
		if (err != nil) != ignoresCase {
			t.Fatalf("the disk ignores case: %v, but got %v", ignoresCase, err)
		}
		d = repo()
		if err := os.WriteFile(filepath.Join(mkdir(d, ".Gemini"), "Config.json"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err = (Antigravity{}).CheckDirs(t.Context(), Request{Workdir: d, Policy: Policy{Isolate: true}})
		if (err != nil) != ignoresCase {
			t.Fatalf("the disk ignores case: %v, but got %v", ignoresCase, err)
		}
	})
	t.Run("no such workdir", func(t *testing.T) {
		if err := (Antigravity{}).CheckDirs(t.Context(), Request{Workdir: "/no/such", Policy: Policy{Isolate: true}}); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestAgyLimits(t *testing.T) {
	read := Policy{Access: AccessRead, Isolate: true}
	for _, c := range []struct {
		p    Policy
		args string
		want string // "" is fine
	}{
		{read, "", ""},
		{read, "--log-file x --log-file=y", ""},
		{Policy{}, "", "needs access: read"},
		{read, "--mode auto", "--mode in args"},
		{read, "-mode=auto", "-mode in args"},
		{read, "--dangerously-skip-permissions", "could change what access allows"},
		{read, "--dangerously-skip-permissions=true", "could change"},
		{read, "--settings={}", "--settings in args"},
		{read, "--sandbox=false", "--sandbox in args"},
		{read, "--no-server=false", "in args"},
		{read, "--add-dir /x", "and repos"},
		{read, "--agent mine", "in args"},
		{read, "-c", "in args"},
		{read, "--remote-agent", "in args"},
		{read, "-- x", "in args"},
		{read, "login", "in args"},
		{read, "--log-file --mode=auto", "--log-file in args needs a path"},
		{read, "--log-file", "needs a path"},
		{read, "--log-file=", "needs a path"},
	} {
		err := (Antigravity{}).Conflict(c.p, strings.Fields(c.args), nil)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v %s: %v", c.p, c.args, err)
		}
	}
	for model, ok := range map[string]bool{"gemini-4-neon-high": true, "gemini-3.1-pro-high": true, "gemini-helium-low": true,
		"": false, "gemini": false, "gemini-4-neon": false, "gemini-pro-orchestrator": false, "claude-opus-5-5-high": false, "Gemini-4-neon-high": false, "gemini-4-neon-high\n": false} {
		if err := (Antigravity{}).CheckModel(model); (err == nil) != ok {
			t.Errorf("%q: %v", model, err)
		}
	}
	if got := strings.Join((Antigravity{}).Gaps(read, nil), "\n"); !strings.Contains(got, "process list") || !strings.Contains(got, "AGENTS.md and GEMINI.md") || strings.Contains(got, "can approve writes") {
		t.Error(got)
	}
	if got := strings.Join((Antigravity{}).Gaps(Policy{Access: AccessRead}, nil), "\n"); !strings.Contains(got, ".gemini/config.json names) without asking, and such a hook can approve writes") {
		t.Error(got)
	}
}
