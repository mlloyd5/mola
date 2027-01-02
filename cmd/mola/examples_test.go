package main

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const examplesDir = "../../examples"

// What the commands and scripts in the examples may use besides mola. All of
// it is in POSIX, except git and mktemp.
var exampleTools = []string{"awk", "basename", "cat", "chmod", "cksum", "cp", "cut", "date", "git", "grep", "head", "ls", "mkdir",
	"mktemp", "mv", "rm", "sed", "sh", "sleep", "sort", "tail", "tee", "touch", "tr", "uniq", "wc"}

// exampleShell returns a function that runs a script in dir as a reader would:
// this test binary is mola, and there is nothing but exampleTools beside it.
func exampleShell(t *testing.T) func(dir, script string) string {
	t.Helper()
	bin, home := t.TempDir(), t.TempDir()
	self, err := os.Executable()
	if err == nil {
		err = os.Symlink(self, filepath.Join(bin, "mola"))
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range exampleTools {
		path, err := exec.LookPath(name)
		if err == nil {
			err = os.Symlink(path, filepath.Join(bin, name))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return func(dir, script string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", script)
		cmd.Path, cmd.Dir = filepath.Join(bin, "sh"), dir
		// No Git identity: the examples have to bring their own.
		cmd.Env = []string{"PATH=" + bin, "HOME=" + home, "TMPDIR=" + os.TempDir(), "MOLA_TEST_MAIN=1",
			"MOLA_PROJECTS=" + filepath.Join(home, "projects.yaml"), "GIT_CONFIG_NOSYSTEM=1"}
		cmd.WaitDelay = 10 * time.Second
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
}

// exampleCopy copies an example without the state of a reader who ran it in
// place. The path has no symlinks, so that it is the one that Mola prints.
func exampleCopy(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err == nil {
		err = os.CopyFS(dir, os.DirFS(filepath.Join(examplesDir, name)))
	}
	if err == nil {
		err = os.RemoveAll(filepath.Join(dir, ".mola"))
	}
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func exampleNames(t *testing.T) []string {
	t.Helper()
	found, err := fs.Glob(os.DirFS(examplesDir), "*/mola.yaml")
	if err != nil || len(found) == 0 {
		t.Fatal("no examples", err)
	}
	for i := range found {
		found[i] = filepath.Dir(found[i])
	}
	return found
}

const realAgents = "\n## With real agents\n"

// commitAll makes a copy a Git repository, as the READMEs do.
const commitAll = `git init -q -b main && git add . && git -c user.name=Demo -c user.email=demo@example.invalid commit -qm Start && `

// Every example loads, and so does the block of real agents in its README.
// Warnings are only for what the README explains.
func TestExamplesAreValid(t *testing.T) {
	run := exampleShell(t)
	for _, name := range exampleNames(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			validate := func(dir, readme string) {
				t.Helper()
				out := run(dir, commitAll+"mola validate && echo valid")
				if !strings.HasSuffix(out, "\nvalid\n") {
					t.Fatal(out)
				}
				for line := range strings.Lines(out) {
					// One warning stands for others with the same advice.
					advice := strings.TrimSpace(line[strings.LastIndex(line, ";")+1:])
					if strings.HasPrefix(line, "warning: ") && !strings.Contains(readme, advice) {
						t.Error("the README doesn't explain", line)
					}
				}
			}
			b, _ := os.ReadFile(filepath.Join(examplesDir, name, "README.md"))
			readme := string(b)
			validate(exampleCopy(t, name), readme)

			_, real, ok := strings.Cut(readme, realAgents)
			if !ok {
				return
			}
			_, block, _ := strings.Cut(real, "```yaml\n")
			block, _, _ = strings.Cut(block, "```")
			dir := exampleCopy(t, name)
			file := filepath.Join(dir, "mola.yaml")
			merged := map[string]any{}
			b, err := os.ReadFile(file)
			if err == nil {
				err = yaml.Unmarshal(b, &merged)
			}
			delete(merged, "agents")
			delete(merged, "harnesses")
			if err == nil {
				err = yaml.Unmarshal([]byte(block), &merged)
			}
			if err == nil {
				b, err = yaml.Marshal(merged)
			}
			if err == nil {
				err = os.WriteFile(file, b, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			validate(dir, readme)
		})
	}
}

var (
	codeBlock = regexp.MustCompile("(?ms)^```(bash|text)\n(.*?)^```$")
	// What differs from one run to the next.
	varying = []struct {
		re *regexp.Regexp
		to string
	}{
		{regexp.MustCompile(`\d{8}-\d{6}-[0-9a-f]{6}`), "RUN"},
		{regexp.MustCompile(`\bdemo-[a-z0-9]{4}\b`), "TICKET"},
		{regexp.MustCompile(`\d{4}-\d\d-\d\d[ T]\d\d:\d\d(:\d\d)?(\.\d+)?(Z|[+-]\d\d:\d\d)?`), "TIME"},
		{regexp.MustCompile(`[A-Z][a-z]{2} \d\d \d\d:\d\d`), "TIME"},
		{regexp.MustCompile(`\b(\d+m)?\d+(\.\d+)?m?s\b`), "TOOK"},
		{regexp.MustCompile(`\b[0-9a-f]{7,64}\b`), "HASH"},
		{regexp.MustCompile(`\s+`), " "},
	}
)

func normal(line string) string {
	for _, v := range varying {
		line = v.re.ReplaceAllString(line, v.to)
	}
	return strings.TrimSpace(line)
}

// The commands of a README, from its first to the section on real agents,
// print what the README says they do. A line of three dots stands for lines
// left out, and dots at the end of a line for the rest of it. A comment
// <!-- varies --> before a block says that its output differs each time.
func TestExampleReadmes(t *testing.T) {
	run := exampleShell(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range exampleNames(t) {
		b, err := os.ReadFile(filepath.Join(examplesDir, name, "README.md"))
		readme, _, _ := strings.Cut(string(b), realAgents)
		// The older READMEs have only commands to pick from. Those of accept and
		// hands-off wait for minutes, and TestAcceptExample and TestHandsOff don't.
		if err != nil || !strings.Contains(readme, "$(mktemp -d)") || name == "accept" || name == "hands-off" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			const mark = "== block =="
			var script strings.Builder
			var want []string // for each command block, the text blocks after it
			blocks := codeBlock.FindAllStringSubmatchIndex(readme, -1)
			for _, m := range blocks {
				text := readme[m[4]:m[5]]
				if readme[m[2]:m[3]] == "bash" {
					script.WriteString("echo '" + mark + "'\n" + strings.ReplaceAll(text, "$(mktemp -d)", tmp))
					want = append(want, "")
				} else if !strings.HasSuffix(readme[:m[0]], "<!-- varies -->\n\n") {
					want[len(want)-1] += text
				}
			}
			out := strings.ReplaceAll(run(root, script.String()), tmp, "/path/to/project")
			got := strings.Split(out, mark+"\n")[1:]
			if len(got) != len(want) {
				t.Fatalf("%d of %d blocks ran:\n%s", len(got), len(want), out)
			}
			for i, text := range want {
				lines := map[string]bool{}
				for line := range strings.Lines(got[i]) {
					lines[normal(line)] = true
				}
				missing := ""
				for line := range strings.Lines(text) {
					line = normal(line)
					start, cut := strings.CutSuffix(line, "...")
					found := line == "" || lines[line]
					for have := range lines {
						found = found || cut && strings.HasPrefix(have, start)
					}
					if !found {
						missing += "\t" + line + "\n"
					}
				}
				if missing != "" {
					t.Errorf("block %d doesn't print\n%sbut\n%s", i+1, missing, got[i])
				}
			}
		})
	}
}

// The swarm takes only pages that a worker of this run finished without failing,
// and keeps the last one that the council didn't reject.
func TestSwarmTakesOnlyGoodPages(t *testing.T) {
	const noPage = "No page of it was left"
	for _, c := range []struct{ name, worker, council, status, board string }{
		{"failed workers", `# In the first round, two of three write bad pages, call them done, and fail.
test "$MOLA_ITERATION$MOLA_BRANCH_INDEX" != 12 || sleep 2
sh scripts/good.sh || exit 1
test "$MOLA_ITERATION" != 1 || test "$MOLA_BRANCH_INDEX" = 2 || { for p in out/*.md; do echo BAD >"$p"; done; exit 1; }
`, "", "succeeded", noPage},
		{"no pages", "sh scripts/good.sh && rm -f out/*.md\n", "", "limit", noPage},
		// Nobody finished the first pages. The next ones are called done, but missing.
		{"unfinished drafts", `if test "$MOLA_ITERATION" = 1; then mkdir -p out; for n in clamp repeat slug; do echo "BAD → 1" >out/$n.md; done; exit; fi
sh scripts/good.sh
test "$MOLA_ITERATION" != 4 || rm -f out/*.md
`, "", "succeeded", noPage},
		// Each also leaves a draft of the pieces that others finished.
		{"drafts of others", `sh scripts/good.sh
for n in clamp repeat slug; do test -f out/$n.md || echo "BAD → 1" >out/$n.md; done
`, "", "succeeded", "The page has no example."},
		// The council rejects a page, and the next worker leaves none.
		{"rejected page", "sh scripts/good.sh\ntest $MOLA_ITERATION != 8 || rm -f out/*.md\n", "", "succeeded", noPage},
		// Accepted in the third round. Nobody asked for the other file.
		{"two objections", "sh scripts/good.sh && echo STRAY >out/README.md\n",
			`if test $MOLA_ITERATION -lt 19; then echo '{"verdict": "object", "piece": "clamp", "reason": "Not yet."}'
else echo '{"verdict": "accept", "piece": "none", "reason": "Fine."}'; fi
`, "succeeded", "Not yet."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := exampleCopy(t, "swarm")
			err := os.Rename(filepath.Join(dir, "scripts/worker.sh"), filepath.Join(dir, "scripts/good.sh"))
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, "scripts/worker.sh"), []byte("set -eu\n"+c.worker), 0o600)
			}
			if err == nil && c.council != "" {
				err = os.WriteFile(filepath.Join(dir, "scripts/council.sh"), []byte(c.council), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			out := exampleShell(t)(dir, commitAll+`mkdir -p docs && echo KEEP >docs/README.md && for n in clamp repeat slug; do echo "OLD → 1" >docs/$n.md; done
mola run swarm; echo; mola runs; cat docs/*.md; mola board topics | while read -r topic _; do mola board read "$topic" -kind objection; done 2>&1`)
			old := 0
			if c.status == "limit" {
				old = 3
			}
			if !strings.Contains(out, " "+c.status+" ") || !strings.Contains(out, c.board) || strings.Count(out, "OLD") != old ||
				strings.Contains(out, "BAD") || strings.Contains(out, "STRAY") || !strings.Contains(out, "KEEP") {
				t.Fatal(out)
			}
			// A page that was written again has the example of its own function.
			if c.status == "succeeded" && (!strings.Contains(out, "    repeat 3 ab\n    → ababab") || !strings.Contains(out, "    slug \"Hello, World\"\n    → hello-world")) {
				t.Fatal("wrong examples:", out)
			}
		})
	}
}
