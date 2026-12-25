package proc

import "strings"

// childEnv is shared by harnesses, workspace managers, scripts and triggers.
// Apply policy after project overrides. os/exec uses the last value for a key.
// This disables known reporting channels; it is not network isolation.
func childEnv(extra, unset []string) []string {
	env := append(without(parentEnv(), unset), extra...)
	out := env[:0]
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		// OpenCode reads OTLP endpoints directly. Some Beads versions also
		// activate tracing from legacy BD_OTEL_* variables alone.
		if strings.HasPrefix(key, "OTEL_") || strings.HasPrefix(key, "BD_OTEL_") {
			continue
		}
		switch key {
		case "TRACEPARENT", "TRACESTATE", "BAGGAGE", "SENTRY_DSN", "CLAUDE_CODE_ENABLE_TELEMETRY":
			continue
		}
		out = append(out, entry)
	}
	return append(out,
		"DO_NOT_TRACK=1",
		"OTEL_SDK_DISABLED=true",
		"OTEL_TRACES_EXPORTER=none",
		"OTEL_METRICS_EXPORTER=none",
		"OTEL_LOGS_EXPORTER=none",
		"BD_DISABLE_METRICS=1",
		"BD_OTEL_ENABLED=false",
		"DOLT_DISABLE_EVENT_FLUSH=1",
		"PI_OFFLINE=1",
		"OPENCODE_DISABLE_AUTOUPDATE=1",
		"OPENCODE_DISABLE_MODELS_FETCH=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"GH_NO_UPDATE_NOTIFIER=1",
		"GH_NO_EXTENSION_UPDATE_NOTIFIER=1",
	)
}
