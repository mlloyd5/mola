package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	if s.Repo, s.Prefix, err = locate(ctx, dir); err != nil {
		return Source{}, err
	}
	s.Commit, err = startCommit(ctx, dir)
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
// accepted new files tracked for the following round's cumulative diff. If it
// fails, w is removed: no agent has worked in it.
func (w *Checkout) Apply(ctx context.Context, patch []byte) error {
	if len(patch) == 0 {
		return nil
	}
	if w.trust.limited() {
		return w.fill(ctx, patch, func(env []string) error { return apply(ctx, w.Root, patch, env) })
	}
	if err := apply(ctx, w.Root, patch, nil); err != nil {
		return errors.Join(err, w.remove(ctx, "--force"))
	}
	return nil
}

// apply writes files as a checkout of the result would. git apply itself goes by
// the attributes from before the patch, so a filter that the patch brings would
// miss the first files for it.
func apply(ctx context.Context, root string, patch []byte, env []string) error {
	if len(patch) == 0 {
		return nil
	}
	dir, err := os.MkdirTemp("", "mola-index-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	git := func(stdin []byte, env []string, args ...string) (string, error) {
		// The patch can bring hooks along.
		r, err := proc.Run(ctx, proc.Cmd{Name: Git, Dir: root, Env: env, Timeout: 2 * time.Minute,
			Args: append([]string{"-c", "core.hooksPath=/dev/null"}, args...), Stdin: bytes.NewReader(stdin)})
		if err == nil && r.ExitCode != 0 {
			err = fmt.Errorf("replay checkpoint: %s", r.Stderr)
		}
		return strings.TrimSpace(r.Stdout), err
	}
	aside := append(slices.Clone(env), "GIT_INDEX_FILE="+filepath.Join(dir, "index"))
	if _, err := git(nil, aside, "read-tree", "HEAD"); err != nil {
		return err
	}
	if _, err := git(patch, aside, "apply", "--cached", "--whitespace=nowarn", "-"); err != nil {
		return err
	}
	// A partial clone can lack files outside a sparse checkout.
	tree, err := git(nil, aside, "write-tree", "--missing-ok")
	if err != nil {
		return err
	}
	// The patch counts outside a sparse checkout too.
	_, err = git(nil, env, "read-tree", "-m", "-u", "--no-sparse-checkout", "--no-recurse-submodules", "HEAD", tree)
	return err
}

// CheckEvaluator is Source.CheckEvaluator for the commit that w started from.
func (w *Checkout) CheckEvaluator(ctx context.Context, files []string) error {
	ctx, _, err := w.find(ctx)
	if err != nil {
		return err
	}
	return Source{Commit: w.Base, EvaluationFiles: files}.CheckEvaluator(ctx, w.Root)
}

// CheckEvaluator binds literal repository paths to the pinned Git tree.
func (s Source) CheckEvaluator(ctx context.Context, root string) error {
	if len(s.EvaluationFiles) == 0 {
		return nil
	}
	args := []string{"--literal-pathspecs", "ls-files", "--error-unmatch", "--"}
	if _, err := git(ctx, root, append(args, s.EvaluationFiles...)...); err != nil {
		return fmt.Errorf("missing evaluation_files: %w", err)
	}
	c, err := findCheckout(ctx, root)
	if err != nil {
		return err
	}
	var paths []string
	for _, f := range s.EvaluationFiles {
		paths = append(paths, filepath.Join(c.root, f))
	}
	specs := literal(c, paths)
	changed, err := c.diff(ctx, c.root, specs, "diff", s.Commit)
	if err != nil {
		return err
	}
	subs, err := c.dirtySubmodules(ctx, look{untracked: "no", specs: specs})
	if err != nil {
		return err
	}
	if len(changed) > 0 || len(subs) > 0 {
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

// Applies checks only that patch still applies. No command reads the files, so
// Git LFS needn't download any, from a server that the patch can name.
func (s Source) Applies(ctx context.Context, patch []byte) error {
	root, err := s.clone(ctx, patch, "GIT_LFS_SKIP_SMUDGE=1")
	os.RemoveAll(root)
	return err
}

// clone makes a fresh clone with patch in it, which the caller has to remove,
// also after an error.
func (s Source) clone(ctx context.Context, patch []byte, env ...string) (root string, err error) {
	if root, err = os.MkdirTemp("", "mola-verify-*"); err != nil {
		return "", err
	}
	if _, err := command(ctx, root, Git, "clone", "--quiet", "--no-checkout", "--shared", "--", s.Repo, root); err != nil {
		return root, err
	}
	if _, err := commandWith(ctx, root, env, Git, "-c", "core.hooksPath=/dev/null", "checkout", "--detach", s.Commit); err != nil {
		return root, err
	}
	return root, apply(ctx, root, patch, env)
}

// Replay runs one command in a fresh clone. Never reuse the files a scorer wrote.
func (s Source) Replay(ctx context.Context, patch []byte, label, check string, timeout time.Duration) (string, error) {
	root, err := s.clone(ctx, patch)
	defer os.RemoveAll(root)
	if err != nil {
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
		msg := strings.TrimSpace(s.Secrets.Redact(r.Stderr) + s.Secrets.Redact(r.Stdout))
		if msg == "" {
			return "", fmt.Errorf("%s exited %d and printed nothing", label, r.ExitCode)
		}
		return "", fmt.Errorf("%s exited %d: %.1000s", label, r.ExitCode, msg)
	}
	return r.Stdout, nil
}
