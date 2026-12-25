package harness

import (
	"maps"
	"os"
	"slices"
	"strings"
)

// vendorKeys are the variables that hold each vendor's credentials. One that
// ends in * stands for every variable that starts with the rest.
var vendorKeys = map[string][]string{
	"anthropic": {"ANTHROPIC_*", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN"},
	"openai":    {"OPENAI_API_KEY", "OPENAI_ADMIN_KEY", "AZURE_OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN"},
	"google":    {"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_GENAI_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY"},
	"others":    {"OPENROUTER_API_KEY", "XAI_API_KEY", "GROQ_API_KEY", "MISTRAL_API_KEY", "DEEPSEEK_API_KEY"},
}

// vendors names whose credentials a built-in harness needs.
var vendors = map[string]string{"claude-code": "anthropic", "codex": "openai", "antigravity": "google"}

// Vendors are the companies that an owner can allow in mola.yaml.
var Vendors = []string{"anthropic", "openai", "google"}

// Vendor returns the company a built-in harness sends code and prompts to, or
// "" if that depends on how its CLI is set up.
func Vendor(name string) string { return vendors[name] }

// Settings that make a CLI send code and prompts to another provider.
var (
	claudeRedirects = []string{"ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
		"CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_USE_GATEWAY",
		"CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD"}
	codexRedirects = []string{"model_provider", "model_providers", "openai_base_url", "chatgpt_base_url", "oss_provider",
		"--oss", "--local-provider", "--profile", "--remote"}
	agyRedirect = "GOOGLE_GEMINI_BASE_URL" // its other ones are in settings that args can't have
)

// Redirect names a setting in an agent's own args or env that can send code and
// prompts to another company than Vendor says, or returns "". It can't see what
// the CLI's settings files or Mola's own environment do.
func Redirect(name string, args []string, env map[string]string) string {
	switch name {
	case "claude-code":
		for _, key := range slices.Sorted(maps.Keys(env)) {
			off := env[key] == "" || env[key] == "0" || env[key] == "false"
			if !off && slices.Contains(claudeRedirects, key) {
				return key + " in env"
			}
		}
		for _, r := range claudeRedirects { // inside --settings
			if slices.ContainsFunc(args, func(arg string) bool { return strings.Contains(arg, r) }) {
				return r + " in args"
			}
		}
	case "codex":
		for _, o := range codexOptions(args) {
			if o.covers(codexRedirects) {
				return o.String() + " in args"
			}
		}
	case "antigravity":
		if env[agyRedirect] != "" {
			return agyRedirect + " in env"
		}
	}
	return ""
}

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
