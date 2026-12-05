package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

func prepareDecisionBridge(body map[string]json.RawMessage, client, wire string) (map[string]json.RawMessage, *decisionBridge, error) {
	if (client != "decisions" && client != "systemone") || (wire != "decisions" && wire != "systemone") {
		return nil, nil, errors.New("unsupported decision profile")
	}
	if client == wire {
		return body, nil, nil
	}
	if len(body) != 3 || body["model"] == nil || body["questions"] == nil {
		return nil, nil, errors.New("translation accepts only model, input/state and questions")
	}
	if (client == "decisions" && !validDecision(body)) || (client == "systemone" && !validSystemOne(body)) {
		return nil, nil, errors.New("invalid translated decision request")
	}
	b := &decisionBridge{Client: client}
	out := map[string]json.RawMessage{"model": body["model"]}
	if client == "decisions" {
		var input string
		if json.Unmarshal(body["input"], &input) != nil || strings.TrimSpace(input) == "" {
			return nil, nil, errors.New("translated Decisions input must be text; native structured messages remain available")
		}
		out["state"] = rawJSON(input)
		var questions []map[string]json.RawMessage
		_ = json.Unmarshal(body["questions"], &questions)
		if len(questions) > 64 {
			return nil, nil, errors.New("translated profile accepts at most 64 questions")
		}
		converted := map[string]any{}
		for i, q := range questions {
			item, convertedQ, err := systemOneQuestionFromOpenAI(q, fmt.Sprintf("q%03d", i))
			if err != nil {
				return nil, nil, err
			}
			converted[item.ID] = convertedQ
			b.Questions = append(b.Questions, item)
		}
		out["questions"] = rawJSON(converted)
	} else {
		var state any
		if decodeBridgeFields(body["state"], &state) != nil {
			return nil, nil, errors.New("invalid state")
		}
		if text, ok := state.(string); ok {
			out["input"] = rawJSON(text)
		} else {
			if !bridgeStructuredState(state, body["state"]) {
				return nil, nil, errors.New("translated structured state requires an object or array of objects within OpenAI JSON limits")
			}
			out["input"] = rawJSON([]any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_json", "data": state}}}})
		}
		var questions map[string]map[string]json.RawMessage
		_ = json.Unmarshal(body["questions"], &questions)
		ids := make([]string, 0, len(questions))
		for id := range questions {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		converted := []any{}
		for _, id := range ids {
			item, convertedQ, err := openAIQuestionFromSystemOne(questions[id], id)
			if err != nil {
				return nil, nil, err
			}
			converted = append(converted, convertedQ)
			b.Questions = append(b.Questions, item)
		}
		out["questions"] = rawJSON(converted)
	}
	return out, b, nil
}

func systemOneQuestionFromOpenAI(q map[string]json.RawMessage, id string) (decisionQuestion, map[string]any, error) {
	item := decisionQuestion{ID: id}
	_ = json.Unmarshal(q["type"], &item.Kind)
	if !bridgeText(q["instructions"], &item.Instructions) || strings.TrimSpace(item.Instructions) == "" {
		return decisionQuestion{}, nil, errors.New("translated instructions must be non-empty text")
	}
	if raw, ok := q["name"]; ok {
		var name string
		if !bridgeText(raw, &name) {
			return decisionQuestion{}, nil, errors.New("invalid question name")
		}
		item.Name = &name
	}
	allowed := map[string]bool{"type": true, "instructions": true, "name": true}
	convertedQ := map[string]any{"instructions": item.Instructions}
	switch item.Kind {
	case "predicate":
		convertedQ["type"] = "noul"
	case "choice":
		allowed["choices"] = true
		var choices []struct {
			Value       any    `json:"value"`
			Description string `json:"description"`
		}
		if decodeBridgeFields(q["choices"], &choices) != nil || !bridgeEntryText(q["choices"], "description", false) {
			return decisionQuestion{}, nil, errors.New("invalid choices")
		}
		criteria := map[string]string{}
		for j, choice := range choices {
			label := fmt.Sprintf("c%03d", j)
			item.Values = append(item.Values, choice.Value)
			item.Labels = append(item.Labels, label)
			item.Descriptions = append(item.Descriptions, choice.Description)
			// Labels are opaque to preserve boolean true versus string "true".
			criteria[label] = string(rawJSON(choice.Value))
			if choice.Description != "" {
				criteria[label] += ": " + choice.Description
			}
		}
		convertedQ["type"], convertedQ["criteria"] = "choice", criteria
	case "score":
		allowed["levels"] = true
		var levels []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		}
		if decodeBridgeFields(q["levels"], &levels) != nil || !bridgeEntryText(q["levels"], "label", true) || !bridgeEntryText(q["levels"], "description", false) {
			return decisionQuestion{}, nil, errors.New("invalid levels")
		}
		criteria := []string{}
		for _, level := range levels {
			item.Labels = append(item.Labels, level.Label)
			text := level.Label
			if level.Description != "" {
				text += ": " + level.Description
			}
			criteria = append(criteria, text)
			item.Descriptions = append(item.Descriptions, text)
		}
		convertedQ["type"], convertedQ["criteria"] = "score", criteria
	default:
		return decisionQuestion{}, nil, errors.New("unsupported translated question")
	}
	for key := range q {
		if !allowed[key] {
			return decisionQuestion{}, nil, errors.New("unsupported translated question field")
		}
	}
	return item, convertedQ, nil
}

func openAIQuestionFromSystemOne(q map[string]json.RawMessage, id string) (decisionQuestion, map[string]any, error) {
	item := decisionQuestion{ID: id, Name: &id}
	_ = json.Unmarshal(q["type"], &item.Kind)
	if !bridgeText(q["instructions"], &item.Instructions) || strings.TrimSpace(item.Instructions) == "" {
		return decisionQuestion{}, nil, errors.New("translated instructions must be non-empty text")
	}
	for field := range q {
		if field != "type" && field != "instructions" && field != "criteria" {
			return decisionQuestion{}, nil, errors.New("unsupported translated question field")
		}
	}
	convertedQ := map[string]any{"name": id, "instructions": item.Instructions}
	switch item.Kind {
	case "noul":
		convertedQ["type"] = "predicate"
		if responseFieldPresent(q["criteria"]) {
			return decisionQuestion{}, nil, errors.New("translated noul criteria have no exact predicate field; use the native System One route")
		}
	case "choice":
		var criteria map[string]string
		if !bridgeTextCriteria(q["criteria"], &criteria) || len(criteria) < 2 || len(criteria) > 255 {
			return decisionQuestion{}, nil, errors.New("translated choice requires 2-255 text criteria")
		}
		labels := make([]string, 0, len(criteria))
		for label := range criteria {
			labels = append(labels, label)
		}
		sort.Strings(labels)
		choices := []any{}
		for _, label := range labels {
			item.Labels = append(item.Labels, label)
			choices = append(choices, map[string]any{"value": label, "description": criteria[label]})
		}
		convertedQ["type"], convertedQ["choices"] = "choice", choices
	case "score":
		var levels []string
		if !bridgeTextLevels(q["criteria"], &levels) || len(levels) < 2 || len(levels) > 10 {
			return decisionQuestion{}, nil, errors.New("translated score requires 2-10 text levels")
		}
		item.Labels = levels
		convertedLevels := []any{}
		for _, label := range levels {
			convertedLevels = append(convertedLevels, map[string]string{"label": label})
		}
		convertedQ["type"], convertedQ["levels"] = "score", convertedLevels
	default:
		return decisionQuestion{}, nil, errors.New("unsupported translated question")
	}
	if convertedQ["instructions"] == "" {
		return decisionQuestion{}, nil, errors.New("translated question requires instructions")
	}
	return item, convertedQ, nil
}
