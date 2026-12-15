package proc

import (
	"os"
	"testing"
)

func TestPrivacyOverridesAmbientAndAgentSettings(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://example.invalid")
	t.Setenv("BD_DISABLE_METRICS", "0")
	t.Setenv("BD_OTEL_METRICS_URL", "https://example.invalid")
	t.Setenv("CLAUDE_CODE_ENABLE_TELEMETRY", "1")
	t.Setenv("PI_OFFLINE", "0")
	r, err := Run(t.Context(), Cmd{
		Name: "sh", Args: []string{"-eu", "-c", `
test -z "${OTEL_EXPORTER_OTLP_ENDPOINT+x}${OTEL_EXPORTER_OTLP_HEADERS+x}${BD_OTEL_METRICS_URL+x}${SENTRY_DSN+x}${CLAUDE_CODE_ENABLE_TELEMETRY+x}"
test "$BD_DISABLE_METRICS/$BD_OTEL_ENABLED/$DOLT_DISABLE_EVENT_FLUSH" = 1/false/1
test "$OTEL_SDK_DISABLED/$OTEL_METRICS_EXPORTER/$OTEL_LOGS_EXPORTER/$OTEL_TRACES_EXPORTER" = true/none/none/none
test "$DO_NOT_TRACK/$PI_OFFLINE/$OPENCODE_DISABLE_AUTOUPDATE/$OPENCODE_DISABLE_MODELS_FETCH" = 1/1/1/1
test "$CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC/$DISABLE_TELEMETRY/$DISABLE_ERROR_REPORTING" = 1/1/1
test "$MOLA_AGENT" = custom
`},
		Env: []string{"MOLA_AGENT=custom", "BD_DISABLE_METRICS=false", "SENTRY_DSN=x", "OTEL_EXPORTER_OTLP_HEADERS=x", "OTEL_SDK_DISABLED=false", "DO_NOT_TRACK=0", "OPENCODE_DISABLE_MODELS_FETCH=0"},
	})
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("privacy checks: %v exit=%d %s", err, r.ExitCode, r.Stderr)
	}
	if os.Getenv("PI_OFFLINE") != "0" {
		t.Fatal("modified parent process")
	}
}
