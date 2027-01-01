package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// deliverFlow builds in a worktree and accepts what is there. The step late runs
// between the review and that.
const deliverFlow = `
start: begin
steps:
  begin: {shell: git rev-parse HEAD, next: build}
  build:
    parallel: {select: all, worktree: true, agent: a, branches: [{prompt: 'RUN: {{ .Event.build }}'}]}
    next: review
  review:
    agent: a
    workdir: '{{ .Steps.build.WinnerWorkdir }}'
    output: review
    review_base: '{{ .Steps.begin.Output }}'
    prompt: "Look for bugs.\nRUN: {{ .Event.review }}"
    next: late
  late: {shell: '{{ .Event.late }}', next: accept}
  accept: {accept: {checks: [tests], review: review, workdir: '{{ .Steps.build.WinnerWorkdir }}'}}
`

const ticketTrigger = "trigger: {type: ticket}\nlimits: {objective_fields: [issue], max_objective_runs: 9}\n"

// delivering is a project whose origin is a repository on this computer. Its
// other clone is somebody else's.
type delivering struct {
	*testing.T
	e                  *Engine
	fl                 *config.Flow
	dir, origin, other string
}

func ownSettings(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.yaml")
	must(t, os.WriteFile(path, []byte(text), 0o600))
	t.Setenv("MOLA_SETTINGS", path)
	return path
}

func newDelivering(t *testing.T, deliver, flow string) *delivering {
	t.Helper()
	ownSettings(t, "autonomy: {deliver: "+deliver+"}\n")
	yaml := acceptedYAML
	if strings.Contains(flow, "type: ticket") {
		yaml += "routes: [{match: {}, flow: f}]\n"
	}
	e, fl := commits(t, yaml, flow)
	tmp := t.TempDir()
	d := &delivering{T: t, e: e, fl: fl, dir: e.Project.Dir, origin: filepath.Join(tmp, "o", "r.git"), other: filepath.Join(tmp, "other")}
	gitT(t, tmp, "init", "-q", "--bare", "-b", "main", d.origin)
	gitT(t, d.dir, "remote", "add", "origin", d.origin)
	gitT(t, d.dir, "push", "-q", "origin", "main")
	gitT(t, tmp, "clone", "-q", d.origin, d.other)
	return d
}

func (d *delivering) git(args ...string) string {
	d.Helper()
	return strings.TrimSpace(gitT(d.T, d.dir, args...))
}

