package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Responses lifecycle. A Responses object lives at the provider
// that created it, and GET /v1/responses/{id} carries no model to route by.
// The gateway hands the client an ID that encodes where the
// response lives; unlike a plain encoding, it is signed and bound to the
// key that created it, so a leaked ID is useless to another tenant and a
// forged one never reaches a provider. No database is needed, and any
// replica can route it.

const wrappedResponsePrefix = "resp_gw1."

type responseRef struct {
	Provider string `json:"p"`
	Upstream string `json:"r"`
	Key      string `json:"k"`
}

var (
	responseIDKeyOnce sync.Once
	responseIDKeyVal  []byte
)

// responseIDKey derives the signing key from the console session secret,
// the way OIDC state is protected. Without one, a per-process key still
// works for a single replica; IDs then do not survive a restart.
func (s *Server) responseIDKey() []byte {
	if key := s.base.SessionSigningKey(); len(key) > 0 {
		return responseKeyFromSession(key)
	}
	if s.base.Features["session_key_rotation"] {
		return nil
	}
	responseIDKeyOnce.Do(func() {
		responseIDKeyVal = make([]byte, 32)
		_, _ = rand.Read(responseIDKeyVal)
	})
	return responseIDKeyVal
}

func (s *Server) wrapResponseID(ref responseRef) string {
	return signedID(s.responseIDKey(), wrappedResponsePrefix, ref)
}

// unwrapResponseID returns the reference only for a well-formed, correctly
// signed ID.
func (s *Server) unwrapResponseID(id string) (responseRef, bool) {
	keys := [][]byte{s.responseIDKey()}
	if s.base.Features["session_key_rotation"] {
		keys = nil
		for _, key := range s.base.SessionVerificationKeys(time.Now()) {
			keys = append(keys, responseKeyFromSession(key))
		}
	}
	for _, key := range keys {
		var ref responseRef
		if len(key) > 0 && openSignedID(key, wrappedResponsePrefix, id, &ref) && ref.Provider != "" && ref.Upstream != "" {
			return ref, true
		}
	}
	return responseRef{}, false
}

