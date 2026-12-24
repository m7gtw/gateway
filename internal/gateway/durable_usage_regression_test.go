package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

func TestDurableValuationUsesAdmissionEstimateWhenTheObservationIsMissing(t *testing.T) {
	attempt := &valuationAttempt{model: "synthetic",
		inputPayload: []byte(`{"input":"hello"}`),
		rate:         &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"}}
	recovery := attempt.recoveryEstimate()
	if recovery == nil {
		t.Fatal("priced input lost its admission estimate")
	}
	event := store.UsageEvent{Status: http.StatusBadGateway}
	receipt := &durableReceipt{requestContext: t.Context(), recoveryEstimate: recovery}
	u := &usageState{durable: receipt}
	rate, reason, _ := u.valuationInputs()
	if value := u.requestValuation(event, rate, reason); value.State != "known" || value.AmountUSD == nil || *value.AmountUSD != "0" {
		t.Fatalf("refusal before dispatch: %+v", value)
	}
	receipt.attemptStarted()
	rate, reason, _ = u.valuationInputs()
	value := u.requestValuation(event, rate, reason)
	if value.State != "estimated" || value.AmountUSD == nil || *value.AmountUSD != "0.000001000000000000000000" ||
		!strings.Contains(strings.Join(value.Basis, " "), "durable_outcome_indeterminate") {
		t.Fatalf("dispatched request: %+v", value)
	}
	for _, enabled := range []bool{true, false} {
		cfg := &config.Config{Features: map[string]bool{"usage_valuation": enabled}}
		if response, ok := valuationFor(cfg, u, event.Status, true); !ok || response.AmountUSD == nil ||
			*response.AmountUSD != *value.AmountUSD || !strings.Contains(strings.Join(response.Basis, " "), "durable_outcome_indeterminate") {
			t.Fatalf("usage_valuation=%t: response lost the receipt estimate: %+v", enabled, response)
		}
		ledger := requestLedger(cfg, u, event.Status)
		if ledger.CostUSD != "0.000001" || ledger.CostState != "estimated" || !slices.Equal(ledger.CostBasis, value.Basis) {
			t.Fatalf("usage_valuation=%t: exported estimate lost its state or basis: %+v", enabled, ledger)
		}
	}
	prepared, estimate := u.prepareValuation(u.valuation, event, reason)
	job := requestEventJob{valuation: &requestEventValuation{usage: prepared, rate: rate, reason: reason, estimate: estimate}}
	encoded, err := job.encode()
	if err != nil {
		t.Fatal(err)
	}
	var logged requestEvent
	if err := json.Unmarshal(encoded, &logged); err != nil || logged.Cost.State != "estimated" ||
		logged.Cost.Amount == nil || *logged.Cost.Amount != *value.AmountUSD || !slices.Equal(logged.Cost.Basis, value.Basis) {
		t.Fatalf("request event lost the receipt estimate: %s %v", encoded, err)
	}
}

func TestDurableValuationWithoutObservableText(t *testing.T) {
	attempt := &valuationAttempt{model: "synthetic", inputPayload: []byte(`{"input":""}`),
		rate: &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "4", OutputPerMillion: "8"}}
	value := attempt.recoveryEstimate()
	if value == nil || value.State != "estimated" || value.AmountUSD == nil || *value.AmountUSD != "0.000004000000000000000000" ||
		!strings.Contains(strings.Join(value.Basis, " "), "One input token assumed") {
		t.Fatalf("indeterminate send without countable input: %+v", value)
	}
}

func TestHistoricalDurableValuationUsesRetainedTargetAfterAliasRemoval(t *testing.T) {
	now := time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC)
	c := &config.Config{
		Features:  map[string]bool{"manual_price_catalog": true},
		Providers: []config.Provider{{ID: "provider"}},
		PriceBook: []config.ManualPrice{{
			ProviderID: "provider", ModelID: "retained", InputPerMillion: "4", OutputPerMillion: "8",
			EffectiveFrom: "2026-01-01T00:00:00Z",
		}},
	}
	row := store.ValuationBackfillRow{
		Event: store.UsageEvent{At: now.AddDate(0, -2, 0), Model: "removed", Operation: "chat",
			Status: http.StatusBadGateway, ErrorCode: "outcome_indeterminate"},
		ReservedProvider: "provider",
		ProviderModel:    "retained",
	}
	value := historicalRecoveryEstimate(c, row, nil, now)
	basis := strings.Join(value.Basis, "\n")
	if value.State != "estimated" || value.AmountUSD == nil || *value.AmountUSD != "0.000004000000000000000000" ||
		!strings.Contains(basis, "Current published price") || !strings.Contains(basis, "retained on the reservation") {
		t.Fatalf("indeterminate receipt lost its retained target or estimate basis: %+v", value)
	}
	row.Connection = config.QuotaConnection(config.Provider{ID: "provider", BaseURL: "https://former.example"})
	if value := historicalRecoveryEstimate(c, row, nil, now); value.AmountUSD != nil {
		t.Fatalf("recovery used a price from a different provider connection: %+v", value)
	}
}

