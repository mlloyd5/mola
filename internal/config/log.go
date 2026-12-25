package config

// Log chooses what Mola saves about agent calls beyond their results.
type Log struct {
	Prompts *bool `yaml:"prompts"` // default true: save rendered prompts, redacted
}

func (l Log) SavePrompts() bool { return l.Prompts == nil || *l.Prompts }
