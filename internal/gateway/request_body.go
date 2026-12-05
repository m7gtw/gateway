package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"unicode/utf8"
)

// readRequestBody reads a whole request body, sized from Content-Length
// when the client declared one so a typical body is one allocation. A
// declared size above limit, which the body reader refuses anyway, is not
// allocated up front.
func readRequestBody(body io.Reader, declared, limit int64) ([]byte, error) {
	if declared <= 0 || declared > limit {
		return io.ReadAll(body)
	}
	// One byte more than declared, so the read ends on EOF without a
	// second buffer. Only the body's own io.EOF ends it: a short body is
	// the transport's io.ErrUnexpectedEOF and stays an error, as it was
	// for the decoder reading the body directly (io.ReadFull would turn
	// both into the same error and hide the difference).
	buf := make([]byte, 0, declared+1)
	for {
		n, err := body.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		switch {
		case err == io.EOF:
			return buf, nil
		case err != nil:
			return buf, err
		case len(buf) == cap(buf):
			rest, err := io.ReadAll(body)
			return append(buf, rest...), err
		}
	}
}

// errorReader replays a read error after the bytes read before it.
type errorReader struct{ err error }

func (e errorReader) Read([]byte) (int, error) { return 0, e.err }

// clientBody is a request body as the client sent it, with what is needed
// to prove, before each attempt, that nothing in the gateway changed it.
//
// Re-encoding a decoded body only to send it again cost a sorted-key
// encode of every field on every same-protocol call. Forwarding the
// client's bytes is safe only when they say exactly what the gateway
// decided to send, so the proof does not trust any step to report its
// own mutation: it compares the decoded map with a snapshot taken right
// after decoding. A step that replaces, adds or removes a field (a
// guardrail mask, the cache option the gateway consumes, a routing
// rewrite) changes the map and the body is encoded as before. The
// decoder copies every value into its own slice, so a replaced value is
// a different slice even when its bytes are equal. A content digest also
// catches in-place edits that keep the same slice identity; only a fixed
// digest per member is retained, rather than another copy of the body.
type clientBody struct {
	raw []byte
	// fields holds each decoded member's name, slice identity and digest.
	// It is a slice because it is built on every request and only scanned.
	fields []memberIdentity
	// sendable is false when the client's bytes could mean something else
	// to a provider than the decoded map: a repeated top-level member (the
	// map kept the last one, a provider might take the first), case-folded
	// top-level names (provider matching/order may differ), or invalid
	// UTF-8 (map keys are normalized by the encoder, while RawMessage
	// values keep the legacy encoder behavior). Such a body always goes
	// out re-encoded. Whitespace and unescaped <, > and & are kept as
	// the client sent them: they mean the same to every JSON parser.
	sendable bool
}

type memberIdentity struct {
	name string
	valueIdentity
}

type valueIdentity struct {
	first *byte
	size  int
	hash  [sha256.Size]byte
}

func identityOf(v json.RawMessage) valueIdentity {
	if len(v) == 0 {
		return valueIdentity{}
	}
	return valueIdentity{first: &v[0], size: len(v), hash: sha256.Sum256(v)}
}

// newClientBody snapshots body, just decoded from raw.
func newClientBody(raw []byte, body map[string]json.RawMessage) *clientBody {
	fields := make([]memberIdentity, 0, len(body))
	seen := make(map[string]struct{}, len(body))
	sendable := topLevelMembers(raw) == len(body) && utf8.Valid(raw)
	for k, v := range body {
		folded := foldName(k)
		if _, exists := seen[folded]; exists {
			sendable = false
		}
		seen[folded] = struct{}{}
		fields = append(fields, memberIdentity{k, identityOf(v)})
	}
	return &clientBody{raw: raw, fields: fields, sendable: sendable}
}

// forward returns the client's bytes when body is still exactly what was
// decoded from them and its model is already model (the target's model as
// the encoder would write it); nil means encode body.
func (c *clientBody) forward(body map[string]json.RawMessage, model json.RawMessage) []byte {
	if c == nil || !c.sendable || len(body) != len(c.fields) || !bytes.Equal(body["model"], model) {
		return nil
	}
	for _, f := range c.fields {
		v, ok := body[f.name]
		if !ok || identityOf(v) != f.valueIdentity {
			return nil
		}
	}
	return c.raw
}

// topLevelMembers counts the members of the JSON object in raw, which the
// decoder already accepted as exactly one valid object.
func topLevelMembers(raw []byte) int {
	depth, members := 0, 0
	inString, escaped, empty := false, false, true
	for _, b := range raw {
		if inString {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			inString = true
			if depth == 1 && empty {
				empty = false
				members = 1
			}
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 1 {
				members++
			}
		}
	}
	return members
}
