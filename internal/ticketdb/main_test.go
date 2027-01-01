package ticketdb

import (
	"os"
	"testing"
)

// No test may read the settings of whoever runs it.
func TestMain(m *testing.M) {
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