// before runs shell code in the project's checkout as if it were an hour ago.
func (d *delivering) before(code string) string {
	d.Helper()
	cmd := exec.Command("sh", "-ec", code)
	cmd.Dir = d.dir
	cmd.Env = append(os.Environ(), fmt.Sprintf("GIT_COMMITTER_DATE=%d +0000", time.Now().Add(-time.Hour).Unix()))
	out, err := cmd.CombinedOutput()
	if err != nil {
		d.Fatalf("%v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func (d *delivering) refs() string {
	d.Helper()
	return gitT(d.T, d.origin, "for-each-ref", "--format=%(refname) %(objectname)")
}

func (d *delivering) run(ev map[string]any) (*store.Run, Acceptance) {
	d.Helper()
	r, a := accepting(d.T, d.e, d.fl, ev)
	if !a.Accepted {
		d.Fatalf("%+v", a)
	}
	return r, a
}

// elsewhere is shell code with which somebody else pushes a file.
func (d *delivering) elsewhere(file, text string) string {
	return "cd " + d.other + " && echo " + text + " >" + file + " && git add . && git -c user.name=o -c user.email=o@o commit -qm theirs && git push -q origin main"
}

// onMerge runs shell code as the check of the merge with what somebody else has
// pushed. The check of the work itself comes before and does nothing.
func (d *delivering) onMerge(code string) {
	c := d.e.Project.Checks["tests"]
	c.Run = "case $MOLA_WORKDIR in *-merged) " + code + ";; esac"
	d.e.Project.Checks["tests"] = c
}

func reviewSince(base string) string {
	return strings.Replace(deliverFlow, "'{{ .Steps.begin.Output }}'", base, 1)
}

func TestMerge(t *testing.T) {
	d := newDelivering(t, "merge", deliverFlow)
	base := d.git("rev-parse", "HEAD")
	hook := filepath.Join(d.dir, ".git", "hooks", "pre-push")
	must(t, os.WriteFile(hook, []byte("#!/bin/sh\npwd -P >"+filepath.Join(d.other, "hook")+"\ncat >/dev/null\n"), 0o755))
	d.git("tag", "-a", "-m", "x", "mine")
	d.git("config", "push.followTags", "true")
	r, a := d.run(work("echo 4 >>a.go; git commit -qam one; echo 5 >>a.go; git commit -qam two; git tag -a -m x theirs", `reply "$(finding low a.go 4 4)"`, "", "own"))
	got := a.Delivery
	if got == nil || got.As != config.DeliverMerge || got.Base != "main" || got.Reason != "" || got.URL != "" || got.Branch != "" {
		t.Fatalf("%+v", got)
	}
	if refs := d.refs(); refs != "refs/heads/main "+got.Commit+"\n" {
		t.Fatal("something else was pushed:", refs)
	}
	if log := d.git("log", "-1", "--format=%P|%ae|%ce|%B", got.Commit); log != base+" "+a.Commit+"|t@t|t@t|Merge Work of flow f ("+r.ID+")\n\nMola run "+r.ID {
		t.Error(log)
	}
	if d.git("rev-parse", got.Commit+"^{tree}") != d.git("rev-parse", a.Commit+"^{tree}") {
		t.Error("what was checked isn't what was pushed")
	}
	real, err := filepath.EvalSymlinks(d.dir)
	must(t, err)
	if at := read(t, d.other, "hook"); strings.TrimSpace(at) != real {
		t.Error("the owner's hook ran in", at)
	}
	if d.git("rev-parse", "HEAD") != base || d.git("symbolic-ref", "HEAD") != "refs/heads/main" {
		t.Error("a run must not move the project's checkout")
	}
	if len(a.Checks) != 2 || a.Left != "Nothing: Mola brings the project's checkout up to date after the run." {
		t.Errorf("%+v", a)
	}
	kept, err := d.e.Store.Acceptance(t.Context(), r.ID)
	if err != nil || kept == nil || kept.Merged != got.Commit || kept.Base != "main" || kept.Ticket != "" || kept.Commit != a.Commit {
		t.Fatalf("%+v %v", kept, err)
	}
}

// Without the setting, Mola doesn't even ask origin.
func TestDeliverNever(t *testing.T) {
	for _, settings := range []string{"", "autonomy: {deliver: never, close: accepted}\n", "autonomy: {deliver: often}\n"} {
		d := newDelivering(t, "merge", deliverFlow)
		must(t, os.WriteFile(os.Getenv("MOLA_SETTINGS"), []byte(settings), 0o600))
		before := d.git("rev-parse", "origin/main")
		r, steps := runFlow(t, d.e, d.fl, work("", "", d.elsewhere("b.go", "x"), ""))
		wantSucceeded(t, r)
		out := steps[len(steps)-1].Output
		if !strings.Contains(out, `"accepted":true`) || strings.Contains(out, "delivery") || strings.Contains(d.refs(), "mola/") || d.git("rev-parse", "origin/main") != before {
			t.Error(settings, out, d.refs())
		}
		if got, err := d.e.Store.Acceptance(t.Context(), r.ID); got != nil || err != nil {
			t.Error(got, err)
		}
	}
}

func TestNothingIsPushed(t *testing.T) {
	token := "ghp_" + strings.Repeat("aB3d", 9)
	inProject := func(d *delivering, code string) string { return "cd " + d.dir + " && " + code }
	for name, c := range map[string]struct {
		flow        string
		prepare     func(d *delivering, ev map[string]any)
		build, want string
	}{
		"the owner's commits": {prepare: func(d *delivering, _ map[string]any) {
			d.git("commit", "-q", "--allow-empty", "-m", "my secret plan")
		}, want: "main has 1 commit that origin doesn't (my secret plan); push them first"},
		// What the reviewers are shown can begin later than the work.
		"a review since origin main": {flow: reviewSince("origin/main"), prepare: func(d *delivering, _ map[string]any) {
			d.git("commit", "-q", "--allow-empty", "-m", "my secret plan")
		}, want: "main has 1 commit that origin doesn't (my secret plan); push them first"},
		"a topic branch": {flow: reviewSince("main"), prepare: func(d *delivering, _ map[string]any) {
			d.git("checkout", "-q", "-b", "topic")
			d.git("commit", "-q", "--allow-empty", "-m", "my secret plan")
		}, want: "the project's checkout is on topic and has 1 commit that main on origin doesn't (my secret plan): switch back to main, or get them into main on origin first"},
		"a merge of the owner's branch": {prepare: func(d *delivering, _ map[string]any) {
			d.git("checkout", "-q", "-b", "wip")
			d.git("commit", "-q", "--allow-empty", "-m", "my secret plan")
			d.git("checkout", "-q", "main")
		}, build: "echo 4 >>a.go; git commit -qam x; git merge -q --no-ff -m y wip", want: "the work has 1 commit that its run didn't make in its own worktree (my secret plan)"},
		// No ref and no worktree is at these any more.
		// Somebody works on while the run goes on.
		"a commit during the run": {prepare: func(d *delivering, ev map[string]any) {
			ev["build"] = "echo 4 >>a.go; git commit -qam x; (cd " + d.dir + "; git commit -q --allow-empty -m 'my secret plan'); git merge -q --no-ff -m y main"
		}, want: "the work has 1 commit that its run didn't make in its own worktree (my secret plan)"},
		"a fast-forward to it": {prepare: func(d *delivering, ev map[string]any) {
			ev["build"] = "(cd " + d.dir + "; git commit -q --allow-empty -m 'my secret plan'); git merge -q main; echo 4 >>a.go; git commit -qam x"
		}, want: "the work has 1 commit that its run didn't make in its own worktree (my secret plan)"},
		"a rebase onto it": {prepare: func(d *delivering, ev map[string]any) {
			ev["build"] = "echo 4 >>a.go; git commit -qam x; (cd " + d.dir + "; git commit -q --allow-empty -m 'my secret plan'); git rebase -q main"
		}, want: "the work has 1 commit that its run didn't make in its own worktree (my secret plan)"},
		"no log": {prepare: func(d *delivering, _ map[string]any) { d.git("config", "core.logAllRefUpdates", "false") },
			want: "the work has 1 commit that its run didn't make in its own worktree (work)"},
		"a commit that was taken back": {prepare: func(d *delivering, ev map[string]any) {
			id := d.before("git commit -q --allow-empty -m 'my secret plan'; git rev-parse HEAD; git reset -q --hard HEAD~1")
			ev["build"] = "echo 4 >>a.go; git commit -qam x; git merge -q --no-ff -m y " + id
		}, want: "the work has 1 commit that its run didn't make in its own worktree (my secret plan)"},
		"an older stash entry": {prepare: func(d *delivering, ev map[string]any) {
			d.before("echo 1 >one; git add one; git stash -q; echo 2 >two; git add two; git stash -q")
			ev["build"] = "echo 4 >>a.go; git commit -qam x; git merge -q --no-ff -m y 'stash@{1}'"
		}, want: "the work has 2 commits that its run didn't make in its own worktree ("},
		"a dropped stash entry": {prepare: func(d *delivering, ev map[string]any) {
			id := d.before("echo 1 >one; git add one; git stash -q; git rev-parse stash; git stash drop -q")
			ev["build"] = "echo 4 >>a.go; git commit -qam x; git merge -q --no-ff -m y " + id
		}, want: "the work has 2 commits that its run didn't make in its own worktree ("},
		"this computer's name": {build: `echo 4 >>a.go; git -c user.email="me@$(hostname)" commit -qam x`, want: "an address with the name of this computer"},
		"submodule":            {build: "git update-index --add --cacheinfo 160000,1234567890123456789012345678901234567890,sub; git commit -qm x; mkdir sub", want: `the submodule "sub"`},
		"a file in LFS":        {build: `printf 'version https://git-lfs.github.com/spec/v1\noid sha256:aa\nsize 1\n' >x.bin; git add .; git commit -qm x`, want: "in Git LFS (a/x.bin b/x.bin)"},
		"token in a file":      {build: "echo " + token + " >x; git add .; git commit -qm x; git rm -q x; echo 4 >>a.go; git commit -qam y", want: "a commit has github-token, in its message or in a/x b/x"},
		"token in a message":   {build: "echo 4 >>a.go; git commit -qam " + token, want: "a commit has github-token"},
		"token in the title":   {prepare: func(_ *delivering, ev map[string]any) { ev["title"] = "Use " + token }, flow: ticketTrigger + deliverFlow, want: "the text of the pull request has github-token"},
		"sensitive file":       {build: "echo x >.env; git add -f .env; git commit -qm x; git rm -q .env; echo 4 >>a.go; git commit -qam y", want: `sensitive path ".env"`},
		"too much":             {build: "head -c 17000000 /dev/zero | tr '\\0' a >big; git add .; git commit -qm x; git rm -q big; echo 4 >>a.go; git commit -qam y", want: "git output exceeds 16 MiB"},
		"workflow":             {build: "mkdir -p .github/workflows; echo x >.github/workflows/ci.yml; git add .; git commit -qm x", want: "GitHub runs a workflow as soon as it is pushed"},
		"action and gone":      {build: "mkdir -p .github/actions; echo x >.github/actions/a; git add .; git commit -qm x; git rm -qr .github; echo 4 >>a.go; git commit -qam y", want: "the commits change .github/actions/a"},
		"new address": {prepare: func(d *delivering, ev map[string]any) {
			ev["late"] = inProject(d, "git remote set-url --push origin "+d.other)
		}, want: "about origin changed during the run"},
		"new program": {prepare: func(d *delivering, ev map[string]any) {
			ev["late"] = inProject(d, "git config remote.origin.receivepack false")
		}, want: "about origin changed during the run"},
		"rewritten address": {prepare: func(d *delivering, ev map[string]any) {
			ev["late"] = inProject(d, "git config url."+d.other+".pushInsteadOf "+d.origin)
		}, want: "about origin changed during the run"},
		"another repository": {prepare: func(d *delivering, _ map[string]any) { d.git("remote", "set-url", "--push", "origin", d.other) }, want: "pushes to another repository than it fetches from"},
		"several addresses": {prepare: func(d *delivering, _ map[string]any) {
			d.git("remote", "set-url", "--add", "--push", "origin", d.origin)
			d.git("remote", "set-url", "--add", "--push", "origin", d.other)
		}, want: "Mola could not read the address of origin"},
		"no origin":        {prepare: func(d *delivering, _ map[string]any) { d.git("remote", "remove", "origin") }, want: "there is no remote origin"},
		"a remote helper":  {prepare: func(d *delivering, _ map[string]any) { d.git("remote", "set-url", "origin", "ext::false") }, want: "a Git remote helper"},
		"a plain server":   {prepare: func(d *delivering, _ map[string]any) { d.git("remote", "set-url", "origin", "http://host.invalid/o/r") }, want: "no such address of origin: http"},
		"project checkout": {flow: acceptedFlow, want: "isn't in a worktree that this run made"},
		"off its branch":   {build: "git checkout -q --detach; echo 4 >>a.go; git commit -qam x", want: "branch"},
		"its own worktree": {flow: strings.ReplaceAll(deliverFlow, "{{ .Steps.build.WinnerWorkdir }}", "../tree"), prepare: func(d *delivering, ev map[string]any) {
			ev["build"] = "git -C " + d.dir + " worktree add -qb mine " + filepath.Join(filepath.Dir(d.dir), "tree") + "; cd " + filepath.Join(filepath.Dir(d.dir), "tree") + "; echo 4 >>a.go; git commit -qam x"
		}, want: "isn't in a worktree that this run made"},
		"no review":         {flow: strings.Replace(deliverFlow, "review: review, ", "", 1), want: "accept names no review"},
		"conflict":          {prepare: func(d *delivering, ev map[string]any) { ev["late"] = d.elsewhere("a.go", "9") }, want: "no merge: it conflicts with main on origin in a.go. no pull request: origin is a directory"},
		"merge driver":      {prepare: func(d *delivering, ev map[string]any) { ev["late"] = inProject(d, "git config merge.x.driver true") }, want: "no merge: the merge drivers in Git's config changed"},
		"checks fail after": {prepare: func(d *delivering, ev map[string]any) { ev["late"] = d.elsewhere("broken", "x") }, want: "in a fresh worktree of the work merged with main from origin, which has nothing that Git ignores: check tests failed: it is broken"},
		"no address of mine": {prepare: func(d *delivering, _ map[string]any) { d.git("config", "--unset", "user.email") },
			build: "echo 4 >>a.go; git -c user.email=x@x commit -qam x", want: "it needs user.name and user.email"},
		"no longer allowed": {prepare: func(d *delivering, ev map[string]any) {
			ev["late"] = d.elsewhere("b.go", "x")
			d.onMerge("echo 'autonomy: {deliver: never}' >" + os.Getenv("MOLA_SETTINGS"))
		}, want: "your settings no longer allow it"},
		"new address while checking": {prepare: func(d *delivering, ev map[string]any) {
			ev["late"] = d.elsewhere("b.go", "x")
			d.onMerge("git -C " + d.dir + " remote set-url --push origin " + d.other)
		}, want: "about origin changed during the run"},
		"ticket changed while checking": {flow: ticketTrigger + deliverFlow, prepare: func(d *delivering, ev map[string]any) {
			ev["late"] = d.elsewhere("b.go", "x")
			file := filepath.Join(d.other, "changed")
			d.e.Settler = &settler{e: d.e, file: file}
			d.onMerge("touch " + file)
		}, want: "ticket t-1: it changed after the claim"},
		"the ticket": {flow: ticketTrigger + deliverFlow, prepare: func(d *delivering, _ map[string]any) { d.e.Settler = &settler{e: d.e, why: "the next stage is test"} }, want: "ticket t-1: the next stage is test"},
	} {
		t.Run(name, func(t *testing.T) {
			flow := c.flow
			if flow == "" {
				flow = deliverFlow
			}
			d := newDelivering(t, "merge", flow)
			d.e.Settler = &settler{e: d.e}
			ev := work(c.build, "", "", "")
			if c.prepare != nil {
				c.prepare(d, ev)
			}
			before := d.refs()
			_, a := d.run(ev)
			if a.Delivery == nil || a.Delivery.As != "" || !strings.Contains(a.Delivery.Reason, c.want) || strings.Contains(a.Delivery.Reason, token) {
				t.Fatalf("%+v, want %s", a.Delivery, c.want)
			}
			after := d.refs()
			if late := ev["late"].(string); strings.Contains(late, "git push") {
				after = strings.ReplaceAll(after, strings.TrimSpace(gitT(t, d.other, "rev-parse", "HEAD")), strings.TrimSpace(gitT(t, d.other, "rev-parse", "HEAD~1")))
			}
			if before != after {
				t.Errorf("pushed all the same:\n%s\n%s", before, after)
			}
			if !strings.Contains(a.Left, "merge commit") && name != "project checkout" {
				t.Error(a.Left)
			}
			if trees := gitT(t, d.dir, "worktree", "list"); strings.Contains(trees, "-merged") {
				t.Error("left behind:", trees)
			}
		})
	}
}

// Somebody else has pushed since the work began. What goes to origin then is
// checked as it is.
func TestMergeChecksTheResult(t *testing.T) {
	d := newDelivering(t, "merge", deliverFlow)
	c := d.e.Project.Checks["tests"]
	c.Run = `echo "$(ls) $MOLA_WORKDIR" >>"$MOLA_RUN_DIR/seen"; touch rubbish`
	d.e.Project.Checks["tests"] = c
	d.git("config", "core.excludesFile", filepath.Join(d.other, "ignore"))
	must(t, os.WriteFile(filepath.Join(d.other, "ignore"), []byte("rubbish\n"), 0o644))
	r, a := d.run(work("", "", d.elsewhere("b.go", "x"), ""))
	if a.Delivery.As != config.DeliverMerge {
		t.Fatalf("%+v", a.Delivery)
	}
	if files := gitT(t, d.origin, "show", "main:a.go", "main:b.go"); files != "1\n2\n3\n4\nx\n" {
		t.Error(files)
	}
	seen := read(t, d.e.Project.Settings.StateDir, "runs", r.ID, "seen")
	if strings.Count(seen, "b.go") != 1 || !strings.Contains(seen, "-merged") {
		t.Error(seen)
	}
	if trees := gitT(t, d.dir, "worktree", "list"); strings.Contains(trees, "-merged") {
		t.Error("left behind:", trees)
	}
}

// wrapReceive puts code after what takes a push on the side of origin.
func (d *delivering) wrapReceive(code string) {
	d.Helper()
	path := filepath.Join(d.TempDir(), "receive")
	must(d.T, os.WriteFile(path, []byte("#!/bin/sh\n"+code+"\n"), 0o755))
	d.git("config", "remote.origin.receivepack", path)
}

func TestPushThatFails(t *testing.T) {
	// It arrived, and only the answer got lost.
	d := newDelivering(t, "merge", deliverFlow)
	d.wrapReceive(`git-receive-pack "$1"; exit 1`)
	if _, a := d.run(work("", "", "", "")); a.Delivery.As != config.DeliverMerge || !strings.Contains(d.refs(), a.Delivery.Commit) {
		t.Fatalf("%+v %s", a.Delivery, d.refs())
	}
	// Nobody can tell.
	d = newDelivering(t, "merge", deliverFlow)
	d.wrapReceive(`git-receive-pack "$1"; mv "$1" "$1.gone"; exit 1`)
	if _, a := d.run(work("", "", "", "")); a.Delivery.As != "" || !strings.Contains(a.Delivery.Reason, "Mola can't tell whether commit") || strings.Contains(a.Delivery.Reason, "pull request") {
		t.Fatalf("%+v", a.Delivery)
	}
	// Somebody was faster. Mola tries only once, and never with force.
	d = newDelivering(t, "merge", deliverFlow)
	must(t, os.WriteFile(filepath.Join(d.dir, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\ncat >/dev/null\nunset GIT_DIR\n"+d.elsewhere("b.go", "x")+"\n"), 0o755))
	_, a := d.run(work("", "", "", ""))
	if a.Delivery.As != "" || !strings.Contains(a.Delivery.Reason, "main moved on origin, or origin refused the push") {
		t.Fatalf("%+v", a.Delivery)
	}
	if log := gitT(t, d.origin, "log", "--format=%s", "main"); log != "theirs\nall\n" {
		t.Error(log)
	}
}

// onGitHub makes origin a repository of a GitHub server, as far as ssh and gh can
// tell. answers are what gh says, by the first words of its arguments.
func (d *delivering) onGitHub(answers map[string]string) (calls func() string) {
	d.Helper()
	bin := d.TempDir()
	for name, code := range map[string]string{
		"ssh": `if [ "$1" = -G ]; then echo "user git"; echo "hostname SSH.GitHub.com"; exit; fi
for last; do :; done
cd "$(dirname "$(dirname "$FAKE_ORIGIN")")" && eval "$last"`,
		"gh": `[ -z "$GH_REPO$GH_DEBUG" ] || exit 9
for a; do printf '%s\n' "$a"; done >>"$FAKE/calls"
case $1 in
auth) f=auth;;
api) f=$(printf '%s' "$4" | tr / _);;
pr) f=pr-$2; [ "$2" != create ] || for a; do [ ! -f "$a" ] || cp "$a" "$FAKE/body"; done;;
esac
[ -f "$FAKE/$f" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
sh "$FAKE/$f"`,
	} {
		must(d.T, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+code+"\n"), 0o755))
	}
	all := map[string]string{"auth": "true", "pr-list": "echo []", "pr-create": "echo Creating >&2; echo https://github.com/o/r/pull/7",
		"repos_o_r_branches_main": `echo '{"protected":false}'`, "repos_o_r_rules_branches_main": "echo []", "repos_o_r": `echo '{"allow_merge_commit":true}'`}
	for name, code := range answers {
		all[name] = code
	}
	for name, code := range all {
		if code != "" {
			must(d.T, os.WriteFile(filepath.Join(bin, name), []byte(code+"\n"), 0o644))
		}
	}
	d.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	d.Setenv("FAKE", bin)
	d.Setenv("FAKE_ORIGIN", d.origin)
	d.Setenv("GH_REPO", "upstream/r")
	d.git("remote", "set-url", "origin", "git@hub:o/r.git")
	return func() string {
		b, _ := os.ReadFile(filepath.Join(bin, "calls"))
		return string(b)
	}
}

func TestPullRequest(t *testing.T) {
	d := newDelivering(t, "pr", ticketTrigger+deliverFlow)
	d.e.Settler = &settler{e: d.e}
	calls := d.onGitHub(nil)
	before := d.refs()
	ev := work("", `reply "$(finding low a.go 4 4)"`, "", "")
	ev["title"], ev["body"] = "Count\nto $(four) `now`", "a private story"
	r, a := d.run(ev)
	branch := "mola/" + r.ID + "/build-0"
	if got := a.Delivery; got.As != config.DeliverPR || got.URL != "https://github.com/o/r/pull/7" || got.Branch != branch || got.Commit != "" || got.Reason != "" {
		t.Fatalf("%+v", got)
	}
	if refs := d.refs(); refs != before+"refs/heads/"+branch+" "+a.Commit+"\n" {
		t.Fatal(refs)
	}
	said := calls()
	for _, want := range []string{"\n--repo\ngithub.com/o/r\n--base\nmain\n--head\n" + branch + "\n--title=Count to $(four) `now` (t-1)\n--body-file\n", "auth\nstatus\n--hostname\ngithub.com\n"} {
		if !strings.Contains(said, want) {
			t.Errorf("no %q in\n%s", want, said)
		}
	}
	if strings.Contains(said, "api\n") {
		t.Error("only a merge needs the rules:", said)
	}
	body := read(t, os.Getenv("FAKE"), "body")
	for _, want := range []string{r.ID, a.Commit, "- `tests`\n", "- low problem (a.go:4)\n", "isn't here on purpose"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in\n%s", want, body)
		}
	}
	if strings.Contains(body, "private story") {
		t.Error(body)
	}
	if want := "Please merge https://github.com/o/r/pull/7 with a merge commit, and pull that into the project's checkout, and accept the work of ticket t-1."; a.Left != want {
		t.Error(a.Left)
	}
	if kept, err := d.e.Store.Acceptance(t.Context(), r.ID); err != nil || kept == nil || kept.Merged != "" {
		t.Errorf("%+v %v", kept, err)
	}
}

func TestPullRequestThatIsThere(t *testing.T) {
	d := newDelivering(t, "pr", deliverFlow)
	calls := d.onGitHub(map[string]string{"pr-create": "exit 1", "pr-list": `echo '[{"url":"https://fork","isCrossRepository":true},{"url":"https://mine","isCrossRepository":false}]'`})
	if _, a := d.run(work("", "", "", "")); a.Delivery.URL != "https://mine" || strings.Contains(calls(), "create") {
		t.Fatalf("%+v\n%s", a.Delivery, calls())
	}
	d = newDelivering(t, "pr", deliverFlow)
	d.onGitHub(map[string]string{"pr-create": "echo no such luck >&2; exit 1"})
	_, a := d.run(work("", "", "", ""))
	if a.Delivery.As != "" || a.Delivery.Branch == "" || !strings.Contains(a.Delivery.Reason, "is on origin, but there is no pull request (gh pr: no such luck)") {
		t.Fatalf("%+v", a.Delivery)
	}
}

// Only a clear yes of GitHub lets Mola merge. Everything else ends in a pull
// request.
func TestMergeOnGitHub(t *testing.T) {
	for name, c := range map[string]struct {
		file, code, want string // want is "" for a merge
	}{
		"no rules":        {"auth", "true", ""},
		"free plan":       {"repos_o_r_rules_branches_main", "echo 'gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)' >&2; exit 1", ""},
		"protected":       {"repos_o_r_branches_main", `echo '{"protected":true}'`, "main is protected"},
		"says nothing":    {"repos_o_r_branches_main", `echo '{}'`, "main is protected on GitHub, or GitHub doesn't say"},
		"branch unknown":  {"repos_o_r_branches_main", "", "can't tell whether main is protected"},
		"rules":           {"repos_o_r_rules_branches_main", `echo '[{"type":"pull_request"}]'`, "main has rules"},
		"no list":         {"repos_o_r_rules_branches_main", "echo null", "main has rules"},
		"other 403":       {"repos_o_r_rules_branches_main", "echo 'gh: Forbidden (HTTP 403)' >&2; exit 1", "can't tell whether main has rules"},
		"only squash":     {"repos_o_r", `echo '{"allow_merge_commit":false}'`, "doesn't allow merge commits"},
		"squash unknown":  {"repos_o_r", `echo '{}'`, "doesn't allow merge commits, or GitHub doesn't say"},
		"not JSON at all": {"repos_o_r", "echo hello", "can't tell whether the repository allows merge commits"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDelivering(t, "merge", deliverFlow)
			calls := d.onGitHub(map[string]string{c.file: c.code})
			before := d.refs()
			_, a := d.run(work("", "", "", ""))
			got := a.Delivery
			if c.want == "" {
				if got.As != config.DeliverMerge || d.refs() != "refs/heads/main "+got.Commit+"\n" {
					t.Fatalf("%+v %s", got, d.refs())
				}
			} else if got.As != config.DeliverPR || got.URL == "" || !strings.Contains(got.Reason, c.want) || !strings.HasPrefix(d.refs(), before) {
				t.Fatalf("%+v %s", got, d.refs())
			}
			if strings.Contains(calls(), "protection") {
				t.Error(calls())
			}
		})
	}
}

func TestMergeThatBecomesAPullRequest(t *testing.T) {
	// A conflict is for the owner, on GitHub.
	d := newDelivering(t, "merge", deliverFlow)
	d.onGitHub(nil)
	_, a := d.run(work("", "", d.elsewhere("a.go", "9"), ""))
	if got := a.Delivery; got.As != config.DeliverPR || !strings.Contains(got.Reason, "conflicts with main on origin in a.go") {
		t.Fatalf("%+v", got)
	}
	// Work that fails its checks is not.
	d = newDelivering(t, "merge", deliverFlow)
	calls := d.onGitHub(nil)
	_, a = d.run(work("", "", d.elsewhere("broken", "x"), ""))
	if got := a.Delivery; got.As != "" || !strings.Contains(got.Reason, "in a fresh worktree") || strings.Contains(calls(), "create") || strings.Contains(d.refs(), "mola/") {
		t.Fatalf("%+v", got)
	}
	// Nor does anything go to a server that gh isn't signed in to.
	d = newDelivering(t, "merge", deliverFlow)
	calls = d.onGitHub(map[string]string{"auth": "echo not logged in >&2; exit 1"})
	before := d.refs()
	_, a = d.run(work("", "", "", ""))
	if got := a.Delivery; got.As != "" || !strings.Contains(got.Reason, "that isn't so for github.com") || strings.Contains(calls(), "api\n") || d.refs() != before {
		t.Fatalf("%+v\n%s", got, calls())
	}
	// The owner has changed their mind meanwhile.
	d = newDelivering(t, "merge", deliverFlow)
	d.onGitHub(map[string]string{"repos_o_r": `echo '{"allow_merge_commit":false}'; echo 'autonomy: {deliver: never}' >` + os.Getenv("MOLA_SETTINGS")})
	before = d.refs()
	_, a = d.run(work("", "", "", ""))
	if got := a.Delivery; got.As != "" || !strings.Contains(got.Reason, "no longer allow it") || d.refs() != before {
		t.Fatalf("%+v", got)
	}
}

// A push that was made must be on record, also if the run is stopped. Otherwise
// the checkout stays behind, and the ticket is done a second time.
func TestDeliveryOfAStoppedRun(t *testing.T) {
	for _, limit := range []time.Duration{0, 6 * time.Second, 30 * time.Second, 2 * time.Minute} {
		name := "max_duration " + limit.String() // 0 is a stop instead
		d := newDelivering(t, "merge", ticketTrigger+deliverFlow)
		s := &settler{e: d.e}
		d.e.Settler = s
		d.wrapReceive(`git-receive-pack "$1"; touch "` + d.other + `/pushed"; sleep 300`)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if limit == 0 {
			go waitFor(ctx, filepath.Join(d.other, "pushed"), cancel)
		}
		d.fl.Limits.MaxDuration = config.Duration(limit)
		r, err := d.e.Run(ctx, d.fl, eventOf(work("", "", "", "")))
		if _, early := os.Stat(filepath.Join(d.other, "pushed")); early != nil && limit > 0 && limit < 2*time.Minute {
			continue // a busy machine didn't get as far as the push
		}
		if err != nil || r.Status != store.StatusSucceeded || r.Error != "" {
			t.Fatal(name, r, err)
		}
		_, step, out, err := d.e.Store.AcceptStep(t.Context(), r.ID)
		must(t, err)
		a, ok := ParseAcceptance(out)
		if !ok || step == "" || a.Delivery == nil || a.Delivery.As != config.DeliverMerge || !strings.Contains(d.refs(), a.Delivery.Commit) {
			t.Fatalf("%s: %s %+v\n%s", name, out, a.Delivery, d.refs())
		}
		pending, err := d.e.Store.PendingAcceptances(t.Context())
		if err != nil || len(pending) != 1 || pending[0].Merged != a.Delivery.Commit || pending[0].Base != "main" || pending[0].Ticket != "t-1" || len(s.calls) != 1 {
			t.Fatal(name, pending, s.calls, err)
		}
		if limit > 0 {
			return
		}
	}
}

// Origin can still be at a push that Mola gave up on.
func TestPushThatMayArrive(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		d := newDelivering(t, "merge", ticketTrigger+deliverFlow)
		d.e.Settler = &settler{e: d.e}
		calls := d.onGitHub(nil)
		// It never answers, and nothing shows yet.
		d.wrapReceive(`touch "` + d.other + `/pushing"; sleep 60`)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if stopped {
			go waitFor(ctx, filepath.Join(d.other, "pushing"), cancel)
		} else {
			d.fl.Step("accept").Timeout = config.Duration(10 * time.Second)
		}
		r, err := d.e.Run(ctx, d.fl, eventOf(work("", "", "", "")))
		if want := map[bool]string{false: store.StatusSucceeded, true: store.StatusFailed}[stopped]; err != nil || r.Status != want {
			t.Fatal(r, err)
		}
		_, _, out, err := d.e.Store.AcceptStep(t.Context(), r.ID)
		must(t, err)
		a, _ := ParseAcceptance(out)
		if got := a.Delivery; got == nil || got.As != "" || got.Commit == "" || !strings.Contains(got.Reason, "can still arrive: look at main on origin") {
			t.Fatalf("%s %+v", out, a.Delivery)
		}
		if strings.Contains(calls(), "pr\n") {
			t.Error("a pull request for work that may be merged:", calls())
		}
		if !strings.Contains(a.Left, "Please pull if main on origin has commit") {
			t.Error(a.Left)
		}
		got, err := d.e.Store.Acceptance(t.Context(), r.ID)
		if err != nil || got == nil || got.Merged != a.Delivery.Commit || got.Base != "main" || got.State != store.AcceptancePending {
			t.Fatal(got, err)
		}
	}
}

