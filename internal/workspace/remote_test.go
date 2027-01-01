package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mlloyd5/mola/internal/secret"
)

// A remote's ref can be left over from commits that are long gone.
func TestInHistory(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	head, err := Head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	gone := strings.Repeat("1", len(head))
	refs := filepath.Join(repo, ".git", "refs", "remotes", "origin")
	if err := errors.Join(os.MkdirAll(refs, 0o755), os.WriteFile(filepath.Join(refs, "old"), []byte(gone+"\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	tips, err := Tips(ctx, repo)
	if err != nil || !slices.Contains(tips, head) || !slices.Contains(tips, gone) {
		t.Fatal(tips, err)
	}
	if old, err := InHistory(ctx, repo, head, tips); err != nil || !old {
		t.Error(old, err)
	}
	if old, err := InHistory(ctx, repo, head, []string{gone}); err != nil || old {
		t.Error(old, err)
	}
}

// All that is on the branch in the end was made in the worktree, in every way that
// Git has. What others made is not, whatever brought it here.
func TestForeign(t *testing.T) {
	const c = `c() { echo "$1" >>"$2"; git add .; git commit -qm "$1"; }; `
	const mine = c + "(cd ../p; echo x >mine; git add mine; git commit -qm mine); "
	for name, tc := range map[string]struct{ code, want string }{
		"commit and amend":  {code: c + "c 1 a; git commit -q --amend -m 2; c 3 b"},
		"another branch":    {code: c + "git checkout -q -b side; c 1 a; c 2 b; git checkout -q -; git merge -q side"},
		"a merge":           {code: c + "git checkout -q -b side; c 1 a; git checkout -q -; c 2 b; git merge -q --no-ff -m m side"},
		"a solved conflict": {code: c + "git checkout -q -b side; c 1 a; git checkout -q -; c 2 a; git merge -q side || c 3 a"},
		"an octopus":        {code: c + "git branch s; git branch r; c 1 a; git checkout -q s; c 2 b; git checkout -q r; c 3 c; git merge -q -m m s work"},
		"revert":            {code: c + "c 1 a; git revert --no-edit HEAD"},
		"cherry-pick":       {code: c + "git checkout -q -b side; c 1 a; c 2 a; git checkout -q -; c 3 b; git cherry-pick side~1 side"},
		"am":                {code: c + "c 1 a; c 2 a; git format-patch -q -2 --stdout >../x; git reset -q --hard HEAD~2; c 3 b; git am -q ../x"},
		"rebase":            {code: c + "git checkout -q -b side; c 1 a; c 2 a; git checkout -q work; c 3 b; git checkout -q side; git rebase -q work"},
		"rebase by patches": {code: c + "git checkout -q -b side; c 1 a; c 2 a; git checkout -q work; c 3 b; git checkout -q side; git rebase -q --apply work"},
		"rebase by pull":    {code: c + "git checkout -q -b side; c 1 a; c 2 a; git checkout -q work; c 3 b; git checkout -q side; git pull -q --rebase . work"},
		"picked, solved":    {code: c + "git checkout -q -b side; c 1 a; git checkout -q -; c 2 a; git cherry-pick side || { echo 3 >a; git add a; git -c core.editor=true cherry-pick --continue; }"},
		"squash and reword": {code: c + "c 1 a; c 2 a; c 3 a; GIT_EDITOR=true GIT_SEQUENCE_EDITOR='f() { printf \"reword %s\\nsquash %s\\nfixup %s\\n\" $(git rev-list --reverse HEAD~3..HEAD@{0}) >$1; }; f' git rebase -q -i HEAD~3"},

		"merged":           {code: mine + "c 1 a; git merge -q --no-ff -m m main", want: "mine"},
		"fast-forward":     {code: mine + "git merge -q main; c 1 a", want: "mine"},
		"pulled":           {code: mine + "git pull -q --ff-only ../p main; c 1 a", want: "mine"},
		"rebased onto":     {code: "c() { :; }; " + mine + "echo 1 >a; git add a; git commit -qm 1; git rebase -q main", want: "mine"},
		"picked with --ff": {code: mine + "git cherry-pick --ff main; c 1 a", want: "mine"},
		"reset to":         {code: mine + "git reset -q --hard main; c 1 a", want: "mine"},
		"branch moved":     {code: mine + "git update-ref HEAD main; git reset -q --hard; c 1 a", want: "mine"},
		"pulled, rebased":  {code: "c() { :; }; " + mine + "echo 1 >a; git add a; git commit -qm 1; git pull -q --rebase ../p main", want: "mine"},
		"stashed there":    {code: c + "(cd ../p; echo x >mine; git add mine; git stash -q); c 1 a; git merge -q --no-ff -m m stash", want: "WIP on main: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			sh := func(at, code string) string {
				t.Helper()
				cmd := exec.Command("sh", "-ec", code)
				cmd.Dir, cmd.Env = filepath.Join(dir, at), append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				return strings.TrimSpace(string(out))
			}
			sh("", "git init -q -b main p; cd p; git config user.name t; git config user.email t@t; echo 0 >0; git add .; git commit -qm base; git worktree add -q -b work ../w")
			base := sh("p", "git rev-parse HEAD")
			sh("w", tc.code)
			n, subjects, err := Foreign(t.Context(), filepath.Join(dir, "p"), base, sh("w", "git rev-parse HEAD"), []string{filepath.Join(dir, "w")})
			if got := strings.Join(subjects, "; "); err != nil || (n > 0) != (tc.want != "") || !strings.Contains(got, tc.want) {
				t.Errorf("%d %q %v, want %q\n%s", n, got, err, tc.want, sh("w", "git log -g --format='%h %gs'"))
			}
		})
	}
}

func TestUnpushed(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	want := func(want string) {
		t.Helper()
		if got, err := Unpushed(ctx, repo); err != nil || got != want {
			t.Fatalf("%q %v, want %q", got, err, want)
		}
	}
	want("") // no origin
	run(t, repo, "branch", "-M", "trunk")
	origin := filepath.Join(t.TempDir(), "o.git")
	run(t, repo, "init", "-q", "--bare", "-b", "trunk", origin)
	run(t, repo, "remote", "add", "origin", origin)
	want("") // nothing is known of it
	run(t, repo, "push", "-q", "origin", "trunk")
	want("")
	for _, name := range []string{"1", "2", "3", "4", "5", "6"} {
		run(t, repo, "commit", "-q", "--allow-empty", "-m", name)
	}
	want("trunk has 6 commits that origin doesn't (6; 5; 4; 3; 2; …); push them first")
	// On another branch, it is still origin's default branch that counts, and
	// pushing the other one would change nothing.
	run(t, repo, "push", "-q", "origin", "trunk")
	run(t, repo, "checkout", "-q", "-b", "mine")
	want("")
	run(t, repo, "commit", "-q", "--allow-empty", "-m", "WIP")
	const mine = "the project's checkout is on mine and has 1 commit that trunk on origin doesn't (WIP): switch back to trunk, or get them into trunk on origin first"
	want(mine)
	run(t, repo, "push", "-q", "origin", "mine")
	run(t, repo, "remote", "set-head", "origin", "trunk")
	want(mine)
	run(t, repo, "checkout", "-q", "--detach")
	want(strings.Replace(mine, "is on mine", "is on no Git branch", 1))
	// Without a word from origin, main is the likely one.
	run(t, repo, "remote", "set-head", "origin", "-d")
	run(t, repo, "push", "-q", "origin", "trunk:refs/heads/main")
	want(strings.NewReplacer("is on mine", "is on no Git branch", "trunk", "main").Replace(mine))
}

// A merge commit can have what none of its parents has.
func TestCheckOutgoingReadsMerges(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	base, err := Head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	run(t, repo, "checkout", "-q", "-b", "side")
	write(t, repo, "side", "x")
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-qm", "side")
	run(t, repo, "checkout", "-q", "-b", "work", base)
	write(t, repo, "work", "x")
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-qm", "work")
	scan := secret.New(nil, nil)
	run(t, repo, "merge", "-q", "--no-ff", "--no-commit", "side")
	write(t, repo, "evil", "ghp_"+strings.Repeat("aB3d", 9))
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-qm", "merge")
	// What Git shows of a merge depends on the owner's config.
	run(t, repo, "config", "log.diffMerges", "off")
	run(t, repo, "config", "log.showSignature", "true")
	if _, err := CheckOutgoing(ctx, repo, base, "HEAD", scan); err == nil || !strings.Contains(err.Error(), "github-token") || !strings.HasSuffix(err.Error(), "in a/evil b/evil") {
		t.Fatal(err)
	}
	if names, err := CheckOutgoing(ctx, repo, base, "HEAD~1", scan); err != nil || strings.Join(names, ",") != "work" {
		t.Fatal(names, err)
	}
	write(t, repo, "evil", "x")
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-q", "--amend", "-m", "merge")
	if names, err := CheckOutgoing(ctx, repo, base, "HEAD", scan); err != nil || !slices.Contains(names, "evil") {
		t.Fatal(names, err)
	}
}

func TestNewEnough(t *testing.T) {
	for version, want := range map[string]bool{
		"git version 2.38.0": true, "git version 2.50.1 (Apple Git-155)": true, "git version 3.0.rc1": true,
		"git version 2.37.9": false, "git version 1.99": false, "git version x": false, "": false,
	} {
		if err := newEnough(version); (err == nil) != want {
			t.Error(version, err)
		}
	}
}

// A commit can add tens of thousands of files, and each merge names them twice.
func TestTouchedIsQuick(t *testing.T) {
	var raw strings.Builder
	for i := range 400_000 {
		fmt.Fprintf(&raw, ":000000 100644 0000000 1234567 A\x00some/directory/file%d\x00", i%200_000)
	}
	began := time.Now()
	names, sub := touched(raw.String() + "\n:000000 160000 0000000 1234567 A\x00:odd name\x00")
	if len(names) != 200_001 || sub != ":odd name" {
		t.Fatal(len(names), sub)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatal(took)
	}
}

func TestCheckOutgoingRefusesWhatItCantSee(t *testing.T) {
	const pointer = "version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize 41\n"
	for name, c := range map[string]struct {
		do   func(repo string)
		want string
	}{
		"text about LFS":  {func(repo string) { write(t, repo, "doc", "A pointer:\n"+pointer) }, ""},
		"new pointer":     {func(repo string) { write(t, repo, "new.bin", fmt.Sprintf(pointer, "aa")) }, "a/new.bin b/new.bin"},
		"file to pointer": {func(repo string) { write(t, repo, "plain", fmt.Sprintf(pointer, "aa")) }, "in Git LFS (a/plain"},
		"other content":   {func(repo string) { write(t, repo, "old.bin", fmt.Sprintf(pointer, "bb")) }, "in Git LFS (a/old.bin"},
		"out of LFS":      {func(repo string) { write(t, repo, "old.bin", "text\n") }, ""},
		"submodule": {func(repo string) {
			run(t, repo, "update-index", "--add", "--cacheinfo", "160000,1234567890123456789012345678901234567890,sub2")
		}, `submodule "sub2"`},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, repo := t.Context(), repository(t)
			write(t, repo, "plain", "text\n")
			write(t, repo, "old.bin", fmt.Sprintf(pointer, "aa"))
			run(t, repo, "add", ".")
			run(t, repo, "commit", "-qm", "before")
			c.do(repo)
			if name != "submodule" {
				run(t, repo, "add", ".")
			}
			run(t, repo, "commit", "-qm", "work")
			_, err := CheckOutgoing(ctx, repo, "HEAD~1", "HEAD", secret.New(nil, nil))
			if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Fatal(err)
			}
		})
	}
}

