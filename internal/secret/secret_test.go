package secret

import (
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
		for _, text := range []string{v, "line\n" + v + "\nafter", "+" + v, `x="` + v + `";`, string(quoted)} {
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

func TestOrdinaryText(t *testing.T) {
	s := New([]string{"MAX_OUTPUT_TOKENS=200000", "DB_PASSWORD=postgres", "TOKEN_URL=https://auth.example.com/oauth/token", "HOME=/Users/somebody", "EMPTY_TOKEN="}, nil)
	for _, text := range []string{
		"", "commit 7669a9c0e49e0648f1e0005f92e6c612d4aaaaaa", "task-" + strings.Repeat("a", 50),
		"sk-learn ghp_ AKIA eyJ", "Look for -----BEGIN " + "PRIVATE KEY----- in the file, then stop.",
		"sha256:" + strings.Repeat("0123456789abcdef", 4), "limit 200000 for postgres at https://auth.example.com/oauth/token in /Users/somebody",
		"aws_secret_access_key = os.environ['X']",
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
