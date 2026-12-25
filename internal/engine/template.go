package engine

import (
	"bytes"
	"fmt"
	"text/template"

	"github.com/mlloyd5/mola/internal/config"
)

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
