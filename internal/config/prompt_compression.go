package config

import "fmt"

// PromptCompressionPolicy (prompt_compression) is an opt-in,
// deterministic, conservative compaction of Chat messages: runs of empty
// lines in prose (not in text with code fences, indented lines or diffs) and
// consecutive exact repeats of a message. It never summarizes, rewrites
// words or lines, drops instructions or calls a model.
type PromptCompressionPolicy struct {
	// Mode is structural, the only mode.
	Mode string `yaml:"mode" json:"mode"`
	// MinChars skips requests whose messages array holds fewer JSON bytes
	// (0–10,000,000; 0 compresses every eligible request).
	MinChars int `yaml:"min_chars,omitempty" json:"min_chars,omitempty"`
}

func (c *Config) ValidatePromptCompression() error {
	for _, m := range c.Models {
		p := m.PromptCompression
		if p == nil {
			continue
		}
		if p.Mode != "structural" || p.MinChars < 0 || p.MinChars > 10_000_000 {
			return fmt.Errorf("model %q prompt compression requires mode structural and min_chars 0..10000000", m.ID)
		}
		if !m.Supports("chat") {
			return fmt.Errorf("model %q prompt compression requires the chat capability", m.ID)
		}
	}
	return nil
}
