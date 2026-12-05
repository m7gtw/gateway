package gateway

import (
	"net/http"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// Regressions, each kept as a test.

// What a proxy in front of the gateway adds about the person (identity
// tokens, e-mail, the client's address) never reaches the provider: the
// profile forwards the client's own headers by name, nothing else.
func TestSubscriptionFrontProxyHeadersStayAtTheGateway(t *testing.T) {
	s, upstream, _ := planFixture(t)
	r := planRequest("/v1/messages", planBody, testToken, planTokenAlex)
	for k, v := range frontProxyHeaders {
		r.Header.Set(k, v)
	}
	if w := serve(s, r); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := upstream.last(t)
	for k := range frontProxyHeaders {
		if v := got.header.Get(k); v != "" {
			t.Errorf("%s reached the provider: %q", k, v)
		}
	}
}

// A second Authorization line is never what reaches the provider.
func TestSubscriptionSecondAuthorizationLineStays(t *testing.T) {
	s, upstream, _ := planFixture(t)
	r := planRequest("/v1/messages", planBody, testToken, planTokenAlex)
	r.Header.Add("Authorization", "Bearer "+planTokenSam)
	if w := serve(s, r); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := upstream.last(t)
	if lines := got.header.Values("Authorization"); len(lines) != 1 || lines[0] != "Bearer "+planTokenAlex {
		t.Errorf("provider Authorization lines: %q", lines)
	}
}

// The reverse rule holds wherever the gateway key travels: a person's own
// provider key in x-api-key beside a gateway key in Authorization is refused
// on a keyed alias, never dropped and served with the connection's key. A
// client that sends its gateway key in x-api-key, alone or in both headers,
// keeps working.
func TestSubscriptionReverseRuleWithTheGatewayKeyInAuthorization(t *testing.T) {
	s, upstream, _ := planFixture(t)
	keyed := strings.Replace(planBody, "claude-plan", "public", 1)
	request := func(body, authorization, apiKey string) *http.Request {
		r := planRequest("/v1/messages", body, "", "")
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		if apiKey != "" {
			r.Header.Set("X-Api-Key", apiKey)
		}
		return r
	}
	before := upstream.count()
	if w := serve(s, request(keyed, "Bearer "+testToken, "sk-ant-api03-PERSONAL-made-up")); w.Code != 422 || problemCode(w) != "subscription_credential_unexpected" {
		t.Errorf("keyed alias, own key in x-api-key: %d %s", w.Code, w.Body.String())
	}
	if w := serve(s, request(planBody, "Bearer "+testToken, "sk-ant-api03-PERSONAL-made-up")); w.Code != 401 || problemCode(w) != "subscription_credential_required" {
		t.Errorf("plan alias, own key in x-api-key: %d %s", w.Code, w.Body.String())
	}
	if upstream.count() != before {
		t.Fatal("a refused request reached a provider")
	}
	for name, r := range map[string]*http.Request{
		"gateway key in x-api-key":  request(keyed, "", testToken),
		"gateway key in both":       request(keyed, "Bearer "+testToken, testToken),
		"gateway key, no other key": request(keyed, "Bearer "+testToken, ""),
	} {
		if w := serve(s, r); w.Code != 200 || upstream.last(t).header.Get("X-Api-Key") != "upstream-secret" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// With the flag off, nothing changes.
	editLiveConfig(s, func(c *config.Config) {
		c.Features[config.SubscriptionPassthroughFlag] = false
		c.Models = c.Models[:1]
		c.Providers = c.Providers[:1]
	})
	if w := serve(s, request(keyed, "Bearer "+testToken, "sk-ant-api03-PERSONAL-made-up")); w.Code != 200 {
		t.Errorf("flag off: %d %s", w.Code, w.Body.String())
	}
}

// Codex's conditional model catalog request: If-None-Match reaches the
// plan's endpoint and its 304 goes back to the client with its headers.
func TestCodexSubscriptionCatalogNotModified(t *testing.T) {
	s, upstream, _, _ := codexPlanFixture(t)
	upstream.answer(304, "", map[string]string{"Etag": `"catalog-made-up"`})
	r := codexModelsRequest(testToken, codexToken)
	r.Header.Set("If-None-Match", `"catalog-made-up"`)
	w := serve(s, r)
	if w.Code != 304 || w.Header().Get("Etag") != `"catalog-made-up"` || w.Body.Len() != 0 {
		t.Errorf("client: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if got := upstream.last(t); got.header.Get("If-None-Match") != `"catalog-made-up"` || upstream.count() != 1 {
		t.Errorf("provider received If-None-Match %q, %d requests", got.header.Get("If-None-Match"), upstream.count())
	}
}

// The device, account and installation identifiers are masked in every
// shape a client sends them, in a body cut short too; the session ID and
// the rest stay as sent.
func TestWithoutPlanIdentity(t *testing.T) {
	for in, want := range map[string]string{
		// Claude Code 2.x: a JSON text inside metadata.user_id.
		`{"metadata":{"user_id":"{\"device_id\":\"DEV1\",\"account_uuid\":\"ACC1\",\"session_id\":\"S1\"}"}}`: `{"metadata":{"user_id":"{\"device_id\":\"[redacted]\",\"account_uuid\":\"[redacted]\",\"session_id\":\"S1\"}"}}`,
		// Codex's client_metadata, plain fields.
		`{"client_metadata":{"installation_id":"INS1","session_id":"S2"}}`: `{"client_metadata":{"installation_id":"[redacted]","session_id":"S2"}}`,
		// Earlier Claude Code releases: one string.
		`{"metadata":{"user_id":"user_0123456789abcdef_account_1b2c3d4e-0000-4000-8000-000000000001_session_5f6a"}}`: `{"metadata":{"user_id":"user_[redacted]_account_[redacted]_session_5f6a"}}`,
		// Cut short inside the value.
		`{"metadata":{"user_id":"{\"device_id\":\"DEV2`: `{"metadata":{"user_id":"{\"device_id\":\"[redacted]`,
		`{"messages":[{"role":"user","content":"x"}]}`:  `{"messages":[{"role":"user","content":"x"}]}`,
	} {
		if got := string(withoutPlanIdentity([]byte(in))); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}
