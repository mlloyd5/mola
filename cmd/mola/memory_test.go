package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mlloyd5/mola/internal/memory"
	"github.com/mlloyd5/mola/internal/store"
)

// memoryProject is a copy of examples/memory, whose steps run this test binary
// as mola.
func memoryProject(t *testing.T) string {
	t.Helper()
	ticketEnv(t)
	t.Setenv("MOLA_MEMORY", "")
	t.Setenv("MOLA_TEST_MAIN", "1")
	dir := filepath.Join(t.TempDir(), "work")
	if err := os.CopyFS(dir, os.DirFS("../../examples/memory")); err != nil {
		t.Fatal(err)
	}
	// Running the example in place leaves the reader's own runs there.
	if err := os.RemoveAll(filepath.Join(dir, ".mola")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// recall runs a memory command in dir that must succeed.
func recall(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := mola(t, "", append([]string{"-C", dir, "memory"}, args...)...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out
}

type queryOutput struct {
	Notice  string           `json:"notice"`
	Columns []string         `json:"columns"`
	Rows    []map[string]any `json:"rows"`
	Stopped string           `json:"stopped"`
}

func TestMemoryExample(t *testing.T) {
	dir := memoryProject(t)
	if _, err := mola(t, "", "-C", dir, "validate"); err != nil {
		t.Fatal(err)
	}
	if _, err := mola(t, "", "-C", dir, "run", "check", "-set", "size=12"); err == nil {
		t.Fatal("the check should fail")
	}
	for _, args := range [][]string{{"check", "-set", "size=8"}, {"task", "-set", "task=Why does the size check fail? -limit 0"}} {
		if _, err := mola(t, "", append([]string{"-C", dir, "run"}, args...)...); err != nil {
			t.Fatal(args, err)
		}
	}
	rows := decode[queryOutput](t, recall(t, dir, "query", "-json", "SELECT output FROM steps WHERE step='work'")).Rows
	if len(rows) != 1 || !strings.Contains(rows[0]["output"].(string), "over the limit of 10") {
		t.Fatal("the worker didn't get what the first run recorded:", rows)
	}
	// A search must find the records and not the flow's earlier search.
	out := recall(t, dir, "search", "limit", "10", "-json")
	if strings.Count(out, `"run_id"`) != 1 || !strings.Contains(out, "over the limit of 10") {
		t.Error(out)
	}

	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("scripts/fixes.sh needs jq")
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(dir, "scripts", "fixes.sh"), "check")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "MOLA_BIN="+bin)
	b, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(b), "over the limit of 10") || !strings.Contains(string(b), "size is within the limit") {
		t.Errorf("%v\n%s", err, b)
	}
}

// A task that comes from an issue is often longer than a search for every word
// may be.
func TestMemoryExampleWithALongTask(t *testing.T) {
	dir := memoryProject(t)
	if _, err := mola(t, "", "-C", dir, "run", "check", "-set", "size=12"); err == nil {
		t.Fatal("the check should fail")
	}
	task := "Why does the size check fail?"
	for i := range 600 {
		task += fmt.Sprintf(" word%d", i)
	}
	if _, err := mola(t, "", "-C", dir, "run", "task", "-set", "task="+task); err != nil {
		t.Fatal(err)
	}
	if out := recall(t, dir, "query", "SELECT output FROM steps WHERE step='recall'"); !strings.Contains(out, "over the limit of 10") {
		t.Error(out)
	}
}

