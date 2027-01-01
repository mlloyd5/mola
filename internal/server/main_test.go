package server

import (
	"os"
	"testing"
)

// No test may read the settings of whoever runs it.
func TestMain(m *testing.M) {
	// Whoever runs them may sign each commit, or have hooks for all repositories.
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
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
