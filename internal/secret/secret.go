// Package secret finds credentials in text that Mola is about to save. It is a
// safety net for accidents, not a barrier against a worker hiding a secret:
// encoded, split or unfamiliar credentials pass through.
package secret

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Shorter values ("postgres", "true", "200000") would match unrelated text.
const minValue = 12

// Finding locates a credential without repeating it.
type Finding struct {
	Kind       string
	Line       int // 1-based
	Start, End int // byte offsets
}

type known struct{ kind, text string }

// Scanner matches the values of secret-looking variables and common key
// formats. A nil Scanner finds nothing.
type Scanner struct {
	known []known
	allow map[string]bool
}

var (
	varName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	secretName = regexp.MustCompile(`(?i)SECRET|TOKEN|PASSWORD|PASSWD|PASSPHRASE|CREDENTIAL|PRIVATE|API_?KEY|ACCESS_?KEY|_KEY$|_PAT$`)
)

// New builds a scanner from KEY=value entries. Text listed in allow is known to
// be harmless, such as a fixture key, and is never reported.
func New(env, allow []string) *Scanner {
	s := &Scanner{allow: map[string]bool{}}
	for _, a := range allow {
		s.allow[a] = true
	}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		value = strings.TrimSpace(value)
		// A connection URL is only secret because of its password.
		if strings.Contains(value, "://") {
			u, err := url.Parse(value)
			if err != nil || u.User == nil {
				continue
			}
			password, _ := u.User.Password()
			s.add(name, password)
			// The raw form differs when the password is percent-encoded.
			if _, raw, ok := strings.Cut(u.User.String(), ":"); ok {
				s.add(name, raw)
			}
			continue
		}
		if !secretName.MatchString(name) {
			continue
		}
		// GOOGLE_APPLICATION_CREDENTIALS and friends name a file.
		if filepath.IsAbs(value) {
			if _, err := os.Stat(value); err == nil {
				continue
			}
		}
		s.add(name, value)
	}
	return s
}

func (s *Scanner) add(name, value string) {
	if len(value) < minValue || s.allow[value] {
		return
	}
	kind := "env"
	if varName.MatchString(name) {
		kind = "env " + name
	}
	texts := []string{value}
	// Agents and scripts often report through JSON, which escapes the value.
	for _, html := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(html)
		if enc.Encode(value) == nil {
			quoted := strings.TrimSuffix(b.String(), "\n")
			texts = append(texts, quoted[1:len(quoted)-1])
		}
	}
	for _, text := range texts {
		if k := (known{kind, text}); len(text) >= minValue && !slices.ContainsFunc(s.known, func(o known) bool { return o.text == text }) {
			s.known = append(s.known, k)
		}
	}
}

// rule is a distinctive key format. The first group is the credential. Hints
// skip the regular expression for text that cannot match.
type rule struct {
	kind  string
	hints []string
	re    *regexp.Regexp
}

// token anchors a format at a word boundary, including after an escaped
// newline inside JSON, where the "n" would otherwise hide the boundary.
func token(kind, pattern string, hints ...string) rule {
	return rule{kind, hints, regexp.MustCompile(`(?:\b|\\[nrt])(` + pattern + `)`)}
}

const (
	pemHead = `-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`
	pemEnd  = `-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`
)

