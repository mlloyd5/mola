package config

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/mlloyd5/mola/internal/harness"
)

// cacheWriteRate is what OpenAI charges for tokens that are written to the
// cache, relative to other input. Older models charge nothing extra.
const cacheWriteRate = 1.25

// defaultVendors may receive code and prompts if mola.yaml doesn't say.
var defaultVendors = []string{"anthropic"}

// Price is what a model costs, in USD per million tokens. Only the first two
// are required. Without the others an estimate should be too high rather than
// too low, so reading the cache costs what input does, and writing it more.
type Price struct {
	In         *float64 `yaml:"in"`
	Out        *float64 `yaml:"out"`
	CacheRead  *float64 `yaml:"cache_read"`
	CacheWrite *float64 `yaml:"cache_write"`
}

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

func (p *Project) checkPrices() error {
	for _, model := range slices.Sorted(maps.Keys(p.Prices)) {
		price := p.Prices[model]
		if price.In == nil || price.Out == nil {
			return fmt.Errorf("prices: %s needs in and out, in USD per million tokens", model)
		}
		for _, v := range []*float64{price.In, price.Out, price.CacheRead, price.CacheWrite} {
			if v != nil && (!(*v >= 0) || math.IsInf(*v, 0)) {
				return fmt.Errorf("prices: %s must have finite prices that aren't negative", model)
			}
		}
	}
	if len(p.Prices) == 0 {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(p.Agents)) {
		if a := p.Agents[name]; a.Model == "" && p.CostSource(a) == harness.CostPriced {
			return fmt.Errorf("agent %s: set model, because %s doesn't report which one it used and prices are looked up by model", name, a.Harness)
		}
	}
	return nil
}

// CostSource says how Mola learns what the agent's calls cost.
func (p *Project) CostSource(a Agent) string {
	if p.Custom(a) {
		return harness.CostUnknown
	}
	return harness.CostSource(a.Harness)
}

// Price returns the price for the agent's calls, or nil if its CLI reports the
// cost itself or there is no price for its model.
func (p *Project) Price(a Agent) *harness.Price {
	price, ok := p.Prices[a.Model]
	if !ok || p.CostSource(a) != harness.CostPriced {
		return nil
	}
	out := &harness.Price{In: *price.In, Out: *price.Out, CacheRead: *price.In, CacheWrite: *price.In * cacheWriteRate}
	if price.CacheRead != nil {
		out.CacheRead = *price.CacheRead
	}
	if price.CacheWrite != nil {
		out.CacheWrite = *price.CacheWrite
	}
	return out
}

// Unpriced reports whether nobody will know what the agent's calls cost.
func (p *Project) Unpriced(a Agent) bool {
	return p.CostSource(a) != harness.CostReported && p.Price(a) == nil
}

// UnpricedWarnings lists agents whose calls slip past a flow's max_cost_usd.
func (p *Project) UnpricedWarnings() []string {
	var out []string
	for _, u := range p.Uses() {
		a := p.Agents[u.Agent]
		if p.Flows[u.Flow].Limits.MaxCostUSD <= 0 || !p.Unpriced(a) {
			continue
		}
		fix := "use timeout, max_steps or max_duration to limit it"
		if p.CostSource(a) == harness.CostPriced {
			fix = priceFix(a)
		}
		w := fmt.Sprintf("%s: max_cost_usd counts calls by %s as $0, because %s doesn't report what they cost; %s", u.Flow, u.Agent, a.Harness, fix)
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// priceFix says what to do about an agent whose calls need a price.
func priceFix(a Agent) string {
	if a.Model == "" {
		return "set its model and add that to prices in mola.yaml"
	}
	return fmt.Sprintf("add %q to prices in mola.yaml", a.Model)
}
