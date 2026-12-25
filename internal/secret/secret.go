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
	docs  map[int]map[string]string // token count -> normalized JSON -> kind
	allow map[string]bool
}

var (
	varName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	signedParam = regexp.MustCompile(`(?i)^(?:key|sig|signature|x-amz-signature|x-goog-signature)$`)
	secretName  = regexp.MustCompile(`(?i)SECRET|TOKEN|PASSWORD|PASSWD|PASSPHRASE|CREDENTIAL|PRIVATE|API_?KEY|ACCESS_?KEY|_KEY$|_PAT$`)
)

// Names lists the variables in env that hold a credential, going by their names.
func Names(env []string) []string {
	var out []string
	for _, entry := range env {
		if name, _, _ := strings.Cut(entry, "="); secretName.MatchString(name) {
			out = append(out, name)
		}
	}
	return out
}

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
		if strings.Contains(value, "://") {
			s.addURL(name, value)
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

// A credential can itself be a URL. Endpoint settings like TOKEN_URL
// normally identify public services, but their passwords and signed query
// parameters are sensitive regardless of the variable name.
func (s *Scanner) addURL(name, value string) {
	upper := strings.ToUpper(name)
	endpoint := strings.HasSuffix(upper, "_URL") || strings.HasSuffix(upper, "_URI") || strings.HasSuffix(upper, "_ENDPOINT")
	u, err := url.Parse(value)
	// A bare address such as https://registry.npmjs.org has nowhere to hold a
	// credential, whatever its variable is called.
	bare := err == nil && u.User == nil && strings.Trim(u.Path, "/") == "" && u.RawQuery == "" && u.Fragment == ""
	if !bare && ((secretName.MatchString(name) && !endpoint) || strings.Contains(upper, "WEBHOOK")) {
		s.add(name, value)
	}
	if err != nil {
		return
	}
	if password, ok := u.User.Password(); ok {
		s.add(name, password)
		if _, raw, ok := strings.Cut(u.User.String(), ":"); ok {
			s.add(name, raw)
		}
	}
	for param := range strings.SplitSeq(u.RawQuery, "&") {
		k, raw, ok := strings.Cut(param, "=")
		if !ok {
			continue
		}
		key, _ := url.QueryUnescape(k)
		if secretName.MatchString(key) || signedParam.MatchString(key) {
			s.add(name, raw)
			if decoded, err := url.QueryUnescape(raw); err == nil {
				s.add(name, decoded)
			}
		}
	}
}

func (s *Scanner) add(name, value string) {
	if len(value) < minValue || s.allow[value] {
		return
	}
	kind := "env"
	if varName.MatchString(name) {
		kind = "env " + name
	}
	s.addDocument(value, kind)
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

// colored is a terminal's color code, as it is or as JSON and scripts write it.
const colored = `(?:\x1b|\\u001[bB]|\\x1[bB]|\\033|\\e)\[[0-9;:?]*[A-Za-z]`

// token anchors a format at a word boundary, including after an escaped
// newline inside JSON or a color code, whose last letter would otherwise hide
// the boundary.
func token(kind, pattern string, hints ...string) rule {
	return rule{kind, hints, regexp.MustCompile(`(?:\b|\\[nrt]|` + colored + `)(` + pattern + `)`)}
}

const (
	// Config files and variables say aws_secret_access_key; the AWS CLI and SDKs
	// say SecretAccessKey and SessionToken.
	awsField     = `(?i:aws_?secret_?(?:access_?)?key|secret_?access_?key)`
	awsValue     = `[A-Za-z0-9/+]{40}`
	sessionField = `(?i:(?:session|security)_?token)`
	sessionValue = `[A-Za-z0-9/+=]{100,}`
	// Between a field and its value: JSON, shell, INI, XML or a CLI table.
	assign  = `[\\"']*\s*(?:[:=]>?|[>|])\s*[\\"']*`
	pemHead = `-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`
	pemEnd  = `-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`
)

// AWS secrets have no distinctive prefix, so only their field identifies them.
var awsFields = []struct {
	kind        string
	name, value *regexp.Regexp
}{
	{"aws-secret-key", regexp.MustCompile(awsField + `$`), regexp.MustCompile(`^(` + awsValue + `)(?:[^A-Za-z0-9/+=]|$)`)},
	{"aws-session-token", regexp.MustCompile(sessionField + `$`), regexp.MustCompile(`^(` + sessionValue + `)`)},
}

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
	{"aws-secret-key", nil, regexp.MustCompile(
		awsField + assign + `(` + awsValue + `)(?:[^A-Za-z0-9/+=]|$)`)},
	{"aws-session-token", nil, regexp.MustCompile(sessionField + assign + `(` + sessionValue + `)`)},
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
	return s.find(text, false)
}

// First avoids collecting every match when a single finding rejects a patch.
func (s *Scanner) First(text string) *Finding {
	found := s.find(text, true)
	if len(found) == 0 {
		return nil
	}
	return &found[0]
}

func (s *Scanner) find(text string, firstOnly bool) []Finding {
	if s == nil || text == "" {
		return nil
	}
	all := s.textMatches(text, firstOnly)
	structured := s.jsonMatches(text, firstOnly, false)
	all = append(all, structured.docs...)
	all = append(all, structured.scalars...)
	return merge(text, all)
}

// textMatches handles literal values and provider formats, also used on
// decoded JSON strings. A case-insensitive rule cannot rely on a case-sensitive hint.
func (s *Scanner) textMatches(text string, firstOnly bool) []Finding {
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
			if firstOnly {
				break
			}
		}
	}
	for _, r := range rules {
		if len(r.hints) > 0 && !slices.ContainsFunc(r.hints, func(h string) bool { return strings.Contains(text, h) }) {
			continue
		}
		for from := 0; from < len(text); {
			m := r.re.FindStringSubmatchIndex(text[from:])
			if m == nil {
				break
			}
			start, end := from+m[2], from+m[3]
			from += m[1]
			if s.allow[text[start:end]] {
				continue
			}
			all = append(all, Finding{Kind: r.kind, Start: start, End: end})
			if firstOnly {
				break
			}
		}
	}
	return all
}

