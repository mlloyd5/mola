package workspace

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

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
func (w *Checkout) Checkpoint(ctx context.Context, path string) (string, error) {
	if _, err := w.head(ctx); err != nil {
		return "", err
	}
	unmerged, err := command(ctx, w.Root, Git, "ls-files", "--unmerged", "-z")
	if err != nil {
		return "", err
	}
	if unmerged != "" {
		return "", fmt.Errorf("resolve conflicts before checkpointing")
	}
	// Fail closed instead of advertising a patch with missing source files.
	unknown, err := command(ctx, w.Root, Git, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return "", err
	}
	if unknown != "" {
		return "", fmt.Errorf("untracked files: explicitly stage intended new files before checkpointing")
	}
	// Refuse common credential paths, including deleted files (a deletion
	// patch also contains the old contents). This is not content scanning.
	names, err := command(ctx, w.Root, Git, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", w.Base, "--")
	if err != nil {
		return "", err
	}
	for _, name := range strings.Split(names, "\x00") {
		if sensitive(name) {
			return "", fmt.Errorf("refusing checkpoint of sensitive path %q", name)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Dir: w.Root, Timeout: 2 * time.Minute, Stdout: io.MultiWriter(f, digest),
		Args: []string{"diff", "--binary", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", w.Base, "--"}})
	closeErr := f.Close()
	if err == nil && r.ExitCode != 0 {
		err = fmt.Errorf("git diff: %s", r.Stderr)
	}
	if err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return "", err
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}
