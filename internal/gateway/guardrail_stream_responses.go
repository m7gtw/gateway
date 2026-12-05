package gateway

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// Masked native Responses streams (guardrail_stream_responses_mask).
// A Responses stream says its text twice: once in output_text deltas, then
// again whole in response.output_text.done, response.content_part.done,
// response.output_item.done and the terminal response.completed (or
// incomplete, failed). The guard masks the deltas like Chat chunks; the
// events that repeat them are then aligned when they are released: the text
// they repeat becomes exactly the masked text the client already received
// for that channel. Nothing is added, removed or reordered, so the event
// grammar and every sequence_number stay as the provider sent them. Text
// that differs from its deltas is not a repeat: it is scanned on its own
// and a finding there still ends the stream (guardrail_stream.go).

// alignResponses returns the raw event to release: unchanged unless it
// repeats the text of a masked channel. ok is false only when an event the
// guard must rewrite cannot be re-encoded; the caller then ends the stream.
func (g *streamGuard) alignResponses(ev heldEvent) ([]byte, bool) {
	if len(g.masked) == 0 || len(bytes.TrimSpace(ev.data)) == 0 {
		return ev.raw, true
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(ev.data, &doc) != nil {
		return ev.raw, true
	}
	var kind string
	_ = json.Unmarshal(doc["type"], &kind)
	changed := false
	switch kind {
	case "response.output_text.done":
		if v, ok := g.alignedText(responsesChannel(doc), doc["text"]); ok {
			doc["text"], changed = v, true
		}
	case "response.content_part.done":
		var part map[string]json.RawMessage
		if json.Unmarshal(doc["part"], &part) == nil && rawJSONString(part["type"]) == "output_text" {
			if v, ok := g.alignedText(responsesChannel(doc), part["text"]); ok {
				part["text"] = v
				doc["part"], changed = plainJSON(part), true
			}
		}
	case "response.output_item.done":
		var index int
		_ = json.Unmarshal(doc["output_index"], &index)
		if item, ok := g.alignedItem(doc["item"], index); ok {
			doc["item"], changed = item, true
		}
	case "response.completed", "response.incomplete", "response.failed":
		var response map[string]json.RawMessage
		if json.Unmarshal(doc["response"], &response) != nil {
			break
		}
		var output []json.RawMessage
		if json.Unmarshal(response["output"], &output) != nil {
			break
		}
		touched := false
		for i := range output {
			if item, ok := g.alignedItem(output[i], i); ok {
				output[i], touched = item, true
			}
		}
		if touched {
			response["output"] = plainJSON(output)
			doc["response"], changed = plainJSON(response), true
		}
	}
	if !changed {
		return ev.raw, true
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, false
	}
	return rebuildEvent(ev.raw, data), true
}

// alignedItem aligns the output_text parts of a finished message item.
func (g *streamGuard) alignedItem(raw json.RawMessage, index int) (json.RawMessage, bool) {
	var item map[string]json.RawMessage
	if json.Unmarshal(raw, &item) != nil || rawJSONString(item["type"]) != "message" {
		return nil, false
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(item["content"], &parts) != nil {
		return nil, false
	}
	touched := false
	for i, p := range parts {
		if rawJSONString(p["type"]) != "output_text" {
			continue
		}
		if v, ok := g.alignedText("r"+strconv.Itoa(index)+":"+strconv.Itoa(i), p["text"]); ok {
			p["text"], touched = v, true
		}
	}
	if !touched {
		return nil, false
	}
	item["content"] = plainJSON(parts)
	return plainJSON(item), true
}

// alignedText is the masked text of channel ch, when raw repeats exactly
// what its deltas said and a mask changed it.
func (g *streamGuard) alignedText(ch string, raw json.RawMessage) (json.RawMessage, bool) {
	if !g.masked[ch] {
		return nil, false
	}
	var text string
	if json.Unmarshal(raw, &text) != nil || !g.repeats(ch, text) {
		return nil, false
	}
	released := ""
	if b := g.releasedText[ch]; b != nil {
		released = b.String()
	}
	if released == text {
		return nil, false
	}
	return plainJSON(released), true
}

func rawJSONString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// plainJSON re-encodes v whole. Unlike mustJSON (what guardrails read), it
// keeps opaque payloads: the client must receive every other field as sent.
func plainJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
