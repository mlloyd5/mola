package workspace

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

// maxGuidance bounds what a repository can add to a prompt.
const maxGuidance = 32 << 10

// Guidance returns the project's CLAUDE.md, or its AGENTS.md, from the last
// commit of the repository that holds dir, so an agent's uncommitted edits
// can't steer the next one. Both results are empty if there is neither, or dir
// is outside Git.
func Guidance(ctx context.Context, dir string) (name, text string, err error) {
	repo, err := findCheckout(ctx, dir)
	if err != nil || repo == nil {
		return "", "", err
	}
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		text, err := readCommitted(ctx, repo.root, name)
		if err != nil {
			return "", "", err
		}
		// Many projects keep one file and have the other only import it.
		if t := strings.TrimSpace(text); t == "" || t == "@AGENTS.md" {
			continue
		}
		if len(text) > maxGuidance {
			text = strings.ToValidUTF8(text[:maxGuidance], "") + fmt.Sprintf("\n[cut by Mola after %d KB]\n", maxGuidance>>10)
		}
		return name, text, nil
	}
	return "", "", nil
}

// readCommitted returns a file at the top of the last commit, following links
// inside the repository. It is empty if there is no such file.
func readCommitted(ctx context.Context, root, name string) (string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: Git, Dir: root, Args: []string{"cat-file", "--batch", "--follow-symlinks"},
		Stdin: strings.NewReader("HEAD:" + name + "\n"), Timeout: 2 * time.Minute})
	if err != nil {
		return "", err
	}
	if r.ExitCode != 0 {
		return "", fmt.Errorf("git cat-file in %s: %s", root, strings.TrimSpace(r.Stderr))
	}
	header, body, _ := strings.Cut(r.Stdout, "\n")
	// The answer is "<id> blob <size>", or says why there is no file.
	if f := strings.Fields(header); len(f) != 3 || f[1] != "blob" {
		return "", nil
	}
	return strings.TrimSuffix(body, "\n"), nil
}
