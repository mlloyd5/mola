package proc

import (
	"path/filepath"
	"testing"
)

func TestChildrenIgnoreInheritedRepository(t *testing.T) {
	for _, key := range gitRepoVars {
		t.Setenv(key, filepath.Join(t.TempDir(), "elsewhere"))
	}
	env := Cmd{Name: "sh", Args: []string{"-c", `env | grep -E '^GIT_(DIR|WORK_TREE|INDEX_FILE|COMMON_DIR|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|PREFIX)='`}}
	if r, err := Run(t.Context(), env); err != nil || r.Stdout != "" {
		t.Fatalf("inherited: %s %v", r.Stdout, err)
	}
	// An agent's own env setting is deliberate.
	env.Env = []string{"GIT_DIR=/chosen"}
	if r, err := Run(t.Context(), env); err != nil || r.Stdout != "GIT_DIR=/chosen\n" {
		t.Fatalf("explicit: %s %v", r.Stdout, err)
	}
}