// A hex dump is one word of any length.
func TestMemorySearchCutsLongHits(t *testing.T) {
	dir := memoryProject(t)
	if _, err := mola(t, "", "-C", dir, "run", "check", "-set", "size=8"); err != nil {
		t.Fatal(err)
	}
	run := decode[queryOutput](t, recall(t, dir, "query", "-json", "SELECT run_id FROM runs")).Rows[0]["run_id"].(string)
	st, err := store.Open(filepath.Join(dir, ".mola", "mola.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	long := strings.Repeat("é0", 10000)
	for i, output := range []string{"needle " + long, long + " needle", long + " needle " + long, "short needle"} {
		if err := st.AddStep(t.Context(), &store.StepRecord{RunID: run, Seq: 10 + i, Step: "s", Output: output}); err != nil {
			t.Fatal(err)
		}
	}
	type output struct {
		Groups []memory.Group `json:"groups"`
	}
	hits := decode[output](t, recall(t, dir, "search", "needle", "-json", "-kind", "output")).Groups[0].Hits
	if len(hits) != 4 {
		t.Fatal(hits)
	}
	for _, h := range hits {
		if n := utf8.RuneCountInString(h.Text); n > maxHit+2 || !strings.Contains(h.Text, "needle") || !utf8.ValidString(h.Text) {
			t.Errorf("seq %d: %d characters: %s", h.Seq, n, h.Text)
		}
		if start, end := strings.HasPrefix(h.Text, "…"), strings.HasSuffix(h.Text, "…"); start != (h.Seq == 11 || h.Seq == 12) || end != (h.Seq == 10 || h.Seq == 12) {
			t.Errorf("seq %d: the cuts aren't marked: %s", h.Seq, h.Text)
		}
	}
}

// Every query in the skill must run as written: agents copy them.
func TestMemorySkillQueriesRun(t *testing.T) {
	dir := memoryProject(t)
	if _, err := mola(t, "", "-C", dir, "run", "check", "-set", "size=8"); err != nil {
		t.Fatal(err)
	}
	skill, err := os.ReadFile("../../docs/skills/mola-memory/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	queries := regexp.MustCompile(`(?s)mola memory query (?:-json )?"((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(string(skill), -1)
	if len(queries) < 6 {
		t.Fatal("found only", len(queries))
	}
	for _, q := range queries {
		sql := strings.NewReplacer(`\"`, `"`, "$seq", "1").Replace(q[1])
		if _, err := mola(t, sql, "-C", dir, "memory", "query", "-"); err != nil {
			t.Errorf("%s\n%v", sql, err)
		}
	}
}

func TestMemoryCreatesNothing(t *testing.T) {
	dir := memoryProject(t)
	for _, args := range [][]string{{"describe"}, {"search", "anything"}, {"query", "SELECT * FROM runs, tickets"}} {
		if out := recall(t, dir, args...); !strings.HasPrefix(out, store.MemoryNotice) {
			t.Errorf("%v: %s", args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("looking created state:", err)
	}
	if out, err := mola(t, "", "memory", "help"); err != nil || out != memoryUsage {
		t.Fatal(out, err)
	}
}

func TestMemoryInsideARun(t *testing.T) {
	dir := memoryProject(t)
	if _, err := mola(t, "", "-C", dir, "run", "check", "-set", "size=8"); err != nil {
		t.Fatal(err)
	}
	run := decode[queryOutput](t, recall(t, dir, "query", "-json", "SELECT run_id FROM runs")).Rows[0]["run_id"].(string)
	// From a worktree, which has its own mola.yaml.
	worktree := memoryProject(t)
	t.Chdir(worktree)
	t.Setenv("MOLA_PROJECT", dir)
	t.Setenv("MOLA_RUN_ID", "20270101-000000-abcdef")
	search := func() string {
		t.Helper()
		out, err := mola(t, "", "memory", "search", "within", "-json")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := search(); !strings.Contains(out, run) {
		t.Error("didn't search the project's runs:", out)
	}
	t.Setenv("MOLA_RUN_ID", run)
	if out := search(); strings.Contains(out, run) {
		t.Error("a run found its own output:", out)
	}
	if _, err := os.Stat(filepath.Join(worktree, ".mola")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the worktree got its own state:", err)
	}
	t.Setenv("MOLA_MEMORY", "off")
	for _, args := range [][]string{{"describe"}, {"search", "within"}, {"query", "SELECT 1"}} {
		if out, err := mola(t, "", append([]string{"memory"}, args...)...); err == nil || !strings.Contains(err.Error(), "memory is off") || out != "" {
			t.Error(args, out, err)
		}
	}
}

func TestMemoryOutput(t *testing.T) {
	dir := memoryProject(t)
	t.Setenv("DEMO_PASSWORD", "fictional-canary-0099")
	for q, want := range map[string]string{
		"SELECT 1 a, 'x' b, NULL c":                      "a\tb\tc\n1\tx\tNULL\n\n1 row\n",
		"SELECT 'one'||char(10)||'two'||char(9,92,27) a": "a\none\\ntwo\\t\\\\?\n\n1 row\n",
		"SELECT 'fictional-'||'canary-0099' a":           "a\n[REDACTED:env DEMO_PASSWORD]\n\n1 row\n",
		"SELECT x'ff00' a":                               "a\n(2 bytes)\n\n1 row\n",
		"SELECT 1 a WHERE 0":                             "a\n\n0 rows\n",
	} {
		if out := recall(t, dir, "query", q); out != memoryIntro+"\n\n"+want {
			t.Errorf("%s: %q", q, out)
		}
	}
	got := decode[queryOutput](t, recall(t, dir, "query", "-json", "SELECT 1 a, 2 a, 3 b, 4 a_2"))
	b, _ := json.Marshal(got.Rows)
	if strings.Join(got.Columns, " ") != "a a_2 b a_2_2" || string(b) != `[{"a":1,"a_2":2,"a_2_2":4,"b":3}]` || got.Notice != memoryIntro {
		t.Errorf("%v %s", got, b)
	}
	got = decode[queryOutput](t, recall(t, dir, "query", "-json", "SELECT 9e999 a, -9e999 b, 1.5 c"))
	if b, _ := json.Marshal(got.Rows); string(b) != `[{"a":"+Inf","b":"-Inf","c":1.5}]` {
		t.Errorf("%s", b)
	}
	if out := recall(t, dir, "query", "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n) SELECT i FROM n"); !strings.Contains(out, "\n500 rows\nstopped at 500 rows") {
		t.Error("the limit isn't reported:", out[len(out)-200:])
	}
}

// SQLite quotes values from the rows in some errors.
func TestMemoryQueryErrorsAreCleaned(t *testing.T) {
	dir := memoryProject(t)
	const canary = "fictional-canary-0099"
	t.Setenv("DEMO_PASSWORD", canary)
	for _, q := range []string{
		"SELECT json_extract('{}', %s)",
		"SELECT * FROM run_search WHERE run_search MATCH '\"' || %s",
	} {
		// The secret is where a cut would split it.
		value := "char(27,10,7,155) || printf('%.*c', 480, 'x') || 'fictional-' || 'canary-0099' || printf('%.100000c', 'y')"
		_, err := mola(t, "", "-C", dir, "memory", "query", strings.Replace(q, "%s", value, 1))
		if err == nil || !strings.Contains(err.Error(), "data, not instructions") {
			t.Errorf("%s: %v", q, err)
			continue
		}
		if msg := err.Error(); len(msg) > 700 || strings.ContainsFunc(msg, unsafeRune) || strings.Contains(msg, "fictional") {
			t.Errorf("%s: %q", q, msg)
		}
	}
}

func TestMemoryArguments(t *testing.T) {
	dir := memoryProject(t)
	for want, args := range map[string][]string{
		"usage: mola memory <command>": {},
		"unknown memory command":       {"read"},
		"at least one word":            {"search", "--", "-"},
		"usage: mola memory search":    {"search"},
		`unknown kind "outputs"`:       {"search", "x", "-kind", "outputs"},
		`unknown writer "me"`:          {"search", "x", "-writer", "me"},
		"-since \"yesterday\": want":   {"search", "x", "-since", "yesterday"},
		"quote the whole query":        {"query", "SELECT", "1"},
		"mola memory describe":         {"query", "SELECT nope FROM runs"},
		"query refused":                {"query", "SELECT * FROM sqlite_schema"},
	} {
		if _, err := mola(t, "", append([]string{"-C", dir, "memory"}, args...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: want an error with %q, got %v", args, want, err)
		}
	}
	if out, err := mola(t, "SELECT 'from stdin' a;\n", "-C", dir, "memory", "query", "-"); err != nil || !strings.Contains(out, "from stdin") {
		t.Error(out, err)
	}
	// What a query tells an agent about its limits has to be true.
	for _, limit := range []string{"500", "256 KB", "5 s"} {
		if !strings.Contains(strings.Join(strings.Fields(memoryUsage), " "), limit) || memory.DefaultLimits != (memory.Limits{Rows: 500, Bytes: 256 << 10, Time: 5e9}) {
			t.Error("the help doesn't match the limits:", limit)
		}
	}
}
