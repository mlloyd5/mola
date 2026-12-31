package ticketdb

import (
	"os"
	"path/filepath"
	"testing"
)

// No test may read the settings of whoever runs it.
func TestMain(m *testing.M) {
	os.Setenv("MOLA_SETTINGS", filepath.Join(os.TempDir(), "no-such-mola-settings.yaml"))
	os.Exit(m.Run())
}
