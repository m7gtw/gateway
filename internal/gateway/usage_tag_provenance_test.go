package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// Each tag names the layer whose value won.
func TestUsageTagSourcesPerLayer(t *testing.T) {
	p := config.UsageTagPolicy{
		AllowedValues:   map[string][]string{"env": {"t", "m", "k", "h"}, "app": {"a"}, "repo": {"r"}, "tier": {"x"}},
		DefaultsByTeam:  map[string]map[string]string{"team": {"env": "t", "app": "a"}},
		DefaultsByModel: map[string]map[string]string{"model": {"env": "m", "repo": "r"}},
		DefaultsByKey:   map[string]map[string]string{"key": {"env": "k"}},
	}
	scope := config.UsageTagScope{Team: "team", Key: "key", Model: "model", Scoped: true}
	tags, sources, err := p.ResolveWithSources(scope, map[string]string{"tier": "x"}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"env": "key", "app": "team", "repo": "model", "tier": "header"}
	for name, layer := range want {
		if sources[name] != layer || tags[name] == "" {
			t.Fatalf("%s: source %q, want %q (tags %v)", name, sources[name], layer, tags)
		}
	}
	if _, sources, _ = p.ResolveWithSources(scope, map[string]string{"env": "h"}, true); sources["env"] != "header" {
		t.Fatal("the header must win and be named", sources)
	}
	if tags, sources, _ = p.ResolveWithSources(scope, nil, false); tags != nil || sources != nil {
		t.Fatal("no defaults and no header must record nothing", tags, sources)
	}
}

// On PostgreSQL: the sources are stored with the event only with the
// flag on and read back by the journey, after its team filter.
func TestUsageTagSourcesRecordedPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	c := s.config.Load()
	for _, flag := range []string{"usage_tags", "usage_tag_defaults", "usage_analytics", "durable_usage"} {
		c.Features[flag] = true
	}
	c.Models[0].Capabilities = []string{"embeddings"}
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {"prod", "dev"}, "app": {"batch"}}, DefaultsByTeam: map[string]map[string]string{c.Keys[0].Team: {"env": "prod", "app": "batch"}}}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":1}}`))}, nil
	})
	call := func() string {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("X-Gateway-Tags", `{"env":"dev"}`)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Header().Get("X-Request-Id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	stored := func(id string) map[string]string {
		t.Helper()
		var raw []byte
		if err := conn.QueryRow(ctx, `SELECT tag_sources FROM gateway_usage_events WHERE request_id=$1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if raw == nil {
			return nil
		}
		out := map[string]string{}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := stored(call()); got != nil {
		t.Fatal("sources recorded with the flag off", got)
	}
	c.Features["usage_tag_provenance"] = true
	id := call()
	if got := stored(id); got["env"] != "header" || got["app"] != "team" || len(got) != 2 {
		t.Fatal("sources", got)
	}
	records, err := f.server.store.RequestJourney(ctx, id, nil, false)
	if err != nil || records.Events[0].TagSources["env"] != "header" {
		t.Fatalf("journey sources: %+v %v", records.Events, err)
	}
	view := buildRequestJourney(id, records, journeyVisibility{Tags: true, TagSources: true})
	found := false
	for _, fact := range view.Stages[0].Facts {
		found = found || fact.Name == "tag_sources" && fact.Value == "app=team, env=header"
	}
	if !found {
		t.Fatalf("tag_sources fact missing: %+v", view.Stages[0].Facts)
	}
	if hidden := buildRequestJourney(id, records, journeyVisibility{Tags: true}); hidden.Event.TagSources != nil {
		t.Fatal("sources shown with the flag off")
	}
	if _, err := f.server.store.RequestJourney(ctx, id, []string{"someone-else"}, false); err == nil {
		t.Fatal("foreign team read the record")
	}
}