// What is known about a push before it is made is all that remains if Mola is
// killed then. A push that origin refuses leaves nothing.
func TestPushIsWrittenDownFirst(t *testing.T) {
	t.Run("ticket", func(t *testing.T) { writtenDownFirst(t, ticketTrigger+deliverFlow, "t-1") })
	t.Run("no ticket", func(t *testing.T) { writtenDownFirst(t, deliverFlow, "") })
}

func writtenDownFirst(t *testing.T, flow, ticket string) {
	d := newDelivering(t, "merge", flow)
	d.e.Settler = &settler{e: d.e}
	copied := filepath.Join(d.other, "db")
	db := filepath.Join(d.e.Project.Settings.StateDir, "mola.db")
	d.wrapReceive(`cp "` + db + `" "` + copied + `"; cp "` + db + `-wal" "` + copied + `-wal"; exit 1`)
	r, _ := d.run(work("", "", "", ""))
	then, err := store.Open(copied)
	must(t, err)
	defer then.Close()
	got, err := then.Acceptance(t.Context(), r.ID)
	if err != nil || got == nil || got.Merged == "" || got.Base != "main" || got.Ticket != ticket {
		t.Fatal(got, err)
	}
	if pending, err := then.PendingAcceptances(t.Context()); err != nil || len(pending) != 0 {
		t.Error("the run still goes on:", pending, err)
	}
	if got, err = d.e.Store.Acceptance(t.Context(), r.ID); err != nil || (got == nil) != (ticket == "") || got != nil && got.Merged != "" {
		t.Error(got, err)
	}
}

