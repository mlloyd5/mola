package engine

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"text/template"

	"github.com/mlloyd5/mola/internal/config"
)

// number is a whole number from JSON that prints as its digits: as a plain
// float64, an ID of seven digits prints as 1.2345678e+07. Comparisons, printf's
// number verbs and json treat it as the float64 it is.
type number float64

func (n number) String() string { return strconv.FormatFloat(float64(n), 'f', -1, 64) }

// readable returns a copy of decoded JSON for templates, with every number
// that would print with an exponent as a number. Above 1<<53 a float64 no longer
// has every digit, so those stay as they are.
func readable(v any) any {
	switch v := v.(type) {
	case float64:
		if n := math.Abs(v); n >= 1e6 && n <= 1<<53 && v == math.Trunc(v) {
			return number(v)
		}
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = readable(x)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = readable(x)
		}
		return out
	}
	return v
}

func parseTemplate(name, src string) (*template.Template, error) {
	return template.New(name).Funcs(config.TemplateFuncs).Option("missingkey=zero").Parse(src)
}

func render(name, src string, data *Context) (string, error) {
	t, err := parseTemplate(name, src)
	if err != nil {
		return "", err
	}
	if err := checkRepoRefs(t.Root, data.Repos); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}
