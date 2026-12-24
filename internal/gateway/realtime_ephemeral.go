package gateway

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Ephemeral realtime credentials. A browser cannot hold a
// gateway key, and OpenAI's answer (POST /v1/realtime/client_secrets) hands
// out a provider secret the browser then uses directly with OpenAI, out of
// the gateway's sight. Here the gateway
// issues its own short-lived token instead: signed, bound to one model and
// to the key that asked for it, and accepted only on this gateway's
// /v1/realtime. The session keeps metering, quotas, logs and panic, and
// revoking the key invalidates every token it issued, because each use
// resolves the key again.

const ephemeralPrefix = "ek_gw1."

type ephemeralClaims struct {
	Digest string `json:"d"` // hex SHA-256 of the issuing key, never the key
	Model  string `json:"m"`
	Exp    int64  `json:"e"`
}

var (
	ephemeralKeyOnce sync.Once
	ephemeralKeyVal  []byte
)

func (s *Server) ephemeralKey() []byte {
	if key := s.base.SessionSigningKey(); len(key) > 0 {
		return derivedSessionKey(key, "gateway-realtime-ephemeral:")
	}
	if s.base.Features["session_key_rotation"] {
		return nil
	}
	ephemeralKeyOnce.Do(func() {
		ephemeralKeyVal = make([]byte, 32)
		_, _ = rand.Read(ephemeralKeyVal)
	})
	return ephemeralKeyVal
}

func (s *Server) mintEphemeral(c ephemeralClaims) string {
	if len(s.ephemeralKey()) == 0 {
		return ""
	}
	payload, _ := json.Marshal(c)
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, s.ephemeralKey())
	mac.Write([]byte(body))
	return ephemeralPrefix + body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyEphemeral(token string, now time.Time) (ephemeralClaims, bool) {
	rest, ok := strings.CutPrefix(token, ephemeralPrefix)
	if !ok {
		return ephemeralClaims{}, false
	}
	body, sig, ok := strings.Cut(rest, ".")
	if !ok {
		return ephemeralClaims{}, false
	}
	keys := [][]byte{s.ephemeralKey()}
	if s.base.Features["session_key_rotation"] {
		keys = nil
		for _, key := range s.base.SessionVerificationKeys(now) {
			keys = append(keys, derivedSessionKey(key, "gateway-realtime-ephemeral:"))
		}
	}
	valid := false
	for _, key := range keys {
		if len(key) == 0 {
			continue
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(body))
		valid = valid || hmac.Equal([]byte(sig), []byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil))))
	}
	if !valid {
		return ephemeralClaims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	var c ephemeralClaims
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Model == "" || len(c.Digest) != 64 || now.Unix() >= c.Exp {
		return ephemeralClaims{}, false
	}
	return c, true
}

// ephemeralFromSubprotocol reads the token a browser puts in
// Sec-WebSocket-Protocol (openai-insecure-api-key.<token>, the OpenAI
// convention), since a browser WebSocket cannot set Authorization. Only an
// ephemeral token is accepted there: a long-lived key in a browser is
// exactly what this exists to avoid.
func ephemeralFromSubprotocol(r *http.Request) string {
	for _, field := range r.Header.Values("Sec-Websocket-Protocol") {
		for _, proto := range strings.Split(field, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(proto), "openai-insecure-api-key."); ok && strings.HasPrefix(v, ephemeralPrefix) {
				return v
			}
		}
	}
	return ""
}

// restrictToEphemeral narrows the issuing key to what the token allows:
// the realtime route and its one model.
// The issuing key is read raw, before caller() expands it, so its list is
// expanded here the same way: a key allowed the canonical model may have
// minted a token for one of its aliases.
func restrictToEphemeral(cfg *config.Config, k *config.Key, c ephemeralClaims) *config.Key {
	if k != nil && cfg.ExpandsModels(k.AllowedModels) {
		expanded := *k
		expanded.AllowedModels = cfg.ExpandModels(k.AllowedModels)
		if !allowed(&expanded, c.Model) {
			return nil
		}
	} else if k == nil || !allowed(k, c.Model) {
		return nil
	}
	if !(hasScope(k, "route:realtime") || hasScope(k, "route:*")) {
		return nil
	}
	restricted := *k
	restricted.Scopes = []string{"route:realtime"}
	restricted.AllowedModels = []string{c.Model}
	return &restricted
}

