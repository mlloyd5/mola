package engine

import (
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

func gitRepo(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	gitT(t, dir, "init", "-q")
	for _, f := range append(files, "README") {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, f), []byte(f+"\n"), 0o644))
	}
	gitT(t, dir, "add", ".")
	gitT(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	// git reports resolved paths, e.g. /private/var on macOS.
	dir, err := filepath.EvalSymlinks(dir)
	must(t, err)
	return dir
}

func TestParallelRepoWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	app, lib, docs := gitRepo(t, "vendor/inner/x"), gitRepo(t), gitRepo(t)
	// Branch 1 edits lib; every branch checks that docs and its own paths
	// are what the template and environment say.
	e, fl := setupProject(t, `
repos:
  lib: {path: `+lib+`, write: true}
  inner: {path: `+filepath.Join(app, "vendor", "inner")+`, write: true}
  docs: `+docs+`
agents:
  sh: {harness: sh, repos: [docs]}
harnesses:
  sh: {command: [sh, -c, 'read p; test "$p" = "$MOLA_REPO_LIB" && test "$0" = "$MOLA_REPO_LIB $MOLA_REPO_INNER $MOLA_REPO_DOCS " && test "$MOLA_REPO_DOCS" = "`+docs+`" && test -f "$MOLA_REPO_INNER/x" && if test $MOLA_BRANCH_INDEX = 1; then echo edit > "$MOLA_REPO_LIB/new"; fi; echo ok', '{{ range .Dirs }}{{ . }} {{ end }}']}
`, `
steps:
  attempts:
    parallel:
      count: 2
      agent: sh
      prompt: '{{ .Repos.lib }}'
      workdir: `+app+`
      worktree: true
      repos: [lib, inner]
      select: best
      score: 'test -f "$MOLA_REPO_LIB/README" && echo $MOLA_BRANCH_INDEX'
    next: check
  check:
    gate: test -f "{{ .Steps.attempts.WinnerRepos.lib }}/new" -a "{{ .Repos.lib }}" = "`+lib+`"
    then: done
    else: fail
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if _, err := os.Stat(filepath.Join(lib, "new")); !os.IsNotExist(err) {
		t.Fatal("branch wrote into the original lib")
	}
	wt := filepath.Join(e.Project.Settings.StateDir, "runs", r.ID, "worktrees")
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if len(cs) != 2 {
		t.Fatalf("candidates: %+v", cs)
	}
	for i, c := range cs {
		// inner lives in the app repo, so it shares the main worktree.
		if len(c.Repos) != 1 || c.Repos[0].Name != "lib" || c.Repos[0].Repo != lib ||
			c.Repos[0].Worktree != filepath.Join(wt, "attempts-"+string(rune('0'+i))+".lib") ||
			c.Repos[0].Branch != "mola/"+r.ID+"/attempts-"+string(rune('0'+i))+".lib" {
			t.Fatalf("candidate %d repos: %+v", i, c.Repos)
		}
	}
	if cs[0].Repos[0].State != "clean" || cs[1].Repos[0].State != "dirty" || !cs[1].Winner {
		t.Fatalf("states: %+v", cs)
	}
	// The clean loser is retired with its lib worktree; the winner keeps both.
	for path, want := range map[string]bool{
		filepath.Join(wt, "attempts-0"): false, filepath.Join(wt, "attempts-0.lib"): false,
		filepath.Join(wt, "attempts-1"): true, filepath.Join(wt, "attempts-1.lib", "new"): true,
	} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", path, err == nil, want)
		}
	}
	if !strings.Contains(gitT(t, lib, "branch", "--list", "mola/*"), "attempts-0.lib") {
		t.Fatal("retired lib branch was deleted")
	}
}

func TestCleanupKeepsBranchReposTogether(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	app, lib := gitRepo(t), gitRepo(t)
	e, fl := setupProject(t, `
settings: {workspace: {retention: all}}
repos:
  lib: {path: `+lib+`, write: true}
agents:
  dry: {harness: echo}
`, `
steps:
  attempts:
    parallel: {count: 2, agent: dry, prompt: hi, workdir: `+app+`, worktree: true, repos: [lib], select: best, score: 'echo $MOLA_BRANCH_INDEX'}
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	ctx := t.Context()
	cs, err := e.Store.RunCandidates(ctx, r.ID)
	must(t, err)
	loser := cs[0]
	f := filepath.Join(loser.Repos[0].Worktree, "later")
	must(t, os.WriteFile(f, nil, 0o600))
	plan, err := e.Cleanup(ctx, r.ID, true)
	must(t, err)
	if len(plan) != 4 || plan[0].Decision != "keep: another worktree of this branch was kept" || plan[1].Decision != "keep: workspace changed" {
		t.Fatalf("dirty lib: %+v", plan)
	}
	must(t, os.Remove(f))
	plan, err = e.Cleanup(ctx, r.ID, true)
	must(t, err)
	if plan[0].Decision != "removed" || plan[1].Decision != "removed" || plan[2].Decision != "keep" || plan[3].Decision != "keep" {
		t.Fatalf("clean: %+v", plan)
	}
	plan, err = e.Cleanup(ctx, r.ID, false)
	must(t, err)
	if plan[0].Decision != "already removed" || plan[1].Decision != "already removed" {
		t.Fatalf("again: %+v", plan)
	}
}

