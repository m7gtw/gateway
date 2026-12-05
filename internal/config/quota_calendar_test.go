package config

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestQuotaCalendarPeriodsMetadataAndLegacyFingerprint(t *testing.T) {
	for _, period := range QuotaBudgetPeriods() {
		q := QuotaConfig{Policies: []QuotaPolicy{{ID: "limit", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: period}}}
		if err := ValidateQuotaConfig(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, period := range []string{"", "7d", "90d", "365d", "Week"} {
		q := QuotaConfig{Policies: []QuotaPolicy{{ID: "limit", Subject: "key", SubjectID: "key_id", BudgetUSD: "1", BudgetPeriod: period}}}
		if ValidateQuotaConfig(q) == nil {
			t.Fatal("unselected period accepted")
		}
	}
	previous := ParameterDefinitionsV14()
	next := ParameterDefinitionsV15()
	a, _ := json.Marshal(previous.Parameters)
	b, _ := json.Marshal(next.Parameters[:len(previous.Parameters)])
	if !bytes.Equal(a, b) || next.Version != 15 || len(next.Parameters) != len(previous.Parameters)+1 {
		t.Fatal("previous published metadata changed")
	}
	meta := QuotaCalendarMetadata()
	if meta.Default != nil || meta.WeekStart != "monday" || meta.Timezone != "UTC" {
		t.Fatal("calendar semantics/default fabricated")
	}
	meta.Values[0] = "corrupt"
	if QuotaCalendarMetadata().Values[0] != "day" {
		t.Fatal("calendar metadata shares mutable slices")
	}
}
