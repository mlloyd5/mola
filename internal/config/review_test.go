package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const goodFinding = `{"severity":"high","title":"t","file":"a.go","line_start":3,"line_end":null,"body":"b","recommendation":""}`

func reply(findings string) string {
	return `{"verdict":"needs-attention","summary":"s","findings":[` + findings + `],"end_marker":"m"}`
}

func TestParseReview(t *testing.T) {
	r, err := ParseReview("\n" + reply(goodFinding) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	f := r.Findings[0]
	if r.Verdict != VerdictAttention || r.EndMarker != "m" || f.Severity != "high" || *f.LineStart != 3 || f.LineEnd != nil {
		t.Errorf("%+v %+v", r, f)
	}
	if r, err = ParseReview(`{"verdict":"approve","summary":"","findings":[],"end_marker":""}`); err != nil || r.Findings == nil {
		t.Error(r, err)
	}
}

func TestParseReviewRefuses(t *testing.T) {
	without := func(field string) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(goodFinding), &m); err != nil {
			t.Fatal(err)
		}
		delete(m, field)
		b, _ := json.Marshal(m)
		return reply(string(b))
	}
	good := reply(goodFinding)
	for name, c := range map[string]struct{ reply, want string }{
		"empty":             {" \n", "empty"},
		"prose around it":   {"Here it is:\n" + good, "schema"},
		"code fence":        {"```json\n" + good + "\n```", "schema"},
		"text after it":     {good + "\nDone.", "schema"},
		"two":               {good + good, "schema"},
		"cut off":           {good[:len(good)-9], "schema"},
		"null":              {"null", "verdict is missing"},
		"no end marker":     {strings.Replace(good, `,"end_marker":"m"`, "", 1), "end_marker is missing"},
		"no findings":       {`{"verdict":"approve","summary":"","end_marker":"m"}`, "findings is missing"},
		"null findings":     {`{"verdict":"approve","summary":"","findings":null,"end_marker":"m"}`, "findings is missing"},
		"unknown field":     {strings.Replace(good, `"summary"`, `"confidence":1,"summary"`, 1), "confidence"},
		"twice":             {strings.Replace(good, `"summary"`, `"verdict":"approve","summary"`, 1), "verdict"},
		"wrong case":        {strings.Replace(good, `"verdict"`, `"Verdict"`, 1), "Verdict"},
		"unknown verdict":   {strings.Replace(good, "needs-attention", "lgtm", 1), "verdict must be one of approve"},
		"unknown severity":  {strings.Replace(good, "high", "urgent", 1), "findings[0].severity must be one of critical"},
		"line as text":      {strings.Replace(good, ":3,", `:"3",`, 1), "findings[0].line_start must be a whole number"},
		"half a line":       {strings.Replace(good, ":3,", `:3.5,`, 1), "line_start must be a whole number"},
		"no line":           {without("line_end"), "findings[0].line_end is missing"},
		"no recommendation": {without("recommendation"), "findings[0].recommendation is missing"},
		"says nothing":      {strings.NewReplacer(`"t"`, `""`, `"b"`, `" "`).Replace(good), "title and body are empty"},
		"nothing found":     {reply(""), "there are no findings"},
		"too many":          {reply(strings.TrimSuffix(strings.Repeat(goodFinding+",", maxFindings+1), ",")), "at most 200"},
		"too long":          {reply(goodFinding) + strings.Repeat(" ", maxReview), "over 1024 KB"},
	} {
		if r, err := ParseReview(c.reply); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %+v, %v, want an error with %q", name, r, err, c.want)
		}
	}
}

// Codex refuses a schema with an optional or unlisted property.
func TestReviewSchemaIsStrict(t *testing.T) {
	var schema any
	if err := json.Unmarshal([]byte(ReviewSchema), &schema); err != nil {
		t.Fatal(err)
	}
	objects := 0
	var walk func(any)
	walk = func(v any) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		if props, ok := m["properties"].(map[string]any); ok {
			objects++
			required, _ := m["required"].([]any)
			for name := range props {
				if !slices.Contains(required, any(name)) {
					t.Errorf("%s is not required", name)
				}
			}
			if len(required) != len(props) || m["additionalProperties"] != false {
				t.Error("not strict:", m)
			}
		}
		for _, v := range m {
			walk(v)
		}
	}
	walk(schema)
	if objects != 2 {
		t.Errorf("found %d objects", objects)
	}
}

const reviewProject = `
agents:
  reader: {harness: claude-code, access: read}
  editor: {harness: claude-code, access: edit}
  blind: {harness: claude-code, access: none}
  stub: {harness: s}
  mixed: {pool: [reader, blind]}
harnesses: {s: {command: [cat]}}
`

func TestReviewSteps(t *testing.T) {
	for step, want := range map[string]string{
		`{agent: reader, prompt: x, output: review, review_input: d.patch}`:                                                           "",
		`{parallel: {prompt: x, branches: [{agent: reader}, {agent: stub}, {agent: editor}]}, output: review, review_input: d.patch}`: "",
		`{agent: reader, prompt: x, output: review}`:                                                                                  "needs review_input",
		`{agent: reader, prompt: x, review_input: d.patch}`:                                                                           "review_input needs output: review",
		`{shell: x, output: review, review_input: d.patch}`:                                                                           "is for prompt steps",
		`{parallel: {agent: reader, count: 2, prompt: x, select: vote}, output: review, review_input: d.patch}`:                       "is for prompt steps",
		`{agent: blind, prompt: x, output: review, review_input: d.patch}`:                                                            "agent blind has access: none",
		`{agent: mixed, prompt: x, output: review, review_input: d.patch}`:                                                            "agent blind has access: none",
		`{agent: reader, prompt: x, output: reviews}`:                                                                                 "output must be text, json or review",
	} {
		p, err := project(t, reviewProject, map[string]string{"f": "steps: {look: " + step + "}\n"})
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", step, err, want)
		}
		if err == nil {
			got := strings.Join(p.ReviewWarnings(), "\n")
			if strings.Contains(step, "editor") != (got == "f: step look: reviewer editor can change files; set access: read") {
				t.Errorf("%s: warnings %q", step, got)
			}
		}
	}
}

// A worktree has only what is committed, so what is to review may be missing.
func TestReviewInWorktreesWarns(t *testing.T) {
	p, err := project(t, reviewProject, map[string]string{"f": "steps: {look: {parallel: {agent: reader, count: 2, prompt: x, worktree: true}, output: review, review_input: d.patch}}\n"})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.ReviewWarnings(); len(got) != 1 || !strings.Contains(got[0], "f: step look: with worktree: true the reviewers see only what is committed") {
		t.Errorf("%q", got)
	}
}
