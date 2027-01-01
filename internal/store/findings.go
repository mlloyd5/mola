package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/printable"
)

// findingMigration adds what reviewers said. review_reports has a row for each
// reviewer, also one whose reply couldn't be used. branch is as in invocations.
// finding_runs keeps every command that was run to reproduce a finding.
const findingMigration = `
CREATE TABLE review_reports(
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch INTEGER NOT NULL, step TEXT NOT NULL,
 agent TEXT NOT NULL, complete INTEGER NOT NULL, detail TEXT NOT NULL, verdict TEXT NOT NULL, summary TEXT NOT NULL,
 workdir TEXT NOT NULL, head TEXT NOT NULL, dirty INTEGER NOT NULL, at TEXT NOT NULL,
 PRIMARY KEY(run_id,seq,branch)
);
CREATE TABLE findings(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 run_id TEXT NOT NULL, seq INTEGER NOT NULL, branch INTEGER NOT NULL, group_id INTEGER NOT NULL DEFAULT 0,
 severity TEXT NOT NULL, title TEXT NOT NULL, file TEXT NOT NULL, line_start INTEGER, line_end INTEGER,
 body TEXT NOT NULL, recommendation TEXT NOT NULL,
 status TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', decided_at TEXT NOT NULL DEFAULT ''
);
CREATE INDEX findings_run ON findings(run_id,seq,branch);
CREATE TABLE finding_runs(
 id INTEGER PRIMARY KEY AUTOINCREMENT, finding_id INTEGER NOT NULL REFERENCES findings(id),
 command TEXT NOT NULL, exit INTEGER NOT NULL, output TEXT NOT NULL,
 workdir TEXT NOT NULL, head TEXT NOT NULL, dirty INTEGER NOT NULL, by_run TEXT NOT NULL, at TEXT NOT NULL
);
CREATE INDEX finding_runs_finding ON finding_runs(finding_id);
`

// Finding statuses. A run can only bring one from candidate to reproduced. The
// operator decides the rest. Nothing sets refuted yet.
const (
	FindingCandidate  = "candidate"
	FindingReproduced = "reproduced" // a command showed the problem
	FindingConfirmed  = "confirmed"
	FindingRefuted    = "refuted"
	FindingDismissed  = "dismissed"
	FindingInvalid    = "invalid" // the file or the lines don't exist
)

// FindingStatuses lists every status in the order a finding goes through them.
var FindingStatuses = []string{FindingCandidate, FindingReproduced, FindingConfirmed, FindingRefuted, FindingDismissed, FindingInvalid}

// Report is what one reviewer of a step returned. An incomplete one has no
// findings, and Detail says why nothing can be concluded from it.
type Report struct {
	RunID    string    `json:"run_id"`
	Seq      int       `json:"seq"`
	Branch   int       `json:"branch"`
	Step     string    `json:"step"`
	Agent    string    `json:"agent"`
	Complete bool      `json:"complete"`
	Detail   string    `json:"detail,omitempty"`
	Verdict  string    `json:"verdict,omitempty"`
	Summary  string    `json:"summary,omitempty"`
	Workdir  string    `json:"workdir,omitempty"`
	Base     string    `json:"base,omitempty"` // the commit before the first reviewed one, with review_base
	Head     string    `json:"head,omitempty"` // of Workdir when the review started, "" outside Git
	Dirty    bool      `json:"dirty"`          // there were changes that Head doesn't have
	At       string    `json:"at"`
	Findings []Finding `json:"-"`
}

// Finding is one problem that a reviewer reported.
type Finding struct {
	ID     int64  `json:"id"`
	RunID  string `json:"run_id"`
	Seq    int    `json:"seq"`
	Branch int    `json:"branch"`
	Step   string `json:"step"`
	Agent  string `json:"agent"`
	// Group is the lowest ID of the findings of the same step visit that are
	// about overlapping lines of the same file.
	Group          int64  `json:"group_id"`
	Severity       string `json:"severity"`
	Title          string `json:"title"`
	File           string `json:"file"`       // from the top of the checkout
	LineStart      *int   `json:"line_start"` // nil if it is about the whole file
	LineEnd        *int   `json:"line_end"`
	Body           string `json:"body"`
	Recommendation string `json:"recommendation,omitempty"`
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"` // for the status
	Workdir        string `json:"workdir,omitempty"`
	Head           string `json:"head,omitempty"`
	Dirty          bool   `json:"dirty"`
	At             string `json:"at"`
	DecidedAt      string `json:"decided_at,omitempty"`
}