// Somebody pushed a commit with a key in it, and takes it back while Mola checks
// the merge with it. The merge would still be a fast-forward.
func TestMergeBringsNothingBack(t *testing.T) {
	d := newDelivering(t, "merge", deliverFlow)
	d.onMerge("git -C " + d.origin + " update-ref refs/heads/main refs/heads/main~1")
	before := d.refs()
	_, a := d.run(work("", "", d.elsewhere("b.go", "x"), ""))
	if a.Delivery.As != "" || !strings.Contains(a.Delivery.Reason, "main moved on origin while Mola checked the merge") || d.refs() != before {
		t.Fatalf("%+v\n%s", a.Delivery, d.refs())
	}
	// So would a pull request, if the work has it.
	d = newDelivering(t, "merge", deliverFlow)
	d.onGitHub(nil)
	d.onMerge("git -C " + d.origin + " update-ref refs/heads/main refs/heads/main~2")
	build := "(" + d.elsewhere("b.go", "ghp_"+strings.Repeat("aB3d", 9)) + "); git fetch -q " + d.origin + " main; git merge -q FETCH_HEAD; echo 4 >>a.go; git commit -qam x"
	_, a = d.run(work(build, "", d.elsewhere("c.go", "x"), ""))
	if a.Delivery.As != "" || !strings.Contains(a.Delivery.Reason, "1 commit that its run didn't make in its own worktree (theirs)") || strings.Contains(d.refs(), "mola/") {
		t.Fatalf("%+v\n%s", a.Delivery, d.refs())
	}
}

