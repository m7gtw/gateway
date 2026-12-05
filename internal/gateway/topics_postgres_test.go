package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Topics, on both span engines, with two organizations: the
// pipeline from traffic to named topics against a stand-in summariser and
// embedder, the planted-intent acceptance set, online assignment, refits
// and identity, the explorer's topic term, per-topic figures, the budget,
// content rights and the organization rule.

// topicsIntents are the planted intents of the synthetic set: the phrases
// a user writes, and what the stand-in summariser says the user wanted.
var topicsIntents = []struct {
	key      string
	asks     []string
	summary  []string
	keywords []string
}{
	{"export", []string{"Please export my orders from last quarter to CSV", "Can you export all the orders as a spreadsheet file", "I need an export of the order history"}, []string{"Export the order history to a file", "Export orders to a spreadsheet file"}, []string{"export"}},
	{"refund", []string{"I want a refund for the damaged item I received", "Refund my last purchase, it arrived broken", "How do I get my money back for a faulty product"}, []string{"Request a refund for a faulty purchase", "Refund a damaged purchase"}, []string{"refund", "money back"}},
	{"shipment", []string{"Where is my shipment, it should have arrived", "Track the delivery of my package", "What is the delivery status of my parcel"}, []string{"Track the delivery status of a parcel", "Check the delivery status of a shipment parcel"}, []string{"shipment", "delivery"}},
	{"password", []string{"I forgot my password and cannot log in", "Reset the password of my account", "Send me a password reset link"}, []string{"Reset the account login password", "Reset a forgotten account password"}, []string{"password"}},
	{"plan", []string{"Upgrade my subscription to the business plan", "Change my subscription plan to annual billing", "Downgrade the subscription plan of our team"}, []string{"Change the subscription plan tier", "Change the team subscription plan"}, []string{"subscription"}},
	{"invoice", []string{"Explain the tax line on my invoice", "Why is my invoice higher this month", "The charges on the invoice look wrong to me"}, []string{"Explain the charges on an invoice", "Explain an invoice tax charge"}, []string{"invoice"}},
	{"cancel", []string{"Cancel my account and delete the workspace", "I would like to cancel and close my account", "Close our workspace account today"}, []string{"Cancel and close the workspace account", "Close the workspace account"}, []string{"cancel", "close"}},
	{"api", []string{"The orders API returns error 500 on every call", "Our API requests fail with a timeout error", "Help me debug an API authentication error"}, []string{"Troubleshoot failing API requests errors", "Debug API request errors"}, []string{"api"}},
	{"triage", []string{"[pipeline] classify this support email: printer offline", "[pipeline] classify this support email: login loop", "[pipeline] classify this support email: late parcel"}, []string{"Classify an incoming support email message", "Classify a support email by category"}, []string{"classify"}},
}

// topicsUpstream is the stand-in provider: chat answers, the summary
// model (a keyword summariser that never sees a label), the naming model
// and the embedder (hashed bag of words).
type topicsUpstream struct {
	mu                         sync.Mutex
	summaries, namings, embeds int
	transcripts                []string
	namingInputs               []string
	failing                    atomic.Bool
	// strict makes the chat model refuse max_tokens and temperature, as
	// newer provider models do.
	strict  atomic.Bool
	refused atomic.Int64
	// refuseEmbedding, when set, is asked before each embedding call; true
	// answers it 503.
	refuseEmbedding atomic.Pointer[func() bool]
}

func topicsEmbedding(text string) []float64 {
	v := make([]float64, 96)
	for _, word := range strings.Fields(strings.ToLower(strings.NewReplacer(".", " ", ",", " ", ":", " ").Replace(text))) {
		if len(word) < 3 {
			continue
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(word))
		sum := h.Sum32()
		sign := 1.0
		if sum&1 == 1 {
			sign = -1
		}
		v[int(sum>>1)%len(v)] += sign
	}
	var norm float64
	for _, x := range v {
		norm += x * x
	}
	if norm == 0 {
		v[0] = 1
		return v
	}
	for i := range v {
		v[i] /= math.Sqrt(norm)
	}
	return v
}

// topicsSummarise is the stand-in summary model.
func topicsSummarise(transcript string, facets []string) map[string]any {
	lower := strings.ToLower(transcript)
	h := fnv.New32a()
	_, _ = h.Write([]byte(transcript))
	pick := int(h.Sum32())
	intent := "Ask something unrelated " + fmt.Sprintf("%x", h.Sum32())
	for _, in := range topicsIntents {
		for _, k := range in.keywords {
			if strings.Contains(lower, k) {
				intent = in.summary[pick%len(in.summary)]
			}
		}
	}
	out := map[string]any{}
	for _, f := range facets {
		switch f {
		case "intent":
			out[f] = map[string]string{"notes": "the user's request", "status": "applicable", "label": "", "summary": intent}
		case "sentiment":
			switch {
			case strings.Contains(lower, "[pipeline]"):
				out[f] = map[string]string{"notes": "no person wrote", "status": "not_applicable", "label": "", "summary": ""}
			case strings.Contains(lower, "thanks"):
				out[f] = map[string]string{"notes": "thanks", "status": "applicable", "label": "Positive", "summary": "Positive: user thanked the assistant."}
			case strings.Contains(lower, "wrong") || strings.Contains(lower, "broken"):
				out[f] = map[string]string{"notes": "complaint", "status": "applicable", "label": "Negative", "summary": "Negative: user complained about a result."}
			default:
				out[f] = map[string]string{"notes": "plain", "status": "applicable", "label": "Neutral", "summary": "Neutral: user made a procedural request."}
			}
		case "outcome":
			out[f] = map[string]string{"notes": "answer", "status": "applicable", "label": "Completed", "summary": "Completed: the request was answered."}
		case "issues":
			if strings.Contains(lower, "wrong") {
				out[f] = map[string]string{"notes": "complaint", "status": "applicable", "label": "", "summary": "Gave an unsupported answer in the final step, so the concern stayed open."}
			} else {
				out[f] = map[string]string{"notes": "fine", "status": "not_applicable", "label": "", "summary": ""}
			}
		default:
			out[f] = map[string]string{"notes": "custom", "status": "applicable", "label": "", "summary": "Custom facet: " + intent}
		}
	}
	return out
}

