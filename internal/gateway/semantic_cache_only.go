package gateway

import (
	"context"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Cache-only requests (cache_only_requests). A request that sends
// Cache-Control: only-if-cached (RFC 9111, section 5.2.1.7), or whose key
// has cache_only, is answered from the chat answer cache or refused with
// 504 cache_miss_only_if_cached. It never reaches a provider: not through a
// stream, a retry, another target, a fallback alias or a helper call made
// on its behalf. Admission (rate limits, concurrency, quota, input
// guardrails) runs before the lookup as for any request.
const (
	cacheOnlyFlag     = "cache_only_requests"
	cacheOnlyMissCode = "cache_miss_only_if_cached"
	// The two reasons a request is cache-only, as logged.
	cacheOnlyByKey     = "key"
	cacheOnlyByRequest = "request"
)

// cacheOnlyKey marks the context of a cache-only request, so the gateway's
// own calls on its behalf (a summary, a routing classifier, a fallback
// alias) inherit the mode: they carry the context, not the client's header.
type cacheOnlyKey struct{}

// cacheOnlySource says why the request is cache-only, or "" when it is not.
// The key's setting wins and no client directive weakens it. The moderation
// guardrail's own call is exempt: input guardrails run as for any request.
func (s *Server) cacheOnlySource(r *http.Request, k *config.Key) string {
	if !s.current(r).Features[cacheOnlyFlag] || k == nil || k.GuardrailCall {
		return ""
	}
	if k.CacheOnly {
		return cacheOnlyByKey
	}
	if source, _ := r.Context().Value(cacheOnlyKey{}).(string); source != "" {
		return source
	}
	for _, field := range r.Header.Values("Cache-Control") {
		for _, d := range strings.Split(field, ",") {
			if strings.EqualFold(strings.TrimSpace(d), "only-if-cached") {
				return cacheOnlyByRequest
			}
		}
	}
	return ""
}

// markCacheOnly returns r carrying the mode for the calls made on its
// behalf, and the mode; r itself when the request is not cache-only.
func (s *Server) markCacheOnly(r *http.Request, k *config.Key) (*http.Request, string) {
	source := s.cacheOnlySource(r, k)
	if source == "" || r.Context().Value(cacheOnlyKey{}) != nil {
		return r, source
	}
	return r.WithContext(context.WithValue(r.Context(), cacheOnlyKey{}, source)), source
}

// failedStatus reports a 5xx that is a failure of the request. A cache-only
// miss is a 504 by RFC 9111 and the expected answer to a client that asked
// for a stored answer only: it is not an error of a span, of the request
// log or of the availability objective.
func failedStatus(status int, errorCode string) bool {
	return status >= 500 && errorCode != cacheOnlyMissCode
}

// refuseCacheOnlyMiss answers a cache-only request that found nothing to
// replay. It is written before any byte of an answer, so a stream gets the
// same JSON problem, and it is counted and logged apart from an ordinary
// miss. The usage event keeps no provider and no tokens: none was called.
func (s *Server) refuseCacheOnlyMiss(w http.ResponseWriter, r *http.Request, alias, source string, stream bool) {
	// Counted once per client request, so the count equals the 504s the
	// availability rules subtract; the gateway's own nested calls are only
	// logged.
	if !isInternalCall(r) {
		s.metrics.SemanticCache(alias, "only_if_cached_miss")
	}
	s.log.InfoContext(r.Context(), "chat_cache_only_miss", "request_id", requestIDOf(r), "model", alias, "source", source, "stream", stream)
	h := w.Header()
	h.Set("X-Gateway-Cache", "miss")
	h.Set("Cache-Control", "private, no-store")
	reason := "the request sent Cache-Control: only-if-cached"
	if source == cacheOnlyByKey {
		reason = "this key is cache-only"
	}
	// gateway:problem-policy a cache-only request with nothing to replay is refused by design; chat_cache_only_miss above records it
	problem(w, http.StatusGatewayTimeout, cacheOnlyMissCode, `No cached answer for model "`+clientModel(r, alias)+`" and `+reason+`; no provider was called`)
}