func TestPullRequestNeedsAnAddress(t *testing.T) {
	d := newDelivering(t, "pr", deliverFlow)
	d.onGitHub(nil)
	d.git("config", "--unset", "user.email")
	before := d.refs()
	_, a := d.run(work("echo 4 >>a.go; git -c user.email=x@x commit -qam x", "", "", ""))
	if a.Delivery.As != "" || !strings.Contains(a.Delivery.Reason, "it needs user.name and user.email") || d.refs() != before {
		t.Fatalf("%+v\n%s", a.Delivery, d.refs())
	}
}

// A step can work on in a worktree of its own that starts from an earlier one.
func TestMergeFromASecondWorktree(t *testing.T) {
	flow := strings.Replace(deliverFlow, "    next: review\n", `    next: more
  more:
    parallel: {select: all, worktree: true, agent: a, branches: [{workdir: '{{ .Steps.build.WinnerWorkdir }}', prompt: 'RUN: echo 5 >>a.go; git commit -qam more'}]}
    next: review
`, 1)
	i := strings.Index(flow, "  review:")
	flow = flow[:i] + strings.ReplaceAll(flow[i:], ".Steps.build.WinnerWorkdir", ".Steps.more.WinnerWorkdir")
	d := newDelivering(t, "merge", flow)
	if _, a := d.run(work("", "", "", "")); a.Delivery.As != config.DeliverMerge || gitT(t, d.origin, "show", "main:a.go") != "1\n2\n3\n4\n5\n" {
		t.Fatalf("%+v", a.Delivery)
	}
}

