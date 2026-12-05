package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
)

func (b *decisionBridge) normalizeResponse(response *http.Response) (*http.Response, error) {
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, (8<<20)+1))
	if err != nil || len(data) > 8<<20 {
		return nil, errors.New("translated response exceeds limit")
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(data, &envelope) != nil || envelope == nil || !bridgeAllowedFields(envelope, "model", "answers", "usage") {
		return nil, errors.New("invalid translated response")
	}
	var model string
	if !bridgeText(envelope["model"], &model) || model == "" {
		return nil, errors.New("missing response model")
	}
	out := map[string]any{"model": model}
	if usage := envelope["usage"]; len(usage) != 0 {
		out["usage"] = usage
	}
	if b.Client == "decisions" {
		var answers map[string]map[string]json.RawMessage
		if json.Unmarshal(envelope["answers"], &answers) != nil || len(answers) != len(b.Questions) {
			return nil, errors.New("answer count mismatch")
		}
		converted := []any{}
		for _, question := range b.Questions {
			answer, ok := answers[question.ID]
			if !ok {
				return nil, errors.New("missing answer")
			}
			result, err := openAIAnswerFromSystemOne(question, answer)
			if err != nil {
				return nil, err
			}
			converted = append(converted, result)
		}
		out["answers"] = converted
	} else {
		var answers []map[string]json.RawMessage
		if json.Unmarshal(envelope["answers"], &answers) != nil || len(answers) != len(b.Questions) {
			return nil, errors.New("answer count mismatch")
		}
		converted := map[string]any{}
		for i, question := range b.Questions {
			answer := answers[i]
			result, err := systemOneAnswerFromOpenAI(question, answer)
			if err != nil {
				return nil, err
			}
			converted[question.ID] = result
		}
		out["answers"] = converted
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(encoded))
	response.ContentLength = int64(len(encoded))
	response.Header.Set("Content-Type", "application/json")
	response.Header.Del("Content-Length")
	response.Header.Del("Content-Encoding")
	return response, nil
}

func openAIAnswerFromSystemOne(question decisionQuestion, answer map[string]json.RawMessage) (map[string]any, error) {
	var kind string
	expected := question.Kind
	if expected == "predicate" {
		expected = "noul"
	}
	if !bridgeText(answer["type"], &kind) || kind != expected {
		return nil, errors.New("answer type mismatch")
	}
	if !validBridgeAnswerFields(answer, expected, false) {
		return nil, errors.New("unsupported translated answer fields")
	}
	result := map[string]any{"type": question.Kind, "name": question.Name}
	if question.Kind == "predicate" {
		n, err := probability(answer["noul"])
		if err != nil {
			return nil, err
		}
		result["probability"] = n
	} else {
		confidence, err := probability(answer["confidence"])
		if err != nil {
			return nil, err
		}
		result["confidence"] = confidence
		var probs map[string]json.RawMessage
		if json.Unmarshal(answer["probabilities"], &probs) != nil || len(probs) != len(question.Labels) {
			return nil, errors.New("probability count mismatch")
		}
		list := []any{}
		for i, label := range question.Labels {
			key := label
			if question.Kind == "score" {
				key = strconv.Itoa(i)
			}
			n, err := probability(probs[key])
			if err != nil {
				return nil, err
			}
			entry := map[string]any{"probability": n}
			if question.Kind == "choice" {
				entry["value"] = question.Values[i]
			} else {
				entry["value"], entry["label"] = i, label
			}
			list = append(list, entry)
		}
		result["probabilities"] = list
		if question.Kind == "choice" {
			var selected string
			if !bridgeText(answer["choice"], &selected) {
				return nil, errors.New("invalid choice")
			}
			found := false
			for i, label := range question.Labels {
				if label == selected {
					result["choice"] = question.Values[i]
					found = true
				}
			}
			if !found {
				return nil, errors.New("unknown choice")
			}
		} else {
			var score float64
			if !bridgeNumber(answer["score"], &score) || score < 0 || score > float64(len(question.Labels)-1) {
				return nil, errors.New("invalid score")
			}
			var legend map[string]string
			if !bridgeTextCriteria(answer["legend"], &legend) || len(legend) != len(question.Labels) {
				return nil, errors.New("invalid score legend")
			}
			for i, expected := range question.Descriptions {
				if legend[strconv.Itoa(i)] != expected {
					return nil, errors.New("score legend mismatch")
				}
			}
			result["score"] = score
		}
	}
	return result, nil
}

func systemOneAnswerFromOpenAI(question decisionQuestion, answer map[string]json.RawMessage) (map[string]any, error) {
	var kind, name string
	_ = json.Unmarshal(answer["type"], &kind)
	_ = json.Unmarshal(answer["name"], &name)
	expected := question.Kind
	if expected == "noul" {
		expected = "predicate"
	}
	if !validBridgeAnswerFields(answer, expected, true) {
		return nil, errors.New("unsupported translated answer fields")
	}
	if name != question.ID || kind != expected {
		return nil, errors.New("answer identity or type mismatch")
	}
	result := map[string]any{"type": question.Kind}
	if question.Kind == "noul" {
		n, err := probability(answer["probability"])
		if err != nil {
			return nil, err
		}
		result["noul"] = n
	} else {
		confidence, err := probability(answer["confidence"])
		if err != nil {
			return nil, err
		}
		result["confidence"] = confidence
		var probabilities []struct {
			Value       json.RawMessage `json:"value"`
			Probability json.RawMessage `json:"probability"`
			Label       json.RawMessage `json:"label"`
		}
		if decodeBridgeFields(answer["probabilities"], &probabilities) != nil || len(probabilities) != len(question.Labels) {
			return nil, errors.New("probability count mismatch")
		}
		probs := map[string]float64{}
		legend := map[string]string{}
		for _, probabilityEntry := range probabilities {
			var key string
			if question.Kind == "choice" {
				if !bridgeText(probabilityEntry.Value, &key) || probabilityEntry.Label != nil {
					return nil, errors.New("invalid choice probability")
				}
				found := false
				for _, label := range question.Labels {
					if label == key {
						found = true
					}
				}
				if !found {
					return nil, errors.New("unknown probability choice")
				}
			} else {
				var index int
				var label string
				if !responseFieldPresent(probabilityEntry.Value) || json.Unmarshal(probabilityEntry.Value, &index) != nil || index < 0 || index >= len(question.Labels) || !bridgeText(probabilityEntry.Label, &label) || label != question.Labels[index] {
					return nil, errors.New("invalid score probability identity")
				}
				key = strconv.Itoa(index)
				legend[key] = label
			}
			if _, exists := probs[key]; exists {
				return nil, errors.New("duplicate probability value")
			}
			n, err := probability(probabilityEntry.Probability)
			if err != nil {
				return nil, err
			}
			probs[key] = n
		}
		result["probabilities"] = probs
		if question.Kind == "choice" {
			var selected string
			if !bridgeText(answer["choice"], &selected) {
				return nil, errors.New("invalid choice")
			}
			if _, ok := probs[selected]; !ok {
				return nil, errors.New("unknown choice")
			}
			result["choice"] = selected
		} else {
			var score float64
			if !bridgeNumber(answer["score"], &score) || score < 0 || score > float64(len(question.Labels)-1) {
				return nil, errors.New("invalid score")
			}
			result["score"], result["legend"] = score, legend
		}
	}
	return result, nil
}
