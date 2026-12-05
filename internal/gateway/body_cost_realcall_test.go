package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The real-call check: through the gateway, one Chat Completions and
// one Responses answer of gpt-4o-mini-2024-07-18 with the smallest output each API
// accepts. Each body must be the provider's own object plus
// gateway_cost_usd, equal to the X-Gateway-Cost-USD header and named by
// X-Gateway-Body-Cost, with the provider's usage intact. Skipped unless
// GATEWAY_BODY_COST_REAL_OPENAI=1; OPENAI_API_KEY comes from the environment or,
// with GATEWAY_REAL_KEYS_FILE, is read as data from that file (never
// printed). About 30 tokens in all, well under US$0.001.
func TestBodyCostRealOpenAI(t *testing.T) {
	if os.Getenv("GATEWAY_BODY_COST_REAL_OPENAI") != "1" {
		t.Skip("set GATEWAY_BODY_COST_REAL_OPENAI=1 for the paid real calls")
	}
	key := realKey(t, "OPENAI_API_KEY")
	if key == "" {
		t.Fatal("OPENAI_API_KEY is not available")
	}
	t.Setenv("BODY_COST_OPENAI_KEY", key)
	s := fixture(t, "https://api.openai.com/v1")
	c := s.config.Load()
	c.Providers[0].APIKeyEnv = "BODY_COST_OPENAI_KEY"
	// The dated snapshot, so the answer names the model that was asked for.
	c.Models[0].Targets[0].Model = "gpt-4o-mini-2024-07-18"
	c.Models[0].Capabilities = []string{"chat", "responses"}
	c.Features["openai_responses"], c.Features["usage_valuation"], c.Features["manual_price_catalog"] = true, true, true
	c.PriceBook = []config.ManualPrice{{ProviderID: c.Providers[0].ID, ModelID: "gpt-4o-mini-2024-07-18", InputPerMillion: "0.15", OutputPerMillion: "0.6", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://platform.openai.com/docs/pricing"}}
	c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true, BodyCost: true}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	for _, tc := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"model":"public","max_completion_tokens":1,"messages":[{"role":"user","content":"Say ok"}]}`},
		{"/v1/responses", `{"model":"public","max_output_tokens":16,"store":false,"input":"Say ok"}`},
	} {
		req, _ := http.NewRequest("POST", gateway.URL+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(tc.path, redact(err.Error(), key))
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var parsed map[string]json.RawMessage
		if err := json.Unmarshal(raw, &parsed); resp.StatusCode != 200 || err != nil {
			t.Fatalf("%s: %d %v %s", tc.path, resp.StatusCode, err, redact(string(raw), key))
		}
		cost := resp.Header.Get(costHeader)
		if cost == "" || string(parsed[streamCostMember]) != strconv.Quote(cost) || resp.Header.Get(bodyCostHeader) != streamCostMember {
			t.Fatalf("%s: cost %q member %s header %q trailer %v", tc.path, cost, parsed[streamCostMember], resp.Header.Get(bodyCostHeader), resp.Trailer)
		}
		if resp.ContentLength != int64(len(raw)) || len(parsed["usage"]) == 0 || !strings.HasSuffix(strings.TrimSpace(string(raw)), `"gateway_cost_usd":"`+cost+`"}`) {
			t.Fatalf("%s: length %d of %d, usage %s", tc.path, resp.ContentLength, len(raw), parsed["usage"])
		}
		t.Logf("%s: cost %s USD, usage %s, %d bytes", tc.path, cost, parsed["usage"], len(raw))
	}
}
