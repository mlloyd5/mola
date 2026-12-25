package harness

// Price is what a model costs in USD per million tokens.
type Price struct{ In, Out, CacheRead, CacheWrite float64 }

// cost charges every input token once. OpenAI counts the ones read from the
// cache and the ones written to it in the input, and bills each at its own rate
// instead of the ordinary one.
func (p Price) cost(u codexUsage) float64 {
	plain := max(u.Input-u.CacheRead-u.CacheWrite, 0)
	return (float64(plain)*p.In + float64(u.CacheRead)*p.CacheRead + float64(u.CacheWrite)*p.CacheWrite + float64(u.Output)*p.Out) / 1e6
}

// Where the cost of a harness's calls comes from.
const (
	CostReported = "reported" // by the CLI
	CostPriced   = "priced"   // from its token counts, if mola.yaml has a price
	CostUnknown  = "unknown"
)

// CostSource says how Mola learns what a built-in harness costs. A custom one
// is always unknown.
func CostSource(name string) string {
	switch name {
	case "claude-code", "pi", "opencode", "echo":
		return CostReported
	case "codex", "antigravity":
		return CostPriced
	}
	return CostUnknown
}
