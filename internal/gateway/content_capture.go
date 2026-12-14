package gateway

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/telemetry"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

// Content capture. With the operator flag content_capture on, the
// request and response bodies of inference requests whose team has a
// capture policy are stored, encrypted, in gateway_content_captures. The
// capture is what the client sent and what it received: an answer an output
// guardrail blocked is stored as the refusal the client got, never as
// the blocked text. Nothing here logs, traces or emits content; the only
// way out is the audited reveal endpoint.

// contentCaptureOperations are the inference operations captured: the text
// generation ingresses. Everything else (embeddings, media, batches run by
// the gateway itself) is out of scope.
var contentCaptureOperations = map[string]bool{"chat": true, "messages": true, "responses": true, "generate_content": true}

// contentCaptureRoute is checked before authentication, on the raw path, to
// decide whether a tap is installed at all.
func contentCaptureRoute(path string) bool {
	switch path {
	case "/v1/chat/completions", "/v1/messages", "/v1/responses", "/v1/responses/compact":
		return true
	}
	return strings.HasPrefix(path, "/v1beta/models/")
}

// contentStreamLineLimit bounds one buffered SSE line; a longer line is
// dropped and the response marked truncated.
const contentStreamLineLimit = 1 << 20

// contentTap copies, bounded, what the client sent and received. It decides
// lazily, at the first body byte, whether this request is captured: by then
// the key is authenticated and its team known. Until it decides it keeps at
// most the policy-independent ceiling; once it decides "no", it keeps nothing.
type contentTap struct {
	mu sync.Mutex
	// captureID is the record's ID, fixed when the request side is written
	// before the send and kept by the full record at the end.
	captureID string
	early     bool
	decide    func() (config.ContentCapturePolicy, bool)
	decided   bool
	active    bool
	policy    config.ContentCapturePolicy
	limit     int
	req       []byte
	reqTotal  int
	resp      []byte
	respSeen  bool
	respType  string
	stream    bool
	// respTotal counts response body bytes the client received; for a
	// stream, the text extracted from it.
	respTotal  int
	streamText bool
	line       []byte
	lineDrop   bool
	cut        bool
	// The sent view: the request after the input guardrails.
	// sentState says what is known of it: nothing yet (sentUnknown, and
	// then no sent copy is stored: a request the guardrails refused, or a
	// path that never reported), that no input guardrail reads this request
	// (sentSame: the received body is the sent one), or the body the input
	// stage let through (sentRewritten, kept in sent).
	sentState   uint8
	sent        []byte
	sentTotal   int
	sentDialect string
	// The parts kept beside the request and the answer.
	// wantMedia and wantReasoning say whether this request's record keeps
	// them (the flags and the team's policy, read once by newContentTap);
	// media is what the input stage's body carried, taken out of it;
	// reasoning is the reasoning a stream carried, apart from its text.
	wantMedia      func(config.ContentCapturePolicy) bool
	wantReasoning  bool
	media          []capturedMedia
	reasoning      []byte
	reasoningTotal int
}

const (
	sentUnknown uint8 = iota
	sentSame
	sentRewritten
)

// wants reports what the record of this request keeps beyond the received
// copy: the sent view and the media of the request.
func (t *contentTap) wants() (sent, media bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resolve()
	if !t.decided || !t.active {
		return false, false
	}
	return t.policy.KeepsView(config.ContentViewSent), t.keepsMedia() && t.policy.Capture != "response"
}

// keepsMedia reports whether the resolved policy stores media; the caller
// holds the lock.
func (t *contentTap) keepsMedia() bool {
	return t.wantMedia != nil && t.wantMedia(t.policy)
}

// requestMedia keeps what the input stage's body carried as media.
func (t *contentTap) requestMedia(media []capturedMedia) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.media = media
}

// sentUnchanged records that no input guardrail reads this request, so
// what is sent on is what the client sent. A body kept earlier in the same
// request stays the sent view.
func (t *contentTap) sentUnchanged() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sentState != sentRewritten {
		t.sentState = sentSame
	}
}

// sentUnavailable forgets the sent view: the record then keeps none.
func (t *contentTap) sentUnavailable() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sentState, t.sent, t.sentTotal = sentUnknown, nil, 0
}

// sentBody keeps, bounded, the request as the input guardrails left it, in
// the dialect of the pipeline that ran them.
func (t *contentTap) sentBody(dialect string, body []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sentState, t.sentDialect, t.sentTotal = sentRewritten, dialect, len(body)
	t.sent = t.keep(t.sent[:0], body)
}

// noteSentView gives the request's content tap the body the input stage
// let through, when the record keeps the sent view: the request as the
// gateway holds it after its guardrails, in the dialect of the pipeline
// that ran them (chat for a request translated before them), whether or
// not a guardrail changed it, so a judge always reads the same shape. A
// nil body is a request no input guardrail reads (native generateContent):
// what is sent on is what came in.
func noteSentView(r *http.Request, dialect string, body map[string]json.RawMessage) {
	u := usageFor(r)
	if u == nil || u.contentTap == nil {
		return
	}
	tap := u.contentTap
	sent, media := tap.wants()
	if !sent && !media {
		return
	}
	if body == nil {
		if sent {
			tap.sentUnchanged()
		}
		return
	}
	raw, err := json.Marshal(body)
	if err != nil {
		// Never fall back to the received copy: no sent view at all.
		tap.sentUnavailable()
		return
	}
	// With the media store, images and audio leave the body here: the sent
	// view keeps a reference to each, so a multimodal request is no longer
	// cut at max_bytes, and the bytes go to the attachments.
	if media {
		var taken []capturedMedia
		raw, taken = extractMedia(raw, "request", tap.mediaLimits(), 0)
		tap.requestMedia(taken)
	}
	if sent {
		tap.sentBody(dialect, raw)
	}
}

