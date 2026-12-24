package gateway

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// corsExposed are the response headers a browser application may read:
// request correlation, back-off advice and the gateway's own
// response details. They are sent whether or not they are exposed.
var corsExposed = strings.Join(append(append([]string{"X-Request-Id", "Traceparent", "Retry-After", "X-Gateway-Provider", "X-Gateway-Fallback", "X-Gateway-Fallback-Refused", budgetFallbackHeader, "X-Gateway-Cache", "X-Gateway-Guardrails", "X-Gateway-Translation", "X-Gateway-Prompt-Compression", "X-Gateway-Context-Overflow", promptRenderHeader, "X-Gateway-Prompt-Render-Expires", promptTrackingHeader, translationLossyHeader, attemptsHeader, servedModelHeader, costHeader, costStateHeader, streamCostHeader, bodyCostHeader}, config.ProviderRateLimitHeaders...), quotaRemainingHeaders[:]...), ", ")

var corsMethods = strings.Join(config.CORSMethods, ", ")

// applyCORS answers a CORS preflight on the inference API and adds the
// CORS headers to the response of an allowed origin. It reports
// true when it answered the request itself. The console and the admin API
// never get CORS: their paths are not inference paths.
//
// CORS only tells a browser which pages may read an answer; it grants
// nothing. Every request still needs its key, and a request from an origin
// that is not allowed is served without CORS headers, so its page cannot
// read the answer.
func applyCORS(c *config.Config, w http.ResponseWriter, r *http.Request) bool {
	cors := c.Server.CORS
	if !cors.Enabled() || !inferencePath(r.URL.Path) {
		return false
	}
	origin := r.Header.Get("Origin")
	h := w.Header()
	if !cors.Wildcard() {
		// The answer depends on the Origin: a shared cache must not reuse
		// one origin's answer for another.
		h.Add("Vary", "Origin")
	}
	preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
	if preflight {
		h.Add("Vary", "Access-Control-Request-Method")
		h.Add("Vary", "Access-Control-Request-Headers")
	}
	allowed := cors.AllowsOrigin(origin)
	if !preflight {
		if allowed {
			allowOrigin(h, cors, origin)
			h.Set("Access-Control-Expose-Headers", corsExposed)
		}
		return false
	}
	// A preflight carries no key; it is answered here, before
	// authentication, and never reaches a provider.
	method := r.Header.Get("Access-Control-Request-Method")
	methodAllowed := false
	for _, m := range config.CORSMethods {
		if method == m {
			methodAllowed = true
		}
	}
	headersAllowed := true
	var requested []string
	for _, field := range r.Header.Values("Access-Control-Request-Headers") {
		for _, name := range strings.Split(field, ",") {
			if name = strings.TrimSpace(name); name != "" {
				headersAllowed = headersAllowed && cors.AllowsHeader(name)
				requested = append(requested, name)
			}
		}
	}
	// Metrics, spans and the request log name preflights apart from unmatched
	// paths; /v1/cors_preflight is a label, not a route.
	r.Pattern = "OPTIONS /v1/cors_preflight"
	if !allowed || !methodAllowed || !headersAllowed {
		problem(w, http.StatusForbidden, "cors_preflight_refused", "The origin, method or headers of this preflight are not allowed by server.cors")
		return true
	}
	allowOrigin(h, cors, origin)
	h.Set("Access-Control-Allow-Methods", corsMethods)
	// The headers the browser asked for, all allowed: a prefix entry such as
	// X-Stainless-* cannot be listed as such.
	if len(requested) > 0 {
		h.Set("Access-Control-Allow-Headers", strings.Join(requested, ", "))
	}
	h.Set("Access-Control-Max-Age", strconv.Itoa(int(cors.MaxAgeDuration().Seconds())))
	w.WriteHeader(http.StatusNoContent)
	return true
}

func allowOrigin(h http.Header, cors config.CORS, origin string) {
	if cors.Wildcard() {
		h.Set("Access-Control-Allow-Origin", "*")
		return
	}
	h.Set("Access-Control-Allow-Origin", origin)
	if cors.AllowCredentials {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
}
