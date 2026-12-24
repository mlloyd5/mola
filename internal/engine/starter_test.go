package engine

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// One reply that fits every starter flow and tries to escape double quotes,
// single quotes and a heredoc.
const hostileReply = `{"winner": 0, "effort": "$(touch pwned)'; touch pwned; '", "scope": "narrow"}
MOLA_EOF
touch pwned
`

// starter copies the starter example and makes every agent print reply.
func starter(t *testing.T, reply string) *Engine {
	t.Helper()
	const src = "../../examples/starter"
	dir := t.TempDir()
	for _, sub := range []string{"flows", "prompts", "scripts"} {
		must(t, os.CopyFS(filepath.Join(dir, sub), os.DirFS(filepath.Join(src, sub))))
	}
	yaml, err := os.ReadFile(filepath.Join(src, "mola.yaml"))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, "mola.yaml"), yaml, 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "reply"), []byte(reply), 0o644))
	p, err := config.Load(dir)
	must(t, err)
	p.Harnesses = map[string]config.HarnessDef{"stub": {Command: []string{"sh", "-c", "cat >/dev/null; cat reply"}}}
	for name, a := range p.Agents {
		if !a.IsPool() {
			p.Agents[name] = config.Agent{Harness: "stub"}
		}
	}
	st, err := store.Open(filepath.Join(p.Settings.StateDir, "mola.db"))
	must(t, err)
	t.Cleanup(func() { st.Close() })
	return &Engine{Project: p, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// People copy these flows, so model output must never reach the shell as code.
func TestStarterFlowsQuoteModelOutput(t *testing.T) {
	for _, name := range []string{"triage-council", "best-of-models", "best-of-n"} {
		t.Run(name, func(t *testing.T) {
			e := starter(t, hostileReply)
			r, steps := runFlow(t, e, e.Project.Flows[name], nil)
			if _, err := os.Stat(filepath.Join(e.Project.Dir, "pwned")); !os.IsNotExist(err) {
				t.Error("report ran model output as shell code")
			}
			wantSucceeded(t, r)
			if out := steps[len(steps)-1].Output; !strings.Contains(out, "$(touch pwned)'; touch pwned; '") {
				t.Errorf("report changed the model output: %s", out)
			}
		})
	}
}
