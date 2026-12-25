package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/harness"
)

// defaultVendors may receive code and prompts if mola.yaml doesn't say.
var defaultVendors = []string{"anthropic"}

// Vendor returns the company that the agent's CLI sends code and prompts to,
// or "" if Mola can't tell. A custom command can have a built-in one's name.
func (p *Project) Vendor(a Agent) string {
	if p.Custom(a) {
		return ""
	}
	return harness.Vendor(a.Harness)
}

// Custom reports whether the agent runs a command from mola.yaml.
func (p *Project) Custom(a Agent) bool {
	_, ok := p.Harnesses[a.Harness]
	return ok
}

// checkVendors refuses agents of vendors that the owner hasn't allowed. The
// message has the whole line to write, for every agent at once.
func (p *Project) checkVendors() error {
	allowed := p.Vendors
	if allowed == nil {
		allowed = defaultVendors
	}
	for _, v := range allowed {
		if !slices.Contains(harness.Vendors, v) {
			return fmt.Errorf("vendors: unknown vendor %q (want some of %s)", v, strings.Join(harness.Vendors, ", "))
		}
	}
	var refused []string
	want := slices.Clone(allowed)
	for _, name := range slices.Sorted(maps.Keys(p.Agents)) {
		a := p.Agents[name]
		v := p.Vendor(a)
		if v == "" || slices.Contains(allowed, v) {
			continue
		}
		refused = append(refused, fmt.Sprintf("agent %s: harness %s sends code and prompts to %s", name, a.Harness, v))
		if !slices.Contains(want, v) {
			want = append(want, v)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	fix := "To allow that, add this line to mola.yaml"
	if p.Vendors != nil {
		fix = "To allow that, change vendors in mola.yaml to"
	}
	return fmt.Errorf("%s, which this project doesn't allow. %s:\n\nvendors: [%s]\n", strings.Join(refused, "; "), fix, strings.Join(want, ", "))
}
