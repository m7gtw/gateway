package gateway

import (
	"context"
	"errors"
	"io"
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

func TestDurableTerminalDetectorIndependentOfTokenReports(t *testing.T) {
	for profile, body := range map[string]string{
		"chat":             "data: {\"choices\":[]}\n\ndata: [DONE]\n\n",
		"messages":         "data: {\"type\":\"message_stop\"}\n\n",
		"responses":        "data: {\"type\":\"response.completed\"}\n\n",
		"generate_content": "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\"}]}\n\n",
	} {
		for _, ending := range []string{"\n", "\r\n", "\r"} {
			t.Run(profile+ending, func(t *testing.T) {
				d := durableStreamTerminal{profile: profile}
				text := "\xef\xbb\xbf" + strings.ReplaceAll(body, "\n", ending)
				for _, b := range []byte(text) {
					d.write([]byte{b})
				}
				if !d.complete() {
					t.Fatal("terminal without any usage counters was lost")
				}
			})
		}
	}
	for name, body := range map[string]string{"missing": "data: {}\n\n", "partial": "data: [DONE]\n", "too_large": "data: " + strings.Repeat("x", (64<<10)+1) + "\n\n"} {
		t.Run(name, func(t *testing.T) {
			d := durableStreamTerminal{profile: "chat"}
			d.write([]byte(body))
			if d.complete() {
				t.Fatal("incomplete terminal accepted")
			}
		})
	}
	gemini := durableStreamTerminal{profile: "generate_content"}
	gemini.write([]byte("data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\"},{\"index\":1}]}\n\n"))
	if gemini.complete() {
		t.Fatal("unfinished candidate treated complete")
	}
}

func TestDurableBodyCopiesAndObservesWithoutTokenExtraction(t *testing.T) {
	s := fixture(t)
	for _, stream := range []bool{false, true} {
		u := &usageState{durable: &durableReceipt{requestContext: context.Background()}}
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
		text := "metadata-free-response"
		if stream {
			text = "data: [DONE]\n\n"
		}
		response := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(text))}
		s.observeDurableResponse(r, response, "chat", stream)
		b, err := io.ReadAll(response.Body)
		if err != nil || string(b) != text {
			t.Fatal("body was changed")
		}
		_ = response.Body.Close()
		if !u.durable.responseEnded || u.durable.uncertain || u.inputTokens != nil || u.outputTokens != nil {
			t.Fatalf("observation changed measurement %+v", u)
		}
	}
	u := &usageState{durable: &durableReceipt{requestContext: context.Background()}}
	r := httptest.NewRequest("GET", "/", nil).WithContext(context.WithValue(context.Background(), usageContextKey{}, u))
	response := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("truncated"))}
	s.observeDurableResponse(r, response, "chat", false)
	_ = response.Body.Close()
	if !u.durable.uncertain {
		t.Fatal("early close was presented complete")
	}
}

