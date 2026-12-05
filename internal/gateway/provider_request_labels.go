package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Provider request labels (provider_request_labels): on a Vertex AI
// target the gateway adds the caller's organization, team and key ID to the
// generateContent body as request labels. Vertex copies them to its billing
// export, so the cloud bill can be read by the gateway's own hierarchy.
//
// Only generateContent and streamGenerateContent take labels. Vertex
// documents the field on :predict as read for image generation alone and
// has none on :countTokens; the Gemini API (not Vertex) refuses the field,
// so nothing is added there.

// providerLabels are the labels of one request for one target. The three
// configured keys are reserved whether or not the caller has that level: a
// client label under any of them is removed, so a key without a team cannot
// name one.
type providerLabels struct {
	values map[string]string
	// reserved are the keys the gateway owns in this call: the three of
	// provider_request_labels when that flag is on, and the connection's
	// static labels. A client label under one of them is replaced.
	reserved []string
}

// providerRequestLabels returns the labels of this request for one target,
// or nil when the flag is off, the target is not Gemini on Vertex AI or the
// request has no authenticated caller.
func (s *Server) providerRequestLabels(r *http.Request, c *config.Config, provider *config.Provider) *providerLabels {
	if c == nil || provider == nil || !provider.VertexGemini() {
		return nil
	}
	out := &providerLabels{values: map[string]string{}}
	// Static labels of the connection (provider_static_labels):
	// validation keeps their keys apart from the three below.
	if c.Features["provider_static_labels"] {
		for name, value := range provider.RequestLabels {
			out.values[name] = value
			out.reserved = append(out.reserved, name)
		}
	}
	u := usageFor(r)
	if !c.Features["provider_request_labels"] || u == nil || u.keyID == "" {
		if len(out.reserved) == 0 {
			return nil
		}
		return out
	}
	settings := c.ProviderRequestLabels
	hashed := settings.ValuesMode() == config.ProviderRequestLabelValuesHashed || s.identifiersHashed(r.Context(), c, u.team)
	dynamic := [3]string{settings.OrganizationLabel(), settings.TeamLabel(), settings.KeyIDLabel()}
	out.reserved = append(out.reserved, dynamic[:]...)
	for i, l := range []struct{ kind, value string }{
		{"organization", u.organization},
		{"team", u.team},
		{"key_id", labelKeyID(r, u.keyID)},
	} {
		// A level the caller does not have (no organization, a key without
		// a team) sends no label instead of an empty one.
		if l.value == "" {
			continue
		}
		if hashed {
			out.values[dynamic[i]] = s.labelDigest(l.kind, l.value)
		} else {
			out.values[dynamic[i]] = providerLabelValue(l.value)
		}
	}
	return out
}

// gatewayCallers are the callers the gateway makes up for its own requests:
// the console Playground, an evaluation run or judge, the auto-route test,
// Ask AI and the compliance check. Their key IDs carry a console user ID or
// a run ID after a colon, which have no place on a bill, so the label names
// the kind of caller alone. A batch line, a summary or a fallback runs as
// the client's own key and keeps its ID.
var gatewayCallers = map[string]bool{"playground": true, "eval": true, "evaltest": true, "auto-route-test": true, "console-ask-ai": true, "console-compliance": true}

func labelKeyID(r *http.Request, id string) string {
	kind, _, _ := strings.Cut(id, ":")
	if !gatewayCallers[kind] {
		return id
	}
	// Only a request the gateway made itself: a client's key may be named
	// anything in the YAML.
	if playground, _ := r.Context().Value(playgroundCallerKey{}).(*config.Key); playground != nil || isInternalCall(r) {
		return kind
	}
	return id
}

// identifiersHashed reports whether the team's content capture policy
// forbids sending its identifiers as they are. The policy counts whether or
// not it captures anything (disabled, or content_capture off): the field
// restricts what leaves the gateway. The console policies are the cached
// snapshot the capture path uses (refreshed every 30 seconds; a failed
// refresh keeps the last one). While they were never read in this process
// the answer is yes, so a gateway that starts without its database never
// sends a plain identifier a policy may have forbidden.
func (s *Server) identifiersHashed(ctx context.Context, c *config.Config, team string) bool {
	if team == "" {
		return false
	}
	if s.store != nil {
		overrides, ok := s.contentOverrides(ctx)
		if !ok {
			return true
		}
		if o, found := overrides[team]; found {
			return o.Policy.HashesIdentifiers()
		}
	}
	for _, p := range c.ContentCapture.Policies {
		if p.Team == team {
			return p.HashesIdentifiers()
		}
	}
	return false
}

// labelDigestKey is the key of the label digests, derived from the same
// source as the routing pins (the provider encryption key, else the session
// signing key, else a random per-process key) under its own label, so the
// digests are the same on every replica and say nothing about a routing pin.
func (s *Server) labelDigestKey() ([]byte, string) {
	root, source := s.routingKey()
	mac := hmac.New(sha256.New, root)
	_, _ = mac.Write([]byte("gateway-provider-request-labels:v1"))
	return mac.Sum(nil), source
}