// noteNativeMedia takes the media of a request no input guardrail reads
// (native generateContent) from the body as it came: the sent view stays a
// reference to the received copy, which keeps the bytes inline within
// max_bytes, and the attachments keep them whole.
func noteNativeMedia(r *http.Request, payload []byte) {
	u := usageFor(r)
	if u == nil || u.contentTap == nil {
		return
	}
	if _, media := u.contentTap.wants(); media {
		_, taken := extractMedia(payload, "request", u.contentTap.mediaLimits(), 0)
		u.contentTap.requestMedia(taken)
	}
}

func (t *contentTap) mediaLimits() config.ContentMediaLimits {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.policy.Media
}

func (t *contentTap) resolve() {
	if t.decided {
		return
	}
	p, ok := t.decide()
	if p.Team == "" && !ok {
		// Not authenticated yet: decide on the next byte.
		return
	}
	t.decided, t.active, t.policy = true, ok, p
	if !ok {
		t.req, t.resp = nil, nil
		return
	}
	t.limit = p.MaxBytes
	if len(t.req) > t.limit {
		t.req = t.req[:t.limit]
	}
}

func (t *contentTap) keep(dst []byte, p []byte) []byte {
	limit := t.limit
	if !t.decided {
		limit = config.ContentCaptureMaxMaxBytes
	}
	if room := limit - len(dst); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		dst = append(dst, p...)
	}
	return dst
}

func (t *contentTap) request(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resolve()
	if t.decided && !t.active {
		return
	}
	t.reqTotal += len(p)
	t.req = t.keep(t.req, p)
}

// response sees each body write with the response headers as they are then.
func (t *contentTap) response(h http.Header, p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.respSeen {
		t.respSeen = true
		t.resolve()
		t.respType = h.Get("Content-Type")
		t.stream = strings.HasPrefix(strings.ToLower(t.respType), "text/event-stream")
	}
	if !t.decided || !t.active || len(p) == 0 {
		return
	}
	if !t.stream {
		t.respTotal += len(p)
		// While the team's media is captured the answer is kept whole a
		// little further, so its media can be moved out before the bound
		// is applied (finishContentCapture).
		if t.keepsMedia() && t.policy.Capture != "request" {
			if room := t.limit + contentMediaAnswerRoom - len(t.resp); room > 0 {
				t.resp = append(t.resp, p[:min(len(p), room)]...)
			}
			return
		}
		t.resp = t.keep(t.resp, p)
		return
	}
	t.streamBytes(p)
}

// streamBytes accumulates the text deltas of an SSE answer; the raw events
// are not kept, so the bound applies to the text itself.
func (t *contentTap) streamBytes(p []byte) {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if !t.lineDrop {
			if len(t.line)+len(chunk) > contentStreamLineLimit {
				t.line, t.lineDrop, t.cut = t.line[:0], true, true
			} else {
				t.line = append(t.line, chunk...)
			}
		}
		if i < 0 {
			return
		}
		if !t.lineDrop {
			t.streamLine(bytes.TrimRight(t.line, "\r"))
		}
		t.line, t.lineDrop = t.line[:0], false
		p = p[i+1:]
	}
}

func (t *contentTap) streamLine(line []byte) {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return
	}
	text, reasoning, ok := streamDelta(data)
	if !ok {
		return
	}
	t.streamText = true
	t.respTotal += len(text)
	t.resp = t.keep(t.resp, []byte(text))
	// Reasoning is never mixed into the answer's text; it is kept, apart
	// and under the same bound, only with content_capture_reasoning.
	if t.wantReasoning && reasoning != "" {
		t.reasoningTotal += len(reasoning)
		t.reasoning = t.keep(t.reasoning, []byte(reasoning))
	}
}

// streamDelta reads the text and, apart from it, the reasoning one SSE
// event adds, in the shapes the captured ingresses stream: Chat Completions
// (content; reasoning_content or reasoning), Messages (text_delta;
// thinking_delta), Responses (output_text; reasoning_summary_text and
// reasoning_text) and generateContent (parts; parts marked thought). Tool
// call arguments are not reassembled. A thought part is reasoning, never
// answer text.
func streamDelta(data []byte) (text, reasoning string, found bool) {
	var event struct {
		Type    string `json:"type"`
		Choices []struct {
			Delta struct {
				Content          *string         `json:"content"`
				ReasoningContent *string         `json:"reasoning_content"`
				Reasoning        json.RawMessage `json:"reasoning"`
			} `json:"delta"`
		} `json:"choices"`
		Delta      json.RawMessage `json:"delta"`
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if json.Unmarshal(data, &event) != nil {
		return "", "", false
	}
	var b, rb strings.Builder
	for _, c := range event.Choices {
		if c.Delta.Content != nil {
			b.WriteString(*c.Delta.Content)
			found = true
		}
		switch {
		case c.Delta.ReasoningContent != nil:
			rb.WriteString(*c.Delta.ReasoningContent)
			found = true
		case len(c.Delta.Reasoning) > 0:
			var r string
			if json.Unmarshal(c.Delta.Reasoning, &r) == nil {
				rb.WriteString(r)
				found = true
			}
		}
	}
	switch event.Type {
	case "content_block_delta":
		var d struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		}
		if json.Unmarshal(event.Delta, &d) == nil {
			switch d.Type {
			case "text_delta":
				b.WriteString(d.Text)
				found = true
			case "thinking_delta":
				rb.WriteString(d.Thinking)
				found = true
			}
		}
	case "response.output_text.delta":
		var d string
		if json.Unmarshal(event.Delta, &d) == nil {
			b.WriteString(d)
			found = true
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		var d string
		if json.Unmarshal(event.Delta, &d) == nil {
			rb.WriteString(d)
			found = true
		}
	}
	for _, c := range event.Candidates {
		for _, part := range c.Content.Parts {
			if part.Thought {
				rb.WriteString(part.Text)
			} else {
				b.WriteString(part.Text)
			}
			found = true
		}
	}
	return b.String(), rb.String(), found
}

type tapBody struct {
	io.ReadCloser
	tap *contentTap
}

func (b tapBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.tap.request(p[:n])
	}
	return n, err
}