func merge(text string, all []Finding) []Finding {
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
	return replace(text, s.Find(text), false)
}

func replace(text string, found []Finding, quote bool) string {
	if len(found) == 0 {
		return text
	}
	var b strings.Builder
	at := 0
	for _, f := range found {
		b.WriteString(text[at:f.Start])
		marker := "[REDACTED:" + f.Kind + "]"
		if quote {
			marker = `"` + marker + `"`
		}
		b.WriteString(marker)
		at = f.End
	}
	b.WriteString(text[at:])
	return b.String()
}

// RedactJSON redacts inside keys and scalars, so the result is always valid
// JSON. Text that isn't JSON is redacted as plain text.
func (s *Scanner) RedactJSON(text string) string {
	if s == nil || text == "" {
		return text
	}
	// Match whole objects before scalar redactions alter their contents.
	// Only a complete JSON value may receive quoted replacement markers.
	matches := s.jsonMatches(text, false, false)
	if len(matches.docs) > 0 {
		if !json.Valid([]byte(text)) {
			return s.Redact(text)
		}
		text = replace(text, merge(text, matches.docs), true)
	}
	// An escape can hide a matching field name or value until decoding.
	if len(matches.scalars) == 0 && !strings.Contains(text, `\`) && len(s.textMatches(text, true)) == 0 {
		return text
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || strings.TrimSpace(text[dec.InputOffset():]) != "" {
		return s.Redact(text)
	}
	var changed bool
	v = s.walk("", v, &changed)
	if changed {
		out, err := json.Marshal(v)
		if err != nil {
			return `"[REDACTED]"`
		}
		text = string(out)
	}
	// A value can still span JSON syntax, even after another was redacted.
	// Never emit a bare marker as JSON.
	raw := s.Redact(text)
	if raw == text || json.Valid([]byte(raw)) {
		return raw
	}
	out, err := json.Marshal(raw)
	if err != nil {
		return `"[REDACTED]"`
	}
	return string(out)
}

func (s *Scanner) walk(field string, v any, changed *bool) any {
	switch v := v.(type) {
	case string:
		return s.redactScalar(field, v, changed)
	case json.Number:
		if r := s.redactScalar(field, v.String(), changed); r != v.String() {
			return r // a redaction marker must be a JSON string, not a number
		}
	case []any:
		for i := range v {
			v[i] = s.walk("", v[i], changed)
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[s.redactScalar("", k, changed)] = s.walk(k, e, changed)
		}
		return out
	}
	return v
}

func (s *Scanner) awsMatch(field, value string) (string, int) {
	// Check the original field name before either the key or part of its
	// value can be redacted.
	for _, f := range awsFields {
		if !f.name.MatchString(field) {
			continue
		}
		if m := f.value.FindStringSubmatch(value); m != nil && !s.allow[m[1]] {
			return f.kind, len(m[1])
		}
	}
	return "", 0
}

func (s *Scanner) redactScalar(field, value string, changed *bool) string {
	if kind, n := s.awsMatch(field, value); n > 0 {
		*changed = true
		return "[REDACTED:" + kind + "]" + s.Redact(value[n:])
	}
	out := s.Redact(value)
	if out != value {
		*changed = true
	}
	return out
}
