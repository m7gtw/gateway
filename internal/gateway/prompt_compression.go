package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/eehooks"
)

// Prompt compression is an Enterprise feature: its rules live in
// ee/promptcompression, linked in through internal/eehooks. A build
// without it leaves Chat bodies as they are.

type promptCompressionStats = eehooks.CompressionStats

// compressChatMessages returns the compacted messages, or ok=false when
// nothing changed or the Enterprise code is not in the build.
func compressChatMessages(messages []json.RawMessage) ([]json.RawMessage, promptCompressionStats, bool) {
	if eehooks.CompressChat == nil {
		return messages, promptCompressionStats{}, false
	}
	return eehooks.CompressChat(messages)
}

// marshalUnescaped encodes without HTML escaping, which would only lengthen
// the text the provider receives.
func marshalUnescaped(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// applyPromptCompression compacts a Chat request of an alias with a policy,
// before guardrails, quota estimation and caches see it, so they all work on
// the same body. Only the native Chat ingress is compressed; a body
// translated from another protocol keeps its own boundaries.
func (s *Server) applyPromptCompression(w http.ResponseWriter, r *http.Request, call *chatCall) {
	c := s.current(r)
	p := call.model.PromptCompression
	if p == nil || !c.Features["prompt_compression"] || call.ingress != "chat" || len(call.messages) == 0 {
		return
	}
	// A body that repeats a member name is refused later on its client
	// bytes; re-encoding it here would hide the repetition.
	raw := call.quotaPayload
	if call.original != nil {
		raw = call.original.raw
	}
	if len(raw) > 0 && repeatsMember(raw) {
		return
	}
	size := len(call.body["messages"])
	if size < p.MinChars {
		return
	}
	compressed, stats, changed := compressChatMessages(call.messages)
	if !changed {
		return
	}
	encoded, err := marshalUnescaped(compressed)
	if err != nil {
		return
	}
	previous := call.body["messages"]
	call.body["messages"] = encoded
	payload, err := marshalUnescaped(call.body)
	if err != nil {
		call.body["messages"] = previous
		return
	}
	call.messages, call.quotaPayload, call.original = compressed, payload, nil
	// What the client sent against what goes on the wire.
	w.Header().Set("X-Gateway-Prompt-Compression", strconv.Itoa(len(previous))+"->"+strconv.Itoa(len(encoded)))
	if s.log != nil {
		s.log.InfoContext(r.Context(), "prompt_compression", "request_id", requestIDOf(r), "model", call.alias, "original_bytes", len(previous), "compressed_bytes", len(encoded), "changed_messages", stats.ChangedMessages, "dropped_repeats", stats.DroppedRepeats)
	}
}