// newContentTap returns a tap for this request, or nil when no team has an
// active policy: then nothing is copied at all.
func (s *Server) newContentTap(r *http.Request, usage *usageState) *contentTap {
	c := s.current(r)
	policies, ok := s.contentPolicies(r.Context(), c)
	if !ok || len(policies) == 0 {
		return nil
	}
	tap := &contentTap{}
	usage.contentTap = tap
	tap.decide = func() (config.ContentCapturePolicy, bool) {
		if usage.keyID == "" || usage.team == "" {
			return config.ContentCapturePolicy{}, false
		}
		// Topics' own model calls are never captured: their
		// prompts are the summaries Topics already keeps sealed, and an
		// organization map's naming call holds summaries of several teams
		// that the one team it is billed to must not read.
		if corekit.TopicsHelperKey(usage.keyID) {
			return config.ContentCapturePolicy{Team: usage.team}, false
		}
		p, found := policies[usage.team]
		if !found || p.Disabled || len(p.Keys) > 0 && !corekit.ContainsString(p.Keys, usage.keyID) {
			return config.ContentCapturePolicy{Team: usage.team}, false
		}
		// A policy kept only for application spans captures no
		// inference request: nothing is buffered for it.
		if !p.HasPurpose(config.ContentPurposeAudit) && !p.HasPurpose(config.ContentPurposeEvaluation) {
			return config.ContentCapturePolicy{Team: usage.team}, false
		}
		return p, contentSampled(p.Rate())
	}
	// The parts kept beside the request and the answer, each behind its
	// own flag.
	if c.Features["content_capture_media"] {
		tap.wantMedia = func(p config.ContentCapturePolicy) bool { return !p.Media.Disabled }
	}
	tap.wantReasoning = c.Features["content_capture_reasoning"]
	return tap
}

// contentSampled draws from crypto/rand. Unlike the eval sample, it never
// hashes the request ID: that ID may come from the client, which could then
// choose IDs that are never sampled and so stay out of the audit record.
func contentSampled(rate float64) bool {
	if rate >= 1 {
		return true
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return true
	}
	return float64(binary.BigEndian.Uint64(b[:])>>11)/float64(1<<53) < rate
}

// resetResponse forgets the response copied so far: the root handler's panic
// recovery dropped a held body the client never received.
func (t *contentTap) resetResponse() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resp, t.respTotal, t.respSeen, t.stream, t.streamText, t.line, t.lineDrop = nil, 0, false, false, false, nil, false
	t.reasoning, t.reasoningTotal = nil, 0
}

// contentPlain is the encrypted document: the sides the policy asked for.
// Request is the request as the client sent it (the received view), Sent
// the request after the input guardrails (the sent view).
type contentPlain struct {
	Version  int          `json:"v"`
	Request  *contentSide `json:"request,omitempty"`
	Sent     *contentSide `json:"request_sent,omitempty"`
	Response *contentSide `json:"response,omitempty"`
	// Reasoning is the model's reasoning, apart from the answer, and Media
	// the attachments taken out of the request and the answer.
	Reasoning *contentSide                `json:"reasoning,omitempty"`
	Media     []evaltypes.ContentMediaRef `json:"media,omitempty"`
	// Redaction is what the stored content redaction did to the record
	// (written by ee/contentredaction); a replay reads whether it wrote a
	// marker.
	Redaction *eehooks.RedactionReport `json:"redaction,omitempty"`
}

type contentSide struct {
	ContentType string `json:"content_type,omitempty"`
	// Format is body for the bytes as exchanged, or stream_text for the
	// text a streamed answer carried.
	Format    string `json:"format"`
	Encoding  string `json:"encoding"`
	Body      string `json:"body"`
	Truncated bool   `json:"truncated"`
	// Dialect names the API shape of a sent view: the request's own
	// operation, or chat when the request was translated to the chat
	// pipeline before the guardrails ran.
	Dialect string `json:"dialect,omitempty"`
	// SameAsReceived marks a sent view the guardrails left unchanged in a
	// record that also keeps the received copy: the body is that one's.
	SameAsReceived bool `json:"same_as_received,omitempty"`
}

func contentSideOf(contentType, format string, raw []byte, truncated bool) *contentSide {
	side := &contentSide{ContentType: contentType, Format: format, Encoding: "utf8", Body: string(raw), Truncated: truncated}
	if !utf8.Valid(raw) {
		side.Encoding, side.Body = "base64", base64.StdEncoding.EncodeToString(raw)
	}
	return side
}