func TestDurableValuationKeepsTierEvidence(t *testing.T) {
	attempt := &valuationAttempt{model: "synthetic", inputPayload: []byte(`{"input":"hello"}`), requestedTier: "priority",
		rate: &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2",
			ServiceTiers: map[string]store.RateSnapshotServiceTier{"priority": {InputPerMillion: "5", OutputPerMillion: "10"}}}}
	for _, tc := range []struct {
		reportedTier string
		split        *config.QuotaTokens
		want         string
	}{
		{"", nil, "0.000005000000000000000000"},
		{"default", nil, "0.000001000000000000000000"},
		{"priority", &config.QuotaTokens{Input: 2}, "0.000010000000000000000000"},
	} {
		value := attempt.evaluate(store.UsageEvent{Status: http.StatusBadGateway, ServiceTier: tc.reportedTier, Tokens: tc.split},
			attempt.rate, "durable_outcome_indeterminate")
		if value.State != "estimated" || value.AmountUSD == nil || *value.AmountUSD != tc.want || len(value.Basis) == 0 {
			t.Fatalf("reported tier %q: %+v, want an estimate of %s", tc.reportedTier, value, tc.want)
		}
	}
}

func TestDurableImageValuationWithoutObservableText(t *testing.T) {
	attempt := &valuationAttempt{model: "synthetic-image",
		rate: &store.RateSnapshot{Currency: "USD", Unit: store.ImageTokenUnit, InputPerMillion: "5",
			ImageInputPerMillion: "8", ImageOutputPerMillion: "30"}}
	attempt.evidence.MediaUnit = "per_image"
	value := attempt.recoveryEstimate()
	if value == nil || value.State != "estimated" || value.AmountUSD == nil || *value.AmountUSD != "0.000005000000000000000000" ||
		!strings.Contains(strings.Join(value.Basis, " "), "One input token assumed") {
		t.Fatalf("indeterminate image send without countable text: %+v", value)
	}
}

func TestDurableReviewGeminiUnspecifiedDoesNotProveTerminal(t *testing.T) {
	for _, body := range []string{
		`{"candidates":[{"index":0,"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`,
		`{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"}}`,
	} {
		d := &durableStreamTerminal{profile: "generate_content"}
		d.write([]byte("data: " + body + "\n\n"))
		if d.complete() {
			t.Fatalf("unspecified Gemini reason was treated as terminal: %s", body)
		}
	}
}

type durableReviewFailureWriter struct{ *httptest.ResponseRecorder }

func (w durableReviewFailureWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type durableReviewCanceledBody struct {
	io.Reader
	cancel context.CancelFunc
}

// Read cancels the request and fails the way a real transport does once its
// request is cancelled: the provider's answer never reaches its end. (A body
// already read to its end stays complete after a cancellation.)
func (b *durableReviewCanceledBody) Read(p []byte) (int, error) {
	b.cancel()
	return 0, context.Canceled
}
func (*durableReviewCanceledBody) Close() error { return nil }
func TestDurableReviewDeliveryFailureAndCancellationStayIndeterminatePostgres(t *testing.T) {
	for _, mode := range []string{"write_failure", "cancel_during_copy"} {
		t.Run(mode, func(t *testing.T) {
			db, _ := isolatedPostgresStore(t)
			s := fixture(t, "https://synthetic.example/v1")
			drain := attachEvents(t, s)
			s.SetStore(db, 0)
			c := s.config.Load()
			c.Features["usage_analytics"] = true
			c.Features["durable_usage"] = true
			// Keep the estimate with the receipt even when detailed valuation is off.
			c.Features["usage_valuation"] = mode == "write_failure"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				var body io.ReadCloser = io.NopCloser(strings.NewReader(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
				if mode == "write_failure" {
					// The client write must fail before the provider's answer
					// ends: a body larger than the held response limit is
					// written while it is still being read. (A failure after the
					// end leaves the receipt complete.)
					body = io.NopCloser(strings.NewReader(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + strings.Repeat(" ", 4*heldBodyLimit)))
				}
				if mode == "cancel_during_copy" {
					body = &durableReviewCanceledBody{Reader: body, cancel: cancel}
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: body, ContentLength: -1}, nil
			})
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"synthetic-only"}]}`)).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if mode == "write_failure" {
				w = durableReviewFailureWriter{rec}
			}
			s.Handler().ServeHTTP(w, r)
			report, err := db.DurableUsage(context.Background(), store.DurableUsageFilter{Filter: store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, Limit: 50})
			if err != nil || report.Coverage.Indeterminate != 1 || report.Coverage.Completed != 0 || len(report.Items) != 1 || report.Items[0].FinalizedAt == nil {
				t.Fatalf("delivery uncertainty lost: %+v %v", report, err)
			}
			values, err := db.UsageValuations(context.Background(), store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, 0, 50)
			if err != nil || values.Coverage.Estimated != 1 || values.Coverage.Unknown != 0 || len(values.Items) != 1 ||
				values.Items[0].AmountUSD == nil || !strings.Contains(strings.Join(values.Items[0].Basis, " "), "durable_outcome_indeterminate") {
				t.Fatalf("uncertain delivery lost its estimated valuation or basis: %+v %v", values, err)
			}
			logged := oneEvent(t, drain())
			cost, ok := logged["cost"].(map[string]any)
			basis, hasBasis := cost["basis"].([]any)
			spanID, hasSpan := logged["span_id"].(string)
			if !ok || !hasBasis || len(basis) == 0 || cost["state"] != "estimated" || cost["amount"] != *values.Items[0].AmountUSD ||
				logged["request_id"] != report.Items[0].RequestID || logged["trace_id"] != report.Items[0].TraceID || !hasSpan || spanID == "" {
				t.Fatalf("request event lost its correlated durable estimate: %+v", logged)
			}
			if mode == "cancel_during_copy" && !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatal("cancellation inverse control did not run")
			}
		})
	}
}
