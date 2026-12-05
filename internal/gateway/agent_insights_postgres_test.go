package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// The agents page on both span engines with two organizations:
// the list, the series, the rankings, an agent's versions (derived from the
// instructions, tools and model, or declared), the comparison of two (tools
// and instructions by permission) and the flag.

type agentUsagePage struct {
	Agents []struct {
		TeamID   string `json:"team_id"`
		Agent    string `json:"agent"`
		Requests int64  `json:"requests"`
		Versions int64  `json:"versions"`
		Spans    int64  `json:"spans"`
		P95US    int64  `json:"p95_duration_us"`
	} `json:"agents"`
	Series []struct {
		Agent  string `json:"agent"`
		Points []struct {
			At       time.Time `json:"at"`
			Requests int64     `json:"requests"`
		} `json:"points"`
	} `json:"series"`
	HighestLatency []struct {
		Agent string `json:"agent"`
	} `json:"highest_latency"`
	StepSeconds int64 `json:"step_seconds"`
}

func TestAgentInsightsPostgres(t *testing.T)           { runAgentInsights(t, false) }
func TestAgentInsightsPostgresClickHouse(t *testing.T) { runAgentInsights(t, true) }

func runAgentInsights(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{traceExplorerFlag, "agent_sessions"} {
			c.Features[f] = true
		}
	})
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit","evaluation"],"max_bytes":4096}`); got.Code != 200 {
		t.Fatal("policy", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/agent-usage", l.admin); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[agentInsightsFlag] = true })
	send := func(token, id, agent, version, system string, tools []string) {
		t.Helper()
		ts := []any{}
		for _, name := range tools {
			ts = append(ts, map[string]any{"type": "function", "function": map[string]any{"name": name, "parameters": map[string]any{"type": "object"}}})
		}
		req := map[string]any{"model": "public", "messages": []any{map[string]string{"role": "system", "content": system}, map[string]string{"role": "user", "content": "go"}}}
		if len(ts) > 0 {
			// A request without tools sends no tools field (the catalogue
			// row of such a version once failed its whole batch).
			req["tools"] = ts
		}
		body, _ := json.Marshal(req)
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", id)
		r.Header.Set(corekit.SessionHeader, "s-"+id)
		r.Header.Set(agentIDHeader, agent)
		if version != "" {
			r.Header.Set(agentVersionHeader, version)
		}
		w := httptest.NewRecorder()
		l.s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(id, w.Code, w.Body.String())
		}
	}
	send(testToken, "ag-1", "planner", "", "Plan carefully, version A", []string{"search"})
	send(testToken, "ag-2", "planner", "", "Plan carefully, version A", []string{"search"})
	send(testToken, "ag-3", "planner", "", "Plan carefully, version B", []string{"fetch", "search"})
	send(testToken, "ag-4", "writer", "w-1", "Write", nil)
	send(globexToken, "ag-5", "planner", "", "Globex planner", []string{"globex_tool"})
	for _, id := range []string{"ag-1", "ag-2", "ag-3", "ag-4", "ag-5"} {
		l.waitFor("the spans of "+id, func() bool { _, _, _, err := l.s.traceOfRequest(t.Context(), id, nil); return err == nil })
	}
	usage := func(cookie, query string) (int, agentUsagePage, string) {
		got := adminGet(l.s, "/api/v1/admin/agent-usage"+query, cookie)
		var p agentUsagePage
		_ = json.Unmarshal(got.Body.Bytes(), &p)
		return got.Code, p, got.Body.String()
	}
	l.waitFor("the agents", func() bool { _, p, _ := usage(l.admin, ""); return len(p.Agents) == 3 })
	_, all, raw := usage(l.admin, "")
	for _, a := range all.Agents {
		switch {
		case a.TeamID == l.acmeTeam && a.Agent == "planner":
			if a.Requests != 3 || a.Versions != 2 || a.Spans < 3 || a.P95US <= 0 {
				t.Fatal("acme planner", raw)
			}
		case a.Agent == "writer":
			if a.Requests != 1 || a.Versions != 1 {
				t.Fatal("writer", raw)
			}
		case a.TeamID == l.globTeam:
			if a.Requests != 1 {
				t.Fatal("globex planner", raw)
			}
		default:
			t.Fatal("unexpected agent", raw)
		}
	}
	if len(all.Series) == 0 || len(all.HighestLatency) != 3 {
		t.Fatal("series and rankings", raw)
	}
	// A gateway-wide reader naming a team gets that team's agents only, and
	// every bucket starts at from + k*step on both engines (a from with
	// milliseconds, as the console sends).
	from := time.Now().Add(-6 * time.Hour).UTC().Truncate(time.Millisecond).Add(123 * time.Millisecond)
	_, one, raw := usage(l.admin, "?team="+l.acmeTeam+"&from="+from.Format(time.RFC3339Nano))
	if len(one.Agents) != 2 || strings.Contains(raw, l.globTeam) {
		t.Fatal("team of a gateway-wide reader", raw)
	}
	for _, s := range one.Series {
		for _, p := range s.Points {
			if d := p.At.Sub(from); d < 0 || d%(time.Duration(one.StepSeconds)*time.Second) != 0 {
				t.Fatal("bucket off the range's steps", p.At, from, one.StepSeconds)
			}
		}
	}
	// Two organizations: each reader lists only its own agents.
	for _, tc := range []struct {
		cookie, other string
		want          int
	}{{l.acmeUser, l.globTeam, 2}, {l.orgAdmin, l.globTeam, 2}, {l.globexUser, l.acmeTeam, 1}} {
		code, p, raw := usage(tc.cookie, "")
		if code != 200 || len(p.Agents) != tc.want || strings.Contains(raw, tc.other) {
			t.Fatal("isolation", code, raw)
		}
		if got := adminGet(l.s, "/api/v1/admin/agent-usage/planner?team="+tc.other, tc.cookie); got.Code != 200 || strings.Contains(got.Body.String(), `"version"`) {
			t.Fatal("the other organization's versions", got.Code, got.Body.String())
		}
	}
	// The versions of acme's planner, and the comparison of the two.
	got := adminGet(l.s, "/api/v1/admin/agent-usage/planner?team="+l.acmeTeam, l.admin)
	var detail struct {
		Versions []struct {
			Version  string   `json:"version"`
			Requests int64    `json:"requests"`
			Tools    []string `json:"tools"`
			Models   []string `json:"models"`
		} `json:"versions"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &detail)
	if got.Code != 200 || len(detail.Versions) != 2 {
		t.Fatal("planner versions", got.Code, got.Body.String())
	}
	byTools := map[string]string{}
	for _, v := range detail.Versions {
		byTools[strings.Join(v.Tools, ",")] = v.Version
		if len(v.Models) != 1 || v.Models[0] != "public" {
			t.Fatal("models of a version", got.Body.String())
		}
	}
	a, b := byTools["search"], byTools["fetch,search"]
	if a == "" || b == "" || !strings.HasPrefix(a, "v-") {
		t.Fatal("derived versions", got.Body.String())
	}
	got = adminGet(l.s, "/api/v1/admin/agent-usage/planner/compare?team="+l.acmeTeam+"&a="+a+"&b="+b, l.admin)
	var cmp struct {
		ToolsAdded          []string `json:"tools_added"`
		ToolsRemoved        []string `json:"tools_removed"`
		InstructionsChanged bool     `json:"instructions_changed"`
		ModelsChanged       bool     `json:"models_changed"`
		InstructionsShown   bool     `json:"instructions_shown"`
		InstructionsA       string   `json:"instructions_a"`
		InstructionsB       string   `json:"instructions_b"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &cmp)
	if got.Code != 200 || len(cmp.ToolsAdded) != 1 || cmp.ToolsAdded[0] != "fetch" || len(cmp.ToolsRemoved) != 0 || !cmp.InstructionsChanged || cmp.ModelsChanged ||
		!cmp.InstructionsShown || cmp.InstructionsA != "Plan carefully, version A" || cmp.InstructionsB != "Plan carefully, version B" {
		t.Fatal("compare", got.Code, got.Body.String())
	}
	// A reader without the sent view sees that the instructions changed,
	// not what they say.
	_, viewer := namedConsoleUser(t, l.s, l.admin, l.csrf, "viewer")
	got = adminGet(l.s, "/api/v1/admin/agent-usage/planner/compare?team="+l.acmeTeam+"&a="+a+"&b="+b, viewer)
	if got.Code == 200 && (strings.Contains(got.Body.String(), "version A") || !strings.Contains(got.Body.String(), `"instructions_changed":true`)) {
		t.Fatal("compare without the sent view", got.Body.String())
	}
	// The declared version.
	got = adminGet(l.s, "/api/v1/admin/agent-usage/writer?team="+l.acmeTeam, l.admin)
	if got.Code != 200 || !strings.Contains(got.Body.String(), `"version":"w-1"`) || !strings.Contains(got.Body.String(), `"declared":true`) {
		t.Fatal("declared version", got.Code, got.Body.String())
	}
}

// The manifest digest is keyed (a reader of span attributes
// cannot test a guessed prompt), and a long multibyte tool name is cut on a
// character boundary (an invalid one failed the catalogue's whole batch).
func TestAgentManifestDigestAndToolNames(t *testing.T) {
	s := &Server{}
	plain := sha256.Sum256([]byte("You are a support bot"))
	if got := s.manifestDigest("You are a support bot"); got == hex.EncodeToString(plain[:8]) || got != s.manifestDigest("You are a support bot") || len(got) != 16 {
		t.Fatal("digest", got)
	}
	long := strings.Repeat("検索", 15)
	body := map[string]json.RawMessage{"tools": json.RawMessage(`[{"type":"function","function":{"name":"` + long + `"}}]`)}
	names := agentToolNames("chat", body)
	if len(names) != 1 || len(names[0]) > 64 || !utf8.ValidString(names[0]) || !strings.HasPrefix(long, names[0]) {
		t.Fatal("tool name", names)
	}
}
