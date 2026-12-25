package store

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
)

func lines(from, to int) (start, end *int) { return &from, &to }

func found(title, file string, from, to int) Finding {
	f := Finding{Severity: "high", Title: title, File: file, Body: "body of " + title}
	if from > 0 {
		f.LineStart, f.LineEnd = lines(from, to)
	}
	return f
}

// review saves one step visit of a running run and returns its findings.
func review(t *testing.T, s *Store, run string, reports ...Report) []Finding {
	t.Helper()
	got, err := s.AddReports(t.Context(), run, 1, "look", reports)
	if err != nil {
		t.Fatal(err)
	}
	var out []Finding
	for _, r := range got {
		out = append(out, r.Findings...)
	}
	return out
}

func TestFindingsAreGroupedByFileAndLines(t *testing.T) {
	s, _ := openT(t)
	started(t, s, "r")
	invalid := found("gone", "a.go", 1, 90)
	invalid.Status = FindingInvalid
	got := review(t, s, "r",
		Report{Branch: 0, Agent: "one", Complete: true, Findings: []Finding{found("a", "a.go", 10, 12), found("b", "a.go", 30, 30), found("c", "b.go", 0, 0)}},
		Report{Branch: 1, Agent: "two", Complete: true, Findings: []Finding{found("d", "a.go", 5, 10), found("e", "a.go", 12, 20), found("f", "b.go", 0, 0), found("g", "b.go", 1, 9), invalid, found("a", "c.go", 10, 12)}},
	)
	var groups []string
	for _, f := range got {
		groups = append(groups, fmt.Sprintf("%s%d", f.Title, f.Group))
	}
	// d, a and e overlap in turn. A finding about a whole file isn't about
	// every line of it.
	if want := "a1 b2 c3 d1 e1 f3 g7 gone8 a9"; strings.Join(groups, " ") != want {
		t.Errorf("got %v, want %s", groups, want)
	}
	saved, err := s.Findings(t.Context(), FindingFilter{Run: "r"})
	if err != nil || len(saved) != len(got) {
		t.Fatal(saved, err)
	}
	for _, f := range saved {
		if f.Group != got[f.ID-1].Group || f.Agent != got[f.ID-1].Agent || f.Step != "look" {
			t.Errorf("%+v", f)
		}
	}
}

func TestFindingsAreCleanedAndBounded(t *testing.T) {
	s, _ := openT(t)
	s.Secrets = secret.New([]string{"API_TOKEN=hunter2hunter2hunter2"}, nil)
	started(t, s, "r")
	f := found("bad\n\x1b[2Jtitle hunter2hunter2hunter2", "a\u202eb.go", 1, 1)
	f.Body, f.Recommendation = "one\r\n\ttwo\x1b]0;x\a"+strings.Repeat("é", maxBody), "use hunter2hunter2hunter2"
	review(t, s, "r", Report{Agent: "a", Complete: true, Summary: "\x1b[31mred", Findings: []Finding{f}})
	got, err := s.Finding(t.Context(), 1, "")
	if err != nil {
		t.Fatal(err)
	}
	all := got.Title + got.File + got.Body + got.Recommendation
	if strings.ContainsAny(all, "\x1b\a\r\u202e") || strings.Contains(all, "hunter2") {
		t.Errorf("%q", all[:200])
	}
	if !strings.HasPrefix(got.Title, "bad ") || !strings.HasPrefix(got.Body, "one\n\ttwo") || !strings.HasSuffix(got.Body, "[cut by Mola]") || len(got.Body) > maxBody+40 {
		t.Errorf("%q %q… (%d bytes)", got.Title, got.Body[:20], len(got.Body))
	}
	if r, err := s.Reports(t.Context(), "r", ""); err != nil || len(r) != 1 || strings.Contains(r[0].Summary, "\x1b") {
		t.Error(r, err)
	}
	if got := indexed(t, s, "hunter2hunter2hunter2"); got != "" {
		t.Error("indexed a secret:", got)
	}
}