// finishContentCapture stores the record once the client has the whole
// answer. It runs on the request goroutine, bounded, like the usage write:
// an audit record is not a sample to drop under load.
// beginContentCapture writes the request side of the record before the
// provider is called, under the same policy, sampling and key as
// the full record, which replaces it at the end. A request the process dies
// during keeps the record of what it sent, so it can be replayed.
func (s *Server) beginContentCapture(r *http.Request) {
	u := usageFor(r)
	if u == nil || u.contentTap == nil {
		return
	}
	span := telemetry.FromContext(r.Context())
	s.storeContentCapture(r, u, u.contentTap, 0, span.RequestID, time.Now(), true)
}

func (s *Server) finishContentCapture(r *http.Request, usage *usageState, tap *contentTap, status int, requestID string, started time.Time) {
	s.storeContentCapture(r, usage, tap, status, requestID, started, false)
}

func (s *Server) storeContentCapture(r *http.Request, usage *usageState, tap *contentTap, status int, requestID string, started time.Time, early bool) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	if early && tap.early {
		return
	}
	tap.resolve()
	if !tap.decided || !tap.active || !contentCaptureOperations[usage.operation] || isInternalCall(r) {
		return
	}
	p := tap.policy
	if !p.Covers(usage.operation) {
		return
	}
	model := usage.requestedModel
	if model == "" {
		model = usage.model
	}
	if len(p.Models) > 0 && !corekit.ContainsString(p.Models, model) {
		return
	}
	c := s.current(r)
	// The strict redaction level calls a detection service: the request
	// side is not written before the provider call, which it would delay,
	// and never written unredacted. The record is written at the end only.
	if early && c.Features["stored_content_redaction"] && p.Redaction.EffectiveLevel() == config.ContentRedactionStrict {
		return
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil || len(keys) == 0 {
		s.log.ErrorContext(r.Context(), "content_capture_failed", "request_id", requestID, "reason", "encryption key unavailable")
		return
	}
	blocked := false
	for _, g := range usage.guardrails {
		if g.Stage == "output" && g.Outcome == "blocked" {
			blocked = true
		}
	}
	// With content_capture_evaluation the record says which copies of the
	// request it keeps and who may use it; without it, it is the record of
	// before: the request as received, for audit.
	views := c.Features["content_capture_evaluation"]
	doc := contentPlain{Version: 1}
	received, sent := tap.req, tap.sent
	if usage.subscription != "" {
		// A person's own plan: the client's device and account
		// identifiers are not kept, only the request around them.
		received, sent = withoutPlanIdentity(received), withoutPlanIdentity(sent)
	}
	if p.KeepsView(config.ContentViewReceived) {
		doc.Request = contentSideOf(r.Header.Get("Content-Type"), "body", received, tap.reqTotal > len(tap.req))
	}
	sentTotal, reasoningTotal := 0, 0
	// The request's media was taken at the input stage; a request that
	// stage refused has none.
	var media []capturedMedia
	if tap.keepsMedia() && p.Capture != "response" && !early {
		media = tap.media
	}
	if views && p.KeepsView(config.ContentViewSent) {
		switch tap.sentState {
		case sentSame:
			// No guardrail changed it: what was sent on is what came in.
			// Beside the received copy it is a reference, not a second copy.
			sentTotal = tap.reqTotal
			if doc.Request != nil {
				doc.Sent = &contentSide{ContentType: doc.Request.ContentType, Format: "body", Encoding: doc.Request.Encoding, Truncated: doc.Request.Truncated, SameAsReceived: true}
			} else {
				doc.Sent = contentSideOf(r.Header.Get("Content-Type"), "body", received, tap.reqTotal > len(tap.req))
			}
			doc.Sent.Dialect = usage.operation
		case sentRewritten:
			doc.Sent, sentTotal = contentSideOf("application/json", "body", sent, tap.sentTotal > len(tap.sent)), tap.sentTotal
			doc.Sent.Dialect = tap.sentDialect
		}
	}
	if p.Capture != "request" && !early {
		// A stream always stores its text, empty when it carried none
		// (only tool calls or an error event): the raw events are not kept.
		format, raw := "body", tap.resp
		if tap.stream {
			format = "stream_text"
		}
		whole := tap.respTotal == len(raw) && !tap.cut
		// The media of a buffered answer read whole moves to the
		// attachments, and the answer keeps a reference to each; then the
		// policy's bound applies to what is left.
		if !tap.stream && tap.keepsMedia() {
			if whole && !blocked {
				stored := 0
				for _, m := range media {
					if m.ref.Stored {
						stored++
					}
				}
				var taken []capturedMedia
				if raw, taken = extractMedia(raw, "response", p.Media, stored); len(taken) > 0 {
					media = append(media, taken...)
				}
			}
			if len(raw) > tap.limit {
				raw, whole = raw[:tap.limit], false
			}
		}
		// Reasoning as its own part (content_capture_reasoning): what a
		// stream carried apart from its text, or what a buffered answer
		// read whole holds. A blocked answer has none: the client got a
		// refusal.
		if tap.wantReasoning && !blocked {
			reasoning, total := tap.reasoning, tap.reasoningTotal
			if !tap.stream && whole {
				reasoning = []byte(answerReasoning(usage.operation, raw))
				if total = len(reasoning); total > tap.limit {
					reasoning = reasoning[:tap.limit]
				}
			}
			if len(reasoning) > 0 {
				doc.Reasoning = contentSideOf("text/plain", "text", reasoning, total > len(reasoning))
				reasoningTotal = total
			}
		}
		doc.Response = contentSideOf(tap.respType, format, raw, !whole)
	}
	for _, m := range media {
		doc.Media = append(doc.Media, m.ref)
	}
	// What a judge can read: the sent view and the answer of a served
	// request. A policy for evaluation alone keeps nothing else: a refused
	// or failed request would be a record nobody may use.
	// The policy's evaluation limits narrow it further: some models and
	// operations, and a share of the captured requests chosen by the
	// request ID (the same request always decides the same way).
	judgeable := views && p.HasPurpose(config.ContentPurposeEvaluation) && doc.Sent != nil && doc.Response != nil && status == http.StatusOK && !blocked &&
		p.Evaluation.Allows(model, usage.operation) && evaltypes.Sampled(requestID, "capture:"+usage.team, p.Evaluation.Rate())
	if views && !judgeable && !p.HasPurpose(config.ContentPurposeAudit) && !(early && p.HasPurpose(config.ContentPurposeEvaluation)) {
		return
	}
	if early && doc.Request == nil && doc.Sent == nil {
		return // the policy keeps no request side to write early
	}
	plain, err := json.Marshal(doc)
	if err != nil {
		return
	}
	var ok bool
	if plain, ok = s.redactStored(r.Context(), c, p, plain, usage.team, requestID, !early); !ok {
		return
	}
	if tap.captureID == "" {
		tap.captureID = "cc_" + corekit.RandomHex(16)
	}
	captured := p.Capture
	if early {
		captured = "request"
	}
	rec := store.ContentCapture{
		ID: tap.captureID, RequestID: requestID, TeamID: usage.team, KeyID: usage.keyID, Model: model, Organization: usage.organization,
		Operation: usage.operation, Status: status, Captured: captured, Stream: tap.stream, OutputBlocked: blocked,
		OccurredAt: started.UTC().Truncate(time.Microsecond),
		ExpiresAt:  time.Now().UTC().Add(time.Duration(p.RetentionDays) * 24 * time.Hour).Truncate(time.Microsecond),
	}
	if doc.Request != nil {
		rec.RequestBytes, rec.RequestTruncated = tap.reqTotal, doc.Request.Truncated
	}
	if doc.Response != nil {
		rec.ResponseBytes, rec.ResponseTruncated = tap.respTotal, doc.Response.Truncated
	}
	if views {
		// The record's purposes say who may really use it: evaluation only
		// when a judge can read it, so the lists, the backfill and the span
		// never promise a refused or failed request to evaluation.
		rec.Purposes = make([]string, 0, len(p.Purposes))
		for _, purpose := range p.Purposes {
			// app_spans is about ingested application spans,
			// never an inference record's.
			if purpose != config.ContentPurposeAppSpans && (purpose != config.ContentPurposeEvaluation || judgeable) {
				rec.Purposes = append(rec.Purposes, purpose)
			}
		}
		switch {
		case doc.Request != nil && doc.Sent != nil:
			rec.RequestView = config.ContentViewBoth
		case doc.Sent != nil:
			rec.RequestView = config.ContentViewSent
		case doc.Request != nil:
			rec.RequestView = config.ContentViewReceived
		default:
			rec.RequestView = contentViewNone
		}
		if doc.Sent != nil {
			rec.SentBytes, rec.SentTruncated = sentTotal, doc.Sent.Truncated
		}
		// Evaluation may stop reading the record before it expires.
		if judgeable && p.Evaluation.RetentionDays > 0 && p.Evaluation.RetentionDays < p.RetentionDays {
			until := time.Now().UTC().Add(time.Duration(p.Evaluation.RetentionDays) * 24 * time.Hour).Truncate(time.Microsecond)
			rec.EvaluationExpiresAt = &until
		}
	}
	if doc.Reasoning != nil {
		rec.ReasoningBytes, rec.ReasoningTruncated = reasoningTotal, doc.Reasoning.Truncated
	}
	rec.KeyRef = keys[0].Ref
	// The record and its attachments are written together. When that
	// write fails for the media's sake (the team's bound is reached, an
	// attachment is refused, the larger write runs out of time) the record
	// is written again without them, on its own deadline: an audit record
	// is never lost to its attachments. The document then names each
	// attachment (type, size, hash) as not stored, with the reason.
	for attempt := 0; ; attempt++ {
		rows := []store.ContentMedia{}
		rec.MediaCount, rec.MediaBytes = 0, 0
		for _, m := range media {
			if m.ref.Stored {
				rec.MediaCount++
				rec.MediaBytes += int64(m.ref.Bytes)
				rows = append(rows, store.ContentMedia{ID: m.ref.ID, OrganizationID: usage.organization, Principal: usage.principal, Source: m.ref.Source, Kind: m.ref.Kind, ContentType: m.ref.ContentType, Bytes: m.ref.Bytes})
			}
		}
		var sealed [][]byte
		rec.WrappedKey, rec.Ciphertext, sealed, err = sealContentParts(keys[0], rec, plain, media)
		if err != nil {
			clear(plain)
			s.log.ErrorContext(r.Context(), "content_capture_failed", "request_id", requestID, "reason", "encryption failed")
			return
		}
		for i := range rows {
			rows[i].Ciphertext = sealed[i]
		}
		// The capture is written after the request, off its path: a
		// background step (storage.database.background_timeout), with more
		// of its own budget when attachments ride along.
		own := 3 * time.Second
		if len(rows) > 0 {
			own = 5 * time.Second
		}
		ctx, cancel := s.backgroundStoreContext(context.WithoutCancel(r.Context()), own)
		err = s.store.InsertContentCaptureMedia(ctx, rec, rows, p.Media.Normalized().MaxTeamBytes)
		cancel()
		if early && err == nil {
			tap.early = true
		}
		if err == nil || len(rows) == 0 || attempt > 0 {
			break
		}
		reason := "store_failed"
		if errors.Is(err, store.ErrContentMediaTeamFull) {
			reason = "team_limit"
		}
		s.log.WarnContext(r.Context(), "content_capture_media_not_stored", "request_id", requestID, "team", usage.team, "reason", reason, "error", err)
		for i := range media {
			if media[i].ref.Stored {
				media[i].ref.Stored, media[i].ref.Reason, media[i].data = false, reason, nil
			}
			doc.Media[i] = media[i].ref
		}
		clear(plain)
		if plain, err = json.Marshal(doc); err != nil {
			return
		}
		if plain, ok = s.redactStored(r.Context(), c, p, plain, usage.team, requestID, !early); !ok {
			return
		}
	}
	clear(plain)
	if err != nil {
		s.log.ErrorContext(r.Context(), "content_capture_failed", "request_id", requestID, "reason", "storage", "error", err)
		return
	}
	if !views {
		return
	}
	// The request span says whether its content was kept, and for what:
	// evaluation only when a judge can read this record.
	usage.captureID, usage.captureState = rec.ID, captureStateAuditOnly
	if judgeable {
		usage.captureState = evaltypes.CaptureStateEvaluation
	}
	// Evaluators read the record from the span store when they run; no
	// rule is queued here.
}