func TestTwoDeliveriesAtOnce(t *testing.T) {
	d := newDelivering(t, "merge", deliverFlow)
	d.wrapReceive(`sleep 1; exec git-receive-pack "$1"`)
	ended := make(chan string, 2)
	for _, name := range []string{"one", "two"} {
		ev := work("echo x >"+name+"; git add .; git commit -qm "+name, "", "", "")
		go func() {
			r, err := d.e.Run(t.Context(), d.fl, eventOf(ev))
			if err != nil {
				ended <- err.Error()
				return
			}
			_, _, out, _ := d.e.Store.AcceptStep(t.Context(), r.ID)
			if a, ok := ParseAcceptance(out); !ok || !a.Delivery.merged() {
				ended <- r.Error + out
				return
			}
			ended <- ""
		}()
	}
	for range 2 {
		if why := <-ended; why != "" {
			t.Error(why)
		}
	}
	if files := gitT(t, d.origin, "ls-tree", "--name-only", "main", "one", "two"); files != "one\ntwo\n" {
		t.Error(files)
	}
}

func TestStoppedWhileAnotherDelivers(t *testing.T) {
	oneDelivery <- struct{}{}
	defer func() { <-oneDelivery }()
	d := newDelivering(t, "merge", deliverFlow)
	d.fl.Limits.MaxDuration = config.Duration(3 * time.Second)
	before, began := d.refs(), time.Now()
	r, err := d.e.Run(t.Context(), d.fl, eventOf(work("", "", "", "")))
	if err != nil || r.Status == store.StatusSucceeded || time.Since(began) > 20*time.Second || d.refs() != before {
		t.Fatal(r, err, time.Since(began))
	}
}

