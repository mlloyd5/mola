package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// lfsHooks are the hooks that Git LFS puts where Git looks for hooks, if they
// are missing, whenever its filter runs. An agent's git status is enough, or
// anything that reads a file of LFS.
var lfsHooks = []string{"post-checkout", "post-commit", "post-merge", "pre-push"}

// lfsHook returns all that Git LFS has as the content of one of these: what
// version 3.8.1 writes, and what it names as the texts of earlier versions.
func lfsHook(name string) []string {
	var out []string
	for _, c := range []struct{ show, file, end string }{
		{`printf >&2 "\n%s\n\n" "`, `the 'NAME' file in the hooks directory (set by 'core.hookspath'; usually '.git/hooks').`, `"`},
		{`echo >&2 "\n`, `the 'NAME' file in the hooks directory (set by 'core.hookspath'; usually '.git/hooks').`, `\n"`},
		{`echo >&2 "\n`, `'.git/hooks/NAME'.`, `\n"`},
		{`echo >&2 "\n`, `.git/hooks/NAME.`, `\n"`},
	} {
		out = append(out, strings.ReplaceAll(`#!/bin/sh
command -v git-lfs >/dev/null 2>&1 || { `+c.show+`This repository is configured for Git LFS but 'git-lfs' was not found on your path. If you no longer wish to use Git LFS, remove this hook by deleting `+c.file+c.end+`; exit 2; }
git lfs NAME "$@"
`, "NAME", name))
	}
	return out
}

// missingFromLFS returns the hooks of repos that Git LFS may still add, with what
// it can write there.
func missingFromLFS(repos []*checkout) map[item][]string {
	out := map[item][]string{}
	for _, repo := range repos {
		if repo == nil {
			continue
		}
		for _, name := range lfsHooks {
			path := filepath.Join(repo.hooks, name)
			if _, err := os.Lstat(path); missing(err) {
				out[item{"", path}] = lfsHook(name)
			}
		}
	}
	return out
}

// fromLFS reports whether the file at i, with this fingerprint, is a hook that
// wasn't there before the call and is exactly what Git LFS writes.
func (s *Snapshot) fromLFS(i item, sum string) bool {
	return slices.ContainsFunc(s.lfs[i], func(text string) bool { return sum == "true:"+hash([]byte(text)) })
}
