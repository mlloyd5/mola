package harness

import (
	"os"
	"slices"
	"strings"
)

// vendorKeys are the variables that hold each vendor's credentials. One that
// ends in * stands for every variable that starts with the rest.
var vendorKeys = map[string][]string{
	"anthropic": {"ANTHROPIC_*", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN"},
	"openai":    {"OPENAI_API_KEY", "OPENAI_ADMIN_KEY", "AZURE_OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN"},
	"google":    {"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY"},
	"others":    {"OPENROUTER_API_KEY", "XAI_API_KEY", "GROQ_API_KEY", "MISTRAL_API_KEY", "DEEPSEEK_API_KEY"},
}

// vendors names whose credentials a built-in harness needs.
var vendors = map[string]string{"claude-code": "anthropic", "codex": "openai"}

// Vendors are the companies that an owner can allow in mola.yaml.
var Vendors = []string{"anthropic", "openai", "google"}

// Vendor returns the company a built-in harness sends code and prompts to, or
// "" if that depends on how its CLI is set up.
func Vendor(name string) string { return vendors[name] }

// OtherKeys lists the variables in Mola's environment that hold credentials
// of vendors the harness doesn't use, except those in pass. Cloud logins, such
// as AWS_*, aren't in the list: Claude Code can run through them.
func OtherKeys(name string, pass []string) []string {
	var out []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if vendor := keyVendor(key); vendor != "" && vendor != vendors[name] && !slices.Contains(pass, key) {
			out = append(out, key)
		}
	}
	return out
}

func keyVendor(key string) string {
	for vendor, names := range vendorKeys {
		for _, name := range names {
			prefix, open := strings.CutSuffix(name, "*")
			if key == name || (open && strings.HasPrefix(key, prefix)) {
				return vendor
			}
		}
	}
	return ""
}
