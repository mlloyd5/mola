package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtraDirs(t *testing.T) {
	dir := t.TempDir()
	scripts := map[string]string{
		"claude": `#!/bin/sh
test "$*" = '-p --output-format json --add-dir /src/lib --add-dir /src/my docs --verbose' || exit 3
echo '{"result":"ok","total_cost_usd":0}'
`,
		// Codex makes every --add-dir writable, so it only gets those.
		"codex": `#!/bin/sh
file=$3
shift 3
test "$1 $2 $3 $4" = '--add-dir /src/my docs --verbose -c' || exit 3
echo ok > "$file"
`,
	}
	for name, s := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	req := Request{Prompt: "x", Workdir: dir, Dirs: []string{"/src/lib", "/src/my docs"}, WriteDirs: []string{"/src/my docs"}, Args: []string{"--verbose"}}
	for _, h := range []Harness{ClaudeCode{}, Codex{}} {
		if r, err := h.Run(t.Context(), req); err != nil || r.Text == "" {
			t.Errorf("%T: %+v %v", h, r, err)
		}
	}
	r, err := (Command{Argv: []string{"/bin/echo", "{{ range .Dirs }}[{{ . }}]{{ end }}"}}).Run(t.Context(), Request{Workdir: dir, Dirs: req.Dirs})
	if err != nil || r.Text != "[/src/lib][/src/my docs]\n" {
		t.Fatalf("command: %q %v", r.Text, err)
	}
}
