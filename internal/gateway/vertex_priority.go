package gateway

import (
	"context"
	"net/http"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Vertex AI Priority PayGo (vertex_priority_paygo). Google asks
// for it with request headers on generateContent, not with a body field
// (docs.cloud.google.com/vertex-ai/generative-ai/docs/priority-paygo, read
// 2026-11-29), on the global endpoint and the us and eu multi-region ones.
// The answer reports how it was served in usageMetadata.trafficType:
// ON_DEMAND_PRIORITY at the priority price, or ON_DEMAND when Google
// downgraded it to standard; geminiTrafficTiers already maps both, so the
// valuation and the budget settle each answer at the tier it reports.
const (
	vertexRequestTypeHeader       = "X-Vertex-AI-LLM-Request-Type"
	vertexSharedRequestTypeHeader = "X-Vertex-AI-LLM-Shared-Request-Type"
)

// configOf is the configuration a call runs under: the request's snapshot
// when the context carries one, the current one otherwise.
func (s *Server) configOf(ctx context.Context) *config.Config {
	if c, ok := ctx.Value(configContextKey{}).(*config.Config); ok && c != nil {
		return c
	}
	return s.config.Load()
}

// vertexPriorityMode is the priority_paygo mode a call to p uses: off unless
// the flag is on and p is Gemini on Vertex AI with a mode set (validation
// already keeps it to the global, us and eu locations).
func vertexPriorityMode(c *config.Config, p *config.Provider) string {
	if c == nil || p == nil || !c.Features["vertex_priority_paygo"] || !p.VertexGemini() {
		return config.PriorityPayGoOff
	}
	return p.PriorityPayGoMode()
}

// vertexGenerationPath reports a generateContent or streamGenerateContent
// call: Priority PayGo applies to generation, never to :predict
// (embeddings) or :countTokens.
func vertexGenerationPath(path string) bool {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	return strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent")
}

// setVertexPriorityHeaders asks for Priority PayGo on req as the mode says.
// The gateway owns both names: a fixed header of the connection with the
// same name is replaced, so the configured mode is what Google receives.
func setVertexPriorityHeaders(req *http.Request, mode string) {
	switch mode {
	case config.PriorityPayGoOn:
		req.Header.Set(vertexRequestTypeHeader, "shared")
		req.Header.Set(vertexSharedRequestTypeHeader, "priority")
	case config.PriorityPayGoProvisionedFirst:
		req.Header.Del(vertexRequestTypeHeader)
		req.Header.Set(vertexSharedRequestTypeHeader, "priority")
	}
}