var rules = []rule{
	// A complete key, or a header followed by key material when the end was cut
	// off. A header alone is ordinary text. Separators allow for diff prefixes
	// and JSON escapes.
	{"private-key", []string{"PRIVATE KEY"}, regexp.MustCompile(
		`(` + pemHead + `[A-Za-z0-9+/=\s\\:,.()-]{40,}?` + pemEnd +
			`|` + pemHead + `(?:(?:[\s+-]|\\[nr])*[A-Za-z0-9+/=]{16,})+(?:(?:[\s+-]|\\[nr])+[A-Za-z0-9+/=]+\z)?)`)},
	token("anthropic-key", `sk-ant-[A-Za-z0-9_-]{20,}`, "sk-ant-"),
	token("openai-key", `sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`, "sk-"),
	token("api-key", `sk-(?:or-v1-)?[A-Za-z0-9]{40,}`, "sk-"),
	token("github-token", `gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{60,}`, "gh", "github_pat_"),
	token("gitlab-token", `glpat-[A-Za-z0-9_-]{20,}`, "glpat-"),
	token("aws-access-key", `(?:AKIA|ASIA)[A-Z2-7]{16}\b`, "AKIA", "ASIA"),
	{"aws-secret-key", []string{"cret", "CRET"}, regexp.MustCompile(
		`(?i:aws_?secret_?(?:access_?)?key)[\\"']*\s*[:=]\s*[\\"']*([A-Za-z0-9/+]{40})(?:[^A-Za-z0-9/+=]|$)`)},
	token("google-key", `AIza[A-Za-z0-9_-]{35}|GOCSPX-[A-Za-z0-9_-]{28}`, "AIza", "GOCSPX-"),
	token("slack-token", `xox[abeoprs]-[A-Za-z0-9-]{10,}|xapp-[A-Za-z0-9-]{20,}`, "xox", "xapp-"),
	token("slack-webhook", `https://hooks\.slack\.com/services/T[A-Za-z0-9]+/B[A-Za-z0-9]+/[A-Za-z0-9]{20,}`, "hooks.slack.com"),
	token("stripe-key", `[sr]k_live_[A-Za-z0-9]{20,}`, "k_live_"),
	token("npm-token", `npm_[A-Za-z0-9]{36}`, "npm_"),
	token("pypi-token", `pypi-[A-Za-z0-9_-]{50,}`, "pypi-"),
	token("huggingface-token", `hf_[A-Za-z0-9]{34,}`, "hf_"),
	token("jwt", `eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`, "eyJ"),
}

// Find returns findings in order. Overlapping matches are merged.
func (s *Scanner) Find(text string) []Finding {
	if s == nil || text == "" {
		return nil
	}
	var all []Finding
	for _, k := range s.known {
		for from := 0; ; {
			i := strings.Index(text[from:], k.text)
			if i < 0 {
				break
			}
			start := from + i
			from = start + len(k.text)
			all = append(all, Finding{Kind: k.kind, Start: start, End: from})
		}
	}
	for _, r := range rules {
		if !slices.ContainsFunc(r.hints, func(h string) bool { return strings.Contains(text, h) }) {
			continue
		}
		for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
			if !s.allow[text[m[2]:m[3]]] {
				all = append(all, Finding{Kind: r.kind, Start: m[2], End: m[3]})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b Finding) int { return a.Start - b.Start })
	out := all[:0]
	line, at := 1, 0
	for _, f := range all {
		if n := len(out); n > 0 && f.Start < out[n-1].End {
			out[n-1].End = max(out[n-1].End, f.End)
			continue
		}
		line += strings.Count(text[at:f.Start], "\n")
		f.Line, at = line, f.Start
		out = append(out, f)
	}
	return out
}

// Redact replaces each credential with its kind. The marker needs no escaping
// inside a JSON string.
func (s *Scanner) Redact(text string) string {
	found := s.Find(text)
	if len(found) == 0 {
		return text
	}
	var b strings.Builder
	at := 0
	for _, f := range found {
		b.WriteString(text[at:f.Start])
		b.WriteString("[REDACTED:" + f.Kind + "]")
		at = f.End
	}
	b.WriteString(text[at:])
	return b.String()
}

// RedactJSON redacts inside keys and scalars, so the result is always valid
// JSON. Text that isn't JSON is redacted as plain text.
func (s *Scanner) RedactJSON(text string) string {
	if len(s.Find(text)) == 0 {
		return text
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return s.Redact(text)
	}
	out, err := json.Marshal(s.walk(v))
	if err != nil {
		return s.Redact(text)
	}
	return string(out)
}

func (s *Scanner) walk(v any) any {
	switch v := v.(type) {
	case string:
		return s.Redact(v)
	case json.Number:
		if r := s.Redact(v.String()); r != v.String() {
			return r
		}
	case []any:
		for i := range v {
			v[i] = s.walk(v[i])
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[s.Redact(k)] = s.walk(e)
		}
		return out
	}
	return v
}