// auditPurposes is the shared, read-only purposes of a policy applied with
// content_capture_evaluation off.
var auditPurposes = []string{config.ContentPurposeAudit}

// contentViewNone is the request_view of a record that keeps no copy of
// the request: a response-only policy, or a sent view the guardrail stage
// never produced (the request was refused before it).
const contentViewNone = "none"

// The capture state of a request span.
const (
	captureStateAuditOnly = "audit_only"
)

// captureSpanAttributes are the exported server span's capture attributes:
// nil (no allocation) unless the request's content was kept under
// content_capture_evaluation. They name the record and its use, never
// content.
func captureSpanAttributes(u *usageState) map[string]any {
	if u.captureState == "" {
		return nil
	}
	return map[string]any{"gateway.capture.state": u.captureState, "gateway.capture.id": u.captureID}
}

// serverSpanAttributes are the extra attributes of the exported server
// span: the capture state, the auto-routing decision and, with
// span_structural_items, the shape of the conversation. Nil (no allocation)
// when the request has none of them.
func serverSpanAttributes(u *usageState) map[string]any {
	out := captureSpanAttributes(u)
	st := structureSpanAttributes(u)
	if u.routeFacts != nil {
		// The auto-routing decision goes out with the span too.
		if st == nil {
			st = map[string]any{}
		}
		setAutoRouteAttrs(st, u.routeFacts)
	}
	for _, more := range []map[string]any{st, agentRunSpanAttributes(u), compactionSpanAttributes(u)} {
		if out == nil {
			out = more
			continue
		}
		for k, v := range more {
			out[k] = v
		}
	}
	return out
}

