package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/mlloyd5/mola/internal/harness"
)

// OutputReview is the output of a step whose agents review a file. Mola checks
// each reply against ReviewSchema and saves its findings.
const OutputReview = "review"

// Review verdicts.
const (
	VerdictApprove   = "approve"
	VerdictAttention = "needs-attention"
)

// Severities a finding can have, worst first.
var Severities = []string{"critical", "high", "medium", "low"}

// ReviewSchema is the JSON Schema of a reply. Codex accepts a schema only if
// every property is required and no others are allowed.
const ReviewSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["verdict", "summary", "findings", "end_marker"],
  "properties": {
    "verdict": {"type": "string", "enum": ["approve", "needs-attention"]},
    "summary": {"type": "string"},
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["severity", "title", "file", "line_start", "line_end", "body", "recommendation"],
        "properties": {
          "severity": {"type": "string", "enum": ["critical", "high", "medium", "low"]},
          "title": {"type": "string"},
          "file": {"type": "string"},
          "line_start": {"type": ["integer", "null"]},
          "line_end": {"type": ["integer", "null"]},
          "body": {"type": "string"},
          "recommendation": {"type": "string"}
        }
      }
    },
    "end_marker": {"type": "string"}
  }
}`

// Limits on a reply. One above them isn't cut, because nobody could tell what
// is missing.
const (
	maxReview   = 1 << 20
	maxFindings = 200
)

// Review is a reviewer's reply that matches ReviewSchema.
type Review struct {
	Verdict   string    `json:"verdict"`
	Summary   string    `json:"summary"`
	Findings  []Finding `json:"findings"`
	EndMarker string    `json:"end_marker"`
}

// Finding is one problem as the reviewer wrote it. Nothing in it is checked
// against the code yet. Without lines it is about the whole file.
type Finding struct {
	Severity       string `json:"severity"`
	Title          string `json:"title"`
	File           string `json:"file"`
	LineStart      *int   `json:"line_start"`
	LineEnd        *int   `json:"line_end"`
	Body           string `json:"body"`
	Recommendation string `json:"recommendation"`
}

// The same with every field optional, to tell a missing one from an empty one.
type (
	rawReview struct {
		Verdict   *string       `json:"verdict"`
		Summary   *string       `json:"summary"`
		Findings  *[]rawFinding `json:"findings"`
		EndMarker *string       `json:"end_marker"`
	}
	rawFinding struct {
		Severity       *string        `json:"severity"`
		Title          *string        `json:"title"`
		File           *string        `json:"file"`
		LineStart      jsontext.Value `json:"line_start"`
		LineEnd        jsontext.Value `json:"line_end"`
		Body           *string        `json:"body"`
		Recommendation *string        `json:"recommendation"`
	}
)

// ParseReview reads a reply, all of which must be one JSON object that matches
// ReviewSchema. CLIs only promise JSON syntax, and some not even that. A reply
// that needs guessing isn't a review: half of one could look clean.
func ParseReview(reply string) (*Review, error) {
	if strings.TrimSpace(reply) == "" {
		return nil, errors.New("the reply is empty")
	}
	if len(reply) > maxReview {
		return nil, fmt.Errorf("the reply is over %d KB", maxReview>>10)
	}
	var raw rawReview
	if err := json.Unmarshal([]byte(reply), &raw, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("the reply doesn't match the review schema: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	r := &Review{Findings: []Finding{}}
	var p parser
	r.Verdict = p.oneOf("verdict", raw.Verdict, VerdictApprove, VerdictAttention)
	r.Summary = p.text("summary", raw.Summary)
	r.EndMarker = p.text("end_marker", raw.EndMarker)
	if raw.Findings == nil {
		p.fail("findings", "is missing")
		return nil, p.err
	}
	if n := len(*raw.Findings); n > maxFindings {
		p.fail("findings", fmt.Sprintf("has %d entries, and Mola takes at most %d", n, maxFindings))
	}
	for i, f := range *raw.Findings {
		at := fmt.Sprintf("findings[%d].", i)
		out := Finding{
			Severity: p.oneOf(at+"severity", f.Severity, Severities...),
			Title:    p.text(at+"title", f.Title), File: p.text(at+"file", f.File),
			LineStart: p.line(at+"line_start", f.LineStart), LineEnd: p.line(at+"line_end", f.LineEnd),
			Body: p.text(at+"body", f.Body), Recommendation: p.text(at+"recommendation", f.Recommendation),
		}
		if out.Title == "" && out.Body == "" {
			p.fail(at+"title", "and body are empty")
		}
		r.Findings = append(r.Findings, out)
	}
	if p.err == nil && r.Verdict == VerdictAttention && len(r.Findings) == 0 {
		p.fail("verdict", "is needs-attention, but there are no findings")
	}
	if p.err != nil {
		return nil, p.err
	}
	return r, nil
}

// parser keeps the first thing that is wrong.
type parser struct{ err error }

func (p *parser) fail(field, problem string) {
	if p.err == nil {
		p.err = fmt.Errorf("the reply doesn't match the review schema: %s %s", field, problem)
	}
}

func (p *parser) text(field string, v *string) string {
	if v == nil {
		p.fail(field, "is missing")
		return ""
	}
	return strings.TrimSpace(*v)
}

func (p *parser) oneOf(field string, v *string, want ...string) string {
	s := p.text(field, v)
	if v != nil && !slices.Contains(want, s) {
		p.fail(field, "must be one of "+strings.Join(want, ", "))
	}
	return s
}

func (p *parser) line(field string, v jsontext.Value) *int {
	if v == nil {
		p.fail(field, "is missing (use null for the whole file)")
		return nil
	}
	if v.Kind() == 'n' {
		return nil
	}
	n, err := strconv.Atoi(string(v))
	if err != nil {
		p.fail(field, "must be a whole number or null")
		return nil
	}
	return &n
}

// checkReview validates output: review and its input.
func (p *Project) checkReview(st *Step) error {
	if st.Output != OutputReview {
		for key, value := range map[string]string{"review_input": st.ReviewInput, "review_base": st.ReviewBase} {
			if value != "" {
				return fmt.Errorf("step %s: %s needs output: review", st.ID, key)
			}
		}
		if st.Fix != "" {
			return fmt.Errorf("step %s: fix needs output: review", st.ID)
		}
		return nil
	}
	if st.Kind != KindPrompt && (st.Kind != KindParallel || st.Parallel.SelectMode() != SelectAll) {
		return fmt.Errorf("step %s: output: review is for prompt steps, and for parallel ones with select: all", st.ID)
	}
	base := strings.TrimSpace(st.ReviewBase) != ""
	if base && st.ReviewInput != "" {
		return fmt.Errorf("step %s: set one of review_input and review_base", st.ID)
	}
	if !base && strings.TrimSpace(st.ReviewInput) == "" {
		return fmt.Errorf("step %s: output: review needs review_input, the file to review, such as a diff that an earlier step wrote, or review_base, the commit or branch since which the commits are reviewed", st.ID)
	}
	for _, name := range p.reviewers(st) {
		if p.Agents[name].Access == harness.AccessNone {
			return fmt.Errorf("step %s: agent %s has access: none, so it can't read the file it should review; use access: read", st.ID, name)
		}
	}
	if base {
		return p.checkReviewBase(st)
	}
	return nil
}

// reviewers lists the concrete agents that can review in the step.
func (p *Project) reviewers(st *Step) []string {
	names := p.members(st.Agent)
	if st.Parallel != nil {
		names = nil
		for _, b := range st.Parallel.Resolved() {
			names = append(names, p.members(b.Agent)...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// ReviewWarnings lists reviewers whose CLI could be told not to change files,
// but isn't. Mola still notices a change afterwards and drops the review. It
// also lists reviews in worktrees, which start from the last commit.
func (p *Project) ReviewWarnings() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		for _, st := range p.Flows[name].Steps {
			if st.Output != OutputReview {
				continue
			}
			if st.Parallel != nil && st.Parallel.Worktree && st.ReviewBase == "" {
				out = append(out, fmt.Sprintf("%s: step %s: with worktree: true the reviewers see only what is committed; if the change under review isn't, leave worktree out", name, st.ID))
			}
			for _, r := range p.reviewers(st) {
				if a := p.Agents[r]; !a.ReadOnly() && p.Vendor(a) != "" {
					out = append(out, fmt.Sprintf("%s: step %s: reviewer %s can change files; set access: read", name, st.ID, r))
				}
			}
		}
	}
	return out
}