func (u *topicsUpstream) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if u.failing.Load() {
			http.Error(w, `{"error":{"message":"invalid api key","code":"invalid_api_key"}}`, 401)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			if refuse := u.refuseEmbedding.Load(); refuse != nil && (*refuse)() {
				http.Error(w, `{"error":{"message":"overloaded","code":"server_error"}}`, 503)
				return
			}
			var in struct {
				Input []string `json:"input"`
			}
			_ = json.Unmarshal(raw, &in)
			data := []any{}
			for i, text := range in.Input {
				data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": topicsEmbedding(text)})
			}
			u.mu.Lock()
			u.embeds++
			u.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "model": "embed-model", "usage": map[string]int{"prompt_tokens": 8 * len(in.Input), "total_tokens": 8 * len(in.Input)}})
			return
		}
		var in struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			ResponseFormat struct {
				JSONSchema struct {
					Schema struct {
						Properties map[string]json.RawMessage `json:"properties"`
					} `json:"schema"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		_ = json.Unmarshal(raw, &in)
		if u.strict.Load() && len(in.ResponseFormat.JSONSchema.Schema.Properties) > 0 {
			for _, param := range []string{"max_tokens", "temperature"} {
				if strings.Contains(string(raw), `"`+param+`"`) {
					u.refused.Add(1)
					w.WriteHeader(400)
					_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: '` + param + `' is not supported with this model.","type":"invalid_request_error","param":"` + param + `","code":"unsupported_parameter"}}`))
					return
				}
			}
		}
		answer := func(content string, promptTokens, out int) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": in.Model, "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}},
				"usage": map[string]int{"prompt_tokens": promptTokens, "completion_tokens": out, "total_tokens": promptTokens + out}})
		}
		system, user := "", ""
		for _, m := range in.Messages {
			if m.Role == "system" {
				system = m.Content
			} else {
				user = m.Content
			}
		}
		switch {
		case strings.HasPrefix(system, "You describe one recorded run"):
			facets := []string{}
			for key := range in.ResponseFormat.JSONSchema.Schema.Properties {
				facets = append(facets, key)
			}
			sort.Strings(facets)
			u.mu.Lock()
			u.summaries++
			u.transcripts = append(u.transcripts, user)
			u.mu.Unlock()
			body, _ := json.Marshal(topicsSummarise(user, facets))
			answer(string(body), 400, 60)
		case strings.HasPrefix(system, "You name one group"):
			u.mu.Lock()
			u.namings++
			u.namingInputs = append(u.namingInputs, user)
			u.mu.Unlock()
			// The name is the two most common words of the descriptions.
			counts := map[string]int{}
			first := ""
			for _, line := range strings.Split(user, "\n") {
				if !strings.HasPrefix(line, "- [") {
					continue
				}
				id, text, _ := strings.Cut(strings.TrimPrefix(line, "- ["), "] ")
				if first == "" {
					first = id
				}
				for _, word := range strings.Fields(strings.ToLower(text)) {
					if len(word) > 3 {
						counts[strings.Trim(word, ".")]++
					}
				}
			}
			words := make([]string, 0, len(counts))
			for word := range counts {
				words = append(words, word)
			}
			sort.Slice(words, func(i, j int) bool {
				if counts[words[i]] != counts[words[j]] {
					return counts[words[i]] > counts[words[j]]
				}
				return words[i] < words[j]
			})
			if len(words) > 3 {
				words = words[:3]
			}
			for i := range words {
				words[i] = strings.ToUpper(words[i][:1]) + words[i][1:]
			}
			body, _ := json.Marshal(map[string]any{"name": strings.Join(words, " "), "description": "Runs about " + strings.ToLower(strings.Join(words, " ")) + ".", "evidence": []string{first}})
			answer(string(body), 200, 30)
		default:
			answer("Here is the answer to: "+user, 20, 10)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type topicsLab struct {
	*tenantLab
	up *topicsUpstream
	n  int
}

func newTopicsLab(t *testing.T, analyticsStore bool) *topicsLab {
	t.Helper()
	up := &topicsUpstream{}
	l := &topicsLab{tenantLab: newTenantLab(t, up.serve(t)), up: up}
	t.Setenv("TEST_VIEWS_PROVIDER_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_VIEWS_CONTENT_KEY", strings.Repeat("5c", 32))
	if analyticsStore {
		withClickHouse(t, l.s, clickhouseTestConfig(t))
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_VIEWS_PROVIDER_KEY"
		c.Storage.ContentEncryptionKeyEnv = "TEST_VIEWS_CONTENT_KEY"
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		for _, f := range []string{"evals", "eval_capture", "durable_usage", evaltypes.EvaluationResultsFlag, "span_store", "request_journey", "content_capture", "content_capture_evaluation", "session_tracking", traceExplorerFlag, corekit.TraceQueryFlag,
			"usage_valuation", "manual_price_catalog", "usage_analytics", "request_logs", "alert_rules", "alert_channels"} {
			c.Features[f] = true
		}
		c.Models = append(c.Models,
			config.Model{ID: "summariser", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "summary-model"}}},
			config.Model{ID: "embedder", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "embed-model"}}})
		c.PriceBook = []config.ManualPrice{
			{ProviderID: "a", ModelID: "upstream-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "a", ModelID: "summary-model", InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			{ProviderID: "a", ModelID: "embed-model", InputPerMillion: "0.1", OutputPerMillion: "0", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
		c.Topics = config.TopicsConfig{SummaryModel: "summariser", EmbeddingModel: "embedder", ReadinessIdle: "1s", Worker: config.TopicsWorker{Interval: "50ms", BatchSize: 400, Concurrency: 8}}
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 4096, BatchSize: 200, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.s.spans.shutdown(ctx)
	})
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, `{"purposes":["audit","evaluation"],"max_bytes":8192}`); got.Code != 200 {
			t.Fatal("policy", got.Code, got.Body.String())
		}
	}
	return l
}

// ask sends one chat request as its own trace and returns its request ID.
func (l *topicsLab) ask(token, text string) string {
	l.t.Helper()
	l.n++
	id := fmt.Sprintf("tq-%04d", l.n)
	body, _ := json.Marshal(map[string]any{"model": "public", "messages": []any{map[string]string{"role": "user", "content": text}}})
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", id)
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		l.t.Fatal("chat", w.Code, w.Body.String())
	}
	return id
}

// runNow makes one worker pass now, with the settings in force, as an
// administrator asks for it (POST /topics/run) instead of waiting for
// worker_interval.
func (l *topicsLab) runNow() {
	l.t.Helper()
	if got := l.asAdmin("POST", "/api/v1/admin/topics/run", ""); got.Code != 200 {
		l.t.Fatal("topics run", got.Code, got.Body.String())
	}
}

// findingsNow makes one findings pass now (POST /topics/findings/run).
func (l *topicsLab) findingsNow() {
	l.t.Helper()
	if got := l.asAdmin("POST", "/api/v1/admin/topics/findings/run", ""); got.Code != 200 {
		l.t.Fatal("findings run", got.Code, got.Body.String())
	}
}

