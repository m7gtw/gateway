package topicsapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Topics' own model calls, the summary, naming and embedding
// helpers, are helper calls of the team, linked to the request they were
// made for. They were steps of TestOriginLinksPostgres in
// internal/gateway, which made the calls through a bridge.
func TestTopicHelperCallsPostgres(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": in.Model, "data": []any{map[string]any{"object": "embedding", "index": 0, "embedding": []float64{1, 2, 0.5}}}, "usage": map[string]int{"prompt_tokens": 4, "total_tokens": 4}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": in.Model,
			"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "{}"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
	}))
	t.Cleanup(upstream.Close)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	var team store.Team
	if got := adminRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Support"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &team) != nil {
		t.Fatal("team", got.Code, got.Body.String())
	}
	editConfig(s, func(c *config.Config) {
		// Origins and helper kinds are recorded with evaluation tracing.
		c.Features["evals"], c.Features[evaltypes.EvaluationResultsFlag], c.Features[evaltypes.EvaluationTracingFlag] = true, true, true
		c.Keys[0].Team, c.Keys[0].AllowedModels = team.ID, []string{"*"}
		c.Models = append(c.Models, config.Model{ID: "emb", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "emb-model"}}})
		gatewaytest.AddTextPrices(c, "a", "emb-model")
	})
	m, sql, ctx := moduleOf(s), fixtureSQL(t), t.Context()
	key := m.Running().Keys[0]
	for _, kind := range []string{helperTopicSummary, helperTopicNaming} {
		if _, err := m.topicChat(ctx, &key, kind, "unit-1", "unit-1."+kind, "public", "Summarize.", "a conversation", map[string]any{"type": "object"}, 50); err != nil {
			t.Fatal(kind, err)
		}
	}
	vectors, err := m.topicEmbed(ctx, &key, "unit-1", "unit-1."+helperTopicEmbedding, "emb", 0, []string{"a conversation"})
	if err != nil || len(vectors) != 1 || len(vectors[0]) != 3 {
		t.Fatal("topic embedding", err, vectors)
	}
	// A chat helper's request ID carries its attempt.
	for kind, id := range map[string]string{helperTopicSummary: "unit-1." + helperTopicSummary + ".0", helperTopicNaming: "unit-1." + helperTopicNaming + ".0", helperTopicEmbedding: "unit-1." + helperTopicEmbedding} {
		var origin, got, parent, rowTeam string
		deadline := time.Now().Add(10 * time.Second)
		for {
			err := sql.QueryRow(context.Background(), `SELECT coalesce(origin,''),coalesce(helper_kind,''),coalesce(parent_request_id,''),team FROM gateway_usage_events WHERE request_id=$1`, id).Scan(&origin, &got, &parent, &rowTeam)
			if err == nil {
				break
			}
			if !errors.Is(err, pgx.ErrNoRows) || time.Now().After(deadline) {
				t.Fatal("the request log row of", id, err)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if origin != "helper" || got != kind || parent != "unit-1" || rowTeam != team.ID {
			t.Fatalf("the %s row: origin %q kind %q parent %q team %q", kind, origin, got, parent, rowTeam)
		}
	}
}
