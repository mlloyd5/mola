package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/secret"
)

// Keep the whole diff available for multiline detection without spilling
// unscanned bytes to disk. Bound Git's file lists as well as the patch.
const maxCheckpointBytes = 16 << 20

var (
	errTooLarge       = fmt.Errorf("git output exceeds %d MiB", maxCheckpointBytes>>20)
	errCheckpointSize = fmt.Errorf("refusing checkpoint: %w", errTooLarge)
)

type checkpointBuffer struct {
	data     strings.Builder
	overflow bool
}

func (b *checkpointBuffer) Write(p []byte) (int, error) {
	if len(p) > maxCheckpointBytes-b.data.Len() {
		b.overflow = true
		return 0, errCheckpointSize
	}
	return b.data.Write(p)
}

func (w *Checkout) checkpointGit(ctx context.Context, env []string, args ...string) (string, error) {
	out, err := limited(ctx, "git "+args[0], reading(w.Root, env, args...))
	if errors.Is(err, errTooLarge) {
		return "", errCheckpointSize
	}
	return out, w.unfetched("the patch", err)
}

// limited returns the output of a Git command, all of it or an error.
func limited(ctx context.Context, name string, c proc.Cmd) (string, error) {
	var buf checkpointBuffer
	c.Stdout = &buf
	r, err := proc.Run(ctx, c)
	// Git may exit with SIGPIPE instead of reporting the writer error.
	if buf.overflow {
		return "", errTooLarge
	}
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "", fmt.Errorf("%s: %s", name, r.Stderr)
	}
	return buf.data.String(), nil
}

// unfetched says what helps if err is that Git would have had to fetch files.
func (w *Checkout) unfetched(of string, err error) error {
	if err == nil || !strings.Contains(err.Error(), "promisor remote") {
		return err
	}
	return fmt.Errorf("the repository is a partial clone without all files of %s, and Mola fetches nothing: run git fetch --refetch --no-filter in %s, then start a new run (%w)", of, w.Repo, err)
}

func sensitive(path string) bool {
	path = strings.ToLower(path)
	for _, part := range strings.Split(path, "/") {
		switch part {
		case ".ssh", ".aws", ".gnupg", ".mola", ".beads", ".netrc", ".npmrc", ".pypirc", ".env", "id_rsa", "id_ed25519", "credentials.json", "credentials", "auth.json":
			return true
		}
	}
	name := filepath.Base(path)
	return strings.HasPrefix(name, ".env.") || strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".key") || strings.HasSuffix(name, ".p12") || strings.HasSuffix(name, ".pfx")
}

