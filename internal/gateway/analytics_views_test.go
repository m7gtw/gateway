package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestAnalyticsViewDefinitionSchema(t *testing.T) {
	valid := `{"schema":1,"filters":{"range":"7d","model":"gpt"},"widgets":[{"title":" Top models ","measure":"tokens","group_by":"model","chart":"bar"}]}`
	out, reason := decodeAnalyticsViewDefinition(json.RawMessage(valid))
	if reason != "" || !strings.Contains(string(out), `"title":"Top models"`) || !strings.Contains(string(out), `"limit":10`) {
		t.Fatal("valid definition", reason, string(out))
	}
	widget := `{"title":"T","measure":"requests","group_by":"time","chart":"line"}`
	for name, raw := range map[string]string{
		"unknown field":     `{"schema":1,"filters":{"range":"24h"},"widgets":[` + widget + `],"extra":1}`,
		"unknown filter":    `{"schema":1,"filters":{"range":"24h","status":"500"},"widgets":[` + widget + `]}`,
		"schema":            `{"schema":2,"filters":{"range":"24h"},"widgets":[` + widget + `]}`,
		"range":             `{"schema":1,"filters":{"range":"1y"},"widgets":[` + widget + `]}`,
		"custom no window":  `{"schema":1,"filters":{"range":"custom"},"widgets":[` + widget + `]}`,
		"custom too long":   `{"schema":1,"filters":{"range":"custom","from":"2026-01-01T00:00:00Z","to":"2026-06-01T00:00:00Z"},"widgets":[` + widget + `]}`,
		"window not custom": `{"schema":1,"filters":{"range":"24h","from":"2026-01-01T00:00:00Z"},"widgets":[` + widget + `]}`,
		"control char":      `{"schema":1,"filters":{"range":"24h","model":"a\u0001"},"widgets":[` + widget + `]}`,
		"long filter":       `{"schema":1,"filters":{"range":"24h","model":"` + strings.Repeat("m", 257) + `"},"widgets":[` + widget + `]}`,
		"tag dimension":     `{"schema":1,"filters":{"range":"24h","tag_dimension":"bad key"},"widgets":[` + widget + `]}`,
		"no widgets":        `{"schema":1,"filters":{"range":"24h"},"widgets":[]}`,
		"too many widgets":  `{"schema":1,"filters":{"range":"24h"},"widgets":[` + strings.TrimSuffix(strings.Repeat(widget+",", 9), ",") + `]}`,
		"line by model":     `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"T","measure":"requests","group_by":"model","chart":"line"}]}`,
		"bar by time":       `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"T","measure":"requests","group_by":"time","chart":"bar"}]}`,
		"time limit":        `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"T","measure":"requests","group_by":"time","chart":"line","limit":5}]}`,
		"limit":             `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"T","measure":"requests","group_by":"model","chart":"table","limit":21}]}`,
		"measure":           `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"T","measure":"cost","group_by":"model","chart":"table"}]}`,
		"empty title":       `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"  ","measure":"requests","group_by":"time","chart":"line"}]}`,
		"trailing data":     `{"schema":1,"filters":{"range":"24h"},"widgets":[` + widget + `]} {}`,
	} {
		if _, reason := decodeAnalyticsViewDefinition(json.RawMessage(raw)); reason == "" {
			t.Fatal("accepted", name)
		}
	}
}