func TestFindingStatus(t *testing.T) {
	s, _ := openT(t)
	ctx := t.Context()
	started(t, s, "r")
	review(t, s, "r", Report{Agent: "a", Complete: true, Findings: []Finding{found("x", "a.go", 1, 1)}})
	try := func(exit int, want string) {
		t.Helper()
		f, err := s.AddReproduction(ctx, Reproduction{FindingID: 1, Command: "sh x", Exit: exit, Output: strings.Repeat("y", 9000) + "\x1b[0mend", ByRun: "r"})
		if err != nil || f.Status != want {
			t.Fatalf("exit %d: status %s, want %s (%v)", exit, f.Status, want, err)
		}
	}
	decide := func(status string) {
		t.Helper()
		if f, err := s.DecideFinding(ctx, 1, status, "because"); err != nil || f.Status != status || f.Reason != "because" || f.DecidedAt == "" {
			t.Fatal(f, err)
		}
	}
	try(0, FindingCandidate)
	try(1, FindingReproduced)
	try(0, FindingReproduced) // fixed since, or flaky: the log has both
	decide(FindingDismissed)
	try(1, FindingDismissed) // a run can't undo a decision
	decide(FindingConfirmed)
	runs, err := s.Reproductions(ctx, 1)
	if err != nil || len(runs) != 4 || runs[0].Exit != 0 || runs[1].Exit != 1 || runs[0].ByRun != "r" {
		t.Fatal(runs, err)
	}
	if out := runs[0].Output; !strings.HasSuffix(out, "end") || strings.Contains(out, "\x1b") || len(out) > maxEvidence+40 {
		t.Errorf("%d bytes, ends %q", len(out), out[len(out)-10:])
	}
	for _, status := range []string{FindingReproduced, FindingInvalid, FindingRefuted, "fixed"} {
		if _, err := s.DecideFinding(ctx, 1, status, ""); err == nil {
			t.Error("decided", status)
		}
	}
	if _, err := s.DecideFinding(ctx, 9, FindingConfirmed, ""); err == nil || !strings.Contains(err.Error(), "no finding 9") {
		t.Error(err)
	}
	if _, err := s.AddReproduction(ctx, Reproduction{FindingID: 9}); err == nil {
		t.Error("saved evidence for a finding that doesn't exist")
	}
}

func TestFindingsOfAHoldoutRun(t *testing.T) {
	s, _ := openT(t)
	ctx := t.Context()
	for _, hold := range []bool{true, false} {
		id := fmt.Sprintf("hold-%t", hold)
		if err := s.CreateRun(ctx, &Run{ID: id, Flow: "f", Status: StatusRunning, StartedAt: time.Now(), Profile: Profile{Holdout: hold}}); err != nil {
			t.Fatal(err)
		}
		review(t, s, id, Report{Agent: "a", Complete: true, Findings: []Finding{found("leaky", "a.go", 1, 1)}}, Report{Branch: 1, Agent: "b", Detail: "leaky"})
	}
	for reader, want := range map[string]int{"": 2, "hold-true": 2, "hold-false": 1, "other": 1} {
		got, err := s.Findings(ctx, FindingFilter{Reader: reader})
		if err != nil || len(got) != want {
			t.Errorf("%q sees %d findings, want %d (%v)", reader, len(got), want, err)
		}
		if r, err := s.Reports(ctx, "hold-true", reader); err != nil || len(r) != 2*(want-1) {
			t.Errorf("%q sees %d reviews of the holdout run (%v)", reader, len(r), err)
		}
		if r, err := s.IncompleteReports(ctx, "", reader, 9); err != nil || len(r) != want {
			t.Errorf("%q sees %d incomplete reviews, want %d (%v)", reader, len(r), want, err)
		}
		if _, err := s.Finding(ctx, 1, reader); (err == nil) != (want == 2) {
			t.Errorf("%q reads the holdout's finding: %v", reader, err)
		}
	}
	if got := indexed(t, s, "leaky"); got != "finding hold-false/1/0" {
		t.Error(got)
	}
}

