package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mlloyd5/mola/internal/proc"
)

// These tests create repositories. Started by git rebase --exec or a hook,
// they would otherwise change the repository Git was working on.
func TestMain(m *testing.M) {
	proc.ClearGitRepo()
	// Nor may they read the settings of whoever runs them.
	os.Setenv("MOLA_SETTINGS", filepath.Join(os.TempDir(), "no-such-mola-settings.yaml"))
	os.Exit(m.Run())
}
