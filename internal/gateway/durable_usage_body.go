package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
)

func (s *Server) observeDurableResponse(r *http.Request, response *http.Response, profile string, stream bool) {
	s.observeQuotaProviderReceipt(r, response, profile)
	u := usageFor(r)
	if u == nil || u.durable == nil || response == nil || response.Body == nil {
		return
	}
	b := &durableUsageBody{ReadCloser: response.Body, receipt: u.durable}
	if stream && response.StatusCode < 400 {
		b.terminal = &durableStreamTerminal{profile: profile, envelope: codeAssistEnvelope(r.Context())}
	}
	response.Body = b
}

type durableUsageBody struct {
	io.ReadCloser
	receipt  *durableReceipt
	terminal *durableStreamTerminal
	eof      bool
}

func (b *durableUsageBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.terminal != nil && n > 0 {
		b.terminal.write(p[:n])
	}
	if err == io.EOF {
		b.eof = true
		b.receipt.markEnded(b.terminal == nil || b.terminal.complete())
	} else if err != nil {
		b.ended()
	}
	return n, err
}

// ended settles a body that stopped before EOF. A stream whose validated
// terminal event was already read is complete on the provider side even when
// the read then fails: a client that disconnects right after the terminal
// event cancels the upstream request, and that cancellation surfaces here.
func (b *durableUsageBody) ended() {
	if b.terminal != nil && b.terminal.complete() {
		b.eof = true
		b.receipt.markEnded(true)
		return
	}
	b.receipt.markUncertain()
}

func (b *durableUsageBody) Close() error {
	if !b.eof {
		b.ended()
	}
	err := b.ReadCloser.Close()
	if err != nil {
		b.receipt.markUncertain()
	}
	return err
}

// This detector reads terminal tags only. It never reads or reports usage
// counters and does not enable stream_usage when that independent flag is off.
// An oversized/unsupported/malformed stream remains indeterminate.
type durableStreamTerminal struct {
	profile string
	// envelope: a Code Assist stream, whose events are opened first.
	envelope          bool
	line, data        []byte
	bytes, events     int
	invalid, terminal bool
	afterCR, seenLine bool
	seen, finished    [64]bool
	// skeleton cuts the long texts of an event as it is read, so a long
	// terminal event still proves the stream's end.
	skeleton answerSSESkeleton
}

func (d *durableStreamTerminal) write(p []byte) {
	if d.invalid {
		return
	}
	if len(p) > 32<<20-d.bytes {
		d.invalid = true
		d.line = nil
		d.data = nil
		return
	}
	d.bytes += len(p)
	for _, b := range p {
		if d.afterCR {
			d.afterCR = false
			if b == '\n' {
				continue
			}
		}
		if b == '\n' || b == '\r' {
			d.consumeLine()
			if b == '\r' {
				d.afterCR = true
			}
		} else {
			if len(d.line) >= 64<<10 {
				d.invalid = true
			} else {
				d.line = d.skeleton.reduce(d.line, b)
			}
		}
		if d.invalid {
			d.line = nil
			d.data = nil
			return
		}
	}
}

func (d *durableStreamTerminal) consumeLine() {
	line := d.line
	d.line = nil
	d.skeleton.endLine(len(line) == 0)
	if !d.seenLine {
		line = bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf})
		d.seenLine = true
	}
	if len(line) == 0 {
		d.dispatch()
		return
	}
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	value := bytes.TrimPrefix(line, []byte("data:"))
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	if len(value)+len(d.data) > 64<<10 {
		d.invalid = true
		return
	}
	if len(d.data) > 0 {
		d.data = append(d.data, '\n')
	}
	d.data = append(d.data, value...)
}

func (d *durableStreamTerminal) dispatch() {
	if len(d.data) == 0 {
		return
	}
	defer func() { d.data = nil }()
	if d.envelope {
		d.data = codeAssistInner(d.data)
	}
	d.events++
	if d.events > 100000 {
		d.invalid = true
		return
	}
	if d.profile == "chat" {
		if string(d.data) == "[DONE]" {
			d.terminal = true
		}
		return
	}
	switch d.profile {
	case "messages", "responses":
		var value struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(d.data, &value) != nil {
			d.invalid = true
			return
		}
		if d.profile == "messages" {
			d.terminal = d.terminal || value.Type == "message_stop"
		} else {
			d.terminal = d.terminal || value.Type == "response.completed" || value.Type == "response.incomplete" || value.Type == "response.failed"
		}
	case "interactions":
		var value struct {
			Type string `json:"event_type"`
		}
		// "done" follows the terminal event and is not JSON.
		if string(d.data) != "[DONE]" && json.Unmarshal(d.data, &value) != nil {
			d.invalid = true
			return
		}
		d.terminal = d.terminal || value.Type == "interaction.completed"
	case "generate_content":
		var value struct {
			Candidates []struct {
				Index        int    `json:"index"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			PromptFeedback struct {
				BlockReason string `json:"blockReason"`
			} `json:"promptFeedback"`
		}
		if json.Unmarshal(d.data, &value) != nil || len(value.Candidates) > 64 {
			d.invalid = true
			return
		}
		if durableGeminiBlock(value.PromptFeedback.BlockReason) {
			d.terminal = true
		}
		for _, c := range value.Candidates {
			if c.Index < 0 || c.Index >= 64 {
				d.invalid = true
				return
			}
			d.seen[c.Index] = true
			if durableGeminiFinish(c.FinishReason) {
				d.finished[c.Index] = true
			}
		}
	default:
		d.invalid = true
	}
}

func durableGeminiBlock(reason string) bool {
	switch reason {
	case "SAFETY", "OTHER", "BLOCKLIST", "PROHIBITED_CONTENT", "IMAGE_SAFETY":
		return true
	}
	return false
}

func durableGeminiFinish(reason string) bool {
	// Official non-default terminal reasons only. Unspecified, absent and future
	// unknown enum values cannot prove the end of an observed request.
	switch reason {
	case "STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "LANGUAGE", "OTHER", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "MALFORMED_FUNCTION_CALL", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_OTHER", "NO_IMAGE", "IMAGE_RECITATION", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS", "MISSING_THOUGHT_SIGNATURE", "MALFORMED_RESPONSE", "ESCALATION", "PUP_LIMITED_DISABLED", "CONTINUATION":
		return true
	}
	return false
}

func (d *durableStreamTerminal) complete() bool {
	if d.invalid || len(d.line) != 0 || len(d.data) != 0 {
		return false
	}
	if d.profile != "generate_content" {
		return d.terminal
	}
	seen, all := false, true
	for i := range d.seen {
		seen = seen || d.seen[i]
		if d.seen[i] && !d.finished[i] {
			all = false
		}
	}
	return d.terminal || (seen && all)
}
