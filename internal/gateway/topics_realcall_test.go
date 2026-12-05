package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The pipeline end to end against a real provider, on request
// only (GATEWAY_TEST_REAL_TOPICS=1, with the provider key in the
// environment of the test process; never in a gate). Client traffic stays
// on the stand-in: only Topics' own calls (summaries, embeddings, names)
// reach the provider, a few dozen small ones. It reports the calls, the
// tokens and the valued cost from the ledger.
func TestTopicsRealProvider(t *testing.T) {
	if os.Getenv("GATEWAY_TEST_REAL_TOPICS") != "1" {
		t.Skip("set GATEWAY_TEST_REAL_TOPICS=1 and OPENAI_API_KEY to run Topics against a real provider")
	}
	if os.Getenv("OPENAI_API_KEY") == "" {
		t.Fatal("OPENAI_API_KEY is not in the environment")
	}
	summary, embedding := os.Getenv("GATEWAY_TEST_TOPICS_SUMMARY_MODEL"), os.Getenv("GATEWAY_TEST_TOPICS_EMBEDDING_MODEL")
	if summary == "" {
		summary = "gpt-6-luna"
	}
	if embedding == "" {
		embedding = "text-embedding-3-small"
	}
	l := newTopicsLab(t, os.Getenv("GATEWAY_TEST_CLICKHOUSE_ADDRESS") != "" && os.Getenv("GATEWAY_TEST_REAL_TOPICS_ENGINE") == "analytics_store")
	ctx := context.Background()
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features[topicsFlag] = true
		c.Providers = append(c.Providers, config.Provider{ID: "real", Protocol: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"})
		for i := range c.Models {
			switch c.Models[i].ID {
			case "summariser":
				c.Models[i].Targets = []config.Target{{Provider: "real", Model: summary}}
			case "embedder":
				c.Models[i].Targets = []config.Target{{Provider: "real", Model: embedding}}
			}
		}
		// List prices per million tokens, so the ledger values the calls.
		c.PriceBook = append(c.PriceBook,
			config.ManualPrice{ProviderID: "real", ModelID: summary, InputPerMillion: "0.10", OutputPerMillion: "0.50", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://openai.com/api/pricing"},
			config.ManualPrice{ProviderID: "real", ModelID: embedding, InputPerMillion: "0.02", OutputPerMillion: "0", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://openai.com/api/pricing"})
		c.Topics.Refit.MinSummaries = 10
		c.Topics.EmbeddingDimensions = 256
		c.Topics.Worker.Concurrency = 4
	})
	for i := 0; i < 24; i++ {
		in := topicsIntents[i%3]
		text := in.asks[(i/3)%len(in.asks)] + fmt.Sprintf(" (ref %d)", 100+i)
		if i%6 == 1 {
			text += " The last answer you gave me was wrong and useless."
		}
		l.askIn(testToken, "", text)
	}
	l.traces(24)
	var m topicMapView
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps", `{"team_id":"`+l.acmeTeam+`","name":"Real","facets":["intent","sentiment","issues","signals"],"small_sample":true}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &m) != nil {
		t.Fatal("create", got.Code, got.Body.String())
	}
	l.work("the real fit", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_maps WHERE id=$1 AND (last_fit_at IS NOT NULL OR status<>'active')`, m.ID) == 1
	})
	var detail topicMapView
	l.get(l.admin, "/api/v1/admin/topics/maps/"+m.ID, &detail)
	if detail.Status != "active" || detail.Units == nil || detail.Units.Done != 24 {
		t.Fatalf("map %s (%s), units %+v", detail.Status, detail.StatusReason, detail.Units)
	}
	var states, runs string
	_ = l.sql.QueryRow(ctx, `SELECT string_agg(facet||':'||state||'='||n, ' ') FROM (SELECT facet,state,count(*) n FROM gateway_topic_summaries GROUP BY 1,2 ORDER BY 1,2) x`).Scan(&states)
	_ = l.sql.QueryRow(ctx, `SELECT string_agg(kind||' '||status||' '||error||' '||detail::text, ' | ') FROM gateway_topic_runs`).Scan(&runs)
	t.Logf("summaries: %s", states)
	t.Logf("runs: %s", runs)
	for _, facet := range []string{"intent", "sentiment", "issues", "signals"} {
		var list topicsList
		l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+m.ID+"/topics?facet="+facet, &list)
		names := []string{}
		for _, tp := range list.Topics {
			names = append(names, fmt.Sprintf("%s (%d)", tp.Name, tp.MemberCount))
			if !tp.Named || tp.Name == "" {
				t.Fatalf("facet %s: an unnamed topic %+v", facet, tp)
			}
		}
		t.Logf("facet %-9s assigned %2d outliers %2d topics: %s", facet, list.Counts.Assigned, list.Counts.Outliers, strings.Join(names, "; "))
		// Three intents asked in three wordings each: a real embedding
		// model may keep the wordings apart in small-sample mode, so
		// three to nine topics, most units assigned.
		if facet == "intent" && (len(list.Topics) < 3 || len(list.Topics) > 9 || list.Counts.Assigned < 16) {
			t.Fatalf("intent: %d topics, %d assigned, for three planted intents of eight", len(list.Topics), list.Counts.Assigned)
		}
	}
	var page struct {
		Summaries []topicSummaryView `json:"summaries"`
	}
	l.get(l.acmeUser, "/api/v1/admin/topics/summaries?map="+m.ID+"&facet=intent&limit=3", &page)
	for _, s := range page.Summaries {
		t.Logf("summary: %s", s.Summary)
	}
	// The cost: valued by the ledger, known, and small.
	var calls, in, out int64
	var usd string
	if err := l.sql.QueryRow(ctx, `SELECT count(*),coalesce(sum(e.input_tokens),0),coalesce(sum(e.output_tokens),0),coalesce(sum(v.amount_usd),0)::text FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id AND v.state='known' WHERE e.principal=$1`, store.TopicPrincipal(m.ID)).Scan(&calls, &in, &out, &usd); err != nil {
		t.Fatal(err)
	}
	if detail.Spend == nil || detail.Spend.State != "known" || !sameDecimal(detail.Spend.KnownUSD, usd) {
		t.Fatalf("spend %+v, ledger %s", detail.Spend, usd)
	}
	t.Logf("real provider: %d calls (summary %d, embedding %d, naming %d), %d input and %d output tokens, US$%s by the ledger", calls, detail.Spend.ByStage["summary"].Requests, detail.Spend.ByStage["embedding"].Requests, detail.Spend.ByStage["naming"].Requests, in, out, strings.TrimRight(usd, "0"))
}
