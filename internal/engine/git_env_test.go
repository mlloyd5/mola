package engine

import (
	"os"
	"testing"

	"github.com/mlloyd5/mola/internal/proc"
)

// These tests create repositories. Started by git rebase --exec or a hook,
// they would otherwise change the repository Git was working on.
func TestMain(m *testing.M) {
	proc.ClearGitRepo()
	os.Exit(m.Run())
}
