package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func script(name, text string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

const hookProject = `
agents:
  opus: {harness: claude-code, access: edit}
  sonnet: {harness: claude-code}
  builder: {pool: [opus, sonnet]}
  reviewer: {harness: claude-code, access: read}
checks:
  test: {run: "go test ./...", timeout: 5m}
hooks:
  - {name: on-branch, on: before, run: ./scripts/on-branch.sh main, match: {access: [edit, full]}}
  - {on: after, check: test, match: {agent: builder}, optional: true}
  - {name: log, on: after, run: "true"}
`

func names(uses []HookUse) string {
	var out []string
	for _, u := range uses {
		out = append(out, u.On+" "+u.Level+" "+u.Name)
	}
	return strings.Join(out, ", ")
}

func TestHooksOfACall(t *testing.T) {
	p, err := project(t, hookProject, map[string]string{"f": `
steps:
  build:
    agent: builder
    prompt: hi
    before: [{name: db, run: make db}]
    after: [{name: lint, run: make lint, retries: 2}]
    next: skip
  skip: {agent: builder, prompt: hi, skip_hooks: [test], next: two}
  two:
    parallel: {agent: opus, count: 2, prompt: hi, worktree: true, select: judge, judge: reviewer}
    after: [{name: mine, run: "true"}]
`}, script("scripts/on-branch.sh", "exit 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	fl := p.Flows["f"]
	for _, c := range []struct {
		step, name, agent string
		judge             bool
		want              string
	}{
		// A pool's name stands for each member, and the project's hooks go first.
		{"build", "builder", "opus", false, "before project on-branch, before step db, after project test, after project log, after step lint"},
		{"build", "builder", "sonnet", false, "before step db, after project test, after project log, after step lint"},
		{"skip", "builder", "sonnet", false, "after project log"},
		{"two", "opus", "opus", false, "before project on-branch, after project log, after step mine"},
		// A step's own hooks are about its branches.
		{"two", "reviewer", "reviewer", true, "after project log"},
	} {
		if got := names(p.HooksFor(fl.Step(c.step), c.name, c.agent, c.judge)); got != c.want {
			t.Errorf("%s %s:\n got %s\nwant %s", c.step, c.agent, got, c.want)
		}
	}
	var plan []string
	for _, h := range p.HookPlans(fl) {
		plan = append(plan, fmt.Sprintf("%s %s %t %d", h.Step, h.Agent, h.Judge, len(h.Hooks)))
	}
	if want := []string{"build opus false 5", "build sonnet false 4", "skip opus false 2", "skip sonnet false 1", "two opus false 3", "two reviewer true 1"}; !slices.Equal(plan, want) {
		t.Errorf("%q", plan)
	}
}

func TestHookErrors(t *testing.T) {
	step := func(s string) string { return "steps:\n  x: {agent: a, prompt: hi, " + s + "}\n" }
	const agents = "agents: {a: {harness: echo}}\n"
	for _, c := range []struct{ yaml, flow, want string }{
		{"checks: {test: {timeout: 1m}}", "", "check test: run is required"},
		{"checks: {'a b': {run: x}}", "", "check \"a b\""},
		{"checks: {test: {run: x, timeout: -1m}}", "", "timeout"},
		{"checks: {test: {run: 'echo {{ .Event.x }}'}}", "", "MOLA_EVENT_FILE"},
		{"checks: {test: {run: 'echo {{ index $.Steps \"my-step\" }}'}}", "", "MOLA_EVENT_FILE"},
		{"checks: {test: {run: '{{if eq .RunID \"x\"}}make{{end}}'}}", "", "MOLA_EVENT_FILE"},
		{"checks: {test: {run: '\"./my scripts/x.sh\"'}}", "", "plain path"},
		{"checks: {test: {run: './scripts/*.sh'}}", "", "plain path"},
		{"hooks: [{name: h, run: x}]", "", "hook h: on must be before or after"},
		{"hooks: [{name: h, on: after}]", "", "hook h: needs exactly one of run or check"},
		{"hooks: [{name: h, on: after, run: x, check: y}]", "", "exactly one of run or check"},
		{"hooks: [{on: after, run: x}]", "", "needs a name"},
		{"hooks: [{on: after, check: '{{ .Event.check }}'}]", "", "needs a name"},
		{"hooks: [{name: h, on: after, check: '{{ .Event.check '}]", "", "hook h: check: template: h:1: unclosed action"},
		{"", step("after: [{name: h, check: '{{ first .Event.checks }}'}]"), "hook h: check: template: h:1: function \"first\" not defined"},
		{"hooks: [{on: after, check: nope}]", "", "unknown check \"nope\""},
		{"hooks: [{name: h, on: before, run: x, retries: 1}]", "", "retries only apply to after"},
		{"hooks: [{name: h, on: after, run: x, retries: 6}]", "", "between 0 and 5"},
		{"hooks: [{name: h, on: after, run: x, match: {agent: b}}]", "", "unknown agent \"b\""},
		{"hooks: [{name: h, on: after, run: x, match: {access: write}}]", "", "none, read, edit or full"},
		{"hooks: [{name: h, on: after, run: x}, {name: h, on: before, run: x}]", "", "two hooks named h"},
		{"hooks: [{name: h, on: after, run: x}]", step("after: [{name: h, run: y}]"), "two hooks named h"},
		{"hooks: [{name: h, on: after, run: x}]", step("skip_hooks: [h]"), "not marked optional"},
		{"", step("skip_hooks: [h]"), "unknown hook \"h\""},
		{"", step("after: [{name: h, run: x, on: before}]"), "field on not found"},
		{"", step("after: [{name: h, run: x, retries: 2}], max_visits: 2"), "max_visits 2 leaves no room for 2 retries of hook h; set at least 3"},
		{"hooks: [{name: h, on: after, run: x, retries: 2}]", step("max_visits: 1"), "max_visits 1"},
		{"", "steps:\n  x: {shell: ls, after: [{name: h, run: x}]}\n", "only apply to prompt and parallel steps"},
		{"", "steps:\n  x: {shell: ls, skip_hooks: [h]}\n", "only apply to prompt and parallel steps"},
		{"", "steps:\n  x: {parallel: {agent: a, count: 1, prompt: hi}, after: [{name: h, run: x, retries: 1}]}\n", "a refused branch is a failed candidate"},
	} {
		flow := c.flow
		if flow == "" {
			flow = "steps:\n  x: {agent: a, prompt: hi}\n"
		}
		if _, err := project(t, agents+c.yaml+"\n", map[string]string{"f": flow}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: %v", c.yaml, c.flow, err)
		}
	}
}

func TestHookCommands(t *testing.T) {
	p := &Project{Dir: "/my projects/p", Checks: map[string]Check{"test": {Run: "go test ./..."}}}
	for run, want := range map[string]string{
		"./scripts/a.sh --fix":         "'/my projects/p/scripts/a.sh' --fix",
		"scripts/a.sh;./b.sh":          "'/my projects/p/scripts/a.sh';./b.sh",
		"go test ./...":                "go test ./...",
		"/usr/bin/make x":              "/usr/bin/make x",
		"TMPDIR=/tmp make x":           "TMPDIR=/tmp make x",
		`"$MOLA_PROJECT/a b.sh"`:       `"$MOLA_PROJECT/a b.sh"`,
		"$MOLA_PROJECT/a.sh":           "$MOLA_PROJECT/a.sh",
		"(cd sub && ./x.sh)":           "(cd sub && ./x.sh)",
		"#!/bin/sh\nmake x":            "#!/bin/sh\nmake x",
		"# don't\n\n#a/b\n./a.sh # x":  "'/my projects/p/a.sh' # x",
		"go list -f '{{.Dir}}' ./cmd/": "go list -f '{{.Dir}}' ./cmd/",
	} {
		if got, _, err := p.HookCommand(Hook{Run: run}, ""); err != nil || got != want {
			t.Errorf("%s: %s %v", run, got, err)
		}
	}
	if _, _, err := p.HookCommand(Hook{Check: "x"}, "nope"); err == nil || !strings.Contains(err.Error(), "unknown check \"nope\"") {
		t.Error(err)
	}
	p.Checks["slow"] = Check{Run: "x", Timeout: 5}
	for _, c := range []struct {
		h     Hook
		check string
		want  Duration
	}{{Hook{Run: "x"}, "", DefaultHookTimeout}, {Hook{}, "slow", 5}, {Hook{Timeout: 7}, "slow", 7}} {
		if _, d, err := p.HookCommand(c.h, c.check); err != nil || d != c.want.D() {
			t.Errorf("%+v: %s %v", c, d, err)
		}
	}
}

func TestChangedFilesBehindHooks(t *testing.T) {
	p, err := project(t, "agents: {a: {harness: echo}}\nchecks: {t: {run: scripts/t.sh}}\n", map[string]string{
		"hooked": "steps:\n  x: {agent: a, prompt: hi, after: [{check: t}, {name: gone, run: ./gone.sh}]}\n",
		"plain":  "steps:\n  x: {agent: a, prompt: hi}\n",
	}, script("scripts/t.sh", "exit 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.ControlFiles(), "scripts/t.sh") || !slices.Contains(p.ControlFiles(), "gone.sh") {
		t.Error(p.ControlFiles())
	}
	changed := func(flow string, want ...string) {
		t.Helper()
		if got := p.Changed(p.Flows[flow]); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", flow, got, want)
		}
	}
	changed("hooked")
	for _, name := range []string{"mola.yaml", "flows/plain.yaml", "flows/hooked.yaml", "gone.sh"} {
		script(name, "# edited\n")(t, p.Dir)
	}
	if err := os.Remove(filepath.Join(p.Dir, "scripts/t.sh")); err != nil {
		t.Fatal(err)
	}
	// Another flow's file doesn't matter, and a flow without hooks runs as before.
	changed("hooked", "flows/hooked.yaml", "gone.sh", "mola.yaml", "scripts/t.sh")
	changed("plain")
	if got := p.Stale(p.Flows["plain"]); !slices.Contains(got, "flows/plain.yaml") || !slices.Contains(got, "mola.yaml") {
		t.Error(got)
	}
	// One built by hand in a test has nothing to compare.
	if got := (&Project{}).Changed(&Flow{}); got != nil {
		t.Error(got)
	}
}

func TestHookWarnings(t *testing.T) {
	const flow = "steps:\n  x: {parallel: {agent: a, prompt: hi, count: 1, worktree: true}, after: [%s]}\n"
	for run, want := range map[string]string{
		"./gone.sh":                             "gone.sh doesn't exist",
		"./ok.sh":                               "",
		"sh ok.sh":                              "ok.sh from the agent's workdir",
		"FOO=1 ./ok.sh":                         "ok.sh from the agent's workdir",
		"./ok.sh && ./own.sh":                   "own.sh from the agent's workdir",
		"npx eslint -c data.json src/ ./...":    "",
		"./own.sh":                              "own.sh finds its own directory",
		`./own.sh -p "$MOLA_WORKDIR"`:           "",
		`"$MOLA_PROJECT/gone.sh"`:               "gone.sh doesn't exist",
		`sh "$MOLA_PROJECT/own.sh"`:             "own.sh finds its own directory",
		`bash -euo pipefail data.json`:          "data.json from the agent's workdir",
		`sh "$MOLA_PROJECT/ok.sh" $MOLA_BRANCH`: "",
		"# don't skip\nsh ok.sh":                "ok.sh from the agent's workdir",
		"# don't skip\n./ok.sh":                 "",
		// Mola can't know which file these are, only that it is one of the project's.
		`"$MOLA_PROJECT/$MOLA_STEP.sh"`:                      "can't tell which script $MOLA_PROJECT/$MOLA_STEP.sh is",
		`sh "$MOLA_PROJECT/$(uname).sh"`:                     "can't tell which script $MOLA_PROJECT/$(uname).sh is",
		`sh "$MOLA_PROJECT"/o*.sh`:                           "can't tell which script $MOLA_PROJECT/o*.sh is",
		`"$TOOLS/bin/x" "$MOLA_PROJECT/$X"`:                  "",
		`go build -o own.sh . && touch ok.sh`:                "",
		`node -e 'console.log(process.env["MOLA_PROJECT"])'`: "",
		`perl -ne 'print "$ENV{MOLA_PROJECT}*"'`:             "",
		// Nor whether these run a file, or which ones.
		`python3 -W ignore ok.sh`:                                    "ok.sh from the agent's workdir",
		`sudo -u ci python3 ok.sh`:                                   "ok.sh from the agent's workdir",
		`go run "$MOLA_PROJECT/tools/check" x`:                       "which files in $MOLA_PROJECT/tools/check this runs",
		`go run ./tools/check`:                                       "tools/check from the agent's workdir",
		`go run example.com/tool@latest`:                             "",
		`python3 -m tools.check`:                                     "which files the module tools.check is made of",
		`python3 -m pytest "$MOLA_PROJECT/tools/check/x.py"`:         "whether $MOLA_PROJECT/tools/check/x.py is a script that this runs",
		`mytool --rules "$MOLA_PROJECT/tools/check/x.py"`:            "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`python3 --new x "$MOLA_PROJECT/tools/check/x.py"`:           "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`T="$MOLA_PROJECT/tools/check/x.py"; python3 "$T"`:           "whether this runs the script in $T",
		`NODE_OPTIONS="-r $MOLA_PROJECT/tools/check/x.py" x`:         "the script in $NODE_OPTIONS",
		`for f in "$MOLA_PROJECT"/t/*.py; do $f; done`:               "whether $MOLA_PROJECT/t/*.py is a script",
		`find "$MOLA_PROJECT/t" -name '*.sh' -exec sh {} \;`:         "which scripts this runs",
		`ls "$MOLA_PROJECT/t" | xargs -n1 sh`:                        "which scripts this runs",
		`gofmt -l "$MOLA_PROJECT/tools/check/x.py"`:                  "",
		`mytool "$MOLA_PROJECT/data.json" $MOLA_PROJECT/t`:           "",
		`python3 $MOLA_PROJECT/ok.sh $MOLA_PROJECT/tools/check/x.py`: "",
		// An option that Mola doesn't know may take the next word, or not.
		`go run -v "$MOLA_PROJECT/tools/check"`:                  "which files in $MOLA_PROJECT/tools/check this runs",
		`go run -race ./tools/check`:                             "runs tools/check from the agent's workdir",
		`go run -new "$MOLA_PROJECT/tools/check"`:                "which files in $MOLA_PROJECT/tools/check this runs",
		`go run -new x "$MOLA_PROJECT/tools/check"`:              "which files in $MOLA_PROJECT/tools/check this runs",
		`go run -new ./tools/check`:                              "may run tools/check from the agent's workdir",
		`node --new x "$MOLA_PROJECT/data.json"`:                 "whether $MOLA_PROJECT/data.json is a script",
		`node --trace-new x "$MOLA_PROJECT/tools/check/x.py"`:    "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`nice --new "$MOLA_PROJECT/data.json"`:                   "whether $MOLA_PROJECT/data.json is a script",
		`make --new "$MOLA_PROJECT/tools/check/x.py"`:            "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`python3 --new <"$MOLA_PROJECT/data.json"`:               "whether $MOLA_PROJECT/data.json is a script",
		`java -cp "$MOLA_PROJECT/tools/check/x.py" Main`:         "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`python3 --new "$MOLA_PROJECT/$X"`:                       "which script $MOLA_PROJECT/$X is",
		`echo "see $MOLA_PROJECT/tools/check/x.py"`:              "",
		`java -Dx=1 Main "$MOLA_PROJECT/data.json"`:              "",
		`S="$MOLA_PROJECT/tools"; python3 "$S/check/x.py"`:       "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`S="$MOLA_PROJECT"; T="${S%/}/tools"; go run "$T/check"`: "which files in $MOLA_PROJECT/tools/check this runs",
		`D="$MOLA_PROJECT/data.json"; "$D"`:                      "whether $MOLA_PROJECT/data.json is a script",
		`export S=tools; python3 "$S/check/x.py"`:                "runs tools/check/x.py from the agent's workdir",
		`S=$(cd "$MOLA_PROJECT/tools" && pwd); sh "$S/x"`:        `which script $(cd "$MOLA_PROJECT/tools" && pwd)/x is`,
		`for d in x "$MOLA_PROJECT/tools"; do sh $d/check; done`: "which files in $MOLA_PROJECT/tools/check this runs",
		`PATH="$MOLA_PROJECT/tools:$PATH" x`:                     "which programs this runs from $MOLA_PROJECT/tools",
		// Paths start elsewhere after a cd.
		`cd "$MOLA_PROJECT" && python3 ok.sh`:                             "whether $MOLA_PROJECT/ok.sh is a script",
		`cd "$MOLA_PROJECT/tools/check" && sh x.py`:                       "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`S="$MOLA_PROJECT"; cd "$S" && cd tools && check/x.py`:            "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`cd tools && sh check/x.py`:                                       "runs tools/check/x.py from the agent's workdir",
		`(cd "$MOLA_PROJECT/tools" && make); sh ok.sh`:                    "runs ok.sh from the agent's workdir",
		`cd "$MOLA_PROJECT/$X" && sh y`:                                   "which script $MOLA_PROJECT/$X/y is",
		`cd "$MOLA_PROJECT" && python3 -m tools.check`:                    "which files the module tools.check is made of",
		`uv run --directory "$MOLA_PROJECT/tools" python3 check/x.py`:     "whether $MOLA_PROJECT/tools/check/x.py is a script",
		`cd "$MOLA_PROJECT" && make && test -s data.json && pytest tools`: "",
		// Settings are no scripts.
		`uv run --with-requirements data.json pytest`:                "",
		`uv run --env-file=data.json pytest`:                         "",
		`uvx --new-config "$MOLA_PROJECT/data.json" x`:               "",
		`tsx --tsconfig data.json "$MOLA_PROJECT/tools/check/x.py"`:  "",
		`S="$MOLA_PROJECT"; uv run --env-file "$S/data.json" pytest`: "",
		// Nor is there anything to say about these.
		`bun run tools`:                       "",
		`bun run --bun tools x`:               "",
		`bun run ./tools/check/x.py`:          "runs tools/check/x.py from the agent's workdir",
		`npm run tools`:                       "",
		`npm test`:                            "",
		`make tools`:                          "",
		`make -C "$MOLA_PROJECT/tools" check`: "",
		`go vet ./...`:                        "",
		`go test -race ./...`:                 "",
		`git diff --check`:                    "",
		`git -C "$MOLA_PROJECT" diff --check`: "",
		`test -s data.json`:                   "",
		`gofmt -l tools/check/x.py`:           "",
		`pytest tools`:                        "",
		`pytest "$MOLA_PROJECT/tools"`:        "",
		`uv run --all-extras pytest tools`:    "",
		`D="$MOLA_PROJECT/tools"; pytest "$D" && test -s "$D/check/x.py"`:          "",
		`T=$(mktemp -d); go build -o "$T/x" . && "$T/x" "$MOLA_PROJECT/data.json"`: "",
	} {
		p, err := project(t, "agents: {a: {harness: echo}}\n",
			map[string]string{"f": fmt.Sprintf(flow, fmt.Sprintf("{name: h, run: %q}", run))},
			script("ok.sh", "exit 0\n"), script("own.sh", "cd \"$(dirname \"$0\")/..\"\n"), script("tools/check/x.py", "x\n"), func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "data.json"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(filepath.Join(dir, "tools/check/x.py"), 0o644); err != nil {
					t.Fatal(err)
				}
			})
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(p.HookWarnings(), "\n")
		if want == "" && got != "" || !strings.Contains(got, want) || strings.Contains(got, "\n") {
			t.Errorf("%s: %q", run, got)
		}
	}
}

// Other tools have templates too, and some of their fields start like ours.
func TestHookRunMayHoldAnotherToolsTemplate(t *testing.T) {
	for _, run := range []string{
		`docker inspect -f "{{.State.Running}}" db | grep -q true`,
		`docker images --format "{{.Repository}}:{{.Tag}}"`,
		`docker inspect -f "{{.Config.Event}} {{(index .Mounts 0).Vars}} {{$x.Last}}" db`,
		`gh pr view --template "{{.headRefName}} {{.Steps_done}}"`,
	} {
		if err := checkHookRun(run, 0); err != nil {
			t.Errorf("%s: %v", run, err)
		}
	}
}

// Every way of naming a script that the docs and messages recommend.
func TestScriptsBehindHooks(t *testing.T) {
	const flow = "steps:\n  x: {agent: a, prompt: hi}\n"
	p, err := project(t, "agents: {a: {harness: echo}}\n", map[string]string{"f": flow},
		script("s/t.sh", "exit 0\n"), script("s/a b.sh", "exit 0\n"), script("notes.md", "x\n"), script("s/t.py", "x\n"), script("bin/python", "x\n"), script("bin/app", "x\n"), script("s/[a].sh", "x\n"),
		script("r.js", "x\n"), script("r.go", "x\n"), script("main.go", "x\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"notes.md", "s/t.py", "r.js", "r.go", "main.go"} {
		if err := os.Chmod(filepath.Join(p.Dir, plain), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(p.Dir, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Dir(p.Dir))
	home := "/" + filepath.Base(p.Dir)
	for run, want := range map[string]string{
		`./s/t.sh`:                                        "s/t.sh",
		`"$MOLA_PROJECT/s/t.sh"`:                          "s/t.sh",
		`$MOLA_PROJECT/s/t.sh --fix`:                      "s/t.sh",
		`"$MOLA_PROJECT"/s/t.sh`:                          "s/t.sh",
		`"${MOLA_PROJECT}/s/t.sh"`:                        "s/t.sh",
		`"$MOLA_PROJECT/s/a b.sh" x`:                      "s/a b.sh",
		`sh "$MOLA_PROJECT/s/t.py"`:                       "s/t.py",
		`/bin/bash -euo pipefail "$MOLA_PROJECT/s/t.py"`:  "s/t.py",
		`uv run python3 -u $MOLA_PROJECT/s/t.py`:          "s/t.py",
		`"$MOLA_PROJECT/bin/python" $MOLA_PROJECT/s/t.py`: "bin/python, s/t.py",
		`. "$MOLA_PROJECT/s/t.py" && x`:                   "s/t.py",
		p.Dir + `/s/t.sh`:                                 "s/t.sh",
		link + `/s/t.sh`:                                  "s/t.sh",
		`~` + home + `/s/t.sh`:                            "s/t.sh",
		`"$HOME` + home + `/s/t.sh"`:                      "s/t.sh",
		`./s/t.sh && "$MOLA_PROJECT/s/a b.sh"`:            "s/t.sh, s/a b.sh",
		"cd x\n\"$MOLA_PROJECT/s/t.sh\"":                  "s/t.sh",
		"make x \\\n  && $MOLA_PROJECT/s/t.py":            "s/t.py",
		`make x 2>&1 | sh $MOLA_PROJECT/s/t.py`:           "s/t.py",
		`CI=1 timeout 60 $MOLA_PROJECT/s/t.py`:            "s/t.py",
		`if ! $MOLA_PROJECT/s/t.py; then exit 1; fi`:      "s/t.py",
		`xargs -n1 "$MOLA_PROJECT/s/t.sh"`:                "s/t.sh",
		`bash -ec '$MOLA_PROJECT/s/t.py --fix'`:           "s/t.py",
		`test "$("$MOLA_PROJECT/s/t.py")" = ok`:           "s/t.py",
		`"$MOLA_PROJECT/gone.sh"`:                         "gone.sh", // the agent could make it
		// An apostrophe in a comment or a here-document opens no quote.
		"# don't skip this one\n\"$MOLA_PROJECT/s/t.py\"":                       "s/t.py",
		"go vet ./... # it's fast\n\"$MOLA_PROJECT/s/t.py\"":                    "s/t.py",
		"make;# don't\n$MOLA_PROJECT/s/t.py # don't":                            "s/t.py",
		"sh -c '# x\n$MOLA_PROJECT/s/t.py'":                                     "s/t.py",
		"# don't\n./s/t.sh":                                                     "s/t.sh",
		"# \"$MOLA_PROJECT/s/t.sh\"\nmake":                                      "",
		"cat <<E\nit's x\nE\n\"$MOLA_PROJECT/s/t.py\"":                          "s/t.py",
		"echo x#'$MOLA_PROJECT/s/t.py' \"# $($MOLA_PROJECT/s/t.py)\"":           "s/t.py",
		"cat <<E\ndon't\nE\n\"$MOLA_PROJECT/s/t.py\" || { echo 'no'; exit 1; }": "s/t.py",
		"cat <<-'E F' >x && make\n\tdon't\n\tE F\n$MOLA_PROJECT/s/t.py 'x'":     "s/t.py",
		"cat <<A <<B\ndon't\nA\nit's\nB\n$MOLA_PROJECT/s/t.py 'x' 'y'":          "s/t.py",
		"<<E cat\ndon't\nE\n$MOLA_PROJECT/s/t.py 'x'":                           "s/t.py",
		"sh <<E\n$MOLA_PROJECT/s/t.py\nE\n$MOLA_PROJECT/s/t.sh":                 "s/t.py, s/t.sh",
		"cat <<E\ndon't\nE":                          "",
		"echo $((1<<2))\n$MOLA_PROJECT/s/t.py":       "s/t.py",
		"cat <<<\"don't\"\n$MOLA_PROJECT/s/t.py 'x'": "s/t.py",
		"cat <<E\nno end\n$MOLA_PROJECT/s/t.py":      "s/t.py",
		`perl -ne 'print' "$MOLA_PROJECT/s/t.py"`:    "",
		`sh -e "$MOLA_PROJECT/s/t.py"`:               "s/t.py",
		// An interpreter with options, and behind other commands.
		`python3 -W ignore "$MOLA_PROJECT/s/t.py" $MOLA_PROJECT/notes.md`:        "s/t.py",
		`python3 -X dev -uW ignore -Wd "$MOLA_PROJECT/s/t.py"`:                   "s/t.py",
		`python3.12 -m coverage run --source x "$MOLA_PROJECT/s/t.py"`:           "s/t.py",
		`/usr/bin/env python3 -W ignore "$MOLA_PROJECT/s/t.py"`:                  "s/t.py",
		`env -u X -i A=1 python3 "$MOLA_PROJECT/s/t.py"`:                         "s/t.py",
		`env -S "python3 -u" "$MOLA_PROJECT/s/t.py"`:                             "s/t.py",
		`node --require "$MOLA_PROJECT/r.js" --no-warnings $MOLA_PROJECT/s/t.py`: "r.js, s/t.py",
		`node --import="$MOLA_PROJECT/r.js" -e 'x()' "$MOLA_PROJECT/notes.md"`:   "r.js",
		`node -r ts-node/register $MOLA_PROJECT/s/t.py`:                          "s/t.py",
		`ruby -I lib -r"$MOLA_PROJECT/r.js" -w $MOLA_PROJECT/s/t.py`:             "r.js, s/t.py",
		`perl -Mstrict -I lib $MOLA_PROJECT/s/t.py`:                              "s/t.py",
		`perl -i.bak -pe 's/a/b/' $MOLA_PROJECT/notes.md`:                        "",
		`php -d a=b -f $MOLA_PROJECT/s/t.py $MOLA_PROJECT/notes.md`:              "s/t.py",
		`deno run -A --preload $MOLA_PROJECT/r.js $MOLA_PROJECT/s/t.py`:          "r.js, s/t.py",
		`sed -Ef "$MOLA_PROJECT/s/t.py" x`:                                       "s/t.py",
		`node --disable-warning X "$MOLA_PROJECT/s/t.py"`:                        "s/t.py",
		`bun run $MOLA_PROJECT/s/t.py`:                                           "s/t.py",
		// Settings can change.
		`uv run --with-requirements "$MOLA_PROJECT/notes.md" pytest`:                   "",
		`uv run --env-file $MOLA_PROJECT/notes.md $MOLA_PROJECT/s/t.py`:                "s/t.py",
		`uvx -c "$MOLA_PROJECT/notes.md" --config-file=$MOLA_PROJECT/notes.md x`:       "",
		`node --env-file="$MOLA_PROJECT/notes.md" "$MOLA_PROJECT/s/t.py"`:              "s/t.py",
		`tsx --tsconfig $MOLA_PROJECT/notes.md $MOLA_PROJECT/s/t.py`:                   "s/t.py",
		`ts-node -P $MOLA_PROJECT/notes.md $MOLA_PROJECT/s/t.py`:                       "s/t.py",
		`deno run --config $MOLA_PROJECT/notes.md $MOLA_PROJECT/s/t.py`:                "s/t.py",
		`bun -c $MOLA_PROJECT/notes.md $MOLA_PROJECT/s/t.py`:                           "s/t.py",
		`python3 -m coverage run --rcfile $MOLA_PROJECT/notes.md $MOLA_PROJECT/s/t.py`: "s/t.py",
		`go run -modfile $MOLA_PROJECT/notes.md $MOLA_PROJECT/main.go`:                 "main.go",
		`bun $MOLA_PROJECT/s/t.py`:                                                     "s/t.py",
		`go run -tags x $MOLA_PROJECT/main.go $MOLA_PROJECT/r.go data`:                 "main.go, r.go",
		`go run $MOLA_PROJECT/s`:                                                       "",
		`bash -O extglob -c '$MOLA_PROJECT/s/t.py' $MOLA_PROJECT/notes.md`:             "s/t.py",
		`uv run --with requests "$MOLA_PROJECT/s/t.py"`:                                "s/t.py",
		`uv run --with requests python3 -u "$MOLA_PROJECT/s/t.py"`:                     "s/t.py",
		`poetry run python3 "$MOLA_PROJECT/s/t.py"`:                                    "s/t.py",
		`pipenv run python "$MOLA_PROJECT/s/t.py"`:                                     "s/t.py",
		`bundle exec ruby "$MOLA_PROJECT/s/t.py"`:                                      "s/t.py",
		`npx -p tsx tsx "$MOLA_PROJECT/s/t.py"`:                                        "s/t.py",
		`npm exec -- node "$MOLA_PROJECT/s/t.py"`:                                      "s/t.py",
		`ls | xargs -n 1 -I{} python3 "$MOLA_PROJECT/s/t.py" {}`:                       "s/t.py",
		`sudo -u ci sh "$MOLA_PROJECT/s/t.py"`:                                         "s/t.py",
		`nice -n 10 time -p timeout -k 5 60 python3 $MOLA_PROJECT/s/t.py`:              "s/t.py",
		`find . -exec grep x {} \; -exec python3 $MOLA_PROJECT/s/t.py {} \;`:           "s/t.py",
		`awk -v a=1 -f "$MOLA_PROJECT/s/t.py" "$MOLA_PROJECT/notes.md"`:                "s/t.py",
		`make -f"$MOLA_PROJECT/s/t.py" test`:                                           "s/t.py",
		`sh <"$MOLA_PROJECT/s/t.py"`:                                                   "s/t.py",
		`python3 - <"$MOLA_PROJECT/s/t.py"`:                                            "s/t.py",
		`diff <(python3 $MOLA_PROJECT/s/t.py) "$MOLA_PROJECT/notes.md"`:                "s/t.py",
		`test $(python3 $MOLA_PROJECT/s/t.py) = "$MOLA_PROJECT/notes.md"`:              "s/t.py",
		"f() { python3 \"$MOLA_PROJECT/s/t.py\"; }; f":                                 "s/t.py",
		`python3 <"$MOLA_PROJECT/notes.md" "$MOLA_PROJECT/s/t.py"`:                     "s/t.py",
		`"$MOLA_PROJECT/s/time" "$MOLA_PROJECT/notes.md"`:                              "s/time",
		// A file that is only checked can change.
		`test -s "$MOLA_PROJECT/notes.md"`:                        "",
		`gofmt -l "$MOLA_PROJECT/main.go" "$MOLA_PROJECT/s/t.sh"`: "",
		`sudo -u ci grep -q x "$MOLA_PROJECT/s/t.sh"`:             "",
		`bash -n "$MOLA_PROJECT/s/t.sh"`:                          "",
		`node --check "$MOLA_PROJECT/r.js"`:                       "",
		`python3 -m json.tool "$MOLA_PROJECT/s/t.sh"`:             "",
		`go vet "$MOLA_PROJECT/main.go"`:                          "",
		`npx eslint "$MOLA_PROJECT/s/t.sh"`:                       "",
		`command -v "$MOLA_PROJECT/s/t.sh"`:                       "",
		`<"$MOLA_PROJECT/notes.md" grep x`:                        "",
		`grep -q x <"$MOLA_PROJECT/s/t.sh"`:                       "",
		`sed -n 1p "$MOLA_PROJECT/s/t.sh"`:                        "",
		`pytest "$MOLA_PROJECT/main.go"`:                          "", // a warning
		// What the hook reads or writes is not what it runs.
		`go build -o "$MOLA_PROJECT/bin/app" ./cmd`:                              "",
		`$MOLA_PROJECT/s/t.py --output $MOLA_PROJECT/bin/app x`:                  "s/t.py",
		`cp x "$MOLA_PROJECT/bin/app" 2>/dev/null || exit 1`:                     "",
		`install -m 755 "$MOLA_PROJECT/s/t.sh" $MOLA_PROJECT/bin/app; x`:         "s/t.sh",
		`(mv x $MOLA_PROJECT/bin/app) # built`:                                   "",
		`rm -f $MOLA_PROJECT/bin/app; make | /usr/bin/tee $MOLA_PROJECT/bin/app`: "",
		`make && test -x "$MOLA_PROJECT/bin/app"`:                                "",
		`cp x $MOLA_PROJECT/bin/app && $MOLA_PROJECT/bin/app`:                    "bin/app",
		`cp "$("$MOLA_PROJECT/s/t.py")" "$("$MOLA_PROJECT/s/t.sh")"`:             "s/t.py, s/t.sh",
		`$MOLA_PROJECT/s/t.py -o && $MOLA_PROJECT/s/t.sh`:                        "s/t.py, s/t.sh",
		`./s/install "$MOLA_PROJECT/s/t.sh"`:                                     "s/install, s/t.sh",
		`xargs -o "$MOLA_PROJECT/s/t.sh"`:                                        "s/t.sh",
		// Nor is a path with a part that only the shell knows.
		`"$MOLA_PROJECT/s/$MOLA_STEP.sh"`:                "",
		`$MOLA_PROJECT/s/$(uname).sh`:                    "",
		`"$MOLA_PROJECT/s/` + "`uname`" + `.sh"`:         "",
		`sh "$MOLA_PROJECT"/s/*.sh`:                      "",
		`sh "$MOLA_PROJECT/s/[a].sh"`:                    "s/[a].sh", // it exists
		`grep -q done "$MOLA_PROJECT/notes.md"`:          "",
		`python3 -c 'print(1)' "$MOLA_PROJECT/notes.md"`: "",
		`echo ok >>"$MOLA_PROJECT/s/t.sh"`:               "",
		`>"$MOLA_PROJECT/log" sh $MOLA_PROJECT/s/t.py`:   "s/t.py",
		`python3 -c 'open("'$MOLA_PROJECT/notes.md'")'`:  "",
		`cd "$MOLA_PROJECT" && make`:                     "",
		`/usr/bin/make x`:                                "",
		`"$MOLA_PROJECT/../other/x.sh"`:                  "",
		`echo "$MOLA_PROJECT/s is (not) a script"`:       "",
		`sh "unclosed`:                                   "",
		``:                                               "",
	} {
		if got := strings.Join(p.scriptsIn(run), ", "); got != want {
			t.Errorf("%s: %q, want %q", run, got, want)
		}
	}
}