// Checkpoint writes the tracked worktree difference from the pinned base,
// not the staging area. Never stage untracked files or run an external diff.
// The caller must explicitly enable this: patches can contain sensitive data.
func (w *Checkout) Checkpoint(ctx context.Context, path string, secrets *secret.Scanner) (string, error) {
	if _, err := w.head(ctx); err != nil {
		return "", err
	}
	ctx, c, err := w.find(ctx)
	if err != nil {
		return "", err
	}
	env, off, err := c.overrides(ctx, "clean")
	if err != nil {
		return "", err
	}
	unmerged, err := w.checkpointGit(ctx, env, "ls-files", "--unmerged", "-z")
	if err != nil {
		return "", err
	}
	if unmerged != "" {
		return "", fmt.Errorf("resolve conflicts before checkpointing")
	}
	// Fail closed instead of advertising a patch with missing source files.
	unknown, err := w.checkpointGit(ctx, env, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	if unknown != "" {
		return "", fmt.Errorf("untracked files: explicitly stage intended new files before checkpointing")
	}
	// Refuse common credential paths, including deleted files (a deletion
	// patch also contains the old contents).
	names, err := w.checkpointGit(ctx, env, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", "--ignore-submodules=dirty", w.Base, "--")
	if err != nil {
		return "", err
	}
	all := strings.FieldsFunc(names, func(r rune) bool { return r == 0 })
	unfiltered, err := c.filteredBy(ctx, off, all, "")
	if err != nil {
		return "", err
	}
	for _, name := range all {
		filter := unfiltered[name]
		if _, err := os.Lstat(filepath.Join(c.root, name)); missing(err) {
			filter = "" // the patch has only what was committed
		}
		if !sensitive(name) && filter == "" {
			continue
		}
		// It can be there only for a new modification time.
		if changed, err := c.diff(ctx, c.root, literal(c, []string{filepath.Join(c.root, name)}), "diff", w.Base); err != nil {
			return "", err
		} else if len(changed) > 0 && sensitive(name) {
			return "", fmt.Errorf("refusing checkpoint of sensitive path %q", name)
		} else if len(changed) > 0 {
			return "", fmt.Errorf("the patch would have the wrong content: %w", c.needs(ctx, "clean", []string{name}))
		}
	}
	patch, err := w.checkpointGit(ctx, env, "diff", "--binary", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", "--ignore-submodules=dirty", w.Base, "--")
	if err != nil {
		return "", err
	}
	subs, err := c.dirtySubmodules(ctx, look{untracked: "no"})
	if err != nil {
		return "", err
	}
	for _, sub := range subs {
		if patch, err = markDirty(ctx, patch, c, sub); err != nil {
			return "", err
		}
	}
	// Refuse rather than redact: an edited patch no longer reproduces the
	// candidate. Scan before writing so the secret never reaches the file.
	if err := checkPatch(patch, secrets); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(patch)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(path)
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(patch))), nil
}

// markDirty says in a patch that sub has changes which the patch doesn't hold, in
// the way that git diff does if it may look for them itself.
func markDirty(ctx context.Context, patch string, c, sub *checkout) (string, error) {
	head, err := headCommit(ctx, sub.root)
	if err != nil {
		return "", err
	}
	name, err := filepath.Rel(c.root, sub.root)
	if err != nil {
		return "", err
	}
	a, b := quotePath("a/"+filepath.ToSlash(name)), quotePath("b/"+filepath.ToSlash(name))
	commit := "+Subproject commit " + head
	before, after, changed := strings.Cut(patch, "\n+++ "+b+"\n")
	if !changed {
		return patch + fmt.Sprintf("diff --git %s %s\n--- %s\n+++ %s\n@@ -1 +1 @@\n-%s\n%s-dirty\n", a, b, a, b, commit[1:], commit), nil
	}
	return before + "\n+++ " + b + "\n" + strings.Replace(after, commit+"\n", commit+"-dirty\n", 1), nil
}

// Scan the exact patch first (including paths), then reconstruct each side
// of each hunk. Diff prefixes and interleaved deletions would otherwise hide
// multiline JSON. Never concatenate unrelated hunks or change saved bytes.
func checkPatch(patch string, scan *secret.Scanner) error {
	if scan == nil {
		return nil
	}
	if kind, file := findInPatch(patch, scan); kind != "" {
		return fmt.Errorf("refusing checkpoint: patch contains %s in %s", kind, file)
	}
	return nil
}

// findInPatch returns the kind of the first likely credential, and its file.
func findInPatch(patch string, scan *secret.Scanner) (kind, file string) {
	if f := scan.First(patch); f != nil {
		return f.Kind, patchFile(patch[:f.Start])
	}
	const header = "\n@@ "
	for rest := patch; ; {
		_, hunk, ok := strings.Cut(rest, header)
		if !ok {
			return "", ""
		}
		_, rest, _ = strings.Cut(hunk, "\n")
		for _, side := range []byte{'-', '+'} {
			var body strings.Builder
			for line := range strings.SplitAfterSeq(rest, "\n") {
				if line == "" || !strings.ContainsRune(" +-\\", rune(line[0])) {
					break
				}
				if line[0] == side || line[0] == ' ' {
					body.WriteString(line[1:])
				}
			}
			if f := scan.First(body.String()); f != nil {
				return f.Kind, patchFile(patch[:len(patch)-len(rest)])
			}
		}
	}
}

// patchFile names the file whose diff is open at the end of patch. Added and
// removed lines carry a prefix, so file content can't pose as a header.
func patchFile(patch string) string {
	const header = "diff --git "
	i := strings.LastIndex(patch, "\n"+header) + 1
	if !strings.HasPrefix(patch[i:], header) {
		return "patch header"
	}
	line, _, complete := strings.Cut(patch[i+len(header):], "\n")
	if !complete {
		return "patch header"
	}
	return line
}