// A misspelled repo name must stop the step. An empty path would run the
// agent in the project directory instead.
func TestUndeclaredRepoFails(t *testing.T) {
	for _, c := range []struct{ where, step string }{
		{"workdir", `{agent: pwd, prompt: hi, workdir: '{{ .Repos.skd }}'}`},
		{"root variable", `{agent: pwd, prompt: hi, workdir: '{{ with .Repos.sdk }}{{ $.Repos.skd }}{{ end }}'}`},
		{"prompt", `{agent: pwd, prompt: 'edit {{ .Repos.skd }}'}`},
		{"shell", `{shell: 'echo {{ quote .Repos.skd }}'}`},
		{"last winner", `{agent: pwd, prompt: hi, workdir: '{{ .Last.WinnerRepos.skd }}'}`},
		{"winner", `{agent: pwd, prompt: hi, workdir: '{{ (index .Steps "first").WinnerRepos.skd }}'}`},
	} {
		e, fl := setupProject(t, `
repos: {sdk: `+t.TempDir()+`}
agents: {pwd: {harness: pwd}}
harnesses: {pwd: {command: [pwd]}}
`, `
steps:
  first: {parallel: {count: 1, agent: pwd, prompt: hi, select: vote}, next: s}
  s: `+c.step+`
`)
		r, steps := runFlow(t, e, fl, nil)
		if r.Status != store.StatusFailed || !strings.Contains(r.Error, `unknown repo "skd"`) {
			t.Errorf("%s: status=%s err=%q output=%q", c.where, r.Status, r.Error, steps[len(steps)-1].Output)
		}
	}
}

// These paths can be missing even for a declared repo, so they can't be
// checked by name. They must still not render as an empty workdir.
func TestMissingRepoPathIsNotEmpty(t *testing.T) {
	c := &Context{Repos: map[string]any{"sdk": "/sdk"}, Last: &StepState{Branches: []BranchResult{{}}},
		Event: map[string]any{"list": []any{map[string]any{"Repos": map[string]any{"x": "event"}}}}}
	for src, want := range map[string]string{
		"{{ .Last.WinnerRepos.sdk }}":                           "<no value>",
		"{{ range .Last.Branches }}{{ .Repos.sdk }}{{ end }}":   "<no value>",
		"{{ range .Event.list }}{{ .Repos.x }}{{ end }}":        "event",
		"{{ .Repos.sdk }}{{ if false }}{{ .Event.y }}{{ end }}": "/sdk",
	} {
		if got, err := render("t", src, c); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", src, got, err, want)
		}
	}
}

