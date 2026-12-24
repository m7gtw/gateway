package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/durability"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

func TestUsageWriteContractProofAndErrorCompatibility(t *testing.T) {
	if ErrDurableReceiptNotFound != usagerepo.ErrReceiptNotFound || ErrDurableUsageUnavailable != durability.ErrUnavailable || ErrConflict != usagerepo.ErrConflict {
		t.Fatal("error identity changed")
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("offset", -5*3600))
	e := UsageEvent{At: at, RequestID: "repeat", KeyID: "key", Operation: "chat", Model: "public", Status: 200}
	a, b := "01.000", "1.0"
	v := UsageValuation{State: "known", Reason: "test", AmountUSD: &a}
	original, _ := json.Marshal(struct {
		Event     UsageEvent
		Valuation UsageValuation
	}{e, v})
	h := sha256.Sum256(original)
	got, err := usagerepo.EventFingerprint(e, &v)
	if err != nil || got != hex.EncodeToString(h[:]) {
		t.Fatal("historical event proof changed")
	}
	finalRaw, _ := json.Marshal(struct {
		Event     UsageEvent
		Valuation *UsageValuation
		Uncertain bool
	}{e, &v, false})
	h = sha256.Sum256(finalRaw)
	final, err := usagerepo.FinalFingerprint(e, &v, false)
	if err != nil || final != hex.EncodeToString(h[:]) {
		t.Fatal("historical final proof changed")
	}
	v.AmountUSD = &b
	different, _ := usagerepo.EventFingerprint(e, &v)
	if different == got {
		t.Fatal("numeric normalization changed proof identity")
	}
	v.AmountUSD = &a
	e.At = e.At.UTC().Truncate(time.Microsecond)
	different, _ = usagerepo.EventFingerprint(e, &v)
	if different == got {
		t.Fatal("SQL time projection changed proof identity")
	}
	for _, value := range []string{"NaN", "+Infinity", "inf", "-inf", " nan "} {
		invalid := UsageValuation{State: "known", AmountUSD: &value}
		if err := (*Store)(nil).RecordValuedUsage(context.Background(), strings.Repeat("a", 32), e, invalid); !errors.Is(err, ErrConflict) {
			t.Fatal("nonfinite valued write reached storage")
		}
		if err := (*Store)(nil).FinalizeDurableUsage(context.Background(), strings.Repeat("a", 32), e, &invalid, false); !errors.Is(err, ErrConflict) {
			t.Fatal("nonfinite finalization reached storage")
		}
	}
}

func TestUsageWriteWideProducerAndNonfinitePostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	max := "999999999999999999999999"
	event := UsageEvent{At: time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("offset", -5*3600)), RequestID: "wide-producer", KeyID: "key", Operation: "images", Model: "public", Status: 200, MediaUnits: &max}
	rate := &RateSnapshot{Currency: "USD", Unit: "per_image", UnitPrice: max}
	v := EvaluateUsage(event, rate, "")
	const expected = "999999999999999999999998000000000000000000000001.000000000000000000000000"
	if v.State != "known" || v.AmountUSD == nil || *v.AmountUSD != expected {
		t.Fatal("wide producer was narrowed")
	}
	id := strings.Repeat("a", 32)
	if err := s.RecordValuedUsage(ctx, id, event, v); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordValuedUsage(ctx, id, event, v); err != nil {
		t.Fatal("identical original retry failed", err)
	}
	var amount string
	if err := s.pool.QueryRow(ctx, `SELECT amount_usd::text FROM gateway_usage_valuations`).Scan(&amount); err != nil || amount != expected {
		t.Fatal("wide actual numeric changed")
	}
	invalid := v
	nan := "NaN"
	invalid.AmountUSD = &nan
	if err := s.RecordValuedUsage(ctx, strings.Repeat("b", 32), event, invalid); !errors.Is(err, ErrConflict) {
		t.Fatal("invalid numeric accepted")
	}
	if err := s.BeginDurableUsage(ctx, strings.Repeat("c", 32), event, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeDurableUsage(ctx, strings.Repeat("c", 32), event, &invalid, false); !errors.Is(err, ErrConflict) {
		t.Fatal("nonfinite finalization accepted")
	}
	var events, pending int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM gateway_usage_events),(SELECT count(*) FROM gateway_durable_usage WHERE state='pending')`).Scan(&events, &pending); err != nil || events != 1 || pending != 1 {
		t.Fatal("refused invalid value changed state")
	}
	// Ordinary events retain the accepted default year0001 timestamp.
	event.At = time.Time{}
	if err := s.Record(ctx, event); err != nil {
		t.Fatal("legacy zero timestamp refused", err)
	}
}
