package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestParseClientPrefix(t *testing.T) {
	for raw, want := range map[string]string{
		"198.51.100.7":        "198.51.100.7/32",
		"::ffff:198.51.100.7": "198.51.100.7/32",
		"198.51.100.77/24":    "198.51.100.0/24",
		"10.0.0.0/8":          "10.0.0.0/8",
		"2001:db8::1":         "2001:db8::1/128",
		"2001:db8:1::/48":     "2001:db8:1::/48",
		"::ffff:10.1.0.0/112": "10.1.0.0/16",
	} {
		if got, ok := parseClientPrefix(raw); !ok || got != want {
			t.Fatalf("%s: %q %v", raw, got, ok)
		}
	}
	for _, raw := range []string{"", "0.0.0.0/0", "10.0.0.0/7", "2001::/31", "::ffff:0:0/95", "fe80::1%eth0", "198.51.100.7, 10.0.0.1", "garbage", strings.Repeat("1", 65)} {
		if got, ok := parseClientPrefix(raw); ok {
			t.Fatalf("%q accepted as %q", raw, got)
		}
	}
}

// TestClientSourceMetadataPostgres proves this end to end through the
// gateway: separate persistence, flag-off behavior, authorized filter before
// pagination, journey/export display by read scope, erasure without touching
// usage, and that the usage record never carries the address.
func TestClientSourceMetadataPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, db, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Features["source_ip_controls"], c.Features["request_journey"], c.Features["request_log_export"] = true, true, true
	s.sourceIP = newSourceIPPolicy(c)
	c.Keys[0].Team = "source-team"
	ensure, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := db.EnsureDeclaredTeams(ensure, c.Keys); err != nil {
		t.Fatal(err)
	}
	chat := func(peer string) string {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"hi"}]}`))
		req.RemoteAddr = peer
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		s.awaitAfterResponse(context.Background())
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Header().Get("X-Request-Id")
	}
	journeyIP := func(id, cookie string) string {
		t.Helper()
		got := adminGet(s, "/api/admin/requests/"+id+"/journey", cookie)
		if got.Code != 200 {
			t.Fatalf("journey: %d %s", got.Code, got.Body.String())
		}
		var v requestJourneyView
		_ = json.Unmarshal(got.Body.Bytes(), &v)
		for _, f := range v.Stages[0].Facts {
			if f.Name == "client_ip" {
				return f.Value
			}
		}
		return ""
	}

	// Flag off: nothing collected, the filter is refused.
	off := chat("198.51.100.7:4000")
	if adminGet(s, "/api/admin/logs?client_ip=198.51.100.7", admin).Code != 404 {
		t.Fatal("filter accepted with the flag off")
	}
	c.Features["client_source_metadata"] = true
	if ip := journeyIP(off, admin); ip != "" {
		t.Fatal("collected with the flag off", ip)
	}
	first := chat("198.51.100.7:4000")
	second := chat("203.0.113.9:4000")
	if ip := journeyIP(first, admin); ip != "198.51.100.7" {
		t.Fatalf("journey address %q", ip)
	}
	// The usage record itself stays address-free.
	if raw := adminGet(s, "/api/admin/requests/"+first, admin).Body.String(); strings.Contains(raw, "198.51.100.7") {
		t.Fatal("usage event carries the address", raw)
	}
	logs := adminGet(s, "/api/admin/logs?client_ip=198.51.100.0/24&limit=1", admin)
	if logs.Code != 200 || !strings.Contains(logs.Body.String(), first) || strings.Contains(logs.Body.String(), second) || strings.Contains(logs.Body.String(), off) || !strings.Contains(logs.Body.String(), `"has_more":false`) {
		t.Fatalf("filter before pagination: %d %s", logs.Code, logs.Body.String())
	}
	for _, bad := range []string{"0.0.0.0/0", "198.51.100.7,10.0.0.1", "nonsense"} {
		if got := adminGet(s, "/api/admin/logs?client_ip="+bad, admin); got.Code != 400 {
			t.Fatalf("%s: %d", bad, got.Code)
		}
	}
	csv := adminGet(s, "/api/admin/logs/export", admin)
	if csv.Code != 200 || !strings.Contains(csv.Body.String(), ",client_ip") || !strings.Contains(csv.Body.String(), ",203.0.113.9") {
		t.Fatalf("export: %d %s", csv.Code, csv.Body.String())
	}

	// Read scope: a team role sees nothing under global, its team's under team.
	_, viewer := namedConsoleUser(t, s, admin, csrf, "team_viewer", c.Keys[0].Team)
	if ip := journeyIP(first, viewer); ip != "" {
		t.Fatal("team role read the address under read: global", ip)
	}
	if got := adminGet(s, "/api/admin/logs?client_ip=198.51.100.7", viewer); got.Code != 404 {
		t.Fatalf("team filter under global read: %d", got.Code)
	}
	if strings.Contains(adminGet(s, "/api/admin/logs/export", viewer).Body.String(), "client_ip") {
		t.Fatal("team export carries addresses under global read")
	}
	c.ClientSourceMetadata = config.ClientSourceMetadata{Read: config.ClientSourceReadTeam}
	if ip := journeyIP(first, viewer); ip != "198.51.100.7" {
		t.Fatalf("team read: %q", ip)
	}

	// Erasure: global administrators only, by prefix or request, audited
	// without the address; usage remains.
	if got := adminProviderRequest(s, "POST", "/api/admin/client-sources/erase", viewer, strings.Split(viewer, ".")[2], `{"client_ip":"198.51.100.7"}`); got.Code != 403 {
		t.Fatalf("team role erased: %d", got.Code)
	}
	for _, body := range []string{`{}`, `{"client_ip":"198.51.100.7","request_id":"x"}`, `{"client_ip":"0.0.0.0/0"}`} {
		if got := adminProviderRequest(s, "POST", "/api/admin/client-sources/erase", admin, csrf, body); got.Code != 400 {
			t.Fatalf("%s: %d", body, got.Code)
		}
	}
	erase := adminProviderRequest(s, "POST", "/api/admin/client-sources/erase", admin, csrf, `{"client_ip":"198.51.100.0/24"}`)
	if erase.Code != 200 || !strings.Contains(erase.Body.String(), `"deleted":1`) {
		t.Fatalf("erase: %d %s", erase.Code, erase.Body.String())
	}
	if ip := journeyIP(first, admin); ip != "" {
		t.Fatal("erased address still read", ip)
	}
	if got := adminGet(s, "/api/admin/requests/"+first, admin); got.Code != 200 {
		t.Fatal("erasure touched usage", got.Code)
	}
	byRequest := adminProviderRequest(s, "POST", "/api/admin/client-sources/erase", admin, csrf, `{"request_id":"`+second+`"}`)
	if byRequest.Code != 200 || !strings.Contains(byRequest.Body.String(), `"deleted":1`) {
		t.Fatalf("erase by request: %d %s", byRequest.Code, byRequest.Body.String())
	}
	c.Features["audit_explorer"] = true
	auditResp := adminGet(s, "/api/admin/audit?limit=100", admin)
	audit := auditResp.Body.String()
	if auditResp.Code != 200 || !strings.Contains(audit, "client_source.erase") {
		t.Fatalf("erasure not audited: %d %s", auditResp.Code, audit)
	}
	if strings.Contains(audit, "198.51.100") || strings.Contains(audit, "203.0.113.9") {
		t.Fatal("audit repeats an erased address")
	}
	// Turning the flag off stops reads; erasure stays available.
	c.Features["client_source_metadata"] = false
	if got := adminProviderRequest(s, "POST", "/api/admin/client-sources/erase", admin, csrf, `{"request_id":"`+first+`"}`); got.Code != 200 {
		t.Fatalf("erasure with the flag off: %d", got.Code)
	}
}
