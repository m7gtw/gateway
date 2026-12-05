package gateway

import (
	"encoding/json"
	"sort"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// renderPromptVariables renders through the production entry point,
// RenderPromptJSON, with string variables. encoding/json would replace an
// invalid UTF-8 value with U+FFFD, so such a value is written into the JSON
// body as its raw bytes: the production decoder must refuse it itself.
func renderPromptVariables(p config.PromptDefinition, variables map[string]string) ([]config.PromptMessage, error) {
	names := make([]string, 0, len(variables))
	for name := range variables {
		names = append(names, name)
	}
	sort.Strings(names)
	raw := []byte{'{'}
	for i, name := range names {
		if i > 0 {
			raw = append(raw, ',')
		}
		key, err := json.Marshal(name)
		if err != nil {
			return nil, err
		}
		raw = append(append(raw, key...), ':')
		value := variables[name]
		if utf8.ValidString(value) {
			encoded, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			raw = append(raw, encoded...)
		} else {
			raw = append(append(append(raw, '"'), value...), '"')
		}
	}
	return config.RenderPromptJSON(p, append(raw, '}'))
}