func TestIdentity(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	run(t, repo, "config", "user.name", "Me")
	if own, err := Identity(ctx, repo); err == nil {
		t.Fatal(own)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	mine := "me@" + host
	run(t, repo, "config", "user.email", mine)
	own, err := Identity(ctx, repo)
	if err != nil || !slices.Equal(own, []string{mine, mine}) {
		t.Fatal(own, err)
	}
	if _, err := command(ctx, repo, Git, "commit", "-q", "--allow-empty", "-m", "x"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		own  []string
		want bool
	}{{own, false}, {nil, true}} {
		if got, err := MadeUp(ctx, repo, "HEAD~1", "HEAD", c.own); err != nil || got != c.want {
			t.Error(c.own, got, err)
		}
	}
}

func TestNotIn(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	first, err := Head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	run(t, repo, "checkout", "-q", "-b", "side")
	run(t, repo, "commit", "-q", "--allow-empty", "-m", "x")
	side, err := Head(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	unknown := strings.Repeat("1", 40)
	for want, commits := range map[string][]string{
		"": {first}, side: {first, side}, unknown + "," + side: {unknown, first, side}, unknown: {unknown},
	} {
		if got, err := NotIn(ctx, repo, first, commits...); err != nil || strings.Join(got, ",") != want {
			t.Error(commits, got, err)
		}
	}
	if yes, err := OnOrigin(ctx, repo, "main", first); yes || err != nil {
		t.Error("origin is unknown:", yes, err)
	}
	run(t, repo, "update-ref", "refs/remotes/origin/main", side)
	if yes, err := OnOrigin(ctx, repo, "main", first); !yes || err != nil {
		t.Error(yes, err)
	}
}

// Stopping mola serve must not leave half of the new files in the owner's
// checkout: Git wouldn't write over them the next time.
func TestFastForwardIsNotCutShort(t *testing.T) {
	repo := repository(t)
	run(t, repo, "branch", "-M", "main")
	run(t, repo, "checkout", "-q", "-b", "work")
	write(t, repo, ".gitattributes", "*.big filter=slow\n")
	for i := range 6 {
		write(t, repo, fmt.Sprintf("f%d.big", i), "x")
	}
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-qm", "big")
	commit, err := Head(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	run(t, repo, "checkout", "-q", "main")
	started := filepath.Join(t.TempDir(), "started")
	run(t, repo, "config", "filter.slow.smudge", "touch "+started+"; sleep 0.3; cat")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ; ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
		}
	}()
	if why, err := FastForward(ctx, repo, "main", commit); why != "" || err != nil {
		t.Fatal(why, err)
	}
	if ctx.Err() == nil {
		t.Fatal("nobody stopped it, so this shows nothing")
	}
	if head, dirty, err := Revision(t.Context(), repo, ""); err != nil || dirty || head != commit {
		t.Fatal(head, dirty, err)
	}
	// Nor does one begin after the stop.
	run(t, repo, "reset", "-q", "--hard", "HEAD~1")
	if _, err := FastForward(ctx, repo, "main", commit); err == nil {
		t.Fatal("it began")
	}
}

// ssh opens the terminal itself to ask for a passphrase, and in the background
// the system stops it there, for as long as the step may take.
func TestNetworkHasNoTerminal(t *testing.T) {
	repo, bin := repository(t), t.TempDir()
	pid, asked := filepath.Join(bin, "pid"), filepath.Join(bin, "asked")
	ssh := "#!/bin/sh\necho $$ >" + pid + ".new\nmv " + pid + ".new " + pid + "\nwhile [ ! -e " + asked + " ]; do sleep 0.05; done\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "remote", "add", "origin", "git@server.invalid:o/r.git")
	run(t, repo, "config", "core.sshCommand", filepath.Join(bin, "ssh"))
	done := make(chan error, 1)
	go func() {
		_, err := Network{Dir: repo, Trust: &Trust{}, Timeout: 20 * time.Second}.DefaultBranch(t.Context())
		done <- err
	}()
	var id int
	for id == 0 {
		select {
		case err := <-done:
			t.Fatal("it never got to ssh: ", err)
		case <-time.After(20 * time.Millisecond):
			b, _ := os.ReadFile(pid)
			id, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
	}
	its, err := unix.Getsid(id)
	ours, err2 := unix.Getsid(0)
	if err != nil || err2 != nil || its == ours {
		t.Error("ssh can open the terminal of mola serve:", its, ours, err, err2)
	}
	if err := os.WriteFile(asked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Error("ssh failed, and nobody said so")
	}
}

// An agent with limits can still write the repository's config, and Mola's push
// runs without these limits.
func TestNetworkRunsNoNewPrograms(t *testing.T) {
	for _, before := range []bool{true, false} {
		ctx, repo, ran := t.Context(), repository(t), filepath.Join(t.TempDir(), "ran")
		run(t, repo, "remote", "add", "origin", "git@server.invalid:o/r.git")
		trust := &Trust{}
		if !before {
			trust.Begin(ctx, true, repo)
		}
		run(t, repo, "config", "core.sshCommand", "touch "+ran+"; false")
		if before { // so it is the owner's
			trust.Begin(ctx, true, repo)
		}
		if _, err := (Network{Dir: repo, Trust: trust, Timeout: 20 * time.Second}).DefaultBranch(ctx); err == nil {
			t.Error("there is no such server")
		}
		if _, err := os.Stat(ran); (err == nil) != before {
			t.Errorf("there before the agent: %t, ran: %v", before, err)
		}
	}
}

func TestMergeCommitIsSigned(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	run(t, repo, "config", "user.name", "Me")
	run(t, repo, "config", "user.email", "me@example.invalid")
	gpg := filepath.Join(t.TempDir(), "gpg")
	if err := os.WriteFile(gpg, []byte("#!/bin/sh\ncat >/dev/null\necho '[GNUPG:] SIG_CREATED ' >&2\necho SIGNED\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "config", "commit.gpgSign", "true")
	run(t, repo, "config", "gpg.program", gpg)
	n := Network{Dir: repo, Trust: &Trust{}, Timeout: time.Minute}
	tree, err := Tree(ctx, repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	commit, err := n.MergeCommit(ctx, tree, "merge", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if text, err := git(ctx, repo, "cat-file", "commit", commit); err != nil || !strings.Contains(text, "gpgsig SIGNED") {
		t.Error(text, err)
	}
	run(t, repo, "config", "gpg.program", "false")
	if commit, err := n.MergeCommit(ctx, tree, "merge", "HEAD"); err == nil {
		t.Error("made without a signature:", commit)
	}
}
