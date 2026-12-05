// Package promptcompression is the Enterprise prompt compression
// (prompt_compression), under the m7gtw Enterprise License.
package promptcompression

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/m7gtw/gateway/internal/eehooks"
)

func init() {
	eehooks.CompressChat = Compress
}

// Prompt compression: an opt-in, deterministic, conservative
// compaction of OpenAI Chat messages. It changes only:
//
//   - runs of two or more empty lines (no character at all, \r aside),
//     kept as one, in prose: a message that contains a code fence (``` or
//     ~~~ anywhere), an indented line (tab or four spaces), or a diff hunk
//     is left whole, since its blank lines may be significant;
//   - a message that repeats, byte for byte, the message just before it with
//     the same role.
//
// It never trims spaces at line ends (Markdown hard breaks, TSV columns),
// leading or trailing blank lines (an assistant prefill), never summarizes,
// reorders, rewrites words or calls a model. Left whole: system and
// developer messages, tool and function messages, messages with tool calls,
// function calls, names or any field beyond role and content, non-string
// content (multimodal parts, thinking signatures, cache_control blocks), and
// content that is a JSON value. Each message is transformed on its own, so a
// prefix compresses the same way on every turn (once the policy's size
// threshold is met) and provider prompt caches keep matching.

// compressibleMessage reports a user or assistant message made only of role
// and string content that is not a JSON value.
func compressibleMessage(raw json.RawMessage) (role, content string, ok bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 {
		return "", "", false
	}
	if json.Unmarshal(fields["role"], &role) != nil || (role != "user" && role != "assistant") {
		return "", "", false
	}
	text := bytes.TrimSpace(fields["content"])
	if len(text) == 0 || text[0] != '"' || json.Unmarshal(text, &content) != nil {
		return "", "", false
	}
	trimmed := strings.TrimSpace(content)
	if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
		return "", "", false
	}
	return role, content, true
}

// whitespaceSignificant reports content whose blank lines may carry
// meaning: code fences, indented code or YAML, and diff hunks.
func whitespaceSignificant(s string) bool {
	if strings.Contains(s, "```") || strings.Contains(s, "~~~") || strings.HasPrefix(s, "@@ ") || strings.Contains(s, "\n@@ ") || strings.Contains(s, "diff --git") {
		return true
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "    ") {
			return true
		}
	}
	return false
}

// CompactText keeps at most one empty line in a row in prose. Lines with
// any character, even a space, are kept as they are.
func CompactText(s string) string {
	if whitespaceSignificant(s) {
		return s
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	empty := 0
	for i, line := range lines {
		if strings.TrimSuffix(line, "\r") == "" && i > 0 && i < len(lines)-1 {
			empty++
			if empty > 1 {
				continue
			}
		} else {
			empty = 0
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// Compress returns the compacted messages, or ok=false when
// nothing changed.
func Compress(messages []json.RawMessage) ([]json.RawMessage, eehooks.CompressionStats, bool) {
	stats := eehooks.CompressionStats{}
	out := make([]json.RawMessage, 0, len(messages))
	var previous json.RawMessage
	previousEligible := false
	for _, raw := range messages {
		stats.OriginalBytes += len(raw)
		role, content, ok := compressibleMessage(raw)
		next := raw
		if ok {
			if compacted := CompactText(content); compacted != content {
				if encoded, err := marshalUnescaped(struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				}{role, compacted}); err == nil {
					next = encoded
					stats.ChangedMessages++
				}
			}
		}
		if ok && previousEligible && bytes.Equal(next, previous) {
			stats.DroppedRepeats++
			continue
		}
		out = append(out, next)
		stats.CompressedBytes += len(next)
		previous, previousEligible = next, ok
	}
	return out, stats, stats.ChangedMessages > 0 || stats.DroppedRepeats > 0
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
