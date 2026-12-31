package workspace

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/secret"
)

func TestUnpushed(t *testing.T) {
	ctx, repo := t.Context(), repository(t)
	want := func(branch string, n int, subjects string) {
		t.Helper()
		b, got, list, err := Unpushed(ctx, repo)
		if err != nil || b != branch || got != n || strings.Join(list, ",") != subjects {
			t.Fatalf("%q %d %q %v, want %q %d %q", b, got, list, err, branch, n, subjects)
		}
	}
	want("", 0, "") // no origin
	run(t, repo, "branch", "-M", "trunk")
	origin := filepath.Join(t.TempDir(), "o.git")
	run(t, repo, "init", "-q", "--bare", "-b", "trunk", origin)
	run(t, repo, "remote", "add", "origin", origin)
	want("", 0, "") // nothing is known of it
	run(t, repo, "push", "-q", "origin", "trunk")
	want("trunk", 0, "")
	for _, name := range []string{"1", "2", "3", "4", "5", "6"} {
		run(t, repo, "commit", "-q", "--allow-empty", "-m", name)
	}
	want("trunk", 6, "6,5,4,3,2")
	if got := UnpushedText("trunk", 6, []string{"6", "5"}); got != "trunk has 6 commits that origin doesn't (6; 5; …); push them first" {
		t.Error(got)
	}
	// On another branch, it is still origin's default branch that counts.
	run(t, repo, "remote", "set-head", "origin", "trunk")
	run(t, repo, "checkout", "-q", "-b", "mine")
	want("trunk", 6, "6,5,4,3,2")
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
	if err := CheckOutgoing(ctx, repo, base, "HEAD", scan); err == nil || !strings.Contains(err.Error(), "github-token") || !strings.HasSuffix(err.Error(), "in a/evil b/evil") {
		t.Fatal(err)
	}
	names, err := Outgoing(ctx, repo, base, "HEAD")
	if err != nil || !strings.Contains(strings.Join(names, ","), "evil") {
		t.Fatal(names, err)
	}
	if err := CheckOutgoing(ctx, repo, base, "HEAD~1", scan); err != nil {
		t.Fatal(err)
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
