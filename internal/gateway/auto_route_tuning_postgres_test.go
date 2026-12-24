package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

type tuningReport struct {
	Strategy string `json:"strategy"`
	Sample   struct {
		Records, Read, Unreadable int
		Truncated                 bool
	} `json:"sample"`
	Summary     map[string]int     `json:"summary"`
	Suggestions []tuningSuggestion `json:"suggestions"`
	Replayed    int                `json:"replayed"`
	Moved       int                `json:"moved"`
	Agrees      int                `json:"agrees_with_log"`
	Moves       []tuningMove       `json:"moves"`
	Cost        struct {
		Before   float64 `json:"before_usd"`
		After    float64 `json:"after_usd"`
		Delta    float64 `json:"delta_usd"`
		Priced   int     `json:"priced_requests"`
		Unpriced int     `json:"unpriced_requests"`
	} `json:"cost"`
	Notes struct {
		NotCalled   int      `json:"classifier_not_called"`
		NotEmbedded int      `json:"prompts_not_embedded"`
		Utterances  []string `json:"utterances_not_embedded"`
	} `json:"notes"`
}

// TestAutoRouteTuningPostgres runs both tuning reads on real captures of
// two organizations: a complexity router whose classifier answered, then a
// semantic one. It checks that the replay calls no provider, that the cost
// comes from the logged tokens at the configured prices, that each read is
// audited, and that a reader's sample never holds another organization's
// requests.
func TestAutoRouteTuningPostgres(t *testing.T) {
	var chats, judges, embeddings atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string `json:"model"`
			Input    []string
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		last := ""
		if n := len(body.Messages); n > 0 {
			last = body.Messages[n-1].Content
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/embeddings"):
			embeddings.Add(1)
			// One axis per topic: a prompt about invoices is close to
			// the billing example, one about refunds half way.
			rows := []string{}
			for i, text := range body.Input {
				vector := "[0,1]"
				switch {
				case strings.Contains(text, "invoice"):
					vector = "[1,0]"
				case strings.Contains(text, "refund"):
					vector = "[0.7,0.714]"
				}
				rows = append(rows, fmt.Sprintf(`{"index":%d,"embedding":%s}`, i, vector))
			}
			_, _ = w.Write([]byte(`{"data":[` + strings.Join(rows, ",") + `],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
		case body.Model == "judge-upstream":
			judges.Add(1)
			tier := "simple"
			if strings.Contains(last, "zorblat") || strings.Contains(last, "wibblefrob") {
				tier = "complex"
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"tier\":\"` + tier + `\"}"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		default:
			chats.Add(1)
			_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`))
		}
	}))
	t.Cleanup(upstream.Close)
	l := newTenantLab(t, upstream.URL)
	t.Setenv("TUNING_CONTENT_KEY", strings.Repeat("5a", 32))
	rate := 1.0
	var provider, small string
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		c.Storage.ContentEncryptionKeyEnv = "TUNING_CONTENT_KEY"
		for _, flag := range []string{"content_capture", "auto_routing", "auto_route_tuning", "embeddings", "manual_price_catalog"} {
			c.Features[flag] = true
		}
		for _, team := range []string{l.acmeTeam, l.globTeam} {
			c.ContentCapture.Policies = append(c.ContentCapture.Policies, config.ContentCapturePolicy{Team: team, Capture: "both", SampleRate: &rate, RetentionDays: 7, MaxBytes: 65536})
		}
		provider, small = c.Models[0].Targets[0].Provider, c.Models[0].Targets[0].Model
		plain := func(id, model string, capabilities ...string) config.Model {
			return config.Model{ID: id, Capabilities: capabilities, Targets: []config.Target{{Provider: provider, Model: model}}}
		}
		c.Models = append(c.Models, plain("big", "big-upstream", "chat"), plain("judge", "judge-upstream", "chat"), plain("embed", "embed-upstream", "embeddings"),
			config.Model{ID: "smart", AutoRoute: &config.AutoRoute{Strategy: "complexity", Default: "public", Tiers: map[string]string{"simple": "public", "complex": "big"}, Classifier: &config.ComplexityClassifier{Mode: "model", Model: "judge"}}},
			config.Model{ID: "topics", AutoRoute: &config.AutoRoute{EmbeddingModel: "embed", Default: "public", Routes: []config.AutoRouteRoute{{Name: "billing", Target: "big", Threshold: 0.9, Utterances: []string{"where is my invoice"}}}}})
		for i := range c.Keys {
			c.Keys[i].AllowedModels = []string{"*"}
		}
		// The shared fixture already prices the small model; this test sets its own rate.
		c.PriceBook = slices.DeleteFunc(c.PriceBook, func(p config.ManualPrice) bool {
			return p.ProviderID == provider && (p.ModelID == small || p.ModelID == "big-upstream")
		})
		c.PriceBook = append(c.PriceBook,
			config.ManualPrice{ProviderID: provider, ModelID: small, InputPerMillion: "1", OutputPerMillion: "2", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"},
			config.ManualPrice{ProviderID: provider, ModelID: "big-upstream", InputPerMillion: "10", OutputPerMillion: "20", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"})
		addTestTextPrices(c, provider, "judge-upstream", "embed-upstream")
	})
	n := 0
	chat := func(token, model, text string) {
		t.Helper()
		n++
		if w := l.send(token, "POST", "/v1/chat/completions", fmt.Sprintf("tune-%s-%d", model, n), `{"model":"`+model+`","messages":[{"role":"user","content":"`+text+`"}]}`); w.Code != 200 {
			t.Fatal(text, w.Code, w.Body.String())
		}
	}
	for _, text := range []string{"what about zorblat today", "zorblat status please", "is zorblat down", "status of lunch please", "what about lunch today", "the weather in portugal"} {
		chat(testToken, "smart", text)
	}
	for _, text := range []string{"restart wibblefrob now", "wibblefrob logs again", "why wibblefrob fails"} {
		chat(globexToken, "smart", text)
	}
	tune := func(cookie, csrf, action, body string) (int, tuningReport, string) {
		t.Helper()
		w := l.do(cookie, csrf, "POST", "/api/admin/auto-routes/tuning/"+action, body)
		var out tuningReport
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.String()
	}
	audits := func() int {
		return l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.route_tuning'`)
	}

	// The records keep the request as received, for audit. The shared
	// administrator session reads no received copy: the sample is counted
	// and none of it is read.
	code, got, raw := tune(l.admin, l.csrf, "suggest", `{"model":"smart"}`)
	if code != 200 || got.Sample.Records != 9 || got.Sample.Read != 0 || got.Sample.Unreadable != 9 || len(got.Suggestions) != 0 {
		t.Fatal("a session without the received view read prompts", code, raw)
	}
	// A named administrator another named administrator gave content:read.
	readerID, secret := l.user(`{"name":"Tuning reader","role":"admin"}`)
	reader, readerCSRF := l.login(secret)
	_, secret = l.user(`{"name":"Tuning granter","role":"admin"}`)
	granter, granterCSRF := l.login(secret)
	if w := l.do(granter, granterCSRF, "PUT", "/api/admin/content-capture/readers/"+readerID, `{"all_teams":true}`); w.Code != 200 {
		t.Fatal("grant", w.Code, w.Body.String())
	}
	l.exec(`DELETE FROM gateway_control_audit WHERE action='content_capture.route_tuning'`)

	// Suggest, as that administrator: both organizations' requests.
	callsBefore := chats.Load() + judges.Load() + embeddings.Load()
	code, got, raw = tune(reader, readerCSRF, "suggest", `{"model":"smart"}`)
	if code != 200 || got.Strategy != "complexity" || got.Sample.Records != 9 || got.Sample.Read != 9 || got.Summary["classifier_decided"] != 9 || got.Summary["different_tier"] != 6 {
		t.Fatal("suggest", code, raw)
	}
	words := map[string]string{}
	for _, s := range got.Suggestions {
		words[s.Keyword] = s.Tier
		if s.Kind != "keyword_rule" || s.Reason != "different_tier" || s.Requests != 3 || s.Precision != 1 {
			t.Fatal("suggestion", raw)
		}
	}
	if len(words) != 2 || words["zorblat"] != "complex" || words["wibblefrob"] != "complex" {
		t.Fatal("suggestions", raw)
	}
	if chats.Load()+judges.Load()+embeddings.Load() != callsBefore || audits() != 1 {
		t.Fatal("a complexity suggest run called a provider or was not audited once", audits())
	}
	// A suggested keyword is a word of the requests behind it: each of the
	// six records is audited as read, by name, once.
	disclosed := func() int {
		return l.count(`SELECT count(DISTINCT target_id) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE 'capture:cc_% request:tune-smart-% view:received via:route_tuning'`)
	}
	if disclosed() != 6 {
		t.Fatal("the records behind the suggested keywords were not audited", disclosed())
	}
	// One request is not enough to back a suggestion; a complexity run
	// meters nothing, so it takes no team; one tuning read at a time.
	before := audits()
	for body, want := range map[string]int{`{"model":"smart","min_support":1}`: 400, `{"model":"smart","team":"` + l.acmeTeam + `"}`: 400} {
		if code, _, raw := tune(reader, readerCSRF, "suggest", body); code != want || audits() != before {
			t.Fatal("suggest accepted", body, code, raw)
		}
	}
	for body := range map[string]bool{`{"model":"smart","min_support":0}`: true, `{"model":"smart","min_support":51}`: true} {
		if code, _, raw := tune(reader, readerCSRF, "suggest", body); code != 400 || audits() != before {
			t.Fatal("suggest accepted", body, code, raw)
		}
	}
	// One read at a time per organization: a read of the sessions that
	// belong to none waits for its own kind only, never for another
	// organization's read.
	other, own := &sync.Mutex{}, &sync.Mutex{}
	l.s.tuningReads.Store(l.globex, other)
	other.Lock()
	if code, _, raw = tune(reader, readerCSRF, "suggest", `{"model":"smart"}`); code != 200 {
		t.Fatal("another organization's read made this one wait", code, raw)
	}
	other.Unlock()
	before = audits()
	l.s.tuningReads.Store("", own)
	own.Lock()
	code, _, raw = tune(reader, readerCSRF, "suggest", `{"model":"smart"}`)
	own.Unlock()
	if code != 429 || !strings.Contains(raw, "tuning_busy") || audits() != before {
		t.Fatal("a second tuning read ran beside the first", code, raw)
	}
	// The suggestion names a word, never a logged prompt, and the audit
	// row names the alias and the count, never a word.
	if strings.Contains(raw, "zorblat status please") || l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.route_tuning' AND target_id='teams:all alias:smart view:received+sent' AND version=9`) != 2 {
		t.Fatal("suggest leaked a prompt or its audit row is wrong", raw)
	}

	// Replay a draft that sends "portugal" to the complex tier: one request
	// moves from public to big, priced from its logged tokens. A rule that
	// repeats the classifier's recorded answer moves nothing.
	draft := `{"strategy":"complexity","default":"public","tiers":{"simple":"public","complex":"big"},"classifier":{"mode":"model","model":"judge"},"keyword_rules":[{"keywords":["portugal"],"tier":"complex"},{"keywords":["zorblat"],"tier":"complex"}]}`
	code, got, raw = tune(reader, readerCSRF, "replay", `{"model":"smart","draft":`+draft+`}`)
	if code != 200 || got.Replayed != 9 || got.Moved != 1 || got.Agrees != 9 || len(got.Moves) != 1 || got.Notes.NotCalled != 0 {
		t.Fatal("replay", code, raw)
	}
	move := got.Moves[0]
	if move.FromRoute != "simple" || move.FromTarget != "public" || move.ToRoute != "complex" || move.ToTarget != "big" || move.Requests != 1 || move.Priced != 1 || len(move.RequestIDs) != 1 || !strings.HasPrefix(move.RequestIDs[0], "tune-smart-") {
		t.Fatal("move", raw)
	}
	// 1000 input and 500 output tokens: 0.002 at public's price, 0.02 at
	// big's. Six requests were on big before, three on public.
	near := func(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }
	if !near(move.CostBeforeUSD, 0.002) || !near(move.CostAfterUSD, 0.02) || got.Cost.Priced != 9 || got.Cost.Unpriced != 0 || !near(got.Cost.Before, 6*0.02+3*0.002) || !near(got.Cost.Delta, 0.018) {
		t.Fatal("cost", raw)
	}
	if chats.Load()+judges.Load()+embeddings.Load() != callsBefore || audits() != 3 {
		t.Fatal("the replay called a provider or was not audited", audits())
	}
	// Without the classifier's recorded answers the replay says so
	// instead of guessing: the draft drops nothing, the log does.
	l.exec(`UPDATE gateway_usage_events SET auto_route_reason='complexity' WHERE auto_route='smart'`)
	if code, got, raw = tune(reader, readerCSRF, "replay", `{"model":"smart","draft":`+draft+`}`); code != 200 || got.Notes.NotCalled != 5 {
		// Nine requests, four of them now decided by a keyword rule.
		t.Fatal("classifier_not_called", code, raw)
	}
	l.exec(`UPDATE gateway_usage_events SET auto_route_reason='classifier' WHERE auto_route='smart'`)

	// A draft is checked as a save would check it, and must keep the
	// strategy; the suggest and replay parameters do not mix.
	for body, want := range map[string]int{
		`{"model":"smart","draft":{"strategy":"complexity","default":"nope","tiers":{"simple":"public"}}}`: 422,
		`{"model":"smart","draft":{"default":"public","embedding_model":"embed","routes":[]}}`:             422,
		`{"model":"smart"}`:                        400,
		`{"model":"smart","limit":501}`:            400,
		`{"model":"public","draft":` + draft + `}`: 404,
		`{"model":"smart","from":"2026-01-01T00:00:00Z","to":"2026-03-01T00:00:00Z","draft":` + draft + `}`: 400,
	} {
		if code, _, raw := tune(reader, readerCSRF, "replay", body); code != want {
			t.Fatal("replay accepted", body, code, raw)
		}
	}
	if code, _, raw := tune(reader, readerCSRF, "suggest", `{"model":"smart","draft":`+draft+`}`); code != 400 {
		t.Fatal("suggest took a draft", code, raw)
	}

	// The organization boundary, at the read itself: a reader of the Acme
	// team gets Acme's six requests and none of Globex's, and the reverse.
	window := func(teams ...string) []store.AutoRouteSample {
		t.Helper()
		filter := store.ContentCaptureFilter{Teams: teams, Limit: 100}
		rows, truncated, err := l.db.AutoRouteTuningSample(store.WithAuditActor(context.Background(), "test"), filter, "smart", []string{"smart", "public", "big"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), "sent", "tune-scope")
		if err != nil || truncated {
			t.Fatal(err, truncated)
		}
		// The listing carries no content; an envelope is read by ID
		// within the same scope, and not outside it.
		for _, row := range rows {
			if row.Capture.Ciphertext != nil || row.Capture.WrappedKey != nil {
				t.Fatal("the listing returned an envelope")
			}
			if _, sealed, found, err := l.db.AutoRouteTuningEnvelope(context.Background(), filter, row.Capture.ID); err != nil || !found || len(sealed) == 0 {
				t.Fatal("envelope of a listed record", found, err)
			}
			if _, _, found, _ := l.db.AutoRouteTuningEnvelope(context.Background(), store.ContentCaptureFilter{Teams: []string{"team_of_nobody"}}, row.Capture.ID); found {
				t.Fatal("an envelope was read outside the reader's teams")
			}
		}
		return rows
	}
	acme, globex := window(l.acmeTeam), window(l.globTeam)
	if len(acme) != 6 || len(globex) != 3 || len(window()) != 0 || len(window("org:"+l.acme)) != 6 {
		t.Fatal("scope", len(acme), len(globex), len(window()), len(window("org:"+l.acme)))
	}
	for _, row := range acme {
		if row.Capture.TeamID != l.acmeTeam || row.Choice == "" || row.Reason != "classifier" || row.InputTokens == nil || *row.InputTokens != 1000 {
			t.Fatalf("acme row: %+v", row)
		}
	}
	for _, row := range globex {
		if row.Capture.TeamID != l.globTeam {
			t.Fatal("a Globex reader read another organization's request")
		}
	}
	// A team administrator does not manage models: the route refuses it
	// before any record is read.
	before = audits()
	if code, _, raw := tune(l.acmeUser, l.acmeUserCSRF, "suggest", `{"model":"smart"}`); code != 403 || audits() != before {
		t.Fatal("team administrator", code, raw)
	}

	// Flags: each of the three gates the read on its own.
	for _, flag := range []string{"auto_route_tuning", "content_capture", "auto_routing"} {
		editLiveConfig(l.s, func(c *config.Config) { c.Features[flag] = false })
		if code, _, raw := tune(reader, readerCSRF, "suggest", `{"model":"smart"}`); code != 404 || !strings.Contains(raw, "feature_disabled") {
			t.Fatal(flag, "off", code, raw)
		}
		editLiveConfig(l.s, func(c *config.Config) { c.Features[flag] = true })
	}

	// Semantic: three requests about refunds fall to the default just
	// under the billing route's bar; one about invoices matches.
	for _, text := range []string{"refund for order 1", "refund for order 2", "refund for order 3", "invoice copy please", "tell me a joke"} {
		chat(testToken, "topics", text)
	}
	embedded := embeddings.Load()
	// The embeddings are metered to a team: one that does not exist is
	// refused before a record is read or a call is made.
	before = audits()
	if code, _, raw := tune(reader, readerCSRF, "suggest", `{"model":"topics","team":"team_that_does_not_exist"}`); code != 403 || !strings.Contains(raw, "team_forbidden") || audits() != before || embeddings.Load() != embedded {
		t.Fatal("embeddings metered to an unknown team", code, raw)
	}
	code, got, raw = tune(reader, readerCSRF, "suggest", `{"model":"topics","team":"`+l.acmeTeam+`","margin":0.25}`)
	if code != 200 || got.Strategy != "semantic" || got.Sample.Read != 5 || got.Summary["matched"] != 1 || got.Summary["near_miss"] != 3 || got.Summary["agrees_with_log"] != 5 || len(got.Suggestions) != 1 {
		t.Fatal("semantic suggest", code, raw)
	}
	suggestion := got.Suggestions[0]
	if suggestion.Kind != "utterance" || suggestion.Route != "billing" || suggestion.Requests != 3 || !strings.HasPrefix(suggestion.Text, "refund for order") || suggestion.Threshold != 0.9 {
		t.Fatal("semantic suggestion", raw)
	}
	if embeddings.Load() == embedded {
		t.Fatal("the sample was not embedded")
	}
	// The suggested example is one request's prompt: its record's read is
	// audited by name, with the copy that was read.
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id LIKE 'capture:cc_% request:tune-topics-% team:` + l.acmeTeam + ` view:received via:route_tuning'`); n != 1 {
		t.Fatal("the disclosed prompt was not audited as a read of its record", n)
	}
	// The replay scores the draft from the vectors of that run: accepting
	// the suggestion moves the three refund requests, with no call.
	callsBefore = chats.Load() + judges.Load() + embeddings.Load()
	text, _ := json.Marshal(suggestion.Text)
	semantic := `{"embedding_model":"embed","default":"public","routes":[{"name":"billing","target":"big","threshold":0.9,"utterances":["where is my invoice",` + string(text) + `,"a brand new example"]}]}`
	code, got, raw = tune(reader, readerCSRF, "replay", `{"model":"topics","draft":`+semantic+`}`)
	if code != 200 || got.Replayed != 5 || got.Moved != 3 || got.Agrees != 5 || len(got.Moves) != 1 || got.Moves[0].ToRoute != "billing" || got.Moves[0].ToTarget != "big" || !near(got.Cost.Delta, 3*0.018) {
		t.Fatal("semantic replay", code, raw)
	}
	// An example nobody embedded yet is named and left out, not embedded.
	if len(got.Notes.Utterances) != 1 || got.Notes.Utterances[0] != "a brand new example" || got.Notes.NotEmbedded != 0 || chats.Load()+judges.Load()+embeddings.Load() != callsBefore {
		t.Fatal("the semantic replay called a provider", raw)
	}
	// The vectors are the reader's own: another administrator's replay
	// finds none, so which examples "have a vector" tells it nothing about
	// what the first reader's sample held. It is refused before any record
	// is read.
	before = audits()
	if code, _, raw := tune(granter, granterCSRF, "replay", `{"model":"topics","draft":`+semantic+`}`); code != 409 || !strings.Contains(raw, "tuning_vectors_missing") || audits() != before {
		t.Fatal("another reader used the first reader's vectors", code, raw)
	}
	// A window of one request holds more: the answer says so and the audit
	// row counts the one record that was read.
	if code, got, raw = tune(reader, readerCSRF, "replay", `{"model":"topics","limit":1,"draft":`+semantic+`}`); code != 200 || !got.Sample.Truncated || got.Sample.Records != 1 || l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.route_tuning' AND target_id LIKE '% alias:topics %' AND version=1`) != 1 {
		t.Fatal("a truncated read", code, raw)
	}
	// On a replica that holds no vectors of a suggest run the replay is
	// refused, with what to do, and calls nothing.
	l.s.tuningVectors.mu.Lock()
	l.s.tuningVectors.items, l.s.tuningVectors.order, l.s.tuningVectors.floats = nil, nil, 0
	l.s.tuningVectors.mu.Unlock()
	if code, _, raw = tune(reader, readerCSRF, "replay", `{"model":"topics","draft":`+semantic+`}`); code != 409 || !strings.Contains(raw, "run suggest again") || chats.Load()+judges.Load()+embeddings.Load() != callsBefore {
		t.Fatal("replay without vectors", code, raw)
	}
}