// The reply of a complete review is all in its findings and summary, so it
// would be found twice. An incomplete one is only there as it is.
func TestReviewsAreIndexedOnce(t *testing.T) {
	s, _ := openT(t)
	ctx, at := t.Context(), time.Now()
	started(t, s, "r")
	review(t, s, "r",
		Report{Branch: 0, Agent: "a", Complete: true, Summary: "sumword", Findings: []Finding{found("titleword", "a.go", 1, 1)}},
		Report{Branch: 1, Agent: "b", Detail: "cut off"})
	step := &StepRecord{RunID: "r", Seq: 1, Step: "look", Output: "stepword", StartedAt: at, FinishedAt: at}
	if err := s.AddStep(ctx, step, Candidate{Index: 0, Output: "titleword sumword"}, Candidate{Index: 1, Output: "brokenword", Error: "cut off"}); err != nil {
		t.Fatal(err)
	}
	for word, want := range map[string]string{"titleword": "finding r/1/0", "sumword": "output r/1/0", "brokenword": "output r/1/1", "stepword": ""} {
		if got := indexed(t, s, word); got != want {
			t.Errorf("%s: got %q, want %q", word, got, want)
		}
	}
}

func TestReportsNeedARunningRun(t *testing.T) {
	s, _ := openT(t)
	started(t, s, "r")
	exec(t, s.db, "UPDATE runs SET status='failed'")
	if _, err := s.AddReports(t.Context(), "r", 1, "look", []Report{{Agent: "a"}}); err == nil {
		t.Fatal("saved a review after the run ended")
	}
}

// Another Mola process may be writing. The reviewers are paid for by then, so
// saving what they found has to wait for its turn.
func TestReportsWaitForAnotherWriter(t *testing.T) {
	s, path := openT(t)
	started(t, s, "r")
	other, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	exec(t, other, "BEGIN IMMEDIATE")
	done := make(chan error)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, err := other.Exec("COMMIT")
		done <- err
	}()
	if _, err := s.AddReports(t.Context(), "r", 1, "look", []Report{{Agent: "a"}}); err != nil {
		t.Error(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Text is redacted whole. A part of a secret no longer looks like one.
func TestSecretsAreReplacedBeforeTextIsCut(t *testing.T) {
	s, _ := openT(t)
	s.Secrets = secret.New([]string{"API_TOKEN=hunter2SECRETSECRETtail99", "TWO_LINE_SECRET=first-half-line\nother-half-line"}, nil)
	ctx := t.Context()
	started(t, s, "r")
	f := found("see first-half-line\nother-half-line", "a.go", 1, 1)
	review(t, s, "r", Report{Agent: "a", Complete: true, Findings: []Finding{f}})
	if f, err := s.Finding(ctx, 1, ""); err != nil || strings.Contains(f.Title, "half") {
		t.Error("title:", f.Title, err)
	}
	key := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(strings.Repeat("KEYLINE8", 8)+"\n", 72) + "-----END PRIVATE KEY-----\n"
	for _, c := range []struct{ output, leak string }{
		{"hunter2SECRETSECRETtail99" + strings.Repeat(".", maxEvidence-10), "tail99"},
		{key + "the end", "KEYLINE8"},
	} {
		if _, err := s.AddReproduction(ctx, Reproduction{FindingID: 1, Command: "x", Exit: 1, Output: c.output}); err != nil {
			t.Fatal(err)
		}
		runs, err := s.Reproductions(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if out := runs[len(runs)-1].Output; strings.Contains(out, c.leak) || !strings.HasSuffix(out, c.output[len(c.output)-7:]) {
			t.Errorf("saved %.80q… %q", out, out[len(out)-7:])
		}
	}
}

func TestFindingPathsAreKept(t *testing.T) {
	s, _ := openT(t)
	started(t, s, "r")
	long := strings.Repeat("directory/", 60) + "a.go"
	got := review(t, s, "r", Report{Agent: "a", Complete: true, Findings: []Finding{
		found("a", "lib/sp  ace.txt", 1, 1), found("b", "lib/sp ace.txt", 1, 1), found("c", long, 1, 1), found("d", "x\nfinding 9: y", 1, 1),
	}})
	if got[0].File != "lib/sp  ace.txt" || got[1].Group == got[0].Group || got[2].File != long || strings.Contains(got[3].File, "\n") {
		t.Errorf("%+v", got)
	}
}