// Location is the file with the lines, as in main.go:3-5.
func (f Finding) Location() string {
	switch {
	case f.LineStart == nil:
		return f.File
	case f.LineEnd == nil || *f.LineEnd == *f.LineStart:
		return fmt.Sprintf("%s:%d", f.File, *f.LineStart)
	}
	return fmt.Sprintf("%s:%d-%d", f.File, *f.LineStart, *f.LineEnd)
}

// Reproduction is one run of a command that should show the problem.
type Reproduction struct {
	FindingID int64  `json:"finding_id"`
	Command   string `json:"command"`
	Exit      int    `json:"exit"`
	Output    string `json:"output"` // its end
	Workdir   string `json:"workdir"`
	Head      string `json:"head,omitempty"`
	Dirty     bool   `json:"dirty"`
	ByRun     string `json:"by_run,omitempty"` // "" for the operator
	At        string `json:"at"`
}

// Limits on saved text. The whole reply stays in the run directory.
const (
	maxLine     = 300
	maxPath     = 4 << 10 // longer than any path a file can have
	maxBody     = 8 << 10
	maxEvidence = 4 << 10
)

// clean prepares text from a model that read untrusted code: no secrets, and
// nothing that changes how a terminal shows what follows. Text has to be cut
// after this, not before, or a cut can leave part of a secret behind.
func (s *Store) clean(text string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && printable.Unsafe(r) {
			return '\uFFFD'
		}
		return r
	}, strings.ReplaceAll(strings.ToValidUTF8(s.Secrets.Redact(text), "\uFFFD"), "\r\n", "\n"))
}

func (s *Store) reviewText(text string, limit int) string {
	text = s.clean(text)
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "… [cut by Mola]"
	}
	return text
}

// reviewLine redacts before it joins the lines, since a secret can have
// several, and reviewText does so afterwards, since a line break can hide one.
func (s *Store) reviewLine(text string) string {
	return s.reviewText(strings.Join(strings.Fields(s.Secrets.Redact(text)), " "), maxLine)
}

// reviewPath keeps the spaces of a file's name. No file that Mola finds has a
// line break in it.
func (s *Store) reviewPath(name string) string {
	return strings.ReplaceAll(s.reviewText(name, maxPath), "\n", "\uFFFD")
}

// evidence is the end of a command's output, which says how it went.
func (s *Store) evidence(output string) string {
	output = strings.TrimSpace(s.clean(output))
	if cut := len(output) - maxEvidence; cut > 0 {
		output = "[cut by Mola] …" + strings.ToValidUTF8(output[cut:], "")
	}
	return output
}

// AddReports saves what the reviewers of one step visit returned, before the
// step itself is saved. It returns the reports as saved, with the findings'
// IDs and groups. Like an agent call, it fails once the run is over.
func (s *Store) AddReports(ctx context.Context, run string, seq int, step string, reports []Report) ([]Report, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// An update that changes nothing, not a select: while another process
	// writes, SQLite waits only if the transaction starts with a write.
	active, err := changed(tx.ExecContext(ctx, `UPDATE runs SET steps=steps WHERE id=? AND status='running'
 AND NOT EXISTS(SELECT 1 FROM inbox WHERE run_id=runs.id AND state!='running')`, run))
	if err != nil {
		return nil, err
	}
	if active == 0 {
		return nil, errors.New("run is no longer active")
	}
	at, all := now(), []*Finding{}
	out := slices.Clone(reports)
	for i := range out {
		r := &out[i]
		r.RunID, r.Seq, r.Step, r.At = run, seq, step, at
		r.Detail, r.Summary = s.reviewText(r.Detail, maxBody), s.reviewText(r.Summary, maxBody)
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_reports(run_id,seq,branch,step,agent,complete,detail,verdict,summary,workdir,base,head,dirty,at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, run, seq, r.Branch, step, r.Agent, r.Complete, r.Detail, r.Verdict, r.Summary, r.Workdir, r.Base, r.Head, r.Dirty, at); err != nil {
			return nil, err
		}
		r.Findings = slices.Clone(r.Findings)
		for j := range r.Findings {
			f := &r.Findings[j]
			f.RunID, f.Seq, f.Branch, f.Step, f.Agent, f.At = run, seq, r.Branch, step, r.Agent, at
			f.Workdir, f.Head, f.Dirty = r.Workdir, r.Head, r.Dirty
			f.Title, f.File, f.Reason = s.reviewLine(f.Title), s.reviewPath(f.File), s.reviewLine(f.Reason)
			f.Body, f.Recommendation = s.reviewText(f.Body, maxBody), s.reviewText(f.Recommendation, maxBody)
			if f.Status == "" {
				f.Status = FindingCandidate
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO findings(run_id,seq,branch,severity,title,file,line_start,line_end,body,recommendation,status,reason)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, run, seq, r.Branch, f.Severity, f.Title, f.File, f.LineStart, f.LineEnd, f.Body, f.Recommendation, f.Status, f.Reason)
			if err != nil {
				return nil, err
			}
			if f.ID, err = res.LastInsertId(); err != nil {
				return nil, err
			}
			all = append(all, f)
		}
	}
	group(all)
	for _, f := range all {
		if _, err := tx.ExecContext(ctx, "UPDATE findings SET group_id=? WHERE id=?", f.Group, f.ID); err != nil {
			return nil, err
		}
	}
	if _, err := changed(tx.ExecContext(ctx, indexFindings, run, seq)); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// group puts findings together that are about overlapping lines of a file, as
// several reviewers often report one problem. Titles aren't compared: they are
// a model's words, and a wrong match would hide a finding. One about a whole
// file overlaps only others that are.
func group(all []*Finding) {
	start := func(f *Finding) int {
		if f.LineStart == nil {
			return 0
		}
		return *f.LineStart
	}
	sorted := slices.Clone(all)
	slices.SortStableFunc(sorted, func(a, b *Finding) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(start(a), start(b)))
	})
	var members []*Finding
	last := 0
	for _, f := range sorted {
		f.Group = f.ID
		if f.Status == FindingInvalid {
			continue
		}
		end := start(f)
		if f.LineEnd != nil {
			end = *f.LineEnd
		}
		if len(members) == 0 || members[0].File != f.File || start(f) > last {
			members, last = nil, end
		}
		members, last = append(members, f), max(last, end)
		lowest := f.ID
		for _, m := range members {
			lowest = min(lowest, m.Group)
		}
		for _, m := range members {
			m.Group = lowest
		}
	}
}