// Codex's --add-dir grants write access, so read-only repos must not get it.
func TestCodexWritesOnlyWritableRepos(t *testing.T) {
	bin, lib, sdk := t.TempDir(), t.TempDir(), t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\necho \"$MOLA_REPO_LIB $*\" > \"$3\"\necho '{\"type\":\"turn.completed\"}'\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	e, fl := setupProject(t, `
repos:
  lib: `+lib+`
  sdk: {path: `+sdk+`, write: true}
vendors: [openai]
agents: {coder: {harness: codex, repos: [lib]}}
`, `
steps:
  s: {agent: coder, prompt: hi, repos: [sdk]}
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	out := steps[0].Output
	if !strings.HasPrefix(out, lib+" ") || !strings.Contains(out, "--add-dir "+sdk) || strings.Contains(out, "--add-dir "+lib) {
		t.Fatal(out)
	}
}

// twoRepos runs two clean branches with a worktree each of app and lib. The
// first loses. prepare runs in every branch.
func twoRepos(t *testing.T, app, lib, prepare, retention string) (*Engine, store.Candidate) {
	t.Helper()
	e, fl := setupProject(t, `
settings: {workspace: {retention: `+retention+`}}
repos:
  lib: {path: `+lib+`, write: true}
agents: {sh: {harness: sh}}
harnesses:
  sh: {command: [sh, -ec, '`+prepare+`']}
`, `
steps:
  attempts:
    parallel: {count: 2, agent: sh, prompt: hi, workdir: `+app+`, worktree: true, repos: [lib], select: best, score: 'echo $MOLA_BRANCH_INDEX'}
`)
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	return e, cs[0]
}

// wantTogether checks that cleanup keeps both worktrees of the loser, says so
// in its preview too, and gives reason for the one Git would refuse.
func wantTogether(t *testing.T, e *Engine, c store.Candidate, blocked int, reason string) {
	t.Helper()
	for _, apply := range []bool{false, true} {
		plan, err := e.Cleanup(t.Context(), c.RunID, apply)
		must(t, err)
		if !strings.Contains(plan[blocked].Decision, reason) || plan[1-blocked].Decision != "keep: another worktree of this branch was kept" {
			t.Errorf("apply=%v: %+v", apply, plan)
		}
	}
	for _, dir := range []string{c.Worktree, c.Repos[0].Worktree} {
		if _, err := os.Stat(dir); err != nil {
			t.Error(err)
		}
	}
}

// Git refuses to remove a worktree with an initialized submodule, even when
// it is clean.
func TestCleanupKeepsSubmoduleWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	withSubmodule := func() string {
		dir := gitRepo(t)
		gitT(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", gitRepo(t), "dep")
		gitT(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "dep")
		return dir
	}
	const update = `git -c protocol.file.allow=always submodule --quiet update --init`
	t.Run("main", func(t *testing.T) {
		e, c := twoRepos(t, withSubmodule(), gitRepo(t), update, "keep-dirty")
		wantTogether(t, e, c, 0, "submodule")
	})
	t.Run("repo", func(t *testing.T) {
		e, c := twoRepos(t, gitRepo(t), withSubmodule(), `cd "$MOLA_REPO_LIB"; `+update, "keep-dirty")
		wantTogether(t, e, c, 1, "submodule")
	})
	t.Run("plain clone", func(t *testing.T) {
		e, c := twoRepos(t, gitRepo(t), withSubmodule(), `cd "$MOLA_REPO_LIB"; git clone -q "$(git config -f .gitmodules submodule.dep.url)" dep`, "keep-dirty")
		wantTogether(t, e, c, 1, "submodule")
	})
	t.Run("not initialized", func(t *testing.T) {
		_, c := twoRepos(t, withSubmodule(), withSubmodule(), "true", "keep-dirty")
		for _, dir := range []string{c.Worktree, c.Repos[0].Worktree} {
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("%s was kept: %v", dir, err)
			}
		}
	})
}

func TestCleanupKeepsLockedWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	app, lib := gitRepo(t), gitRepo(t)
	e, c := twoRepos(t, app, lib, "true", "all")
	gitT(t, lib, "worktree", "lock", c.Repos[0].Worktree)
	wantTogether(t, e, c, 1, "locked")
	gitT(t, lib, "worktree", "unlock", c.Repos[0].Worktree)
	gitT(t, app, "worktree", "lock", c.Worktree)
	wantTogether(t, e, c, 0, "locked")
}

// A removal can still fail after the checks pass. The rest must then stay.
func TestCleanupStopsAfterFailedRemoval(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	e, c := twoRepos(t, gitRepo(t), gitRepo(t), "true", "all")
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "git"), []byte(`#!/bin/sh
case "$1 $2" in "worktree remove") echo refused >&2; exit 1;; esac
exec `+git+` "$@"
`), 0o755))
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+path)
	plan, err := e.Cleanup(t.Context(), c.RunID, true)
	must(t, err)
	if !strings.Contains(plan[0].Decision, "refused") || plan[1].Decision != "keep: another worktree of this branch was kept" {
		t.Fatalf("%+v", plan)
	}
}

// The warning has to name the worktree with the changes, not the clean one.
func TestKeepingWorktreeWarning(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	e, fl := setupProject(t, `
repos:
  lib: {path: `+gitRepo(t)+`, write: true}
agents: {sh: {harness: sh}}
harnesses:
  sh: {command: [sh, -c, 'touch "$MOLA_REPO_LIB/new"']}
`, `
steps:
  attempts:
    parallel: {count: 2, agent: sh, prompt: hi, workdir: `+gitRepo(t)+`, worktree: true, repos: [lib], select: best, score: 'echo $MOLA_BRANCH_INDEX'}
`)
	var log bytes.Buffer
	e.Log = slog.New(slog.NewTextHandler(&log, nil))
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	var kept []string
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.Contains(line, "keeping worktree") {
			kept = append(kept, line)
		}
	}
	if len(kept) != 1 || !strings.Contains(kept[0], "attempts-0.lib state=dirty") {
		t.Fatalf("%q", kept)
	}
}

// Failed runs keep their worktrees, so a setup that can't work must fail
// before creating any.
func TestRepoSetupFailsBeforeWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	app, plain, empty := gitRepo(t), t.TempDir(), t.TempDir()
	gitT(t, empty, "init", "-q")
	release := filepath.Join(t.TempDir(), "release")
	gitT(t, app, "worktree", "add", "-q", "-b", "release", release)
	gitT(t, release, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "only on release")
	for path, want := range map[string]string{
		plain:                        "not a git repository",
		empty:                        "HEAD",
		filepath.Join(plain, "gone"): "is not a directory",
		release:                      "another worktree of the main workdir's repository",
	} {
		e, fl := setupProject(t, `
repos:
  x: {path: `+path+`, write: true}
agents: {dry: {harness: echo}}
`, `
steps:
  s: {parallel: {count: 3, agent: dry, prompt: hi, workdir: `+app+`, worktree: true, repos: [x]}}
`)
		r, _ := runFlow(t, e, fl, nil)
		if r.Status != store.StatusFailed || !strings.Contains(r.Error, "repo x: ") || !strings.Contains(r.Error, want) {
			t.Errorf("%s: %s %q", want, r.Status, r.Error)
		}
		if b := gitT(t, app, "branch", "--list", "mola/*"); b != "" {
			t.Errorf("%s: created %s", want, b)
			for _, name := range strings.Fields(strings.ReplaceAll(b, "+", "")) {
				gitT(t, app, "update-ref", "-d", "refs/heads/"+name)
			}
		}
	}
}

