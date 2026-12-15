package trigger

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGitHubPaginationAndBoundary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	stub := `#!/bin/sh
case "$*" in
 *after=page2*)
  test "$FAIL_PAGE" != 1 || exit 2
  n=$SECOND;more=false;;
 *) n=1;more=true;;
esac
echo '{"data":{"repository":{"pullRequests":{"nodes":[{"updatedAt":"2026-01-01T00:00:01Z","number":'$n'}],"pageInfo":{"endCursor":"page2","hasNextPage":'$more'}}}}}'
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	g := GitHubPR{Repos: []string{"a/b"}, Dir: dir}
	t.Setenv("SECOND", "2")
	ctx := t.Context()
	es, cur, err := g.Poll(ctx, "")
	if err != nil || len(es) != 0 {
		t.Fatal(es, err)
	}
	t.Setenv("SECOND", "3")
	es, next, err := g.Poll(ctx, cur)
	if err != nil || len(es) != 1 || es[0].ID != "a/b#3@2026-01-01T00:00:01Z" {
		t.Fatal(es, err)
	}
	if es, _, err = g.Poll(ctx, next); err != nil || len(es) != 0 {
		t.Fatal(es, err)
	}
	g.Backfill = true
	if es, _, err = g.Poll(ctx, ""); err != nil || len(es) != 2 {
		t.Fatal(es, err)
	}
	t.Setenv("FAIL_PAGE", "1")
	if es, next, err = g.Poll(ctx, cur); err == nil || next != cur || len(es) != 0 {
		t.Fatal(es, next, err)
	}
}
