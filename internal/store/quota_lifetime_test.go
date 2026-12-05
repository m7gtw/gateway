package store

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestQuotaLifetimeHistoryModernPartialAndImmutableBaseline(t *testing.T) {
	base := lifetimeLedger{calendarLedger: calendarHistoryFixture()}
	base.CreatedAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, dim := range []string{"week", "quarter", "year"} {
		w, _ := quotaWindow(base.Charges[0].Window, dim)
		base.Charges = append(base.Charges, quotaCharge{Subject: "key", SubjectID: "key_id", Dimension: dim, Window: w, Reserved: 100})
	}
	base.CalendarCaptured = json.RawMessage(`true`)
	for _, marker := range []string{`null`, `1`, `"true"`, `{}`, `[]`} {
		invalid := base
		invalid.CalendarCaptured = json.RawMessage(marker)
		if _, _, err := lifetimeHistoryMoney(invalid, nil); err == nil {
			t.Fatal("null/nonboolean historical marker accepted")
		}
	}
	legacy := base
	legacy.CalendarCaptured = nil
	legacy.Charges = legacy.Charges[:2]
	if _, _, err := lifetimeHistoryMoney(legacy, nil); err != nil {
		t.Fatal("missing pre120 marker rejected", err)
	}
	paid := int64(35)
	pairs, amount, err := lifetimeHistoryMoney(base, &paid)
	if err != nil || amount != 35 || pairs["key\x00key_id"].day.Reserved != 100 {
		t.Fatal("modern views charged twice or reserve baseline changed", err)
	}
	partial := base
	partial.Charges = append([]quotaCharge(nil), base.Charges[:3]...)
	if _, _, err = lifetimeHistoryMoney(partial, nil); err == nil {
		t.Fatal("modern missing calendar view accepted")
	}
	partial.CalendarCaptured = json.RawMessage(`false`)
	if _, _, err = lifetimeHistoryMoney(partial, nil); err != nil {
		t.Fatal("legacy partial120 rejected", err)
	}
	bad := base
	bad.Charges = append([]quotaCharge(nil), base.Charges...)
	bad.Charges[2].Window = bad.Charges[2].Window.AddDate(0, 0, 1)
	if _, _, err = lifetimeHistoryMoney(bad, nil); err == nil {
		t.Fatal("corrupt calendar view accepted")
	}
	if start, end := quotaWindow(time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), "lifetime"); start.Year() != 1970 || !end.IsZero() || quotaRetryAfter(time.Now(), end) != 0 {
		t.Fatal("lifetime has changing identity or fake reset")
	}
}
func TestQuotaLifetimeWorstReachableChargeBytes(t *testing.T) {
	charges := []quotaCharge{}
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	for _, subject := range []string{"key", "team", "model", "user", "project", "organization", "end_user"} {
		id := strings.Repeat("a", 64)
		if subject == "model" {
			id = strings.Repeat("\x01", 128)
		}
		if subject == "end_user" {
			id += "/" + strings.Repeat("<", 128)
		}
		for _, dimension := range []string{"tokens", "tokens_day", "day", "week", "month", "quarter", "year", "lifetime"} {
			w, _ := quotaWindow(now, dimension)
			charges = append(charges, quotaCharge{Subject: subject, SubjectID: id, Dimension: dimension, Window: w, Reserved: math.MaxInt64})
		}
	}
	raw, err := json.Marshal(charges)
	if err != nil || len(charges) != 56 || len(raw) > 32768 || len(raw) <= 16384 {
		t.Fatalf("reachable56 does not fit known bound:%d", len(raw))
	}
}