func offeredSubprotocol(r *http.Request, name string) bool {
	for _, field := range r.Header.Values("Sec-Websocket-Protocol") {
		for _, proto := range strings.Split(field, ",") {
			if strings.TrimSpace(proto) == name {
				return true
			}
		}
	}
	return false
}

const (
	ephemeralDefaultTTL = 10 * time.Minute
	ephemeralMinTTL     = 10 * time.Second
	ephemeralMaxTTL     = 2 * time.Hour
)

// realtimeClientSecret answers POST /v1/realtime/client_secrets in the
// OpenAI shape ({value, expires_at, session}).
func (s *Server) realtimeClientSecret(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["realtime"] || !c.Features["realtime_client_secrets"] {
		problem(w, 404, "feature_disabled", "Realtime client secrets are disabled")
		return
	}
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if ok && strings.HasPrefix(bearer, ephemeralPrefix) {
		problem(w, 403, "scope_forbidden", "An ephemeral token cannot issue another")
		return
	}
	k := s.callerForInference(w, r, "route:realtime")
	if k == nil {
		return
	}
	// The caller may bind the request to its organization's aliases.
	c = s.current(r)
	if !ok || strings.Count(bearer, ".") == 2 {
		// The token is bound to the key's hash; a JWT caller has none.
		problem(w, 422, "unsupported_credential", "Client secrets are issued for gateway keys")
		return
	}
	var in struct {
		ExpiresAfter *struct {
			Seconds int `json:"seconds"`
		} `json:"expires_after"`
		Session struct {
			Type  string `json:"type"`
			Model string `json:"model"`
		} `json:"session"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		problem(w, 400, "invalid_request", "session.model is required")
		return
	}
	if in.Session.Model == "" {
		// The default model of the caller's request ceiling.
		ceiling, ok := s.realtimeCeiling(w, r, k)
		if !ok {
			return
		}
		if ceiling != nil && ceiling.defaultModel != "" {
			in.Session.Model = ceiling.defaultModel
			w.Header().Set("X-Gateway-Default-Model", in.Session.Model)
		}
	}
	if in.Session.Model == "" {
		problem(w, 400, "invalid_request", "session.model is required")
		return
	}
	ttl := ephemeralDefaultTTL
	if in.ExpiresAfter != nil {
		ttl = time.Duration(in.ExpiresAfter.Seconds) * time.Second
		if ttl < ephemeralMinTTL || ttl > ephemeralMaxTTL {
			problem(w, 400, "invalid_request", "expires_after.seconds must be between 10 and 7200")
			return
		}
	}
	alias := in.Session.Model
	model, _ := c.ResolveModel(alias)
	if !allowed(k, alias) || model == nil || model.Disabled || !model.Supports("realtime") {
		problem(w, 404, "model_not_found", "Unknown realtime model for this key")
		return
	}
	if u := usageFor(r); u != nil {
		u.operation, u.model = "realtime_client_secret", servedName(r, alias, model)
	}
	if _, ok := s.tagTargets(w, r, model, nil); !ok {
		return
	}
	digest := sha256.Sum256([]byte(bearer))
	exp := time.Now().Add(ttl).Unix()
	if u := usageFor(r); u != nil {
		u.operation, u.model = "realtime_client_secret", servedName(r, alias, model)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"value":      s.mintEphemeral(ephemeralClaims{Digest: hex.EncodeToString(digest[:]), Model: alias, Exp: exp}),
		"expires_at": exp,
		"session":    map[string]string{"type": "realtime", "model": alias},
	})
}
