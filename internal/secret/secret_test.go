package secret

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fake credentials are assembled at run time so hosting scanners don't flag
// this file.
func fake(prefix string, n int) string { return prefix + strings.Repeat("aB3d", n/4+1)[:n] }

func pem(sep string) string {
	lines := []string{"-----BEGIN RSA " + "PRIVATE KEY-----", fake("MII", 61), fake("", 64), fake("", 20) + "==", "-----END RSA " + "PRIVATE KEY-----"}
	return strings.Join(lines, sep)
}

func TestFormats(t *testing.T) {
	s := New(nil, nil)
	for kind, v := range map[string]string{
		"anthropic-key":     fake("sk-ant-"+"api03-", 60),
		"openai-key":        fake("sk-"+"proj-", 60),
		"api-key":           fake("sk-", 48),
		"github-token":      fake("gh"+"p_", 36),
		"gitlab-token":      fake("glpat"+"-", 20),
		"aws-access-key":    "AK" + "IA" + strings.Repeat("Q", 16),
		"google-key":        fake("AI"+"za", 35),
		"slack-token":       "xox" + "b-123456789012-" + fake("", 24),
		"slack-webhook":     "https://hooks.slack" + ".com/services/T000/B000/" + fake("", 24),
		"stripe-key":        fake("sk_"+"live_", 24),
		"npm-token":         fake("npm"+"_", 36),
		"pypi-token":        fake("pypi"+"-", 60),
		"huggingface-token": fake("hf"+"_", 34),
		"jwt":               fake("ey"+"J", 20) + "." + fake("ey"+"J", 20) + "." + fake("", 20),
		"private-key":       pem("\n"),
	} {
		want := "[REDACTED:" + kind + "]"
		quoted, _ := json.Marshal("line\n" + v + "\nafter")
		red := "\x1b[1;31m" + v + "\x1b[0m"
		quotedRed, _ := json.Marshal(red)
		for _, text := range []string{v, "line\n" + v + "\nafter", "+" + v, `x="` + v + `";`, string(quoted), red, string(quotedRed), `\033[31m` + v + `\033[0m`} {
			got := s.Redact(text)
			if strings.Contains(got, v) || strings.Count(got, want) != 1 {
				t.Errorf("%s: %q -> %q", kind, text, got)
			}
			if again := s.Redact(got); again != got {
				t.Errorf("%s: not stable: %q", kind, again)
			}
		}
		if got := s.Redact("line\n" + v + "\nafter"); got != "line\n"+want+"\nafter" {
			t.Errorf("%s: lost surrounding text: %q", kind, got)
		}
	}
	// Diff prefixes and a key cut off before its end.
	if got := s.Redact("+" + pem("\n+") + "\n+next"); got != "+[REDACTED:private-key]\n+next" {
		t.Errorf("diff: %q", got)
	}
	cut := pem("\n")
	if got := s.Redact(cut[:len(cut)-40]); got != "[REDACTED:private-key]" {
		t.Errorf("cut: %q", got)
	}
	secret := fake("", 40)
	for _, text := range []string{"aws_secret_access_key = " + secret, `"AWS_SECRET_ACCESS_KEY": "` + secret + `"`, `{\"SecretAccessKey\":1,\"awsSecretKey\":\"` + secret + `\"}`} {
		if got := s.Redact(text); strings.Contains(got, secret) {
			t.Errorf("aws secret: %q", got)
		}
	}
}

// The shapes printed by "aws sts assume-role" and "aws configure export-credentials".
func TestAWSCredentials(t *testing.T) {
	s := New(nil, nil)
	id, key, session := "AS"+"IA"+strings.Repeat("Q", 16), fake("", 38)+"/+", fake("IQoJ", 400)+"=="
	compact := `{"Credentials":{"AccessKeyId":"` + id + `","SecretAccessKey":"` + key + `","SessionToken":"` + session + `","Expiration":"2030-01-01T00:00:00Z"}}`
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(compact), "", "    "); err != nil {
		t.Fatal(err)
	}
	quoted, _ := json.Marshal("ran:\n" + pretty.String())
	for name, text := range map[string]string{
		"json":    compact,
		"pretty":  pretty.String(),
		"prose":   "Here you go:\n" + pretty.String() + "\nDone.",
		"quoted":  `{"text":` + string(quoted) + `}`,
		"slashes": strings.ReplaceAll(compact, "/", `\/`),
		"env":     "export AWS_ACCESS_KEY_ID=" + id + "\nexport AWS_SECRET_ACCESS_KEY=" + key + "\nexport AWS_SESSION_TOKEN=" + session + "\n",
		"sdk":     "{ accessKeyId: '" + id + "', secretAccessKey: '" + key + "', sessionToken: '" + session + "' }",
		"xml":     "<AccessKeyId>" + id + "</AccessKeyId><SecretAccessKey>" + key + "</SecretAccessKey><SessionToken>" + session + "</SessionToken>",
		"table":   "||  AccessKeyId     |  " + id + "  ||\n||  SecretAccessKey |  " + key + "  ||\n||  SessionToken    |  " + session + "  ||",
	} {
		for how, got := range map[string]string{"Redact": s.Redact(text), "RedactJSON": s.RedactJSON(text)} {
			if name == "slashes" && how == "Redact" {
				continue // escapes are only decoded for whole JSON documents
			}
			for _, kind := range []string{"aws-access-key", "aws-secret-key", "aws-session-token"} {
				if strings.Count(got, "[REDACTED:"+kind+"]") != 1 {
					t.Errorf("%s %s: %s not redacted once: %q", name, how, kind, got)
				}
			}
			if strings.Contains(got, "aB3daB3d") || json.Valid([]byte(text)) && !json.Valid([]byte(got)) {
				t.Errorf("%s %s: %q", name, how, got)
			}
		}
	}
	if got := New(nil, []string{id, key, session}).RedactJSON(compact); got != compact {
		t.Errorf("changed allowed fixture: %s", got)
	}
}

