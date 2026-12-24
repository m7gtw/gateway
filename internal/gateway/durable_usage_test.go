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
	e.Organization = "org_a"
	id := corekit.RandomHex(16)
	attempt := valuationAttempt{rate: valuationRate(), model: "upstream", inputPayload: []byte(`{"input":"hello"}`)}
	estimate := attempt.recoveryEstimate()
	if estimate == nil {
		t.Fatal("priced receipt fixture has no recovery estimate")
	}
	if err := db.BeginDurableUsage(ctx, id, e, estimate); err != nil {
		t.Fatal(err)
	}
	if err := db.BeginDurableUsage(ctx, id, e, nil); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate acceptance=%v", err)
	}
	// Failed finalization must leave both the receipt and analytics untouched.
	invalid := store.UsageValuation{State: "invalid", Reason: "synthetic"}
	if err := db.FinalizeDurableUsage(ctx, id, e, &invalid, false); err == nil {
		t.Fatal("invalid valuation committed")
	}
	unpriced := store.UsageValuation{State: "unknown", Reason: "rate_unavailable"}
	amount := "0.000001"
	noBasis := store.UsageValuation{State: "estimated", Reason: "token_count_estimate", AmountUSD: &amount}
	for _, value := range []*store.UsageValuation{nil, &unpriced, &noBasis} {
		if err := db.FinalizeDurableUsage(ctx, id, e, value, true); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("indeterminate receipt accepted incomplete valuation %+v: %v", value, err)
		}
	}
	f := store.DurableUsageFilter{Filter: store.Filter{From: e.At.Add(-time.Hour), To: e.At.Add(time.Hour), Team: "platform"}, Limit: 50}
	pending, err := db.DurableUsage(ctx, f)
	if err != nil || pending.Coverage.Pending != 1 || len(pending.Items) != 1 || pending.Items[0].Status != nil {
		t.Fatalf("receipt=%+v %v", pending, err)
	}
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial usage insert=%d %v", count, err)
	}
	// Crash recovery records uncertainty only; it cannot infer a provider result.
	if _, err := conn.Exec(ctx, `INSERT INTO gateway_quota_reservations
(id,request_id,trace_id,key_id,team_id,model,provider_id,upstream_model,state,reserved_tokens,reserved_units,charges,organization_id)
VALUES(repeat('a',32),$1,$2,$3,$4,$5,'test','upstream','reserved',1,100,'[]','org_a'),
      (repeat('b',32),$1,$2,$3,$4,$5,'test','upstream','reserved',1,100,'[]','org_b')`,
		e.RequestID, e.TraceID, e.KeyID, e.Team, e.Model); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 second' WHERE internal_event_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ReconcileDurableUsage(ctx, 500); err != nil || n != 1 {
		t.Fatalf("recovery=%d %v", n, err)
	}
	r, err := db.DurableUsage(ctx, f)
	if err != nil || r.Coverage.Indeterminate != 1 || len(r.Items) != 1 || r.Items[0].FinalizedAt != nil || r.Items[0].Status != nil {
		t.Fatalf("indeterminate=%+v %v", r, err)
	}
	var recoveredState, recoveredAmount, recoveredRequest, recoveredTrace string
	var recoveredBasis []string
	if err := conn.QueryRow(ctx, `SELECT v.state,v.amount_usd::text,v.basis,e.request_id,e.trace_id
FROM gateway_usage_events e JOIN gateway_usage_valuations v ON v.usage_id=e.id
WHERE e.internal_event_id=$1 AND e.error_code='outcome_indeterminate'`, id).
		Scan(&recoveredState, &recoveredAmount, &recoveredBasis, &recoveredRequest, &recoveredTrace); err != nil {
		t.Fatal(err)
	}
	if recoveredState != "estimated" || strings.TrimRight(recoveredAmount, "0") != "0.00000125" ||
		len(recoveredBasis) == 0 || recoveredRequest != e.RequestID || recoveredTrace != e.TraceID {
		t.Fatalf("recovery valuation lost amount, basis or correlation: %s %s %v %s %s", recoveredState, recoveredAmount, recoveredBasis, recoveredRequest, recoveredTrace)
	}
	for organization, want := range map[string]string{"org_a": "unknown", "org_b": "reserved"} {
		var state string
		if err := conn.QueryRow(ctx, `SELECT state FROM gateway_quota_reservations WHERE organization_id=$1 AND team_id=$2`,
			organization, e.Team).Scan(&state); err != nil || state != want {
			t.Fatalf("reservation of %s: state=%q, want %q, error=%v", organization, state, want, err)
		}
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
	if err != nil || r.Coverage.Completed != 1 || len(r.Items) != 1 || r.Items[0].FinalizedAt == nil || r.Items[0].Status == nil || *r.Items[0].Status != 200 {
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
	if err := db.BeginDurableUsage(ctx, second, e, nil); err != nil {
		t.Fatal(err)
	}
	cached := evaluateUsage(e, nil, cacheHitZeroCost)
	refused := http.StatusTooManyRequests
	earlier := store.EarlierLine("test", "upstream", store.LineProviderError, &refused, nil)
	cached = store.ComposeAttempts(cached, []store.ChargeLine{earlier}, store.ChargeLine{
		Provider: "test", Model: "upstream", Outcome: store.LineAnswered,
	})
	if err := db.FinalizeDurableUsage(ctx, second, e, &cached, true); err != nil {
		t.Fatalf("interrupted cache delivery lost the proven zero-cost valuation: %v", err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("request-ID reused ingress was deduplicated: %d %v", count, err)
	}

	// An interrupted provider-plan request remains covered during lease
	// recovery and when the original process finalizes its observation.
	u := &usageState{subscription: "synthetic-plan", durable: &durableReceipt{requestContext: ctx}}
	request := httptest.NewRequest("POST", "/", nil).
		WithContext(context.WithValue(ctx, usageContextKey{}, u))
	covered := (&Server{}).durableRecoveryEstimate(request, nil, "chat", nil)
	third := corekit.RandomHex(16)
	if covered == nil {
		t.Fatal("provider-plan receipt lost its coverage evidence")
	}
	if err := db.BeginDurableUsage(ctx, third, e, covered); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_durable_usage SET lease_until=clock_timestamp()-interval '1 second' WHERE internal_event_id=$1`, third); err != nil {
		t.Fatal(err)
	}
	if n, err := db.ReconcileDurableUsage(ctx, 500); err != nil || n != 1 {
		t.Fatalf("provider-plan recovery=%d %v", n, err)
	}
	valuationFilter := f.Filter
	valuationFilter.Team = store.RecordedTeamFilter(e.Organization, e.Team)
	assertCovered := func() {
		t.Helper()
		got, err := db.UsageValuations(ctx, valuationFilter, 0, 50)
		if err != nil || got.Coverage.Covered != 1 {
			t.Fatalf("provider-plan receipt lost coverage: %+v %v", got, err)
		}
	}
	assertCovered()
	u.durable.attemptStarted()
	rate, reason, _ := u.valuationInputs()
	value := u.requestValuation(e, rate, reason)
	if err := db.FinalizeDurableUsage(ctx, third, e, &value, true); err != nil {
		t.Fatal(err)
	}
	assertCovered()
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
		if err := db.BeginDurableUsage(ctx, id, e, nil); err != nil {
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
	if err := db.BeginDurableUsage(canceled, corekit.RandomHex(16), e, nil); err == nil {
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
