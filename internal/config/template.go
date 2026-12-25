package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"
	"text/template"
	"time"
)

// TemplateFuncs are the functions of every template in the YAML.
var TemplateFuncs = template.FuncMap{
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
	"truncate": func(n int, s string) string { // to n characters
		for i := range s {
			if n <= 0 {
				return s[:i] + "…"
			}
			n--
		}
		return s
	},
}

func joinAny(v []any, sep string) string {
	parts := make([]string, len(v))
	for i, x := range v {
		parts[i] = fmt.Sprint(x)
	}
	return strings.Join(parts, sep)
}
