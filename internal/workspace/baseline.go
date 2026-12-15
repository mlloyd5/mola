package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
	"github.com/mlloyd5/mola/internal/secret"
)

// Source identifies the original checkout, including the relative working
// directory. Patches in one experiment are always cumulative against Commit.
type Source struct {
	Repo, Prefix, Commit string
	EvaluationFiles      []string
	Secrets              *secret.Scanner
}

func Resolve(ctx context.Context, dir string) (Source, error) {
	var s Source
	var err error
	if s.Repo, err = command(ctx, dir, Git, "rev-parse", "--show-toplevel"); err != nil {
		return Source{}, err
	}
	if s.Prefix, err = command(ctx, dir, Git, "rev-parse", "--show-prefix"); err != nil {
		return Source{}, err
	}
	s.Commit, err = command(ctx, dir, Git, "rev-parse", "--verify", "HEAD^{commit}")
	return s, err
}

// ReadPatch hashes the exact bytes that will be applied, not a path which
// another process could change between verification and replay.
func ReadPatch(path, digest string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return nil, fmt.Errorf("checkpoint SHA-256 mismatch: %s", path)
	}
	return data, nil
}

// Apply stages the accepted patch only in an isolated checkout. This keeps
// accepted new files tracked for the following round's cumulative diff.
func Apply(ctx context.Context, root string, patch []byte) error {
	if len(patch) == 0 {
		return nil
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Dir: root, Timeout: 2 * time.Minute,
		Args: []string{"apply", "--index", "--whitespace=nowarn", "-"}, Stdin: bytes.NewReader(patch)})
	if err != nil {
		return err
	}
	if r.ExitCode != 0 {
		return fmt.Errorf("replay checkpoint: %s", r.Stderr)
	}
	return nil
}

// CheckEvaluator binds literal repository paths to the pinned Git tree.
func (s Source) CheckEvaluator(ctx context.Context, root string) error {
	if len(s.EvaluationFiles) == 0 {
		return nil
	}
	args := []string{"--literal-pathspecs", "ls-files", "--error-unmatch", "--"}
	if _, err := command(ctx, root, Git, append(args, s.EvaluationFiles...)...); err != nil {
		return fmt.Errorf("missing evaluation_files: %w", err)
	}
	args = []string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", s.Commit, "--"}
	diff, err := command(ctx, root, Git, append(args, s.EvaluationFiles...)...)
	if err != nil {
		return err
	}
	if diff != "" {
		return fmt.Errorf("candidate changed protected evaluation_files")
	}
	return nil
}

// Verify never uses the agent's working tree: the scorer may have changed it.
// A temporary local clone also keeps verification out of the source index and
// worktree registry. Like other shell steps, verify is trusted project code.
func (s Source) Verify(ctx context.Context, patch []byte, check string, timeout time.Duration) error {
	_, err := s.Replay(ctx, patch, "verify", check, timeout)
	return err
}

// Replay runs one command in a fresh clone. Never reuse the files a scorer wrote.
func (s Source) Replay(ctx context.Context, patch []byte, label, check string, timeout time.Duration) (string, error) {
	root, err := os.MkdirTemp("", "mola-verify-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(root)
	if _, err := command(ctx, root, Git, "clone", "--quiet", "--no-checkout", "--shared", "--", s.Repo, root); err != nil {
		return "", err
	}
	if _, err := command(ctx, root, Git, "-c", "core.hooksPath=/dev/null", "checkout", "--detach", s.Commit); err != nil {
		return "", err
	}
	if err := Apply(ctx, root, patch); err != nil {
		return "", err
	}
	if err := s.CheckEvaluator(ctx, root); err != nil {
		return "", err
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: "sh", Args: []string{"-c", check}, Dir: filepath.Join(root, s.Prefix), Timeout: timeout})
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	if r.ExitCode != 0 {
		// Redact each stream before truncation can leave part of a value.
		msg := s.Secrets.Redact(r.Stderr) + s.Secrets.Redact(r.Stdout)
		return "", fmt.Errorf("%s exited %d: %.1000s", label, r.ExitCode, msg)
	}
	return r.Stdout, nil
}
