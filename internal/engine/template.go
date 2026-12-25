package engine

import (
	"bytes"
	"fmt"
	"text/template"

	"github.com/mlloyd5/mola/internal/config"
)

func render(name, src string, data *Context) (string, error) {
	t, err := template.New(name).Funcs(config.TemplateFuncs).Option("missingkey=zero").Parse(src)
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
