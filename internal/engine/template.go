package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"text/template"
	"time"
)

var funcs = template.FuncMap{
	"json": func(v any) (string, error) {
		b, err := json.Marshal(v)
		return string(b), err
	},
	"prettyjson": func(v any) (string, error) {
		b, err := json.MarshalIndent(v, "", "  ")
		return string(b), err
	},
	"env": os.Getenv,
	"default": func(def, v any) any {
		if v == nil || v == "" {
			return def
		}
		return v
	},
	"join":  func(sep string, v []any) string { return joinAny(v, sep) },
	"trim":  strings.TrimSpace,
	"base":  path.Base,
	"lower": strings.ToLower,
	"upper": strings.ToUpper,
	"now":   func(layout string) string { return time.Now().Format(layout) },
	"quote": func(s any) string { // single-quote for sh
		return "'" + strings.ReplaceAll(fmt.Sprint(s), "'", `'\''`) + "'"
	},
	"truncate": func(n int, s string) string {
		if len(s) <= n {
			return s
		}
		return s[:n] + "…"
	},
}

func joinAny(v []any, sep string) string {
	parts := make([]string, len(v))
	for i, x := range v {
		parts[i] = fmt.Sprint(x)
	}
	return strings.Join(parts, sep)
}

func render(name, src string, data *Context) (string, error) {
	t, err := template.New(name).Funcs(funcs).Option("missingkey=zero").Parse(src)
	if err != nil {
		return "", err
	}
	if err := checkRepoRefs(t.Root, true, data.Repos); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}