// work runs worker passes until done answers true.
func (l *topicsLab) work(what string, done func() bool) {
	l.t.Helper()
	l.workWithin(what, 40*time.Second, done)
}

// workWithin is work with its own deadline.
func (l *topicsLab) workWithin(what string, limit time.Duration, done func() bool) {
	l.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		l.runNow()
		if done() {
			return
		}
		if time.Now().After(deadline) {
			var state string
			_ = l.sql.QueryRow(context.Background(), `SELECT coalesce(string_agg(format('%s %s/%s [%s] cursor=%s fit=%s/%s last=%s units=%s', m.name, m.status, m.status_reason, m.kind, m.cursor_at, m.fit_requested_at, m.fit_kind, m.last_fit_at,
 (SELECT string_agg(state||':'||reason||'='||n, ',') FROM (SELECT state,reason,count(*) n FROM gateway_topic_units u WHERE u.map_id=m.id GROUP BY 1,2) x)), E'\n'),'no maps') FROM gateway_topic_maps m`).Scan(&state)
			var runs string
			_ = l.sql.QueryRow(context.Background(), `SELECT coalesce(string_agg(kind||' '||status||' '||error||' '||detail::text, E'\n'),'no runs') FROM gateway_topic_runs`).Scan(&runs)
			l.t.Fatalf("timed out working on %s\n%s\n%s\nsummaries=%d embeds=%d namings=%d", what, state, runs, l.up.summaries, l.up.embeds, l.up.namings)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (l *topicsLab) get(cookie, path string, into any) int {
	l.t.Helper()
	got := adminGet(l.s, path, cookie)
	if into != nil {
		_ = json.Unmarshal(got.Body.Bytes(), into)
	}
	return got.Code
}

type topicsList struct {
	Topics []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Kind        string `json:"kind"`
		Label       string `json:"label"`
		MemberCount int    `json:"member_count"`
		Named       bool   `json:"named"`
		NamePinned  bool   `json:"name_pinned"`
		Metrics     *struct {
			Units         int64   `json:"units"`
			CostUSD       *string `json:"cost_usd"`
			DurationP95US int64   `json:"duration_p95_us"`
			Errors        int64   `json:"errors"`
		} `json:"metrics"`
		Share float64 `json:"share"`
	} `json:"topics"`
	Counts struct {
		Assigned int `json:"assigned"`
		Outliers int `json:"outliers"`
		Mapped   int `json:"mapped"`
		Online   int `json:"online"`
	} `json:"counts"`
}

func TestTopicsPostgres(t *testing.T)           { runTopics(t, false) }
func TestTopicsPostgresClickHouse(t *testing.T) { runTopics(t, true) }

func runTopics(t *testing.T, analyticsStore bool) {
	l := newTopicsLab(t, analyticsStore)
	ctx := context.Background()
	mapBody := func(team, name string, facets ...string) string {
		b, _ := json.Marshal(map[string]any{"team_id": team, "name": name, "facets": facets})
		return string(b)
	}

	// --- 0. The flag off: no route, no worker read, no helper call. ---
	l.ask(testToken, "Please export my orders from last quarter to CSV")
	for _, path := range []string{"/api/v1/admin/topics/maps", "/api/v1/admin/topics/settings", "/api/v1/admin/topics/facets"} {
		if got := adminGet(l.s, path, l.admin); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
			t.Fatal("flag off", path, got.Code, got.Body.String())
		}
	}
	if got := l.asAdmin("POST", "/api/v1/admin/topics/maps", mapBody(l.acmeTeam, "Support", "intent")); got.Code != 404 {
		t.Fatal("create with the flag off", got.Code)
	}
	if got := adminGet(l.s, "/api/v1/admin/traces?q="+url.QueryEscape(`topic.intent:"Export"`), l.admin); got.Code != 400 {
		t.Fatal("a topic term with the flag off", got.Code, got.Body.String())
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Features[topicsFlag] = true })

	// --- 1. The synthetic set: nine planted intents, off-topic requests. ---
	truth := map[string]string{}
	send := func(token, intent, text string) {
		truth[l.ask(token, text)] = intent
	}
	for i := 0; i < 288; i++ {
		in := topicsIntents[i%len(topicsIntents)]
		text := in.asks[(i/len(topicsIntents))%len(in.asks)] + fmt.Sprintf(" (ref %d)", 1000+i)
		switch {
		case in.key == "triage":
		case i%7 == 0:
			text += " thanks a lot"
		case i%11 == 0:
			text += " this is wrong"
		}
		send(testToken, in.key, text)
	}
	for i := 0; i < 14; i++ {
		send(testToken, "", fmt.Sprintf("zq%dx vv%dk unrelated question number %d about qq%dz", i*7, i*13, i, i*31))
	}
	// Globex sends the same words as Acme: the same bytes, another tenant.
	for i := 0; i < 40; i++ {
		in := topicsIntents[i%2]
		l.ask(globexToken, in.asks[i%len(in.asks)]+fmt.Sprintf(" (ref %d)", 5000+i))
	}
	l.waitFor("the spans", func() bool {
		rows, err := evalsHost(l.s).ExplorerTraces(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{l.acmeTeam, l.globTeam}, From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 1})
		if err != nil || len(rows) == 0 {
			return false
		}
		stats, _ := evalsHost(l.s).ExplorerStats(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{l.acmeTeam, l.globTeam}, From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)})
		return stats.Rows >= 343
	})
	time.Sleep(1200 * time.Millisecond)

	// --- 2. Maps: bounds, rights, then one live map per organization. ---
	for name, bad := range map[string]string{
		"no facets":       `{"team_id":"` + l.acmeTeam + `","name":"x","facets":[]}`,
		"unknown facet":   mapBody(l.acmeTeam, "x", "mood"),
		"unknown field":   `{"team_id":"` + l.acmeTeam + `","name":"x","facets":["intent"],"prompt":"x"}`,
		"bad filter":      `{"team_id":"` + l.acmeTeam + `","name":"x","facets":["intent"],"filter":"nope:1"}`,
		"span filter":     `{"team_id":"` + l.acmeTeam + `","name":"x","facets":["intent"],"filter":"provider:a"}`,
		"sample":          `{"team_id":"` + l.acmeTeam + `","name":"x","facets":["intent"],"sample_rate":2}`,
		"snapshot window": `{"team_id":"` + l.acmeTeam + `","name":"x","facets":["intent"],"kind":"snapshot"}`,
		"live window":     `{"team_id":"` + l.acmeTeam + `","name":"x","facets":["intent"],"window_from":"2026-01-01T00:00:00Z"}`,
	} {
		if got := l.asAdmin("POST", "/api/v1/admin/topics/maps", bad); got.Code != 400 {
			t.Fatal("accepted", name, got.Code, got.Body.String())
		}
	}
	// A team administrator creates a map of its own team only.
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps", mapBody(l.globTeam, "Theirs", "intent")); got.Code != 403 {
		t.Fatal("a map of another organization's team", got.Code, got.Body.String())
	}
	var acmeMap, globexMap topicMapView
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps", mapBody(l.acmeTeam, "Support", "intent", "sentiment", "outcome", "issues", "signals")); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &acmeMap) != nil {
		t.Fatal("create", got.Code, got.Body.String())
	}
	if got := l.do(l.globexUser, l.globexUserCSRF, "POST", "/api/v1/admin/topics/maps", mapBody(l.globTeam, "Support", "intent", "signals")); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &globexMap) != nil {
		t.Fatal("create globex", got.Code, got.Body.String())
	}
	if acmeMap.OrganizationID != l.acme || globexMap.OrganizationID != l.globex || acmeMap.Status != "active" || acmeMap.FitKind != "setup" {
		t.Fatalf("maps: %+v %+v", acmeMap.TopicMap, globexMap.TopicMap)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps", mapBody(l.acmeTeam, "support", "intent")); got.Code != 409 {
		t.Fatal("a second map of the same name", got.Code)
	}

	// --- 3. The worker: select, summarise, embed, fit, name. ---
	l.work("the setup fit", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_maps WHERE last_fit_at IS NOT NULL`) == 2
	})
	// The setup fit runs once nine in ten of the backfill settled. A unit
	// whose helper call the gateway refused (a slow database turns the
	// durable receipt down with 503) is back in the queue for its backoff
	// (30 s, then 2 min) and is placed online when it is summarised: the
	// figures below are read once every unit settled.
	l.workWithin("every unit settled", 3*time.Minute, func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_units WHERE state='pending'`) == 0
	})
	if n := l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1 AND state='done'`, acmeMap.ID); n != 303 {
		t.Fatal("acme units summarised", n, l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1`, acmeMap.ID))
	}
	// One summary call per unit attempt covered every model facet, and one
	// embedding call embedded them: every unit was summarised, no attempt
	// was summarised or embedded twice, and a unit summarised more than
	// once is one whose earlier attempt failed (its embedding refused under
	// a slow database) and was counted as an attempt. Every call the
	// upstream answered is in the ledger. The summary model never saw
	// another tenant's text, nor Topics' own calls.
	l.up.mu.Lock()
	summaries, embeds := l.up.summaries, l.up.embeds
	l.up.mu.Unlock()
	answered := func(stage string) int {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE starts_with(principal,'topics:') AND starts_with(request_id,$1) AND status BETWEEN 200 AND 399`, "topics."+stage+".")
	}
	l.waitFor("the ledger rows of the helper calls", func() bool { return answered("summary") == summaries && answered("embedding") == embeds })
	for _, stage := range []string{"summary", "embedding"} {
		var calls, units, attempts, short int
		if err := l.sql.QueryRow(ctx, `WITH c AS (SELECT split_part(request_id,'.',3) AS map_id,split_part(request_id,'.',4) AS unit_id,split_part(request_id,'.',5) AS attempt FROM gateway_usage_events
 WHERE starts_with(principal,'topics:') AND starts_with(request_id,$1) AND status BETWEEN 200 AND 399), per AS (SELECT map_id,unit_id,count(*) AS n FROM c GROUP BY 1,2)
SELECT (SELECT count(*) FROM c),(SELECT count(*) FROM per),(SELECT count(DISTINCT (map_id,unit_id,attempt)) FROM c),
 (SELECT count(*) FROM per JOIN gateway_topic_units u ON u.map_id=per.map_id AND u.unit_id=per.unit_id WHERE u.attempts<per.n)`, "topics."+stage+".").Scan(&calls, &units, &attempts, &short); err != nil {
			t.Fatal(err)
		}
		if units != 343 || attempts != calls || short != 0 {
			var repeated string
			_ = l.sql.QueryRow(ctx, `SELECT coalesce(string_agg(e.request_id||' '||e.status||' '||e.occurred_at::text||' attempts='||u.attempts, E'\n' ORDER BY e.request_id,e.occurred_at),'') FROM gateway_usage_events e
 JOIN gateway_topic_units u ON u.map_id=split_part(e.request_id,'.',3) AND u.unit_id=split_part(e.request_id,'.',4)
 WHERE starts_with(e.request_id,$1) AND (SELECT count(*) FROM gateway_usage_events x WHERE starts_with(x.request_id,$1||u.map_id||'.'||u.unit_id||'.') AND x.status BETWEEN 200 AND 399)>u.attempts`, "topics."+stage+".").Scan(&repeated)
			var unanswered string
			_ = l.sql.QueryRow(ctx, `SELECT coalesce(string_agg(u.unit_id||' '||u.state||' attempts='||u.attempts||' summaries='||coalesce((SELECT string_agg(ts.facet||':'||ts.state,',') FROM gateway_topic_summaries ts WHERE ts.team_id=u.team_id AND ts.unit_id=u.unit_id),''), E'\n'),'') FROM gateway_topic_units u
 WHERE NOT EXISTS (SELECT 1 FROM gateway_usage_events e WHERE starts_with(e.request_id,$1||u.map_id||'.'||u.unit_id||'.') AND e.status BETWEEN 200 AND 399)`, "topics."+stage+".").Scan(&unanswered)
			t.Fatalf("%s calls: %d for %d units, %d distinct attempts, %d units with fewer attempts than calls\n%s\nunits without an answered call:\n%s", stage, calls, units, attempts, short, repeated, unanswered)
		}
	}
	for _, transcript := range l.up.transcripts {
		if strings.Contains(transcript, "You describe one recorded run") || !strings.HasPrefix(transcript, "user: ") {
			t.Fatal("the summary model read something that is not a client transcript:", transcript[:min(len(transcript), 120)])
		}
	}
	// Summary text is sealed at rest; the embedding and the label are not.
	var stored string
	_ = l.sql.QueryRow(ctx, `SELECT string_agg(encode(ciphertext,'escape'),' ') FROM (SELECT ciphertext FROM gateway_topic_summaries WHERE ciphertext IS NOT NULL LIMIT 50) x`).Scan(&stored)
	if strings.Contains(stored, "Export") || strings.Contains(stored, "refund") || l.count(`SELECT count(*) FROM gateway_topic_summaries WHERE state='applicable' AND facet='intent' AND (ciphertext IS NULL OR embedding IS NULL OR key_ref IS NULL)`) != 0 {
		t.Fatal("summary text is stored in clear, or a summary lacks its sealed text or its embedding")
	}

	var intent topicsList
	if code := l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+acmeMap.ID+"/topics?facet=intent", &intent); code != 200 {
		t.Fatal("topics", code)
	}
	// Acceptance: one topic per planted intent, each of at least
	// min_topic_members units; at least nine in ten assigned units in the
	// topic of their intent; at most 15% outliers; no two topics of a
	// facet share a name.
	if len(intent.Topics) != len(topicsIntents) {
		t.Fatalf("%d intent topics, want %d: %+v", len(intent.Topics), len(topicsIntents), intent.Topics)
	}
	names := map[string]bool{}
	for _, tp := range intent.Topics {
		if tp.MemberCount < 15 || !tp.Named || names[strings.ToLower(tp.Name)] || tp.Metrics == nil || tp.Metrics.Units != int64(tp.MemberCount) {
			t.Fatalf("topic %+v", tp)
		}
		names[strings.ToLower(tp.Name)] = true
	}
	var right, assigned int
	majority := map[string]map[string]int{}
	rows, err := l.sql.Query(ctx, `SELECT a.topic_id,e.request_id FROM gateway_topic_assignments a JOIN gateway_usage_events e ON e.trace_id=a.unit_id AND e.team=a.team_id AND e.request_id LIKE 'tq-%' WHERE a.map_id=$1 AND a.facet='intent' AND a.topic_id<>''`, acmeMap.ID)
	if err != nil {
		t.Fatal(err)
	}
	type placed struct{ topic, intent string }
	var all []placed
	for rows.Next() {
		var topic, request string
		_ = rows.Scan(&topic, &request)
		if majority[topic] == nil {
			majority[topic] = map[string]int{}
		}
		majority[topic][truth[request]]++
		all = append(all, placed{topic, truth[request]})
	}
	rows.Close()
	major := map[string]string{}
	for topic, counts := range majority {
		best := 0
		for in, n := range counts {
			if n > best {
				best, major[topic] = n, in
			}
		}
	}
	distinct := map[string]bool{}
	for _, m := range major {
		distinct[m] = true
	}
	for _, p := range all {
		assigned++
		if p.intent != "" && major[p.topic] == p.intent {
			right++
		}
	}
	if len(distinct) != len(topicsIntents) || float64(right) < 0.9*float64(assigned) || intent.Counts.Outliers > 45 || intent.Counts.Assigned+intent.Counts.Outliers != 303 || intent.Counts.Outliers < 14 {
		t.Fatalf("intent: %d topics of %d intents, %d of %d in the right topic, %d outliers", len(major), len(distinct), right, assigned, intent.Counts.Outliers)
	}
	// Sentiment: grouped by label first, at most one topic per label; the
	// automated pipeline has none.
	var sentiment topicsList
	l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+acmeMap.ID+"/topics?facet=sentiment", &sentiment)
	labels := map[string]int{}
	for _, tp := range sentiment.Topics {
		if tp.Kind != "label" || tp.Name != tp.Label {
			t.Fatalf("sentiment topic %+v", tp)
		}
		labels[tp.Label] += tp.MemberCount
	}
	if len(sentiment.Topics) != 3 || labels["Positive"] == 0 || labels["Negative"] == 0 || labels["Neutral"] == 0 || labels["Positive"]+labels["Negative"]+labels["Neutral"] != 303-32 {
		t.Fatalf("sentiment labels %v", labels)
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_summaries WHERE facet='sentiment' AND state='not_applicable' AND team_id=$1`, l.acmeTeam); n != 32 {
		t.Fatal("pipeline units with a sentiment", n)
	}
	// Signals: no model, every unit clean here.
	var signals topicsList
	l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+acmeMap.ID+"/topics?facet=signals", &signals)
	if len(signals.Topics) != 1 || signals.Topics[0].Name != "Clean" || signals.Topics[0].MemberCount != 303 {
		t.Fatalf("signals %+v", signals.Topics)
	}
	// Names were written from summaries alone.
	for _, input := range l.up.namingInputs {
		if strings.Contains(input, "(ref ") || strings.Contains(input, "user: ") {
			t.Fatal("the naming model read a transcript:", input)
		}
	}

	// --- 4. Helper calls: their own kinds, billed to the team, valued. ---
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE team=$1 AND principal=$2`, l.acmeTeam, store.TopicPrincipal(acmeMap.ID)); n < 606 {
		t.Fatal("helper calls of the map in the request log", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_usage_events WHERE starts_with(principal,'topics:') AND team NOT IN ($1,$2)`, l.acmeTeam, l.globTeam); n != 0 {
		t.Fatal("a helper call billed outside its team", n)
	}
	// Topics' own calls are never captured, nor queued for the team's
	// evaluators: their prompts are summaries Topics keeps sealed.
	if n := l.count(`SELECT (SELECT count(*) FROM gateway_content_captures WHERE starts_with(key_id,'topics:'))+(SELECT count(*) FROM gateway_eval_team_captures WHERE starts_with(request_id,'topics.'))`); n != 0 {
		t.Fatal("a Topics helper call was captured", n)
	}
	// The map's spend by stage counts the answered calls the ledger holds:
	// one per unit, plus a unit's retried attempt.
	acmeAnswered := func(stage string) int {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE principal=$1 AND starts_with(request_id,$2) AND status BETWEEN 200 AND 399`, store.TopicPrincipal(acmeMap.ID), "topics."+stage+".")
	}
	var mapDetail topicMapView
	if code := l.get(l.admin, "/api/v1/admin/topics/maps/"+acmeMap.ID, &mapDetail); code != 200 || mapDetail.Spend == nil || mapDetail.Spend.State != "known" || mapDetail.Spend.Requests < 606 || mapDetail.Spend.ByStage["summary"].Requests != acmeAnswered("summary") || mapDetail.Spend.ByStage["embedding"].Requests != acmeAnswered("embedding") || acmeAnswered("summary") < 303 || mapDetail.Spend.ByStage["naming"].Requests < 9 {
		t.Fatalf("spend %+v", mapDetail.Spend)
	}
	var ledger string
	_ = l.sql.QueryRow(ctx, `SELECT sum(v.amount_usd)::text FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE e.principal=$1 AND v.state='known'`, store.TopicPrincipal(acmeMap.ID)).Scan(&ledger)
	if !sameDecimal(mapDetail.Spend.KnownUSD, ledger) {
		t.Fatal("map spend", mapDetail.Spend.KnownUSD, "ledger", ledger)
	}

	// --- 5. The organization rule and the content rule. ---
	var seen struct {
		Maps []topicMapView `json:"maps"`
	}
	l.get(l.globexUser, "/api/v1/admin/topics/maps", &seen)
	if len(seen.Maps) != 1 || seen.Maps[0].ID != globexMap.ID {
		t.Fatalf("globex sees %d maps", len(seen.Maps))
	}
	l.get(l.orgAdmin, "/api/v1/admin/topics/maps", &seen)
	if len(seen.Maps) != 1 || seen.Maps[0].ID != acmeMap.ID {
		t.Fatalf("the Acme organization admin sees %d maps", len(seen.Maps))
	}
	l.get(l.admin, "/api/v1/admin/topics/maps", &seen)
	if len(seen.Maps) != 2 {
		t.Fatal("the gateway administrator sees", len(seen.Maps))
	}
	exportTopic := ""
	for _, tp := range intent.Topics {
		if major[tp.ID] == "export" {
			exportTopic = tp.ID
		}
	}
	for _, path := range []string{"/api/v1/admin/topics/maps/" + acmeMap.ID, "/api/v1/admin/topics/maps/" + acmeMap.ID + "/topics", "/api/v1/admin/topics/maps/" + acmeMap.ID + "/points?facet=intent", "/api/v1/admin/topics/maps/" + acmeMap.ID + "/runs",
		"/api/v1/admin/topics/summaries?map=" + acmeMap.ID + "&facet=intent", "/api/v1/admin/topics/assignments?map=" + acmeMap.ID, "/api/v1/admin/topics/" + exportTopic} {
		if got := adminGet(l.s, path, l.globexUser); got.Code != 404 {
			t.Fatal("another organization read", path, got.Code, got.Body.String())
		}
	}
	for _, write := range [][2]string{{"PATCH", "/api/v1/admin/topics/maps/" + acmeMap.ID}, {"DELETE", "/api/v1/admin/topics/maps/" + acmeMap.ID}, {"POST", "/api/v1/admin/topics/maps/" + acmeMap.ID + "/refresh"}, {"PATCH", "/api/v1/admin/topics/" + exportTopic}} {
		if got := l.do(l.globexUser, l.globexUserCSRF, write[0], write[1], `{}`); got.Code != 404 {
			t.Fatal("another organization wrote", write, got.Code, got.Body.String())
		}
	}
	// Identical traffic: Globex's own topics hold only Globex's units.
	if n := l.count(`SELECT count(*) FROM gateway_topic_assignments a JOIN gateway_topic_maps m ON m.id=a.map_id WHERE a.team_id<>m.team_id OR a.organization_id<>m.organization_id`); n != 0 {
		t.Fatal("an assignment outside its map's tenant", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_units u JOIN gateway_topic_maps m ON m.id=u.map_id WHERE u.team_id<>m.team_id OR u.organization_id<>m.organization_id`); n != 0 {
		t.Fatal("a unit outside its map's tenant", n)
	}
	var globexTopics topicsList
	l.get(l.globexUser, "/api/v1/admin/topics/maps/"+globexMap.ID+"/topics?facet=intent", &globexTopics)
	total := 0
	for _, tp := range globexTopics.Topics {
		total += tp.MemberCount
	}
	if len(globexTopics.Topics) != 2 || total > 40 || total < 36 {
		t.Fatalf("globex topics %+v", globexTopics.Topics)
	}
	// Summary text: a team administrator (content_sent:read) reads it; a
	// member (topics:read alone) gets the topic and no text, on every
	// route.
	_, member := namedConsoleUser(t, l.s, l.admin, l.csrf, "user", l.acmeTeam)
	var page struct {
		Summaries []topicSummaryView `json:"summaries"`
		Next      string             `json:"next_cursor"`
	}
	if code := l.get(l.acmeUser, "/api/v1/admin/topics/summaries?map="+acmeMap.ID+"&facet=intent&topic="+exportTopic+"&limit=5", &page); code != 200 || len(page.Summaries) != 5 || page.Next == "" || !strings.Contains(page.Summaries[0].Summary, "Export") || page.Summaries[0].ContentHidden {
		t.Fatalf("summaries for a content reader: %d %+v", code, page)
	}
	page.Summaries = nil
	if code := l.get(member, "/api/v1/admin/topics/summaries?map="+acmeMap.ID+"&facet=intent&topic="+exportTopic+"&limit=5", &page); code != 200 || len(page.Summaries) != 5 {
		t.Fatal("summaries for a member", code)
	}
	for _, sum := range page.Summaries {
		if sum.Summary != "" || !sum.ContentHidden || sum.TopicID != exportTopic {
			t.Fatalf("a reader without content_sent:read got %+v", sum)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/topics/"+exportTopic, member); got.Code != 200 || strings.Contains(got.Body.String(), `"summary":"`) || !strings.Contains(got.Body.String(), `"content_hidden":true`) {
		t.Fatal("topic detail for a member", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/topics/"+exportTopic, l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), `"summary":"Export`) || !strings.Contains(got.Body.String(), `"deployments":[{"model":"public"`) {
		t.Fatal("topic detail for a content reader", got.Code, got.Body.String())
	}
	// A member cannot write.
	if got := l.do(member, strings.Split(member, ".")[2], "POST", "/api/v1/admin/topics/maps", mapBody(l.acmeTeam, "Mine", "signals")); got.Code != 403 {
		t.Fatal("a member created a map", got.Code)
	}

	// --- 6. The explorer: the topic term on this engine. ---
	traces := func(cookie, q string) (int, int) {
		var out struct {
			Traces []json.RawMessage `json:"data"`
		}
		got := adminGet(l.s, "/api/v1/admin/traces?limit=200&q="+url.QueryEscape(q), cookie)
		_ = json.Unmarshal(got.Body.Bytes(), &out)
		return got.Code, len(out.Traces)
	}
	if analyticsStore {
		l.runNow()
	}
	exportName, exportCount := "", 0
	for _, tp := range intent.Topics {
		if tp.ID == exportTopic {
			exportName, exportCount = tp.Name, tp.MemberCount
		}
	}
	for q, want := range map[string]int{
		`topic.intent:"` + exportName + `"`:           exportCount,
		`topic.id:` + exportTopic:                     exportCount,
		`topic.intent:outlier`:                        intent.Counts.Outliers,
		`topic.intent:* topic.sentiment:none`:         32,
		`topic.sentiment:"Negative" topic.issues:*`:   l.count(`SELECT count(*) FROM gateway_topic_assignments a JOIN gateway_topics t ON t.id=a.topic_id JOIN gateway_topic_assignments i ON i.map_id=a.map_id AND i.unit_id=a.unit_id AND i.facet='issues' AND i.topic_id<>'' WHERE a.map_id=$1 AND t.label='Negative'`, acmeMap.ID),
		`topic.intent:none topic.sentiment:"Neutral"`: 0,
		`topic.intent:"No Such Topic"`:                0,
	} {
		code, n := traces(l.acmeUser, q)
		if want > 200 {
			want = 200
		}
		if code != 200 || n != want {
			t.Fatalf("%s: %d traces (HTTP %d), want %d", q, n, code, want)
		}
	}
	// Globex resolves the same name to its own topic, never Acme's; an
	// Acme topic ID names nothing for it.
	if code, n := traces(l.globexUser, `topic.id:`+exportTopic); code != 200 || n != 0 {
		t.Fatal("another organization filtered by an Acme topic", code, n)
	}
	// Per-topic spend equals the sum of the valued usage of its units, and
	// p95 the explorer's for the same filter.
	set, err := evalsHost(l.s).ResolveTopicTermIn(ctx, querylang.TopicTerm{Mode: querylang.TopicID, Value: exportTopic}, store.TopicReadVisibility([]string{l.acmeTeam}, ""))
	if err != nil {
		t.Fatal(err)
	}
	stats, err := evalsHost(l.s).ExplorerStats(ctx, store.TraceQuery{Scope: store.TraceScopeTraces, Teams: []string{l.acmeTeam}, From: time.Now().AddDate(0, 0, -7), To: time.Now().Add(time.Minute), Expr: set})
	if err != nil {
		t.Fatal(err)
	}
	var adminIntent topicsList
	l.get(l.admin, "/api/v1/admin/topics/maps/"+acmeMap.ID+"/topics?facet=intent", &adminIntent)
	for _, tp := range adminIntent.Topics {
		if tp.ID != exportTopic {
			continue
		}
		var unitCost string
		_ = l.sql.QueryRow(ctx, `SELECT sum(v.amount_usd)::text FROM gateway_topic_assignments a JOIN gateway_usage_events e ON e.trace_id=a.unit_id AND e.team=a.team_id JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE a.topic_id=$1`, exportTopic).Scan(&unitCost)
		if tp.Metrics == nil || tp.Metrics.CostUSD == nil || !sameDecimal(strings.TrimRight(*tp.Metrics.CostUSD, "0"), strings.TrimRight(unitCost, "0")) {
			t.Fatalf("topic cost %v, units' valued usage %s", tp.Metrics, unitCost)
		}
		if stats.Rows != tp.Metrics.Units || stats.DurationP95US != tp.Metrics.DurationP95US {
			t.Fatalf("explorer %+v, topic %+v", stats, tp.Metrics)
		}
	}

	// --- 7. Online assignment: a later unit joins without a refit. ---
	fits := l.count(`SELECT count(*) FROM gateway_topic_runs WHERE map_id=$1`, acmeMap.ID)
	// A unit retried after the setup fit was placed online already.
	online := l.count(`SELECT count(*) FROM gateway_topic_assignments WHERE map_id=$1 AND facet='intent' AND origin='online'`, acmeMap.ID)
	late := l.ask(testToken, "Could you export the complete order history for me (ref 9001)")
	odd := l.ask(testToken, "kk91 completely different zz77 words pp55 here mm33")
	var lateTrace, oddTrace string
	l.waitFor("the late traces", func() bool {
		var err1, err2 error
		lateTrace, _, _, err1 = evalsHost(l.s).TraceOfRequest(ctx, late, []string{l.acmeTeam})
		oddTrace, _, _, err2 = evalsHost(l.s).TraceOfRequest(ctx, odd, []string{l.acmeTeam})
		return err1 == nil && err2 == nil
	})
	time.Sleep(1200 * time.Millisecond)
	l.work("the online assignment", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_assignments WHERE map_id=$1 AND facet='intent' AND origin='online'`, acmeMap.ID) == online+2
	})
	if n := l.count(`SELECT count(*) FROM gateway_topic_runs WHERE map_id=$1`, acmeMap.ID); n != fits {
		t.Fatal("an online assignment ran a fit", n, fits)
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_assignments WHERE map_id=$1 AND facet='intent' AND unit_id=$2 AND topic_id=$3 AND origin='online' AND x IS NULL AND distance IS NOT NULL`, acmeMap.ID, lateTrace, exportTopic); n != 1 {
		t.Fatal("the late export request is not in the export topic")
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_assignments WHERE map_id=$1 AND facet='intent' AND unit_id=$2 AND topic_id=''`, acmeMap.ID, oddTrace); n != 1 {
		t.Fatal("the unrelated late request is not an outlier")
	}
	if n := l.count(`SELECT member_count FROM gateway_topics WHERE id=$1`, exportTopic); n != exportCount+1 {
		t.Fatal("the topic's count after an online assignment", n, exportCount)
	}
	if analyticsStore {
		l.runNow()
	}
	if code, n := traces(l.acmeUser, `topic.id:`+exportTopic); code != 200 || n != exportCount+1 {
		t.Fatal("the explorer after an online assignment", code, n)
	}
	var chips struct {
		Topics []store.UnitTopic `json:"topics"`
	}
	if code := l.get(l.acmeUser, "/api/v1/admin/topics/units?team="+l.acmeTeam+"&unit="+lateTrace, &chips); code != 200 || len(chips.Topics) != 4 {
		t.Fatalf("unit topics %d %+v", code, chips.Topics)
	}
	if l.get(l.globexUser, "/api/v1/admin/topics/units?team="+l.acmeTeam+"&unit="+lateTrace, &chips); len(chips.Topics) != 0 {
		t.Fatal("another organization read a unit's topics")
	}

	// --- 8. Rename and pin, then a refit: identity and names survive. ---
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PATCH", "/api/v1/admin/topics/"+exportTopic, `{"name":"Data Exports"}`); got.Code != 200 || !strings.Contains(got.Body.String(), `"name_pinned":true`) {
		t.Fatal("rename", got.Code, got.Body.String())
	}
	before := map[string]string{}
	for _, tp := range intent.Topics {
		before[tp.ID] = tp.Name
	}
	namings := l.up.namings
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps/"+acmeMap.ID+"/refresh", `{}`); got.Code != 202 {
		t.Fatal("refresh", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps/"+acmeMap.ID+"/refresh", `{}`); got.Code != 429 {
		t.Fatal("a second refresh inside the cooldown", got.Code)
	}
	l.work("the refresh", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_runs WHERE map_id=$1 AND kind='refresh' AND status='succeeded'`, acmeMap.ID) == 1
	})
	var after topicsList
	l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+acmeMap.ID+"/topics?facet=intent", &after)
	if len(after.Topics) != len(intent.Topics) {
		t.Fatal("topics after the refit", len(after.Topics))
	}
	for _, tp := range after.Topics {
		want, kept := before[tp.ID]
		if tp.ID == exportTopic {
			want = "Data Exports"
		}
		if !kept || tp.Name != want {
			t.Fatalf("after the refit topic %s is %q, was %q (kept %v)", tp.ID, tp.Name, want, kept)
		}
	}
	if l.up.namings != namings {
		t.Fatal("unchanged topics were named again", l.up.namings-namings)
	}
	if n := l.count(`SELECT count(*) FROM gateway_topics WHERE map_id=$1 AND retired_at IS NOT NULL`, acmeMap.ID); n != 0 {
		t.Fatal("a refit of unchanged members retired a topic", n)
	}
	// The scatter: the fit cohort has coordinates, in range.
	var points struct {
		Points []struct {
			X, Y    float32
			TopicID string `json:"topic_id"`
		} `json:"points"`
	}
	if code := l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+acmeMap.ID+"/points?facet=intent", &points); code != 200 || len(points.Points) != 305 {
		t.Fatal("points", code, len(points.Points))
	}
	for _, p := range points.Points {
		if p.X < -1.001 || p.X > 1.001 || p.Y < -1.001 || p.Y > 1.001 {
			t.Fatal("a point outside the plane", p)
		}
	}

	// --- 9. The budget: the organization's maps pause, one alert, no call. ---
	zero := 0.0000001
	editLiveConfig(l.s, func(c *config.Config) { c.Topics.BudgetUSDPerDay = &zero })
	l.ask(testToken, "Reset the password of my account (ref 9100)")
	time.Sleep(1300 * time.Millisecond)
	calls := l.up.summaries
	l.work("the budget pause", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_maps WHERE status='paused_budget'`) == 2
	})
	for i := 0; i < 3; i++ {
		l.runNow()
	}
	if l.up.summaries != calls {
		t.Fatal("a helper call after the budget was reached", l.up.summaries-calls)
	}
	if n := l.count(`SELECT count(*) FROM gateway_alerts WHERE source='topics' AND rule_id='topics:budget' AND team_id=$1`, l.acmeTeam); n != 1 {
		t.Fatal("budget alerts of Acme", n)
	}
	// Reads keep working; resuming is explicit.
	if code := l.get(l.acmeUser, "/api/v1/admin/topics/maps/"+acmeMap.ID+"/topics?facet=intent", nil); code != 200 {
		t.Fatal("reads while paused", code)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Topics.BudgetUSDPerDay = nil })
	l.runNow()
	if n := l.count(`SELECT count(*) FROM gateway_topic_maps WHERE status='paused_budget'`); n != 2 {
		t.Fatal("a map resumed by itself", n)
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "PATCH", "/api/v1/admin/topics/maps/"+acmeMap.ID, `{"status":"active"}`); got.Code != 200 {
		t.Fatal("resume", got.Code, got.Body.String())
	}
	l.work("the resumed map", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1 AND state='pending'`, acmeMap.ID) == 0 && l.up.summaries == calls+1
	})

	// --- 10. No content capture: no summary, no call; Signals still. ---
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit"],"max_bytes":8192}`); got.Code != 200 {
		t.Fatal("policy", got.Code, got.Body.String())
	}
	l.s.contentCache.invalidate()
	uncaptured := l.ask(testToken, "Please export my orders from last quarter to CSV (ref 9200)")
	var uncapturedTrace string
	l.waitFor("the uncaptured trace", func() bool {
		var err error
		uncapturedTrace, _, _, err = evalsHost(l.s).TraceOfRequest(ctx, uncaptured, []string{l.acmeTeam})
		return err == nil
	})
	time.Sleep(1300 * time.Millisecond)
	calls = l.up.summaries
	l.work("the uncaptured unit", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_units WHERE map_id=$1 AND unit_id=$2 AND state='done' AND reason='content_not_captured'`, acmeMap.ID, uncapturedTrace) == 1
	})
	if l.up.summaries != calls {
		t.Fatal("a unit with no captured content reached the summary model")
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_summaries WHERE unit_id=$1 AND facet='intent' AND state='content_not_captured' AND ciphertext IS NULL`, uncapturedTrace); n != 1 {
		t.Fatal("the uncaptured unit's intent row", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_topic_assignments a JOIN gateway_topics t ON t.id=a.topic_id WHERE a.unit_id=$1 AND a.facet='signals' AND t.name='Clean'`, uncapturedTrace); n != 1 {
		t.Fatal("Signals for a unit with no content", n)
	}

	// --- 11. A provider refusal pauses the map; a person resumes it. ---
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit","evaluation"],"max_bytes":8192}`); got.Code != 200 {
		t.Fatal("policy", got.Code)
	}
	l.s.contentCache.invalidate()
	l.ask(testToken, "Cancel my account and delete the workspace (ref 9300)")
	time.Sleep(1300 * time.Millisecond)
	l.up.failing.Store(true)
	l.work("the provider pause", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_maps WHERE id=$1 AND status='paused_provider'`, acmeMap.ID) == 1
	})
	l.up.failing.Store(false)

	// --- 12. Deleting a map removes its topics; summaries stay for reuse. ---
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "DELETE", "/api/v1/admin/topics/maps/"+acmeMap.ID, ``); got.Code != 204 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT (SELECT count(*) FROM gateway_topics WHERE map_id=$1)+(SELECT count(*) FROM gateway_topic_assignments WHERE map_id=$1)+(SELECT count(*) FROM gateway_topic_units WHERE map_id=$1)`, acmeMap.ID); n != 0 {
		t.Fatal("rows of a deleted map", n)
	}
	// A second map of the team reuses the stored summaries: no new call.
	calls = l.up.summaries
	var again topicMapView
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/topics/maps", mapBody(l.acmeTeam, "Again", "intent")); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &again) != nil {
		t.Fatal("create again", got.Code, got.Body.String())
	}
	l.work("the second map", func() bool {
		return l.count(`SELECT count(*) FROM gateway_topic_maps WHERE id=$1 AND last_fit_at IS NOT NULL`, again.ID) == 1
	})
	if l.up.summaries-calls > 2 {
		t.Fatal("a second map paid again for stored summaries", l.up.summaries-calls)
	}
}
