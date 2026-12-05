package gateway

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// In-band cost on buffered answers (server.response_headers.body_cost).
// The cost of a buffered answer is otherwise only the X-Gateway-Cost-USD
// header, which a client loses when its SDK returns the parsed body alone or
// its pipeline stores bodies and drops headers. With the option on, the JSON
// body also carries it as one top-level member, the one streams use:
//
//	"gateway_cost_usd": "0.000123"
//
// The value is the header's, from the same call, and the unknown rule is the
// same: no member when the cost is not known. The answer is held (as it
// already is under budgets or usage analytics) until the handler has
// returned, because the cost is only known then; the member is appended to
// what is held, and the provider's own members keep every byte.

// bodyCostHeader names the member the gateway wrote into this answer's body.
// It is set only on an answer whose body was written, so a client trusts the
// member only with the header: a body that came with a member of that name
// is relayed as it is, without the header.
const bodyCostHeader = "X-Gateway-Body-Cost"

// bodyCostWanted reports whether this request's buffered answer may carry
// the in-band cost. A native passthrough answer keeps its raw bytes.
func bodyCostWanted(c *config.Config, r *http.Request) bool {
	return c.Server.ResponseHeaders.BodyCost && c.Server.ResponseHeaders.Cost && !strings.HasPrefix(r.URL.Path, "/v1/passthrough/")
}

// bodyCostCandidate says whether an answer with this status and these
// headers can carry the member: a success whose body is plain JSON. A
// compressed or non-JSON body (audio, an event stream) is never rewritten.
func bodyCostCandidate(status int, h http.Header) bool {
	if status < 200 || status > 299 {
		return false
	}
	if encoding := h.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return false
	}
	media, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	return err == nil && strings.EqualFold(media, "application/json")
}

// addBodyCost appends the member to a whole held answer and corrects its
// length. An answer that is not held any more (a stream, or a body past
// heldBodyLimit) has already left and is unchanged.
func (w *statusWriter) addBodyCost(amount string) {
	if !w.bodyCost || !w.holding || !bodyCostCandidate(w.status, w.Header()) {
		return
	}
	edited, ok := withBodyCost(w.held, amount)
	if !ok {
		return
	}
	w.held = edited
	h := w.Header()
	h.Set("Content-Length", strconv.Itoa(len(edited)))
	h.Set(bodyCostHeader, streamCostMember)
}

// withBodyCost returns body with the cost member appended as its last
// top-level member, every other byte kept. It reports false, and changes
// nothing, unless body is exactly one JSON object without a member of that
// name already, in any case.
func withBodyCost(body []byte, amount string) ([]byte, bool) {
	end := len(bytes.TrimRight(body, " \t\r\n"))
	start := skipJSONSpace(body, 0)
	if end-start < 2 || body[start] != '{' || body[end-1] != '}' || !json.Valid(body) {
		return nil, false
	}
	members := jsonObjectMembers(body[start:end])
	for _, m := range members {
		// Any case: a decoder that folds case would merge the two.
		if strings.EqualFold(m.name, streamCostMember) {
			return nil, false
		}
	}
	member := `"` + streamCostMember + `":` + strconv.Quote(amount)
	out := make([]byte, 0, len(body)+len(member)+1)
	out = append(out, body[:end-1]...)
	if len(members) > 0 {
		out = append(out, ',')
	}
	out = append(out, member...)
	return append(out, body[end-1:]...), true
}