// labelDigest is the hashed form of one identifier: 32 lowercase hex
// characters of a keyed digest over the level and the value, so the same ID
// at two levels (a team and a key both named "ops") gives two digests and a
// reader of the bill cannot test a guessed ID.
func (s *Server) labelDigest(kind, value string) string {
	key, _ := s.labelDigestKey()
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(kind))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// providerLabelValue fits an identifier to the provider's rule for a label
// value: at most 63 characters of lowercase letters, digits, underscores
// and dashes. An ID that already fits is sent as it is. Any other is
// lowercased, its other characters become underscores, and a dash with 8
// hex characters of its SHA-256 is appended, so two IDs that differ only in
// case or punctuation (Team.A and team_a) never share a label value.
func providerLabelValue(id string) string {
	fits := len(id) <= config.ProviderRequestLabelMaxLength
	for i := 0; fits && i < len(id); i++ {
		fits = labelByte(id[i])
	}
	if fits {
		return id
	}
	const suffix = 9 // a dash and 8 hex characters
	var b strings.Builder
	for _, ch := range strings.ToLower(id) {
		if b.Len() == config.ProviderRequestLabelMaxLength-suffix {
			break
		}
		if ch < 0x80 && labelByte(byte(ch)) { // #nosec G115 -- ch < 0x80 is checked first
			b.WriteRune(ch)
		} else {
			b.WriteByte('_')
		}
	}
	sum := sha256.Sum256([]byte(id))
	return b.String() + "-" + hex.EncodeToString(sum[:4])
}

func labelByte(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-'
}

// withProviderLabels returns the generateContent body with the gateway's
// labels in its top-level labels object.
//
//   - A label the client sent under one of the gateway's three keys is
//     removed, also when the gateway has no value for that key: the
//     attribution on the bill is the gateway's, never the caller's claim.
//   - The client's other labels are kept as they came. When the two sets
//     together pass the provider's limit of 64, the client's extra ones are
//     dropped, last in key order first, so the gateway's labels never turn an
//     accepted request into a refused one.
//   - A labels member that is not a JSON object (the provider would refuse
//     it) is replaced by the gateway's labels.
//
// A body that is not a JSON object is returned unchanged.
func withProviderLabels(payload []byte, labels *providerLabels) []byte {
	if labels == nil {
		return payload
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(payload, &body) != nil || body == nil {
		return payload
	}
	merged := map[string]json.RawMessage{}
	if raw, ok := body["labels"]; ok {
		if json.Unmarshal(raw, &merged) != nil || merged == nil {
			merged = map[string]json.RawMessage{}
		}
	}
	for _, name := range labels.reserved {
		delete(merged, name)
	}
	if room := config.ProviderRequestLabelMaxCount - len(labels.values); len(merged) > room {
		names := make([]string, 0, len(merged))
		for name := range merged {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names[max(room, 0):] {
			delete(merged, name)
		}
	}
	for name, value := range labels.values {
		encoded, err := json.Marshal(value)
		if err != nil {
			return payload
		}
		merged[name] = encoded
	}
	if len(merged) == 0 {
		delete(body, "labels")
	} else {
		encoded, err := json.Marshal(merged)
		if err != nil {
			return payload
		}
		body["labels"] = encoded
	}
	// The client's members are written back as they came: no HTML escaping
	// of the text inside them.
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return payload
	}
	return bytes.TrimRight(out.Bytes(), "\n")
}

// providerRequestLabelsView is the effective provider_request_labels block
// for the admin API and the console: the label keys in use, how the values
// are written and which secret keys the digests.
func (s *Server) providerRequestLabelsView(c *config.Config) map[string]any {
	l := c.ProviderRequestLabels
	_, source := s.labelDigestKey()
	return map[string]any{
		"enabled":          c.Features["provider_request_labels"],
		"static_enabled":   c.Features["provider_static_labels"],
		"static_labels":    providerStaticLabelsView(c),
		"organization":     l.OrganizationLabel(),
		"team":             l.TeamLabel(),
		"key_id":           l.KeyIDLabel(),
		"values":           l.ValuesMode(),
		"digest_key":       source,
		"max_labels":       config.ProviderRequestLabelMaxCount,
		"max_length":       config.ProviderRequestLabelMaxLength,
		"source":           "yaml",
		"restart_required": false,
	}
}

// providerStaticLabelsView lists the connections that declare static labels,
// with their labels: operator configuration, not secrets.
func providerStaticLabelsView(c *config.Config) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, p := range c.Providers {
		if len(p.RequestLabels) > 0 {
			out[p.ID] = p.RequestLabels
		}
	}
	return out
}
