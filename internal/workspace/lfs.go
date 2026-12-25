package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// lfsHooks are the hooks that Git LFS puts where Git looks for hooks, if they
// are missing, whenever its filter runs. It also brings those of its earlier
// versions up to date. An agent's git status is enough, or anything that reads a
// file of LFS.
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

// oldPrePush has the other texts that version 3.8.1 brings up to date. Versions
// from 2015 and early 2016 wrote them, when this was their only hook.
var oldPrePush = []string{
	"#!/bin/sh\ngit lfs push --stdin $*\n",
	"#!/bin/sh\ngit lfs push --stdin \"$@\"\n",
	"#!/bin/sh\ngit lfs pre-push \"$@\"\n",
	`#!/bin/sh
command -v git-lfs >/dev/null 2>&1 || { echo >&2 "\nThis repository has been set up with Git LFS but Git LFS is not installed.\n"; exit 0; }
git lfs pre-push "$@"
`,
	`#!/bin/sh
command -v git-lfs >/dev/null 2>&1 || { echo >&2 "\nThis repository has been set up with Git LFS but Git LFS is not installed.\n"; exit 2; }
git lfs pre-push "$@"
`,
}

// lfsWrites is what Git LFS can write as one hook. A new one is executable, and
// one that was there stays as it was.
type lfsWrites struct {
	texts []string
	exec  bool
}

// writableByLFS returns the hooks of repos that Git LFS may add or bring up to
// date, with what it can write there. It leaves alone what isn't its own.
func writableByLFS(repos []*checkout) map[item]lfsWrites {
	out := map[item]lfsWrites{}
	for _, repo := range repos {
		if repo == nil {
			continue
		}
		for _, name := range lfsHooks {
			path, texts := filepath.Join(repo.hooks, name), lfsHook(name)
			info, err := os.Lstat(path)
			if err == nil && info.Mode().IsRegular() {
				old, err := os.ReadFile(path)
				is := func(text string) bool { return strings.TrimSpace(text) == strings.TrimSpace(string(old)) }
				if err == nil && (is("") || slices.ContainsFunc(texts, is) || name == "pre-push" && slices.ContainsFunc(oldPrePush, is)) {
					out[item{"", path}] = lfsWrites{texts, info.Mode()&0o111 != 0}
				}
			} else if missing(err) {
				out[item{"", path}] = lfsWrites{texts, true}
			}
		}
	}
	return out
}

// fromLFS reports whether the file at i, with this fingerprint, is a hook that Git
// LFS could write there, and is exactly that, with the right mode.
func (s *Snapshot) fromLFS(i item, sum string) bool {
	w := s.lfs[i]
	return slices.ContainsFunc(w.texts, func(text string) bool { return sum == fmt.Sprintf("%t:%s", w.exec, hash([]byte(text))) })
}

// frozenFromLFS is fromLFS for a frozen checkout, where state is what addStatus or
// addSince has about the file. Nobody may have staged it.
func (s *Snapshot) frozenFromLFS(i item, state string) bool {
	f := strings.Fields(state)
	if len(f) == 0 || !s.fromLFS(i, f[len(f)-1]) {
		return false
	}
	// Otherwise it is "1 XY sub mH mI mW hH hI", and only the file differs.
	return len(f) == 1 || len(f) == 2 && f[0] == "?" ||
		len(f) == 9 && f[1] == ".M" && f[3] == f[4] && f[4] == f[5] && f[6] == f[7]
}