// Over HTTP: flag gate, CSRF, role permissions, schema errors,
// sharing with a team member, owner-only edit, CAS and delete.
func TestAnalyticsViewsHTTPPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	s, bootstrap := adminFixture(t)
	s.SetStore(db, 0)
	c := s.config.Load()
	for _, f := range []string{"console_users", "team_scoped_console", "team_management", "identity_management", "granular_rbac", "usage_analytics"} {
		c.Features[f] = true
	}
	ctx := context.Background()
	if err := db.EnsureDeclaredTeams(ctx, c.Keys); err != nil {
		t.Fatal(err)
	}
	csrf := strings.Split(bootstrap, ".")[1]
	member := func(name, role string) (string, string) {
		teams := `["platform"]`
		if role == "operator" {
			teams = `[]`
		}
		created := adminProviderRequest(s, "POST", "/api/admin/users", bootstrap, csrf, `{"name":"`+name+`","role":"`+role+`","team_ids":`+teams+`}`)
		if created.Code != 201 {
			t.Fatalf("user: %d %s", created.Code, created.Body.String())
		}
		var out struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(created.Body.Bytes(), &out)
		login := adminProviderRequest(s, "POST", "/api/admin/login", "", "", `{"token":"`+out.Secret+`"}`)
		if login.Code != 200 {
			t.Fatalf("login: %d", login.Code)
		}
		var view struct {
			CSRF string `json:"csrf_token"`
		}
		_ = json.Unmarshal(login.Body.Bytes(), &view)
		value := login.Result().Cookies()[0]
		return value.Name + "=" + value.Value, view.CSRF
	}
	ownerCookie, ownerCSRF := member("View owner", "user")
	peerCookie, peerCSRF := member("View peer", "team_viewer")
	operatorCookie, operatorCSRF := member("View operator", "operator")
	definition := `{"schema":1,"filters":{"range":"24h"},"widgets":[{"title":"Requests over time","measure":"requests","group_by":"time","chart":"line"},{"title":"Top models","measure":"tokens","group_by":"model","chart":"table","limit":5}]}`
	body := `{"name":"Daily traffic","description":"Team overview","team":"platform","definition":` + definition + `}`
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/analytics/views", ownerCookie, ownerCSRF, body); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	c.Features["analytics_saved_views"] = true
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/analytics/views", ownerCookie, "wrong", body); got.Code != 403 {
		t.Fatal("CSRF", got.Code)
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/analytics/views", operatorCookie, operatorCSRF, body); got.Code != 403 {
		t.Fatal("operator saved", got.Code)
	}
	for name, bad := range map[string]string{
		"unknown field": `{"name":"x","definition":` + definition + `,"owner":"someone"}`,
		"version":       `{"name":"x","definition":` + definition + `,"version":1}`,
		"empty name":    `{"name":" ","definition":` + definition + `}`,
		"empty team":    `{"name":"x","team":"","definition":` + definition + `}`,
		"definition":    `{"name":"x","definition":{"schema":1}}`,
		"missing":       `{"name":"x"}`,
	} {
		if got := adminProviderRequest(s, "POST", "/api/v1/admin/analytics/views", ownerCookie, ownerCSRF, bad); got.Code != 400 && got.Code != 422 {
			t.Fatal("accepted", name, got.Code)
		}
	}
	created := adminProviderRequest(s, "POST", "/api/v1/admin/analytics/views", ownerCookie, ownerCSRF, body)
	var view struct {
		ID             string          `json:"id"`
		Version        int64           `json:"version"`
		Own            bool            `json:"own"`
		CanEdit        bool            `json:"can_edit"`
		ShareEffective bool            `json:"share_effective"`
		Definition     json.RawMessage `json:"definition"`
	}
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &view) != nil || !view.Own || !view.ShareEffective || view.Version != 1 || created.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("create", created.Code, created.Body.String())
	}
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/analytics/views", ownerCookie, ownerCSRF, `{"name":"x","team":"other-team","definition":`+definition+`}`); got.Code != 403 {
		t.Fatal("foreign share", got.Code, got.Body.String())
	}
	// The team viewer reads the share but cannot change it.
	list := adminGet(s, "/api/v1/admin/analytics/views", peerCookie)
	if list.Code != 200 || !strings.Contains(list.Body.String(), view.ID) || !strings.Contains(list.Body.String(), `"own":false`) {
		t.Fatal("peer list", list.Code, list.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/analytics/views?scope=all", peerCookie); got.Code != 400 {
		t.Fatal("list query", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/analytics/views/"+view.ID, peerCookie); got.Code != 200 || !strings.Contains(got.Body.String(), `"Top models"`) {
		t.Fatal("peer read", got.Code)
	}
	if got := adminGet(s, "/api/v1/admin/analytics/views/not-an-id", peerCookie); got.Code != 400 {
		t.Fatal("bad id", got.Code)
	}
	update := `{"version":1,"name":"Daily traffic","team":"platform","definition":` + definition + `}`
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/analytics/views/"+view.ID, peerCookie, peerCSRF, update); got.Code != 403 {
		t.Fatal("peer edit", got.Code, got.Body.String())
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/analytics/views/"+view.ID+"?version=1", peerCookie, peerCSRF, ""); got.Code != 403 {
		t.Fatal("peer delete", got.Code)
	}
	// Owner revokes the share by saving without a team (PUT replaces).
	revoke := `{"version":1,"name":"Daily traffic","definition":` + definition + `}`
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/analytics/views/"+view.ID, ownerCookie, ownerCSRF, revoke); got.Code != 200 || !strings.Contains(got.Body.String(), `"version":2`) || !strings.Contains(got.Body.String(), `"team":null`) {
		t.Fatal("revoke", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/analytics/views/"+view.ID, peerCookie); got.Code != 404 {
		t.Fatal("revoked read", got.Code)
	}
	if got := adminProviderRequest(s, "PUT", "/api/v1/admin/analytics/views/"+view.ID, ownerCookie, ownerCSRF, revoke); got.Code != 409 || !strings.Contains(got.Body.String(), "version_conflict") {
		t.Fatal("stale update", got.Code, got.Body.String())
	}
	for _, q := range []string{"", "?version=0", "?version=2&x=1", "?version=+2", "?version=2&version=2"} {
		if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/analytics/views/"+view.ID+q, ownerCookie, ownerCSRF, ""); got.Code != 400 {
			t.Fatal("delete query", q, got.Code)
		}
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/analytics/views/"+view.ID+"?version=1", ownerCookie, ownerCSRF, ""); got.Code != 409 {
		t.Fatal("stale delete", got.Code)
	}
	if got := adminProviderRequest(s, "DELETE", "/api/v1/admin/analytics/views/"+view.ID+"?version=2", ownerCookie, ownerCSRF, ""); got.Code != 204 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if got := adminGet(s, "/api/v1/admin/analytics/views/"+view.ID, ownerCookie); got.Code != 404 {
		t.Fatal("deleted read", got.Code)
	}
	// The bootstrap administrator owns its own views.
	if got := adminProviderRequest(s, "POST", "/api/v1/admin/analytics/views", bootstrap, csrf, `{"name":"Admin","definition":`+definition+`}`); got.Code != 201 {
		t.Fatal("bootstrap create", got.Code, got.Body.String())
	}
	c.Features["usage_analytics"] = false
	if got := adminGet(s, "/api/v1/admin/analytics/views", bootstrap); got.Code != 404 {
		t.Fatal("usage analytics off", got.Code)
	}
}
