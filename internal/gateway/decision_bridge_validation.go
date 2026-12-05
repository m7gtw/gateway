package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
)

func probability(raw json.RawMessage) (float64, error) {
	var n float64
	if !bridgeNumber(raw, &n) || n < 0 || n > 1 {
		return 0, errors.New("invalid probability")
	}
	return n, nil
}

func bridgeText(raw json.RawMessage, text *string) bool {
	return responseFieldPresent(raw) && json.Unmarshal(raw, text) == nil
}

func bridgeNumber(raw json.RawMessage, number *float64) bool {
	return responseFieldPresent(raw) && json.Unmarshal(raw, number) == nil
}

func decodeBridgeFields(raw json.RawMessage, value any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	return d.Decode(value)
}

func bridgeAllowedFields(value map[string]json.RawMessage, fields ...string) bool {
	allowed := map[string]bool{}
	for _, field := range fields {
		allowed[field] = true
	}
	for field := range value {
		if !allowed[field] {
			return false
		}
	}
	return true
}

func bridgeEntryText(raw json.RawMessage, field string, required bool) bool {
	var entries []map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return false
	}
	for _, entry := range entries {
		value, exists := entry[field]
		if !exists && !required {
			continue
		}
		var text string
		if !bridgeText(value, &text) || (required && text == "") {
			return false
		}
	}
	return true
}

func bridgeTextCriteria(raw json.RawMessage, out *map[string]string) bool {
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return false
	}
	*out = map[string]string{}
	for key, raw := range values {
		var text string
		if !bridgeText(raw, &text) {
			return false
		}
		(*out)[key] = text
	}
	return true
}

func bridgeTextLevels(raw json.RawMessage, out *[]string) bool {
	var values []json.RawMessage
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return false
	}
	for _, raw := range values {
		var text string
		if !bridgeText(raw, &text) {
			return false
		}
		*out = append(*out, text)
	}
	return true
}

func bridgeStructuredState(value any, raw json.RawMessage) bool {
	if len(raw) > 256<<10 {
		return false
	}
	switch state := value.(type) {
	case map[string]any:
	case []any:
		for _, entry := range state {
			if _, ok := entry.(map[string]any); !ok {
				return false
			}
		}
	default:
		return false
	}
	count := 0
	var visit func(any, int) bool
	visit = func(value any, depth int) bool {
		count++
		if count > 10000 {
			return false
		}
		switch entry := value.(type) {
		case map[string]any:
			if depth >= 32 {
				return false
			}
			for _, child := range entry {
				if !visit(child, depth+1) {
					return false
				}
			}
		case []any:
			if depth >= 32 {
				return false
			}
			for _, child := range entry {
				if !visit(child, depth+1) {
					return false
				}
			}
		}
		return true
	}
	return visit(value, 0)
}

func validBridgeAnswerFields(answer map[string]json.RawMessage, kind string, openAI bool) bool {
	fields := []string{"type"}
	if openAI {
		fields = append(fields, "name")
	}
	switch kind {
	case "predicate":
		fields = append(fields, "probability")
	case "noul":
		fields = append(fields, "noul")
	case "choice":
		fields = append(fields, "choice", "confidence", "probabilities")
	case "score":
		fields = append(fields, "score", "confidence", "probabilities")
		if !openAI {
			fields = append(fields, "legend")
		}
	default:
		return false
	}
	return bridgeAllowedFields(answer, fields...)
}