// compactionSpanAttributes mark a request that compacts a conversation, so
// a trace backend can tell compaction spend from answers: a POST
// /v1/responses/compact call, with the size of the window it was sent (its
// input items and the input tokens the provider counted), and a coding
// agent's turn whose window starts from a compaction summary
// (agent_recognition). Nil (no allocation) for any other request.
func compactionSpanAttributes(u *usageState) map[string]any {
	compacted := u.agentRun != nil && u.agentRun.compacted
	if !u.compaction && !compacted {
		return nil
	}
	out := map[string]any{"gen_ai.conversation.compacted": true}
	if u.compaction {
		out["gateway.compaction.input_items"] = u.compactedItems
		if u.inputTokens != nil {
			out["gateway.compaction.input_tokens"] = *u.inputTokens
		}
	}
	return out
}

// --- envelope encryption ---

// contentAAD binds a ciphertext to its record: changing any stored
// metadata (moving it to another row, request ID, team or key, its status,
// sides, sizes, the output_blocked flag, or extending its expiry) makes it
// fail authentication. Times are in microseconds, PostgreSQL's precision.
// The key reference is not part of it: only the wrapped data key is bound
// to the content key (contentWrapAAD), so a rotation can rewrap data keys
// without touching the content. The expiry is: changing a record's
// retention means writing it again.
//
// A record with a request view also binds the view, the
// purposes, the size of the sent copy and the end of its evaluation purpose, under its own label: nobody can
// add the evaluation purpose to a stored audit record, or relabel which
// copy of the request it holds. A record written before has no view and
// keeps the first form.
func contentAAD(c store.ContentCapture) []byte {
	fields := []any{c.ID, c.RequestID, c.TeamID, c.KeyID, c.Model, c.Operation, c.Status, c.Captured, c.Stream,
		c.RequestBytes, c.ResponseBytes, c.RequestTruncated, c.ResponseTruncated, c.OutputBlocked,
		c.OccurredAt.UnixMicro(), c.ExpiresAt.UnixMicro()}
	label := "gateway-content-capture:v1\x00"
	if c.RequestView != "" {
		var evaluationUntil int64
		if c.EvaluationExpiresAt != nil {
			evaluationUntil = c.EvaluationExpiresAt.UnixMicro()
		}
		fields = append(fields, c.RequestView, strings.Join(c.Purposes, ","), c.SentBytes, c.SentTruncated, evaluationUntil)
		label = "gateway-content-capture:v2\x00"
	}
	meta, _ := json.Marshal(fields)
	return append([]byte(label), meta...)
}