func TestDurableUsageAtomicFinalizeAndRecoveryPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	e := valuationEvent("platform")
	e.RequestID = "same-client-request-id"
	e.DurationMS = 42
	id := corekit.RandomHex(16)
	if err := db.BeginDurableUsage(ctx, id, e); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginDurableUsage(ctx, id, e); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate acceptance=%v", err)
	}
	// Failed finalization must leave both the receipt and analytics untouched.
	invalid := store.UsageValuation{State: "invalid", Reason: "synthetic"}
	if err := db.FinalizeDurableUsage(ctx, id, e, &invalid, false); err == nil {
		t.Fatal("invalid valuation committed")
	}
	f := store.DurableUsageFilter{Filter: store.Filter{From: e.At.Add(-time.Hour), To: e.At.Add(time.Hour), Team: "platform"}, Limit: 50}
	pending, err := db.DurableUsage(ctx, f)
	if err != nil || pending.Coverage.Pending != 1 || pending.Items[0].Status != nil {
		t.Fatalf("receipt=%+v %v", pending, err)
	}
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial usage insert=%d %v", count, err)
	}
	// Crash recovery records uncertainty only; it cannot infer a provider result.
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 second' WHERE internal_event_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ReconcileDurableUsage(ctx, 500); err != nil || n != 1 {
		t.Fatalf("recovery=%d %v", n, err)
	}
	r, err := db.DurableUsage(ctx, f)
	if err != nil || r.Coverage.Indeterminate != 1 || r.Items[0].FinalizedAt != nil || r.Items[0].Status != nil {
		t.Fatalf("indeterminate=%+v %v", r, err)
	}
	v := store.EvaluateUsage(e, valuationRate(), "")
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- db.FinalizeDurableUsage(ctx, id, e, &v, false) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err = db.DurableUsage(ctx, f)
	if err != nil || r.Coverage.Completed != 1 || r.Items[0].FinalizedAt == nil || r.Items[0].Status == nil || *r.Items[0].Status != 200 {
		t.Fatalf("final receipt=%+v %v", r, err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("idempotence=%d %v", count, err)
	}
	changed := e
	changed.Status = 500
	if err := db.FinalizeDurableUsage(ctx, id, changed, &v, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("divergent finalize=%v", err)
	}
	if err := db.FinalizeDurableUsage(ctx, corekit.RandomHex(16), e, &v, false); !errors.Is(err, store.ErrDurableReceiptNotFound) {
		t.Fatalf("missing receipt=%v", err)
	}
	if err := db.FinalizeDurableUsage(ctx, id, e, &v, true); !errors.Is(err, store.ErrConflict) {
		t.Fatal("uncertain outcome acquired a known financial estimate")
	}
	second := corekit.RandomHex(16)
	if err := db.BeginDurableUsage(ctx, second, e); err != nil {
		t.Fatal(err)
	}
	if err := db.FinalizeDurableUsage(ctx, second, e, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("request-ID reused ingress was deduplicated: %d %v", count, err)
	}
}

func TestDurableRecoveryBoundedConcurrentAndFinalizationRacePostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	e := valuationEvent("platform")
	ids := []string{}
	for range 13 {
		id := corekit.RandomHex(16)
		ids = append(ids, id)
		if err := db.BeginDurableUsage(ctx, id, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); _, err := db.ReconcileDurableUsage(ctx, 5); errs <- err }()
	go func() { defer wg.Done(); errs <- db.FinalizeDurableUsage(ctx, ids[0], e, nil, false) }()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := db.DurableUsage(ctx, store.DurableUsageFilter{Filter: store.Filter{From: e.At.Add(-time.Hour), To: e.At.Add(time.Hour)}, Limit: 5})
	if err != nil || r.Coverage.Events != 13 || r.Coverage.Completed != 1 || r.Coverage.Indeterminate > 5 || len(r.Items) != 5 || !r.HasMore {
		t.Fatalf("bounded=%+v %v", r, err)
	}
	for range 3 {
		if _, err := db.ReconcileDurableUsage(ctx, 5); err != nil {
			t.Fatal(err)
		}
	}
	r, err = db.DurableUsage(ctx, store.DurableUsageFilter{Filter: store.Filter{From: e.At.Add(-time.Hour), To: e.At.Add(time.Hour)}, Limit: 50})
	if err != nil || r.Coverage.Pending != 0 || r.Coverage.Indeterminate != 12 || r.Coverage.Completed != 1 {
		t.Fatalf("settled=%+v %v", r, err)
	}
	if _, err := db.ReconcileDurableUsage(ctx, 501); !errors.Is(err, store.ErrConflict) {
		t.Fatal("unbounded recovery accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.BeginDurableUsage(canceled, corekit.RandomHex(16), e); err == nil {
		t.Fatal("canceled ingress accepted")
	}
	s := fixture(t)
	s.SetStore(db, 0)
	stopCtx, stop := context.WithCancel(ctx)
	done := s.StartDurableUsageRecovery(stopCtx)
	stop()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker failed shutdown")
	}
}