func TestPlaceOf(t *testing.T) {
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\ncase $2 in\n*hub) echo hostname github.com;;\n*nothing) ;;\n*) echo \"hostname ${2#*@}\";;\nesac\n"), 0o755))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for address, want := range map[string]place{
		"https://GitHub.com/o/r.git":           {host: "github.com", repo: "o/r"},
		"https://x:pw@github.com/o/r/":         {host: "github.com", repo: "o/r"},
		"git@hub:o/r.git":                      {host: "github.com", repo: "o/r"},
		"hub:o/r":                              {host: "github.com", repo: "o/r"},
		"ssh://git@ssh.github.com:443/o/r.git": {host: "github.com", repo: "o/r"},
		"/srv/r.git":                           {dir: "/srv/r.git"},
		"../r.git":                             {dir: "/top/r.git"},
		"file:///srv/r.git":                    {dir: "/srv/r.git"},
		"./a:b":                                {dir: "/top/p/a:b"},
	} {
		if got, err := placeOf(t.Context(), "/top/p", address); err != nil || got != want {
			t.Errorf("%s: %+v %v", address, got, err)
		}
	}
	for _, address := range []string{"", "http://github.com/o/r", "https://github.com:8443/o/r", "git://github.com/o/r", "ext::sh -c x", "-oProxyCommand=x:o/r", "nothing:o/r", "file://server/r"} {
		if got, err := placeOf(t.Context(), "/top/p", address); err == nil {
			t.Errorf("%s: %+v", address, got)
		}
	}
	if _, err := placeOf(t.Context(), "/", "http://me:hunter2@x/y"); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Error(err)
	}
	for _, repo := range []string{"", "r", "o/r/x", "-o/r", "../r", "o/r?x"} {
		if _, err := newGitHub(t.Context(), place{host: "github.com", repo: repo}, t.TempDir(), 0); err == nil || !strings.Contains(err.Error(), "no repository on GitHub") {
			t.Error(repo, err)
		}
	}
}

