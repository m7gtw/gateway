package store

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func calendarHistoryFixture() calendarLedger {
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	day, _ := quotaWindow(now, "day")
	month, _ := quotaWindow(now, "month")
	held := int64(100)
	return calendarLedger{ID: strings.Repeat("a", 32), State: "unknown", CreatedAt: now, ReservedUnits: &held, Rate: json.RawMessage(`{"provider_id":"provider"}`), Charges: []quotaCharge{{Subject: "key", SubjectID: "key_id", Dimension: "day", Window: day, Reserved: held}, {Subject: "key", SubjectID: "key_id", Dimension: "month", Window: month, Reserved: held}}}
}
func TestQuotaCalendarHistoryProofRejectsMissingAndAmbiguousMoney(t *testing.T) {
	base := calendarHistoryFixture()
	for _, change := range []func(*calendarLedger){
		func(v *calendarLedger) { v.Charges[0].Window = time.Time{}; v.Charges[1].Window = time.Time{} },
		func(v *calendarLedger) { v.Charges = v.Charges[:1] }, func(v *calendarLedger) { v.Charges = append(v.Charges, v.Charges[0]) },
		func(v *calendarLedger) { v.Charges[0].Reserved++ }, func(v *calendarLedger) { v.Charges[1].Window = v.Charges[1].Window.AddDate(0, 1, 0) },
		func(v *calendarLedger) { v.State = "settled"; v.ActualUnits = nil }, func(v *calendarLedger) { v.ReservedUnits = nil }, func(v *calendarLedger) { v.Rate = json.RawMessage(`null`) },
	} {
		copy := base
		copy.Charges = append([]quotaCharge(nil), base.Charges...)
		change(&copy)
		if _, _, err := calendarHistoryMoney(copy, nil); err == nil {
			t.Fatal("unproven monetary history accepted")
		}
	}
	var missing calendarLedger
	if err := json.Unmarshal([]byte(`{"id":"id","state":"unknown","created_at":"2026-11-12T12:00:00Z","reserved_units":100,"rate":{},"charges":[{"subject":"key","subject_id":"key_id","dimension":"day","reserved":100},{"subject":"key","subject_id":"key_id","dimension":"month","reserved":100}]}`), &missing); err != nil {
		t.Fatal(err)
	}
	if _, _, err := calendarHistoryMoney(missing, nil); err == nil {
		t.Fatal("missing JSON day/month anchors accepted")
	}
	paid := int64(35)
	pairs, amount, err := calendarHistoryMoney(base, &paid)
	if err != nil || amount != 35 || len(pairs) != 1 || pairs["key\x00key_id"].day.Reserved != 100 {
		t.Fatal("USD proof override changed original held charge")
	}
	base.Rate = nil
	base.Charges = []quotaCharge{{Subject: "key", SubjectID: "key_id", Dimension: "tokens", Reserved: 100}}
	if pairs, _, err = calendarHistoryMoney(base, nil); err != nil || len(pairs) != 0 {
		t.Fatal("TPM-only history invented a USD obligation")
	}
}

func TestQuotaCalendarWorstReachableChargeBytes(t *testing.T) {
	windows := []string{"tokens", "tokens_day", "day", "week", "month", "quarter", "year"}
	subjects := []string{"key", "team", "model", "user", "project", "organization", "end_user"}
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	charges := []quotaCharge{}
	for _, subject := range subjects {
		id := "a" + strings.Repeat("b", 63)
		if subject == "model" {
			id = strings.Repeat("\x01", 128)
		}
		if subject == "end_user" {
			id += "/" + strings.Repeat("<", 128)
		}
		for _, dimension := range windows {
			window, _ := quotaWindow(now, dimension)
			charges = append(charges, quotaCharge{Subject: subject, SubjectID: id, Dimension: dimension, Window: window, Reserved: math.MaxInt64})
		}
	}
	raw, err := json.Marshal(charges)
	if err != nil || len(charges) != 49 || len(raw) > 32768 {
		t.Fatalf("reachable49 exceeds captured charge byte bound: %d", len(raw))
	}
	if len(raw) <= 16384 {
		t.Fatal("fixture did not prove the former byte bound is too small")
	}
}
