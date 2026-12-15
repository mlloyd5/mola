package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodexPrivacyArgs(t *testing.T) {
	dir := t.TempDir()
	const script = `#!/bin/sh
set -eu
test "$1" = exec
test "$2" = --output-last-message
file=$3
shift 3
test "$*" = '-c analytics.enabled=false -c feedback.enabled=false -c otel.exporter="none" -c otel.trace_exporter="none" -c otel.metrics_exporter="none" -c check_for_update_on_startup=false -'
echo ok > "$file"
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	r, err := (Codex{}).Run(t.Context(), Request{Prompt: "test", Workdir: dir})
	if err != nil || r.Text != "ok\n" {
		t.Fatalf("%+v: %v", r, err)
	}
}
