package config

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxCodexBaseInstructionsBytes bounds models[].codex.base_instructions: the
// client's own base prompts are about 20 KiB, and its whole catalog must
// stay under 1 MiB.
const MaxCodexBaseInstructionsBytes = 64 << 10

// CodexModelSettings tunes an alias's entry in the Codex CLI model catalog
// (flag codex_model_catalog). BaseInstructions replaces the base
// prompt the client sends with this alias: the client's own prompt for a
// model it knows, or its generic prompt for any other. Settable in YAML,
// the admin model API and the console's model editor.
type CodexModelSettings struct {
	BaseInstructions string `yaml:"base_instructions" json:"base_instructions"`
}

// CloneCodexModel copies the settings so a candidate never shares them with
// the snapshot it came from.
func CloneCodexModel(c *CodexModelSettings) *CodexModelSettings {
	if c == nil {
		return nil
	}
	out := *c
	return &out
}

func validateCodexModel(m Model) error {
	if m.Codex == nil {
		return nil
	}
	b := m.Codex.BaseInstructions
	switch {
	case strings.TrimSpace(b) == "":
		return fmt.Errorf("model %q: codex.base_instructions is required when codex is set; omit codex to keep the client's own prompt", m.ID)
	case len(b) > MaxCodexBaseInstructionsBytes:
		return fmt.Errorf("model %q: codex.base_instructions is longer than %d bytes", m.ID, MaxCodexBaseInstructionsBytes)
	case !utf8.ValidString(b) || strings.ContainsRune(b, 0):
		return fmt.Errorf("model %q: codex.base_instructions must be UTF-8 text without NUL", m.ID)
	}
	return nil
}