// With one branch there is nothing to choose, and the output stays a list.
func TestSingleBranchWins(t *testing.T) {
	d := newDelivering(t, "never", deliverFlow+"  # x\n")
	r, _ := d.run(work("", "", "", ""))
	list, err := d.e.Store.RunCandidates(t.Context(), r.ID)
	must(t, err)
	if len(list) != 1 || !list[0].Winner {
		t.Fatalf("%+v", list)
	}
	_, steps, err := d.e.Store.GetRun(t.Context(), r.ID)
	must(t, err)
	if i := slices.IndexFunc(steps, func(s store.StepRecord) bool { return s.Step == "build" }); !strings.HasPrefix(steps[i].Output, `[{"index":0,`) {
		t.Error(steps[i].Output)
	}
}

// While an agent works, nobody may touch the checkout that Mola compares.
func TestARunHoldsTheLock(t *testing.T) {
	d := newDelivering(t, "never", deliverFlow)
	inside, goOn := filepath.Join(d.other, "inside"), filepath.Join(d.other, "go")
	done := make(chan error, 1)
	go func() {
		_, err := d.e.Run(t.Context(), d.fl, eventOf(work("", "", "touch "+inside+"; while [ ! -e "+goOn+" ]; do sleep 0.05; done", "")))
		done <- err
	}()
	waitFor(t.Context(), inside, func() {
		if alone, err := WithoutRuns(d.e.Project.Settings.StateDir, func() error { return nil }); alone || err != nil {
			t.Error(alone, err)
		}
	})
	must(t, os.WriteFile(goOn, nil, 0o600))
	must(t, <-done)
}

func TestRunLock(t *testing.T) {
	state := t.TempDir()
	called := false
	do := func() error { called = true; return nil }
	one, err := holdRunLock(t.Context(), state)
	must(t, err)
	two, err := holdRunLock(t.Context(), state)
	must(t, err)
	one.Close()
	if alone, err := WithoutRuns(state, do); alone || called || err != nil {
		t.Fatal(alone, called, err)
	}
	two.Close()
	alone, err := WithoutRuns(state, func() error {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := holdRunLock(ctx, state); err == nil {
			t.Error("a run started meanwhile")
		}
		return do()
	})
	if !alone || !called || err != nil {
		t.Fatal(alone, called, err)
	}
}