// indexFindings adds the findings of step visit ?2 of run ?1 to the full-text
// index. A finding keeps its row when its status changes.
const indexFindings = indexInto + `
SELECT 'finding',run_id,seq,branch,step,at,` + indexBody + ` FROM (
 SELECT f.id,f.run_id,f.seq,f.branch,r.step,r.at,
  'finding '||f.id||', '||f.severity||': '||f.title||char(10)||f.file||char(10)||f.body||char(10)||f.recommendation body
 FROM findings f JOIN review_reports r USING(run_id,seq,branch)
) WHERE run_id=?1 AND seq=?2 AND` + notHoldout + ` ORDER BY id`

const findingColumns = `SELECT f.id,f.run_id,f.seq,f.branch,r.step,r.agent,f.group_id,f.severity,f.title,f.file,f.line_start,f.line_end,
 f.body,f.recommendation,f.status,f.reason,r.workdir,r.head,r.dirty,r.at,f.decided_at
 FROM findings f JOIN review_reports r USING(run_id,seq,branch) `

func scanFinding(row interface{ Scan(...any) error }) (Finding, error) {
	var f Finding
	err := row.Scan(&f.ID, &f.RunID, &f.Seq, &f.Branch, &f.Step, &f.Agent, &f.Group, &f.Severity, &f.Title, &f.File, &f.LineStart, &f.LineEnd,
		&f.Body, &f.Recommendation, &f.Status, &f.Reason, &f.Workdir, &f.Head, &f.Dirty, &f.At, &f.DecidedAt)
	return f, err
}

// FindingFilter says which findings to list. Empty fields don't filter.
type FindingFilter struct {
	Run    string
	Status string
	// Reader is the run that asks. It sees no other run that is a holdout.
	Reader string
	Limit  int
}