// contentWrapAAD binds the wrapped data key to its record and to the content
// key that wrapped it.
func contentWrapAAD(c store.ContentCapture) []byte {
	aad := append([]byte("dek\x00"+c.KeyRef+"\x00"), contentAAD(c)...)
	return aad
}

func gcmFor(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func seal(aead cipher.AEAD, plain, aad []byte) ([]byte, error) {
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plain, aad), nil
}

func open(aead cipher.AEAD, sealed, aad []byte) ([]byte, error) {
	if len(sealed) <= aead.NonceSize() {
		return nil, errContentUndecryptable
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], aad)
	if err != nil {
		return nil, errContentUndecryptable
	}
	return plain, nil
}

var (
	errContentUndecryptable = errors.New("captured content cannot be decrypted")
	errContentKeyMissing    = errors.New("the content key that wrapped this record is not configured")
)

// sealContent encrypts plain with a fresh 256-bit data key and wraps that
// key with the content key. One data key per record: nonces never repeat
// under one data key, and a future rewrap tool only re-seals 60-byte keys.
func sealContent(kek config.ContentKey, rec store.ContentCapture, plain []byte) ([]byte, []byte, error) {
	wrapped, ciphertext, _, err := sealContentParts(kek, rec, plain, nil)
	return wrapped, ciphertext, err
}

// contentMediaAAD binds an attachment to its record and to what the
// document says of it: it cannot be moved to another record or team, nor
// relabelled as another type or size.
func contentMediaAAD(rec store.ContentCapture, id, source, kind, contentType string, size int) []byte {
	meta, _ := json.Marshal([]any{id, rec.ID, rec.RequestID, rec.TeamID, source, kind, contentType, size})
	return append([]byte("gateway-content-media:v1\x00"), meta...)
}

// sealContentParts is sealContent with the record's attachments: each
// stored one is sealed under the same data key, with its own nonce and its
// own associated data, in the order of media. So a record has one wrapped
// key whatever it keeps, and the key rotation rewraps that one.
func sealContentParts(kek config.ContentKey, rec store.ContentCapture, plain []byte, media []capturedMedia) ([]byte, []byte, [][]byte, error) {
	if rec.KeyRef != kek.Ref {
		return nil, nil, nil, errContentKeyMissing
	}
	dek := make([]byte, 32)
	defer clear(dek)
	if _, err := rand.Read(dek); err != nil {
		return nil, nil, nil, err
	}
	aad := contentAAD(rec)
	data, err := gcmFor(dek)
	if err != nil {
		return nil, nil, nil, err
	}
	ciphertext, err := seal(data, plain, aad)
	if err != nil {
		return nil, nil, nil, err
	}
	var sealed [][]byte
	for _, m := range media {
		if !m.ref.Stored {
			continue
		}
		part, err := seal(data, m.data, contentMediaAAD(rec, m.ref.ID, m.ref.Source, m.ref.Kind, m.ref.ContentType, m.ref.Bytes))
		if err != nil {
			return nil, nil, nil, err
		}
		sealed = append(sealed, part)
	}
	wrap, err := gcmFor(kek.Key)
	if err != nil {
		return nil, nil, nil, err
	}
	wrapped, err := seal(wrap, dek, contentWrapAAD(rec))
	if err != nil {
		return nil, nil, nil, err
	}
	return wrapped, ciphertext, sealed, nil
}

// openContentMedia decrypts one attachment with the data key of its
// record.
func openContentMedia(keys []config.ContentKey, rec store.ContentCapture, m store.ContentMedia) ([]byte, error) {
	for _, k := range keys {
		if k.Ref != rec.KeyRef {
			continue
		}
		wrap, err := gcmFor(k.Key)
		if err != nil {
			return nil, err
		}
		dek, err := open(wrap, rec.WrappedKey, contentWrapAAD(rec))
		if err != nil {
			return nil, err
		}
		defer clear(dek)
		data, err := gcmFor(dek)
		if err != nil {
			return nil, err
		}
		return open(data, m.Ciphertext, contentMediaAAD(rec, m.ID, m.Source, m.Kind, m.ContentType, m.Bytes))
	}
	return nil, errContentKeyMissing
}

// openContent finds the key named by the record (current or previous) and
// decrypts it.
func openContent(keys []config.ContentKey, rec store.ContentCapture) ([]byte, error) {
	for _, k := range keys {
		if k.Ref != rec.KeyRef {
			continue
		}
		aad := contentAAD(rec)
		wrap, err := gcmFor(k.Key)
		if err != nil {
			return nil, err
		}
		dek, err := open(wrap, rec.WrappedKey, contentWrapAAD(rec))
		if err != nil {
			return nil, err
		}
		defer clear(dek)
		data, err := gcmFor(dek)
		if err != nil {
			return nil, err
		}
		return open(data, rec.Ciphertext, aad)
	}
	return nil, errContentKeyMissing
}

// --- effective policies ---

// contentPolicyCache holds the console overrides; the YAML base is read
// from the current configuration on every lookup. A replica sees another
// replica's override within contentPolicyTTL. Until one load succeeds no
// request is captured: an override may disable a YAML policy, so guessing
// from the YAML alone could capture what an operator turned off.
type contentPolicyCache struct {
	mu        sync.Mutex
	at        time.Time
	failedAt  time.Time
	loaded    bool
	loading   chan struct{} // closed when the refresh in flight ends
	overrides map[string]store.ContentPolicyOverride
	gen       uint64
}

const contentPolicyTTL = 30 * time.Second

func (c *contentPolicyCache) invalidate() {
	c.mu.Lock()
	c.at, c.failedAt = time.Time{}, time.Time{}
	c.gen++
	c.mu.Unlock()
}

