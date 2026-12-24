package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// This is the pre-tags wire representation, deliberately independent of the
// production event type. Do not add new fields here during schema evolution.
type usageTagsLegacyEvent struct {
	At           time.Time `json:"at"`
	RequestID    string    `json:"request_id"`
	TraceID      string    `json:"trace_id"`
	Principal    string    `json:"principal"`
	KeyID        string    `json:"key_id"`
	Team         string    `json:"team"`
	Operation    string    `json:"operation"`
	Model        string    `json:"model"`
	Provider     string    `json:"provider"`
	Status       int       `json:"status"`
	DurationMS   int64     `json:"duration_ms"`
	InputTokens  *int64    `json:"input_tokens,omitempty"`
	OutputTokens *int64    `json:"output_tokens,omitempty"`
}

func legacyTaglessEvent(e store.UsageEvent) usageTagsLegacyEvent {
	return usageTagsLegacyEvent{e.At, e.RequestID, e.TraceID, e.Principal, e.KeyID, e.Team, e.Operation, e.Model, e.Provider, e.Status, e.DurationMS, e.InputTokens, e.OutputTokens}
}
func legacyTagsReviewHash(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func TestUsageTagsReviewLegacyReceiptAndValuationFingerprintsRemainIdempotentWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	e := valuationEvent("platform")
	e.DurationMS = 42
	receiptID := corekit.RandomHex(16)
	if err := db.BeginDurableUsage(ctx, receiptID, e, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.FinalizeDurableUsage(ctx, receiptID, e, nil, false); err != nil {
		t.Fatal(err)
	}
	legacyFinal := legacyTagsReviewHash(t, struct {
		Event     usageTagsLegacyEvent
		Valuation *store.UsageValuation
		Uncertain bool
	}{legacyTaglessEvent(e), nil, false})
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET final_fingerprint=$2 WHERE internal_event_id=$1`, receiptID, legacyFinal); err != nil {
		t.Fatal(err)
	}
	if err := db.FinalizeDurableUsage(ctx, receiptID, e, nil, false); err != nil {
		t.Fatalf("pre-tags finalized receipt no longer idempotent: %v", err)
	}
	v := store.EvaluateUsage(e, nil, "")
	eventID := corekit.RandomHex(16)
	if err := db.RecordValuedUsage(ctx, eventID, e, v); err != nil {
		t.Fatal(err)
	}
	legacyEventHash := legacyTagsReviewHash(t, struct {
		Event     usageTagsLegacyEvent
		Valuation store.UsageValuation
	}{legacyTaglessEvent(e), v})
	if _, err := conn.Exec(ctx, `UPDATE gateway_usage_events SET event_fingerprint=$2 WHERE internal_event_id=$1`, eventID, legacyEventHash); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordValuedUsage(ctx, eventID, e, v); err != nil {
		t.Fatalf("pre-tags valuation event no longer idempotent: %v", err)
	}
	var usageCount, receiptCount int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE internal_event_id=ANY($1::text[])`, []string{receiptID, eventID}).Scan(&usageCount); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_durable_usage WHERE internal_event_id=$1 AND state='completed'`, receiptID).Scan(&receiptCount); err != nil {
		t.Fatal(err)
	}
	if usageCount != 2 || receiptCount != 1 {
		t.Fatalf("legacy replay duplicated/changed state: events%d receipts%d", usageCount, receiptCount)
	}
}

func TestUsageTagsReviewAllStorePredicatesKeepFourWayANDAndTeamIsolationWithPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tags := map[string]string{"env": "retired-enum", "app": "web", "stage": "stable", "region": "br"}
	e := valuationEvent("platform")
	e.RequestID = "same-client-id"
	e.DurationMS = 42
	e.Tags = tags
	id := corekit.RandomHex(16)
	add := func(eventID string, event store.UsageEvent) {
		t.Helper()
		v := store.EvaluateUsage(event, valuationRate(), "")
		if err := db.BeginDurableUsage(ctx, eventID, event, nil); err != nil {
			t.Fatal(err)
		}
		if err := db.FinalizeDurableUsage(ctx, eventID, event, &v, false); err != nil {
			t.Fatal(err)
		}
	}
	add(id, e)
	foreign := e
	foreign.Team = "foreign"
	add(corekit.RandomHex(16), foreign)
	partial := e
	partial.Tags = map[string]string{"env": "retired-enum", "app": "web", "stage": "stable"}
	add(corekit.RandomHex(16), partial)
	older := e
	older.At = e.At.Add(-2 * time.Hour)
	add(corekit.RandomHex(16), older)
	legacy := e
	legacy.Tags = nil
	if err := db.Record(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	f := store.Filter{From: e.At.Add(-time.Hour), To: e.At.Add(time.Hour), Team: "platform", Principal: e.Principal, Model: e.Model, Provider: e.Provider, KeyID: e.KeyID, Operation: e.Operation, Tags: tags, TagDimension: "app"}
	summary, err := db.Summary(ctx, f)
	if err != nil || summary.Requests != 1 {
		t.Fatalf("summary leaked/ignored tags %+v %v", summary, err)
	}
	report, err := db.Analytics(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.Requests != 1 || len(report.Recent) != 1 || report.Recent[0].Team != "platform" || len(report.ByTag) != 1 || report.ByTag[0].Name != "web" || report.ByTag[0].Requests != 1 {
		t.Fatalf("analytics predicates differ %+v", report)
	}
	if err := db.AttachStatusBreakdown(ctx, f, &report); err != nil || len(report.ByStatus) != 1 || report.ByStatus[0].Requests != 1 {
		t.Fatalf("status predicate differs %+v %v", report.ByStatus, err)
	}
	logs, err := db.ListUsage(ctx, store.LogFilter{Filter: f, RequestID: e.RequestID, TraceID: e.TraceID, Status: "success", StatusCode: 200, Limit: 1})
	if err != nil || len(logs.Items) != 1 || logs.HasMore || logs.Items[0].Team != "platform" || logs.Items[0].Tags["region"] != "br" {
		t.Fatalf("logs SQL positions/predicates differ %+v %v", logs, err)
	}
	valuations, err := db.UsageValuations(ctx, f, 0, 1)
	if err != nil || valuations.Coverage.Events != 1 || valuations.Coverage.Known != 1 || len(valuations.Items) != 1 || valuations.Items[0].EventID != id || len(valuations.ByTag) != 1 || valuations.ByTag[0].Coverage.Events != 1 || valuations.KnownAmountUSD == nil || *valuations.KnownAmountUSD != "0.000175000000000000000000" {
		t.Fatalf("valuation tags changed historical amount/coverage %+v %v", valuations, err)
	}
	receipts, err := db.DurableUsage(ctx, store.DurableUsageFilter{Filter: f, State: "completed", RequestID: e.RequestID, InternalEventID: id, Limit: 1})
	if err != nil || receipts.Coverage.Events != 1 || len(receipts.Items) != 1 || receipts.Items[0].InternalEventID != id || receipts.Items[0].Tags["region"] != "br" {
		t.Fatalf("durable SQL positions/predicates differ %+v %v", receipts, err)
	}
	f.Tags = map[string]string{"env": "retired-enum", "app": "web", "stage": "stable", "region": "missing"}
	if result, err := db.UsageValuations(ctx, f, 0, 1); err != nil || result.Coverage.Events != 0 || result.KnownAmountUSD == nil || *result.KnownAmountUSD != "0" {
		t.Fatalf("empty tags filter did not report zero spend %+v %v", result, err)
	}
}

func TestUsageTagsReviewReceiptTagConflictCannotWinFinalizationRaceWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	e := valuationEvent("platform")
	e.Tags = map[string]string{"env": "prod"}
	id := corekit.RandomHex(16)
	if err := db.BeginDurableUsage(ctx, id, e, nil); err != nil {
		t.Fatal(err)
	}
	altered := e
	altered.Tags = map[string]string{"env": "dev"}
	var wg sync.WaitGroup
	var mu sync.Mutex
	accepted, rejected := 0, 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(changed bool) {
			defer wg.Done()
			event := e
			if changed {
				event = altered
			}
			err := db.FinalizeDurableUsage(ctx, id, event, nil, false)
			mu.Lock()
			defer mu.Unlock()
			if changed {
				if !errors.Is(err, store.ErrConflict) {
					t.Errorf("different tags finalized original receipt: %v", err)
				} else {
					rejected++
				}
			} else {
				if err != nil {
					t.Errorf("matching tags rejected: %v", err)
				} else {
					accepted++
				}
			}
		}(i%2 == 1)
	}
	wg.Wait()
	if accepted != 6 || rejected != 6 {
		t.Fatalf("race accepted%d rejected%d", accepted, rejected)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var count int
	var tag string
	if err := conn.QueryRow(ctx, `SELECT count(*),min(tags->>'env') FROM gateway_usage_events WHERE internal_event_id=$1`, id).Scan(&count, &tag); err != nil || count != 1 || tag != "prod" {
		t.Fatalf("receipt/event identity drift count%d tag%s err%v", count, tag, err)
	}
}

func TestUsageTagsReviewCacheHitKeepsIngressTagsAndRejectsBeforeReceiptWithPostgres(t *testing.T) {
	f := newRotationFixture(t)
	s := f.server
	c := s.config.Load()
	c.Features["usage_tags"] = true
	c.Features["durable_usage"] = true
	c.Features["exact_cache"] = true
	firstValue, secondValue := "private-analytics-label-97", "second-analytics-label-53"
	c.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"env": {firstValue, secondValue}}}
	c.Models[0].Capabilities = []string{"embeddings"}
	c.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "30s"}
	var logs bytes.Buffer
	s.log = slog.New(slog.NewJSONHandler(&logs, nil))
	calls := 0
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("X-Gateway-Tags") != "" {
			t.Error("client tags leaked upstream")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":1}}`)), ContentLength: -1}, nil
	})
	send := func(requestID string, headers []string, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(`{"model":"public","input":"same body"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Request-Id", requestID)
		r.Header.Set("X-Gateway-Cache", "allow")
		for _, header := range headers {
			r.Header.Add("X-Gateway-Tags", header)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	first := send("tag-review-first", []string{`{"env":"` + firstValue + `"}`}, testToken)
	second := send("tag-review-second", []string{`{"env":"` + secondValue + `"}`}, testToken)
	if first.Code != 200 || second.Code != 200 || first.Header().Get("X-Gateway-Cache") != "miss" || second.Header().Get("X-Gateway-Cache") != "hit" || calls != 1 {
		t.Fatalf("tags changed cache scope/cache missed: %d/%d calls%d headers%v", first.Code, second.Code, calls, second.Header())
	}
	firstReceipt, secondReceipt := first.Header().Get("X-Gateway-Usage-Receipt"), second.Header().Get("X-Gateway-Usage-Receipt")
	if firstReceipt == "" || secondReceipt == "" || firstReceipt == secondReceipt {
		t.Fatal("cache hit reused original durable identity")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, f.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, item := range []struct{ id, tag string }{{firstReceipt, firstValue}, {secondReceipt, secondValue}} {
		var receiptTag, eventTag string
		if err := conn.QueryRow(ctx, `SELECT d.tags->>'env',e.tags->>'env' FROM gateway_durable_usage d JOIN gateway_usage_events e ON e.internal_event_id=d.internal_event_id WHERE d.internal_event_id=$1`, item.id).Scan(&receiptTag, &eventTag); err != nil || receiptTag != item.tag || eventTag != item.tag {
			t.Fatalf("cached event inherited another request tags receipt%s event%s err%v", receiptTag, eventTag, err)
		}
	}
	for _, headers := range [][]string{{`{"env":"not-allowed"}`}, {`{"env":null}`}, {`{"env":"` + firstValue + `"}`, `{"env":"` + secondValue + `"}`}} {
		got := send("tag-review-invalid", headers, testToken)
		if got.Code != 400 || got.Header().Get("X-Gateway-Usage-Receipt") != "" || got.Header().Get("X-Gateway-Cache") != "" {
			t.Fatalf("invalid tags reached receipt/cache %d %v", got.Code, got.Header())
		}
	}
	if got := send("tag-review-denied", []string{`{"env":"` + firstValue + `"}`}, "invalid-client"); got.Code != 401 {
		t.Fatalf("tags granted access %d", got.Code)
	}
	c.Features["usage_tags"] = false
	if got := send("tag-review-off", []string{`{"env":"` + firstValue + `"}`}, testToken); got.Code != 404 || got.Header().Get("X-Gateway-Usage-Receipt") != "" {
		t.Fatalf("disabled tags silently accepted %d", got.Code)
	}
	var receipts int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_durable_usage`).Scan(&receipts); err != nil || receipts != 2 || calls != 1 {
		t.Fatalf("invalid request created acceptance/upstream: receipts%d calls%d err%v", receipts, calls, err)
	}
	if strings.Contains(logs.String(), firstValue) || strings.Contains(logs.String(), secondValue) || strings.Contains(logs.String(), "X-Gateway-Tags") {
		t.Fatal("tags leaked into structured logs")
	}
}