func TestOrdinaryText(t *testing.T) {
	s := New([]string{"MAX_OUTPUT_TOKENS=200000", "DB_PASSWORD=postgres", "TOKEN_URL=https://auth.example.com/oauth/token", "HOME=/Users/somebody", "EMPTY_TOKEN="}, nil)
	for _, text := range []string{
		"", "commit 7669a9c0e49e0648f1e0005f92e6c612d4aaaaaa", "task-" + strings.Repeat("a", 50),
		"sk-learn ghp_ AKIA eyJ", "Look for -----BEGIN " + "PRIVATE KEY----- in the file, then stop.",
		"sha256:" + strings.Repeat("0123456789abcdef", 4), "limit 200000 for postgres at https://auth.example.com/oauth/token in /Users/somebody",
		"aws_secret_access_key = os.environ['X']", `{"SecretAccessKey":"","SessionToken":null}`,
		`{"sessionToken":"short-opaque-id"}`, "SecretAccessKey: see the vault; SessionToken: string",
	} {
		if f := s.Find(text); f != nil {
			t.Errorf("%q: %+v", text, f)
		}
	}
}

func TestEnvironmentValues(t *testing.T) {
	file := filepath.Join(t.TempDir(), "credentials-file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	s := New([]string{"ACME_TOKEN=correct horse <battery>\"", "DATABASE_URL=postgres://app:p%40ssw0rd-long@db/x", "GOOGLE_APPLICATION_CREDENTIALS=" + file,
		"NUMERIC_SECRET=123456789012345", "bad\"name_TOKEN=abcdefghijklmnop", "PLAIN=abcdefghijklmnopq", "FIXTURE_TOKEN=fixture-value-1"}, []string{"fixture-value-1"})
	for in, want := range map[string]string{
		`a correct horse <battery>" b`:                           "a [REDACTED:env ACME_TOKEN] b",
		`{"a":"correct horse <battery>\""}`:                      `{"a":"[REDACTED:env ACME_TOKEN]"}`,
		`{"a":"correct horse \` + `u003cbattery\` + `u003e\""}`:  `{"a":"[REDACTED:env ACME_TOKEN]"}`,
		"postgres://app:p%40ssw0rd-long@db/x and p@ssw0rd-long.": "postgres://app:[REDACTED:env DATABASE_URL]@db/x and [REDACTED:env DATABASE_URL].",
		"open " + file:     "open " + file,
		"abcdefghijklmnop": "[REDACTED:env]",
		"fixture-value-1":  "fixture-value-1",
	} {
		if got := s.Redact(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	got := s.RedactJSON(`{"n":123456789012345,"big":12345678901234567890123,"correct horse <battery>\"":["abcdefghijklmnop",null,true]}`)
	if want := `{"[REDACTED:env ACME_TOKEN]":["[REDACTED:env]",null,true],"big":"[REDACTED:env NUMERIC_SECRET]67890123","n":"[REDACTED:env NUMERIC_SECRET]"}`; got != want {
		t.Errorf("json: %s", got)
	}
	if in := `{"b": 1,  "a": 2}`; s.RedactJSON(in) != in {
		t.Error("rewrote clean JSON")
	}
}

func TestRedactStructuredOutput(t *testing.T) {
	key := fake("", 40)
	s := New([]string{"DEMO_TOKEN=123456789012345"}, nil)
	in := `{"items":[{"aws_secret_access_key":"` + key + `","id":123456789012345,"n":12345678901234567890123}]}`
	want := `{"items":[{"aws_secret_access_key":"[REDACTED:aws-secret-key]","id":"[REDACTED:env DEMO_TOKEN]","n":"[REDACTED:env DEMO_TOKEN]67890123"}]}`
	if got := s.RedactJSON(in); got != want || !json.Valid([]byte(got)) || s.RedactJSON(got) != got {
		t.Errorf("mixed fields: %s", got)
	}
	escaped := `{"aws\u0053ecretKey":"\u0061` + key[1:] + `"}`
	if got := s.RedactJSON(escaped); !strings.Contains(got, "[REDACTED:aws-secret-key]") {
		t.Errorf("escaped field: %s", got)
	}
	if got := New(nil, []string{key}).RedactJSON(in); got != in {
		t.Errorf("changed fixture: %s", got)
	}
	doc := `{"opaque":"fictional-credential"}`
	if got := New([]string{"APP_CREDENTIALS=" + doc}, nil).RedactJSON(doc); got != `"[REDACTED:env APP_CREDENTIALS]"` {
		t.Errorf("whole JSON credential: %q", got)
	}
	// Other redactions in the same document, or different formatting, don't
	// hide it, and the fields around it survive.
	token := fake("gh"+"p_", 36)
	creds := New([]string{`APP_CREDENTIALS={"b":["fictional-credential"], "a":1}`}, nil)
	for _, in := range []string{
		`{"cfg":{"b":["fictional-credential"], "a":1},"t":"` + token + `","x":2}`,
		`{"cfg":{"a":1,"b":["fictional-credential"]},"t":"` + token + `","x":2}`,
	} {
		want := `{"cfg":"[REDACTED:env APP_CREDENTIALS]","t":"[REDACTED:github-token]","x":2}`
		if got := creds.RedactJSON(in); got != want || creds.RedactJSON(got) != got {
			t.Errorf("JSON credential beside another: %s", got)
		}
	}
	if got := creds.RedactJSON(`{"x":{"b":["fictional-credential"], "a":1}}`); got != `{"x":"[REDACTED:env APP_CREDENTIALS]"}` {
		t.Errorf("nested JSON credential: %s", got)
	}
	// A value that only spans syntax falls back to one opaque string.
	span := New([]string{`ODD_TOKEN=first","b":"second`}, nil)
	if got := span.RedactJSON(`{"a":"first","b":"second","t":"` + token + `"}`); strings.Contains(got, "second") || strings.Contains(got, token) || !json.Valid([]byte(got)) {
		t.Errorf("spanning value: %s", got)
	}
	// A valid JSON prefix doesn't make the rest of an agent's output disposable.
	mixed := "{}\nnotes: 123456789012345"
	if got := s.RedactJSON(mixed); got != "{}\nnotes: [REDACTED:env DEMO_TOKEN]" {
		t.Errorf("lost trailing text: %q", got)
	}
}

func TestSecretURLs(t *testing.T) {
	hook := "https://notify.example.invalid/private-webhook-987654321"
	signed := "https://example.invalid/download?X-Amz-Signature=sample%2Bsignature&ttl=10"
	public := "https://auth.example.invalid/oauth/token"
	s := New([]string{"WEBHOOK_SECRET=" + hook, "DOWNLOAD_URL=" + signed, "TOKEN_URL=" + public}, nil)
	for _, text := range []string{hook, signed, "sample%2Bsignature", "sample+signature"} {
		if got := s.Redact(text); got == text || strings.Contains(got, "private-webhook") || strings.Contains(got, "signature") {
			t.Errorf("not redacted: %q", got)
		}
	}
	if s.Redact(public) != public || New([]string{"WEBHOOK_SECRET=" + hook}, []string{hook}).Redact(hook) != hook {
		t.Error("redacted ordinary endpoint or allowed URL")
	}
}

func TestDocumentDetectionAcrossPolicies(t *testing.T) {
	original := `{"b":["fictional-credential"], "a":1}`
	formatted := "{\n  \"a\": 1,\n  \"b\": [\"fictional-credential\"]\n}"
	s := New([]string{"APP_CREDENTIALS=" + original}, nil)
	for _, input := range []string{formatted, "config:\n" + formatted + "\nend", `{"nested":[` + formatted + `]}`, "before [invalid] " + formatted} {
		found := s.Find(input)
		f := s.First(input)
		if len(found) != 1 || f == nil || *f != found[0] || f.Kind != "env APP_CREDENTIALS" || input[f.Start:f.End] != formatted || f.Line != 1+strings.Count(input[:f.Start], "\n") {
			t.Fatalf("document location: %+v, %+v", found, f)
		}
		for _, got := range []string{s.Redact(input), s.RedactJSON(input)} {
			if strings.Contains(got, "fictional-credential") || !strings.Contains(got, "[REDACTED:env APP_CREDENTIALS]") {
				t.Errorf("missed document: %s", got)
			}
		}
	}
	if f := New([]string{"APP_CREDENTIALS=" + original}, []string{original}).First(formatted); f != nil {
		t.Fatalf("allowed fixture rejected: %+v", f)
	}
	arr := New([]string{`APP_CREDENTIALS=[9007199254740993, "fixture"]`}, nil)
	if arr.First(`[9007199254740993,"fixture"]`) == nil || arr.First(`[9007199254740992,"fixture"]`) != nil {
		t.Fatal("lost array or number precision")
	}
}

func TestQuotedDocuments(t *testing.T) {
	for _, tt := range []struct{ original, reformatted string }{
		{`[9007199254740993, 1]`, `[9007199254740993,1]`},
		{`{"z":"fictional-canary","a":1}`, `{"a":1, "z":"fictional-canary"}`},
	} {
		s := New([]string{"APP_CREDENTIALS=" + tt.original}, nil)
		q, _ := json.Marshal(tt.reformatted)
		for _, raw := range []string{string(q), `{"note":` + string(q) + `}`} {
			got := s.RedactJSON(raw)
			if !json.Valid([]byte(got)) || !strings.Contains(got, "[REDACTED:env APP_CREDENTIALS]") || s.First(raw) == nil || s.RedactJSON(got) != got {
				t.Errorf("quoted document %s: %s", raw, got)
			}
		}
	}
}

func TestAWSCaseAndEscapes(t *testing.T) {
	s := New(nil, nil)
	for _, text := range []string{
		"SeCrEtAcCeSsKeY=" + fake("", 40),
		`{"SessionToKen":"` + fake("", 140) + `"}`,
		`{"SecUrity_ToKeN":"` + fake("", 140) + `"}`,
		`{"Secret\u0041ccessKey":"` + fake("", 39) + `\/"}`,
	} {
		if f := s.First(text); f == nil || !strings.HasPrefix(f.Kind, "aws-") || len(s.Find(text)) != 1 || strings.Contains(s.RedactJSON(text), "aB3daB3d") {
			t.Errorf("missed AWS match: %+v", f)
		}
	}
}

func BenchmarkNestedJSON(b *testing.B) {
	s := New([]string{`APP_CREDENTIALS={"opaque":"fictional-canary"}`}, nil)
	input := strings.Repeat("[", 1600) + "0" + strings.Repeat("]", 1600)
	b.ReportAllocs()
	for b.Loop() {
		if s.RedactJSON(input) != input {
			b.Fatal("changed clean JSON")
		}
	}
}

func TestBareAddressIsNotSecret(t *testing.T) {
	s := New([]string{"PRIVATE_REGISTRY=https://registry.example.invalid/", "TOKEN_ISSUER=https://accounts.example.invalid", "GITHUB_WEBHOOK_URL=http://localhost:3000"}, nil)
	for _, text := range []string{"https://registry.example.invalid/left-pad", "https://accounts.example.invalid", "http://localhost:3000/health"} {
		if got := s.Redact(text); got != text {
			t.Errorf("redacted address: %q", got)
		}
	}
	for _, value := range []string{"https://h.example.invalid/services/abc", "https://h.example.invalid?abc", "https://opaque@h.example.invalid", "https://h.example.invalid/#abc"} {
		if got := New([]string{"DEPLOY_SECRET=" + value}, nil).Redact(value); got != "[REDACTED:env DEPLOY_SECRET]" {
			t.Errorf("kept %q", got)
		}
	}
}

func TestFirstSkipsAllowedMatches(t *testing.T) {
	fixture := fake("gh"+"p_", 36)
	key := fake("gh"+"p_", 40)
	s := New([]string{"ACME_TOKEN=fictional-password"}, []string{fixture})
	text := fixture + "\n" + key + "\nfictional-password"
	if f := s.First(text); f == nil || f.Kind != "github-token" || f.Line != 2 || text[f.Start:f.End] != key {
		t.Fatalf("unexpected first match: %+v", f)
	}
	if s.First(fixture) != nil {
		t.Fatal("rejected fixture")
	}
}

func TestFindingsDoNotOverlap(t *testing.T) {
	key := fake("gh"+"p_", 36)
	s := New([]string{"GITHUB_TOKEN=" + key}, nil)
	f := s.Find("one\ntwo " + key + "\n" + key)
	if len(f) != 2 || f[0].Line != 2 || f[1].Line != 3 || f[0].Kind != "env GITHUB_TOKEN" {
		t.Fatalf("%+v", f)
	}
	if New(nil, []string{key}).Find(key) != nil {
		t.Fatal("reported allowed text")
	}
	var none *Scanner
	if none.Redact(key) != key || none.RedactJSON(`"`+key+`"`) != `"`+key+`"` {
		t.Fatal("nil scanner changed text")
	}
}