// contentOverrides returns the cached overrides, refreshing them when stale.
// One refresh runs at a time; others use the previous snapshot meanwhile,
// or wait for the first one, so the first requests after boot are captured.
func (s *Server) contentOverrides(ctx context.Context) (map[string]store.ContentPolicyOverride, bool) {
	c := &s.contentCache
	c.mu.Lock()
	fresh := c.loaded && time.Since(c.at) < contentPolicyTTL
	if fresh || time.Since(c.failedAt) < evaltypes.CaptureFailTTL {
		defer c.mu.Unlock()
		return c.overrides, c.loaded
	}
	if c.loading != nil {
		wait := c.loading
		if c.loaded {
			defer c.mu.Unlock()
			return c.overrides, true
		}
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, false
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.overrides, c.loaded
	}
	done := make(chan struct{})
	c.loading = done
	gen := c.gen
	c.mu.Unlock()
	lctx, cancel := s.admissionStepContext(ctx, "content_policy_overrides", evaltypes.CapturePolicyTimeout)
	items, err := s.store.ContentPolicyOverrides(lctx)
	cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loading = nil
	close(done)
	switch {
	case err == nil:
		next := make(map[string]store.ContentPolicyOverride, len(items))
		for _, o := range items {
			next[o.Policy.Team] = o
		}
		c.overrides, c.loaded = next, true
		if gen == c.gen {
			c.at = time.Now()
		}
		c.failedAt = time.Time{}
	case ctx.Err() == nil:
		s.log.WarnContext(ctx, "content_capture_policy_unavailable", "error", err)
		c.failedAt = time.Now()
	}
	return c.overrides, c.loaded
}

// contentPolicyView is one team's effective policy and where it comes from.
type contentPolicyView struct {
	Policy    config.ContentCapturePolicy  `json:"policy"`
	Source    string                       `json:"source"`
	YAML      *config.ContentCapturePolicy `json:"yaml,omitempty"`
	UpdatedBy string                       `json:"updated_by,omitempty"`
	UpdatedAt *time.Time                   `json:"updated_at,omitempty"`
}

func effectiveContentPolicies(c *config.Config, overrides map[string]store.ContentPolicyOverride) map[string]contentPolicyView {
	out := map[string]contentPolicyView{}
	for _, p := range c.ContentCapture.Policies {
		yaml := p.Normalized()
		out[p.Team] = contentPolicyView{Policy: yaml, Source: "yaml", YAML: &yaml}
	}
	for team, o := range overrides {
		v := out[team]
		at := o.UpdatedAt
		v.Policy, v.Source, v.UpdatedBy, v.UpdatedAt = o.Policy.Normalized(), "console", o.UpdatedBy, &at
		out[team] = v
	}
	return out
}

// contentPolicies is the capture path's view: active policies by team.
func (s *Server) contentPolicies(ctx context.Context, c *config.Config) (map[string]config.ContentCapturePolicy, bool) {
	if s.store == nil {
		return nil, false
	}
	// The evaluation capture policies become content policies before the
	// first lookup with the views on.
	s.ensureContentFold(ctx, c, false)
	overrides, ok := s.contentOverrides(ctx)
	if !ok {
		return nil, false
	}
	views := c.Features["content_capture_evaluation"]
	out := map[string]config.ContentCapturePolicy{}
	for team, v := range effectiveContentPolicies(c, overrides) {
		p := v.Policy
		if p.Disabled {
			continue
		}
		// Without the flag a policy is what it was before the views: the
		// request as received, for audit. One that asks for less than that
		// (evaluation alone, the sent view alone, some operations) is idle:
		// the flag going off must never store what it was written to leave
		// out. No copy is made on this path.
		if !views {
			if !p.PlainAudit() {
				continue
			}
			p.RequestView, p.Purposes = config.ContentViewReceived, auditPurposes
		}
		out[team] = p
	}
	return out, true
}

// contentPurgeEvery spaces the retention passes. Each pass removes up to
// 20,000 expired records; a pass that leaves more starts the next at once.
var contentPurgeEvery = time.Minute

// contentPurgeLoop deletes captured content past its retention, and the
// replay keys past their 24 hours (store.PurgeReplayClaims). It runs
// whatever the flags say (turning capture off must not keep content) and
// also in panic mode, which stops traffic, not data hygiene.
func (s *Server) contentPurgeLoop(ctx context.Context) {
	tick := time.NewTicker(contentPurgeEvery)
	defer tick.Stop()
	// The first pass runs at once: a replica restarting faster than the
	// interval must still purge.
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
		for pass := 0; pass < 10 && ctx.Err() == nil && !s.stopping(); pass++ {
			n, more, err := s.store.PurgeContentCaptures(ctx)
			if err != nil {
				if ctx.Err() == nil {
					s.log.ErrorContext(ctx, "content_captures_purge_failed", "error", err)
				}
				break
			}
			if n > 0 {
				s.log.InfoContext(ctx, "content_captures_purged", "count", n)
			}
			if !more {
				break
			}
		}
		for pass := 0; pass < 10 && ctx.Err() == nil && !s.stopping(); pass++ {
			n, more, err := s.store.PurgeReplayClaims(ctx)
			if err != nil {
				if ctx.Err() == nil {
					s.log.ErrorContext(ctx, "replay_claims_purge_failed", "error", err)
				}
				break
			}
			if n > 0 {
				s.log.InfoContext(ctx, "replay_claims_purged", "count", n)
			}
			if !more {
				break
			}
		}
	}
}