// Findings lists findings, those of the newest run first and in each step
// visit the worst first.
func (s *Store) Findings(ctx context.Context, q FindingFilter) ([]Finding, error) {
	if q.Limit <= 0 {
		q.Limit = -1
	}
	rows, err := s.db.QueryContext(ctx, findingColumns+`WHERE (@run='' OR f.run_id=@run) AND (@status='' OR f.status=@status) AND `+visible+`
 ORDER BY r.at DESC,f.run_id,f.seq DESC,CASE f.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END,f.group_id,f.id LIMIT @limit`,
		sql.Named("run", q.Run), sql.Named("status", q.Status), sql.Named("reader", q.Reader), sql.Named("limit", q.Limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Finding{}
	for rows.Next() {
		f, err := scanFinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// visible hides the reports r of holdout runs from @reader, which is empty for
// the operator.
const visible = `(@reader='' OR r.run_id=@reader OR NOT EXISTS(SELECT 1 FROM run_profiles p WHERE p.run_id=r.run_id AND p.holdout))`

// Finding returns one finding, for reader as in FindingFilter.
func (s *Store) Finding(ctx context.Context, id int64, reader string) (Finding, error) {
	f, err := scanFinding(s.db.QueryRowContext(ctx, findingColumns+"WHERE f.id=@id AND "+visible, sql.Named("id", id), sql.Named("reader", reader)))
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("there is no finding %d", id)
	}
	return f, err
}

const reportColumns = `SELECT r.run_id,r.seq,r.branch,r.step,r.agent,r.complete,r.detail,r.verdict,r.summary,r.workdir,r.base,r.head,r.dirty,r.at
 FROM review_reports r `

// Reports lists the reviewers of a run, without their findings, for reader as
// in FindingFilter.
func (s *Store) Reports(ctx context.Context, run, reader string) ([]Report, error) {
	return s.reports(ctx, `WHERE r.run_id=@run AND `+visible+` ORDER BY r.seq,r.branch`, sql.Named("run", run), sql.Named("reader", reader))
}

// IncompleteReports lists the newest reviews of all runs that say nothing
// about the code, back to the time since, or all if that is empty.
func (s *Store) IncompleteReports(ctx context.Context, since, reader string, limit int) ([]Report, error) {
	return s.reports(ctx, `WHERE NOT r.complete AND r.at>=@since AND `+visible+` ORDER BY r.at DESC,r.run_id,r.seq DESC,r.branch LIMIT @limit`,
		sql.Named("since", since), sql.Named("reader", reader), sql.Named("limit", limit))
}

func (s *Store) reports(ctx context.Context, where string, args ...any) ([]Report, error) {
	rows, err := s.db.QueryContext(ctx, reportColumns+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Report{}
	for rows.Next() {
		var r Report
		if err := rows.Scan(&r.RunID, &r.Seq, &r.Branch, &r.Step, &r.Agent, &r.Complete, &r.Detail, &r.Verdict, &r.Summary, &r.Workdir, &r.Base, &r.Head, &r.Dirty, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddReproduction saves a command that was run for a finding, and returns the
// finding as it is then. Exit code 1 says that the problem is there. It makes
// a candidate reproduced and changes no other status: a run may add evidence,
// but not undo what the operator decided.
func (s *Store) AddReproduction(ctx context.Context, r Reproduction) (Finding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Finding{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO finding_runs(finding_id,command,exit,output,workdir,head,dirty,by_run,at) VALUES(?,?,?,?,?,?,?,?,?)`,
		r.FindingID, s.reviewText(r.Command, maxBody), r.Exit, s.evidence(r.Output), r.Workdir, r.Head, r.Dirty, r.ByRun, now()); err != nil {
		return Finding{}, err
	}
	if r.Exit == 1 {
		if _, err := tx.ExecContext(ctx, "UPDATE findings SET status=? WHERE id=? AND status=?", FindingReproduced, r.FindingID, FindingCandidate); err != nil {
			return Finding{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Finding{}, err
	}
	return s.Finding(ctx, r.FindingID, "")
}

// Reproductions lists the commands that were run for a finding, oldest first.
func (s *Store) Reproductions(ctx context.Context, finding int64) ([]Reproduction, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT finding_id,command,exit,output,workdir,head,dirty,by_run,at
 FROM finding_runs WHERE finding_id=? ORDER BY id`, finding)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Reproduction{}
	for rows.Next() {
		var r Reproduction
		if err := rows.Scan(&r.FindingID, &r.Command, &r.Exit, &r.Output, &r.Workdir, &r.Head, &r.Dirty, &r.ByRun, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DecideFinding records what the operator thinks of a finding: confirmed or
// dismissed, with an optional reason. A later decision replaces it. It changes
// nothing else: no ticket, approval or code depends on it. The caller has to
// make sure that it is the operator who decides.
func (s *Store) DecideFinding(ctx context.Context, id int64, status, reason string) (Finding, error) {
	if status != FindingConfirmed && status != FindingDismissed {
		return Finding{}, fmt.Errorf("a finding can be %s or %s, not %s", FindingConfirmed, FindingDismissed, status)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE findings SET status=?,reason=?,decided_at=? WHERE id=?", status, s.reviewText(reason, maxBody), now(), id); err != nil {
		return Finding{}, err
	}
	return s.Finding(ctx, id, "")
}