// A repo inside the main workdir's Git repository must use the branch's main
// worktree, even if the two paths are in different worktrees of it. A second
// step on the winner is one such case.
func TestRepoSharesLinkedWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	app := gitRepo(t, "vendor/inner/x")
	linked := filepath.Join(t.TempDir(), "linked")
	gitT(t, app, "worktree", "add", "-q", "-b", "feature", linked)
	e, fl := setupProject(t, `
repos:
  inner: {path: `+filepath.Join(app, "vendor", "inner")+`, write: true}
agents: {sh: {harness: sh}}
harnesses:
  sh: {command: [sh, -ec, 'read p || true; test "$MOLA_REPO_INNER" -ef vendor/inner; cat vendor/inner/x; if test "$p" = first; then echo improved > vendor/inner/x; git -c user.name=t -c user.email=t@t commit -qam improve; fi']}
`, `
steps:
  a:
    parallel: {count: 1, agent: sh, prompt: first, workdir: `+linked+`, worktree: true, repos: [inner], select: vote}
    next: b
  b:
    parallel: {count: 2, agent: sh, prompt: second, workdir: '{{ .Steps.a.WinnerWorkdir }}', worktree: true, repos: [inner], select: vote}
`)
	r, steps := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	if steps[1].Output != "improved\n" {
		t.Errorf("b read %q", steps[1].Output)
	}
	cs, err := e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	for _, c := range cs {
		if len(c.Repos) != 0 {
			t.Errorf("split into %+v", c.Repos)
		}
	}
}

// A fingerprint follows the repos an agent or scorer uses. Without any, it
// must stay what it was before repos existed, or saved history stops matching.
func TestRepoFingerprints(t *testing.T) {
	repos := func(lib, sdk config.Repo) *Engine {
		return &Engine{Project: &config.Project{Repos: map[string]config.Repo{"lib": lib, "sdk": sdk}}}
	}
	base := repos(config.Repo{Path: "/lib"}, config.Repo{Path: "/sdk"})
	moved := repos(config.Repo{Path: "/lib"}, config.Repo{Path: "/sdk2"})
	writable := repos(config.Repo{Path: "/lib"}, config.Repo{Path: "/sdk", Write: true})

	agent := config.Agent{Harness: "claude-code", Model: "m", Args: []string{"-x"}}
	const oldAgent = "23dc12445c154a577bd779e5493ccbd3db0a75b5f4c2a325a89d9aa9284e51c1"
	if got := base.agentHash(agent); got != oldAgent {
		t.Errorf("agent without repos: %s", got)
	}
	with := func(e *Engine, repo string) string {
		a := agent
		a.Repos = []string{repo}
		return e.agentHash(a)
	}
	if with(base, "sdk") == with(moved, "sdk") || with(base, "sdk") == with(writable, "sdk") {
		t.Error("agent hash ignores its repo's path or access")
	}
	if with(base, "lib") != with(moved, "lib") {
		t.Error("agent hash depends on another agent's repo")
	}

	score := func(e *Engine, cmd string) string {
		h, err := e.evaluatorHash(&config.Parallel{Score: cmd, Verify: "go test ./..."})
		must(t, err)
		return h
	}
	const oldScore = "1f9db5d035381a529dbb2cfbbb459c8f186253e8184becc3415b6a62e0669c3e"
	if got := score(base, "./score"); got != oldScore {
		t.Errorf("score without repos: %s", got)
	}
	for _, cmd := range []string{"{{ .Repos.sdk }}/score", `$MOLA_REPO_SDK/score`, `{{ index .Repos "sdk" }}/score`} {
		if score(base, cmd) == score(moved, cmd) {
			t.Errorf("%s: hash ignores the repo's path", cmd)
		}
	}
	for _, cmd := range []string{"{{ .Repos.lib }}/score", "$MOLA_REPO_LIB/score", "./sdk/score"} {
		if score(base, cmd) != score(moved, cmd) {
			t.Errorf("%s: hash depends on an unused repo", cmd)
		}
	}
}
