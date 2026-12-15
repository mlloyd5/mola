package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStarterReview(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq unavailable")
	}
	dir := t.TempDir()
	script, err := filepath.Abs("../../examples/starter/scripts/save_review.sh")
	must(t, err)
	for i, report := range []string{
		`{"blocking":"false","summary":"x","issues":[]}`,
		`{"blocking":false,"summary":"x","issues":[{}]}`,
		`{"blocking":true,"summary":"$(touch leaked)","issues":[{"file":"x","line":1,"problem":"y"}]}`,
	} {
		in := filepath.Join(dir, "in")
		must(t, os.WriteFile(in, []byte(report), 0600))
		cmd := exec.Command("sh", script)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "MOLA_LAST_OUTPUT_FILE="+in, "MOLA_RUN_ID=test")
		out, err := cmd.CombinedOutput()
		saved, readErr := os.ReadFile(filepath.Join(dir, "reviews/test.json"))
		if i == 2 {
			if err != nil || readErr != nil || !json.Valid(saved) {
				t.Fatalf("%s %v %v", out, err, readErr)
			}
		} else if err == nil || !os.IsNotExist(readErr) {
			t.Fatal("invalid report accepted")
		}
		if _, err = os.Stat(filepath.Join(dir, "leaked")); !os.IsNotExist(err) {
			t.Fatal("executed review text")
		}
	}
}
