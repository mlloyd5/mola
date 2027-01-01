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
	// Whoever runs them may sign each commit, or have hooks for all repositories.
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	// Nor may they read the settings of whoever runs them.
	empty, err := os.CreateTemp("", "mola-settings-*.yaml")
	if err != nil {
		panic(err)
	}
	empty.Close()
	os.Setenv("MOLA_SETTINGS", empty.Name())
	code := m.Run()
	os.Remove(empty.Name())
	os.Exit(code)
}
