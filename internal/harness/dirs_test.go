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
	}
	for name, s := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	req := Request{Prompt: "x", Workdir: dir, Dirs: []string{"/src/lib", "/src/my docs"}, WriteDirs: []string{"/src/my docs"}, Args: []string{"--verbose"}}
	if r, err := (ClaudeCode{}).Run(t.Context(), req); err != nil || r.Text == "" {
		t.Errorf("%+v %v", r, err)
	}
}

// A command element that uses .Dirs becomes one argument per directory, so
// paths with spaces survive and no repos means no arguments.
func TestCommandDirs(t *testing.T) {
	argv := []string{"sh", "-c", `for a; do printf '<%s>' "$a"; done`, "x", "-v",
		"{{ .Dirs }}", "--dir={{.Dirs}}", "--write={{ .WriteDirs }}", "{{ range .Dirs }}[{{ . }}]{{ end }}", "{{ .Model }}"}
	for _, c := range []struct {
		dirs, write []string
		want        string
	}{
		{nil, nil, "<-v><><m>"},
		{[]string{"/a b"}, nil, "<-v></a b><--dir=/a b><[/a b]><m>"},
		{[]string{"/a b", "/c"}, []string{"/c"}, "<-v></a b></c><--dir=/a b><--dir=/c><--write=/c><[/a b][/c]><m>"},
	} {
		r, err := (Command{Argv: argv}).Run(t.Context(), Request{Model: "m", Workdir: t.TempDir(), Dirs: c.dirs, WriteDirs: c.write})
		if err != nil || r.Text != c.want {
			t.Errorf("%v: got %q %v, want %q", c.dirs, r.Text, err, c.want)
		}
	}
	if _, err := (Command{Argv: []string{"{{ .Dirs }}"}}).Run(t.Context(), Request{Workdir: t.TempDir()}); err == nil {
		t.Error("ran an empty command")
	}
}