// signedID encodes ref as <prefix><payload>.<HMAC>, the format of every
// gateway-issued ID that routes back to a provider resource.
func signedID(key []byte, prefix string, ref any) string {
	if len(key) == 0 {
		return ""
	}
	payload, _ := json.Marshal(ref)
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	return prefix + body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// openSignedID decodes into ref only when the prefix and signature match.
func openSignedID(key []byte, prefix, id string, ref any) bool {
	rest, ok := strings.CutPrefix(id, prefix)
	if !ok {
		return false
	}
	body, sig, ok := strings.Cut(rest, ".")
	if !ok {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	return err == nil && json.Unmarshal(raw, ref) == nil
}

// idRewrite says which provider IDs in a body become gateway IDs: response
// IDs bound to a key and conversation IDs bound to an owner
// . An empty field leaves that kind of ID as the provider sent it.
type idRewrite struct {
	provider          string
	responseKey       string
	conversationOwner string
	// containers records the containers an answer shows were used (ADR
	// 0123); it rewrites nothing, since container IDs are the provider's.
	containers *containerClaim
}

func (rw idRewrite) active() bool {
	return rw.responseKey != "" || rw.conversationOwner != "" || rw.containers != nil
}

// stateRewrite is the rewrite for Responses served to key k: each kind of
// ID only when its flag is on.
func (s *Server) stateRewrite(r *http.Request, provider string, k *config.Key) idRewrite {
	rw := idRewrite{provider: provider}
	if s.responsesLifecycleEnabled(r) {
		rw.responseKey = k.ID
	}
	if s.conversationsEnabled(r) {
		rw.conversationOwner = conversationOwner(k)
	}
	rw.containers = s.newContainerClaim(r, provider, k)
	return rw
}

// rewriteResponseObject replaces the id of a Responses object ("response"
// or "response.deleted") or of a conversation, the conversation a response
// belongs to, and the same fields of the object nested in stream events.
func (s *Server) rewriteResponseObject(raw []byte, rw idRewrite) []byte {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return raw
	}
	if rw.containers != nil {
		rw.containers.observe(doc)
	}
	changed := false
	if s.rewriteIDField(doc, rw) {
		changed = true
	}
	if nested, ok := doc["response"]; ok {
		var inner map[string]json.RawMessage
		if json.Unmarshal(nested, &inner) == nil && s.rewriteIDField(inner, rw) {
			doc["response"], _ = json.Marshal(inner)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

func (s *Server) rewriteIDField(doc map[string]json.RawMessage, rw idRewrite) bool {
	var object, id string
	_ = json.Unmarshal(doc["object"], &object)
	_ = json.Unmarshal(doc["id"], &id)
	switch object {
	case "response", "response.deleted":
		changed := false
		if rw.responseKey != "" && id != "" && !strings.HasPrefix(id, wrappedResponsePrefix) {
			doc["id"], _ = json.Marshal(s.wrapResponseID(responseRef{Provider: rw.provider, Upstream: id, Key: rw.responseKey}))
			changed = true
		}
		if rw.conversationOwner != "" && s.rewriteResponseConversation(doc, rw) {
			changed = true
		}
		return changed
	case "conversation", "conversation.deleted":
		if rw.conversationOwner == "" || id == "" || strings.HasPrefix(id, wrappedConversationPrefix) {
			return false
		}
		doc["id"], _ = json.Marshal(s.wrapConversationID(conversationRef{Provider: rw.provider, Upstream: id, Owner: rw.conversationOwner}))
		return true
	}
	return false
}

// rewriteResponseConversation wraps response.conversation.id, so a client
// reading a response never learns the raw ID of its conversation.
func (s *Server) rewriteResponseConversation(doc map[string]json.RawMessage, rw idRewrite) bool {
	var conversation map[string]json.RawMessage
	var id string
	if json.Unmarshal(doc["conversation"], &conversation) != nil || conversation == nil || json.Unmarshal(conversation["id"], &id) != nil || id == "" || strings.HasPrefix(id, wrappedConversationPrefix) {
		return false
	}
	conversation["id"], _ = json.Marshal(s.wrapConversationID(conversationRef{Provider: rw.provider, Upstream: id, Owner: rw.conversationOwner}))
	doc["conversation"], _ = json.Marshal(conversation)
	return true
}

// wrapResponseBody rewrites IDs in a JSON body or, line by line, in an SSE
// stream, so every ID the client sees can be routed back.
func (s *Server) wrapResponseBody(resp *http.Response, rw idRewrite) {
	if resp == nil || resp.StatusCode >= 300 || !rw.active() {
		return
	}
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		reader, writer := io.Pipe()
		src := resp.Body
		translateInBackground(src, writer, "responses_rewrite", func() error {
			scanner, buffer := newLineScanner(src, 16<<20)
			defer buffer.release()
			var err error
			for scanner.Scan() {
				line := scanner.Bytes()
				if data, ok := bytes.CutPrefix(line, []byte("data: ")); ok && len(data) > 0 && data[0] == '{' {
					line = append([]byte("data: "), s.rewriteResponseObject(data, rw)...)
				}
				if _, err = writer.Write(append(line, '\n')); err != nil {
					break
				}
			}
			if err == nil {
				err = scanner.Err()
			}
			return err
		})
		resp.Body = reader
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	resp.Body.Close()
	if err != nil {
		resp.Body = io.NopCloser(bytes.NewReader(nil))
		return
	}
	out := s.rewriteResponseObject(raw, rw)
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header.Del("Content-Length")
}

func (s *Server) responsesLifecycleEnabled(r *http.Request) bool {
	f := s.current(r).Features
	return f["openai_responses"] && f["responses_lifecycle"]
}

// rawResponseIDsAllowed says whether a plain previous_response_id may pass
// to the provider. In multi-tenant mode it may not: every tenant's
// responses live in the same provider account, so a raw ID could continue
// another organization's stored response; only the key's own signed IDs
// are accepted there.
func (s *Server) rawResponseIDsAllowed(r *http.Request) bool {
	return !corekit.OrganizationAdminsEnabled(s.current(r))
}

// responseRoutes serves the stored-response operations. Each one resolves
// the signed ID, checks it belongs to the calling key and goes to the
// provider that created the response.
func (s *Server) responseRoutes(mux *http.ServeMux) {
	handle := func(method, suffix string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.responsesLifecycleEnabled(r) {
				problem(w, 404, "feature_disabled", "Responses lifecycle is disabled")
				return
			}
			// A cancellation counts in RPM and takes no concurrency slot:
			// a background response streaming to the key may hold the
			// key's only one, and disconnecting does not stop it.
			if suffix == "/cancel" {
				r = deferSlot(r)
			}
			k := s.callerFor(w, r, "route:responses")
			if k == nil || suffix == "/cancel" && !s.countRequest(w, r, k, false) {
				return
			}
			ref, ok := s.unwrapResponseID(r.PathValue("id"))
			// Another key's response is reported as missing, not forbidden,
			// so IDs cannot be probed.
			if !ok || ref.Key != k.ID {
				problem(w, 404, "response_not_found", "Unknown response ID")
				return
			}
			var provider *config.Provider
			for i := range s.current(r).Providers {
				if s.current(r).Providers[i].ID == ref.Provider {
					provider = &s.current(r).Providers[i]
				}
			}
			if provider == nil {
				problem(w, 404, "response_not_found", "The provider of this response is no longer configured")
				return
			}
			// A background response whose reservation is still open is
			// settled from what the provider shows; deleting it
			// first would leave the reservation without proof.
			background, backgroundStore, pending, lookupErr := s.backgroundPending(r, k, provider, ref.Upstream)
			if lookupErr != nil && method == http.MethodDelete {
				s.fail(w, r, 503, "background_state_unavailable", "Background response state unavailable; the response was not deleted", lookupErr)
				return
			}
			if pending && method == http.MethodDelete {
				problem(w, 409, "background_response_pending", "The background response is still open under its budget reservation; cancel it or wait until it ends before deleting it")
				return
			}
			path := "/responses/" + url.PathEscape(ref.Upstream) + suffix
			if r.URL.RawQuery != "" {
				path += "?" + r.URL.RawQuery
			}
			var payload []byte
			if method == http.MethodPost {
				payload = []byte("{}")
			}
			if u := usageFor(r); u != nil {
				u.operation, u.provider = "responses", provider.ID
				u.storedResponseCall = true
			}
			ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
			defer cancel()
			upstream, err := s.forwardMethod(ctx, method, provider, path, "application/json", payload)
			if err != nil {
				s.upstreamFailed(w, r, ctx, provider.ID, err)
				return
			}
			defer upstream.Body.Close()
			if suffix != "/input_items" {
				s.wrapResponseBody(upstream, s.stateRewrite(r, provider.ID, k))
			}
			if pending && (suffix == "" && method == http.MethodGet || suffix == "/cancel") {
				s.observeBackgroundLifecycle(r, upstream, background, backgroundStore)
			}
			w.Header().Set("Content-Type", upstream.Header.Get("Content-Type"))
			w.Header().Set("X-Gateway-Provider", provider.ID)
			// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
			w.WriteHeader(upstream.StatusCode)
			s.relayStream(w, r, upstream.Body, provider.ID)
		}
	}
	mux.HandleFunc("GET /v1/responses/{id}", handle(http.MethodGet, ""))
	mux.HandleFunc("DELETE /v1/responses/{id}", handle(http.MethodDelete, ""))
	mux.HandleFunc("POST /v1/responses/{id}/cancel", handle(http.MethodPost, "/cancel"))
	mux.HandleFunc("GET /v1/responses/{id}/input_items", handle(http.MethodGet, "/input_items"))
}

// continuationTarget resolves a signed previous_response_id on a create
// call: the request must go to the provider holding that response, with
// the provider's own ID. ok is false when the ID is signed but unusable by
// this key or alias. Plain IDs pass through untouched (found false) when
// rawAllowed; otherwise they are refused like a foreign signed ID.
func (s *Server) continuationTarget(body map[string]json.RawMessage, keyID string, model *config.Model, rawAllowed bool) (provider string, found, ok bool) {
	var prev string
	if !responseFieldPresent(body["previous_response_id"]) {
		return "", false, true
	}
	if json.Unmarshal(body["previous_response_id"], &prev) != nil || !strings.HasPrefix(prev, wrappedResponsePrefix) {
		return "", !rawAllowed, rawAllowed
	}
	ref, valid := s.unwrapResponseID(prev)
	if !valid || ref.Key != keyID {
		return "", true, false
	}
	for _, t := range model.Targets {
		if t.Provider == ref.Provider {
			body["previous_response_id"], _ = json.Marshal(ref.Upstream)
			return ref.Provider, true, true
		}
	}
	return "", true, false
}
