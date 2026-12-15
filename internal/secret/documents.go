package secret

import (
	"encoding/json"
	"encoding/json/jsontext"
	"strings"
)

// RedactEvent requires an object, not merely valid JSON. A whole-document
// credential becomes a string in ordinary output. Never schedule that string
// (or the empty placeholder we retain for an unusable delivery).
func (s *Scanner) RedactEvent(text string) (string, bool) {
	clean := strings.TrimSpace(s.RedactJSON(text))
	if !strings.HasPrefix(clean, "{") || !json.Valid([]byte(clean)) {
		return "{}", false
	}
	return clean, true
}

// Format sorts keys and normalizes whitespace and escapes without converting
// numbers to float64. Token count is invariant under these transformations.
func normalized(text string) string {
	v := jsontext.Value(text)
	if v.Format(jsontext.ReorderRawObjects(true)) != nil {
		return ""
	}
	return string(v)
}

func (s *Scanner) addDocument(value, kind string) {
	if value[0] != '{' && value[0] != '[' {
		return
	}
	doc := normalized(value)
	if doc == "" {
		return
	}
	d := jsontext.NewDecoder(strings.NewReader(doc))
	n := 0
	for {
		if _, err := d.ReadToken(); err != nil {
			break
		}
		n++
	}
	if s.docs == nil {
		s.docs = make(map[int]map[string]string)
	}
	if s.docs[n] == nil {
		s.docs[n] = make(map[string]string)
	}
	if s.docs[n][doc] == "" {
		s.docs[n][doc] = kind
	}
}

// Look through one layer of string encoding, not an unbounded chain of
// strings containing other strings. Raw offsets inside escapes aren't the
// decoded offsets, so a finding covers the string contents, not its quotes.
func (s *Scanner) stringKind(field, value string) string {
	if kind, _ := s.awsMatch(field, value); kind != "" {
		return kind
	}
	if len(s.docs) > 0 && strings.ContainsAny(value, "[{") {
		if m := s.jsonMatches(value, true, true); len(m.docs) > 0 {
			return m.docs[0].Kind
		}
	}
	if matches := s.textMatches(value, true); len(matches) > 0 {
		return matches[0].Kind
	}
	return ""
}

// Document spans include the braces or brackets. String spans exclude
// the quotes and are only needed for detection; redaction edits decoded
// strings so the unmodified portions remain available to scripts.
type structuredMatches struct {
	docs, scalars []Finding
}

func (m structuredMatches) any() bool { return len(m.docs)+len(m.scalars) > 0 }

// jsonMatches locates complete documents in JSON, prose and diff lines. Read
// each token once. Only normalize containers with a known token count: those
// of any one size are disjoint, even for deeply nested input. Offsets refer
// to the original text, not the normalized version.
func (s *Scanner) jsonMatches(text string, firstOnly, docsOnly bool) structuredMatches {
	var found structuredMatches
	escapes := !docsOnly && (strings.Contains(text, `\u`) || strings.Contains(text, `\/`))
	if len(s.docs) == 0 && !escapes {
		return found
	}
	if !docsOnly {
		trimmed := strings.TrimSpace(text)
		var value string
		if strings.HasPrefix(trimmed, `"`) && json.Unmarshal([]byte(trimmed), &value) == nil {
			if kind := s.stringKind("", value); kind != "" {
				start := strings.IndexByte(text, '"') + 1
				found.scalars = []Finding{{Kind: kind, Start: start, End: start + len(trimmed) - 2}}
			}
			return found
		}
	}
	type frame struct {
		start, token int
		field        string
	}
	var stack []frame
	var r strings.Reader
	d := jsontext.NewDecoder(&r)
	for pos := 0; pos < len(text); {
		i := strings.IndexAny(text[pos:], "[{")
		if i < 0 {
			break
		}
		base := pos + i
		r.Reset(text[base:])
		d.Reset(&r, jsontext.AllowDuplicateNames(true))
		stack = stack[:0]
		pos = base
		for n := 0; ; n++ {
			t, err := d.ReadToken()
			if err != nil {
				// Resume after consumed tokens, not at each nested opener.
				pos = max(pos, base+1)
				break
			}
			prev := pos
			pos = base + int(d.InputOffset())
			switch t.Kind() {
			case '{', '[':
				stack = append(stack, frame{start: pos - 1, token: n})
			case '}', ']':
				last := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if docs := s.docs[n-last.token+1]; docs != nil {
					raw := text[last.start:pos]
					if kind := docs[normalized(raw)]; kind != "" && !s.allow[raw] {
						found.docs = append(found.docs, Finding{Kind: kind, Start: last.start, End: pos})
					}
				}
			case '"':
				if docsOnly {
					break
				}
				raw := text[prev:pos]
				if !escapes && !strings.ContainsAny(raw, "[{") {
					break
				}
				value := t.String()
				parent := &stack[len(stack)-1]
				k, index := d.StackIndex(d.StackDepth())
				if k == '{' && index%2 == 1 {
					parent.field = value
				}
				if kind := s.stringKind(parent.field, value); kind != "" {
					start := prev + strings.IndexByte(raw, '"') + 1
					found.scalars = append(found.scalars, Finding{Kind: kind, Start: start, End: pos - 1})
				}
			}
			if firstOnly && found.any() {
				return found
			}
			if len(stack) == 0 {
				break
			}
		}
	}
	return found
}
