package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
)

func TestScanAndValidateWarnings(t *testing.T) {
	token := "gl" + "pat-" + strings.Repeat("aB3d", 6)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "flows"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"mola.yaml":    "agents:\n  a:\n    harness: echo\n    env:\n      ACME_PASSWORD: long-literal-password\n      MODE: long-but-not-secret\n",
		"flows/f.yaml": "steps:\n  s: {shell: 'curl -H " + token + "'}\n",
		"flows/g.yaml": "steps:\n  s: {shell: 'true'}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	warnings, err := p.SecretWarnings()
	if got := strings.Join(warnings, "\n"); err != nil || got != "mola.yaml:5: env ACME_PASSWORD\nflows/f.yaml:2: gitlab-token" {
		t.Fatal(got, err)
	}
	s := p.Secrets()
	if err := cmdScan(s, strings.NewReader("ordinary text")); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"a\n" + token, "long-literal-password"} {
		if err := cmdScan(s, strings.NewReader(text)); err == nil || strings.Contains(err.Error(), text) {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	log := slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{ReplaceAttr: redactLog(s)}))
	log.With("flow", "f").Warn("failed "+token, "error", token, "err", errors.New("x "+token), "n", 3)
	if strings.Contains(b.String(), token) || strings.Count(b.String(), "[REDACTED:gitlab-token]") != 3 || !strings.Contains(b.String(), "n=3") {
		t.Fatal(b.String())
	}
}
