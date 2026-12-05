package config

import (
	"strings"
	"testing"
)

func TestQuotaExactMoneyBoundsAndClone(t *testing.T) {
	r := QuotaRate{ProviderID: "openai", Model: "model", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "0.000001", OutputUSDPerMillion: "3.123456", Revision: "approved_1"}
	n, e := QuotaCost(r, 1, 1)
	if e != nil || n != 3_123_457 || QuotaUSD(n) != "0.000003123457" {
		t.Fatal(n, e, QuotaUSD(n))
	}
	for _, s := range []string{"-1", "1e2", "01", "0.1234567", "1000001", "NaN"} {
		if _, e = QuotaDecimalUnits(s); e == nil {
			t.Fatal("bad decimal accepted", s)
		}
	}
	q := QuotaConfig{Policies: []QuotaPolicy{{ID: "team_daily", Subject: "team", SubjectID: "platform", TPM: 10000, BudgetUSD: "1.25", BudgetPeriod: "day"}}, Rates: []QuotaRate{r}}
	if e = ValidateQuotaConfig(q); e != nil {
		t.Fatal(e)
	}
	clone := CloneQuotaConfig(q)
	clone.Policies[0].TPM = 1
	clone.Rates[0].Revision = "changed"
	if q.Policies[0].TPM != 10000 || q.Rates[0].Revision != "approved_1" {
		t.Fatal("aliasing")
	}
	source := CloneQuotaConfig(q)
	source.Policies[0].Source = "console"
	if QuotaBaseFingerprint(source) != QuotaBaseFingerprint(q) {
		t.Fatal("presentation source changed fingerprint")
	}
}

func TestQuotaPolicySettingsFixedBoundsAndApprovalSeparation(t *testing.T) {
	for i, max := range []int64{100000000, 100000, 4096, 4096, 1000, 86400} {
		for _, v := range []int64{-1, 0, 1, max, max + 1} {
			q := QuotaSettings{}
			switch i {
			case 0:
				q.MaxInputTokens = v
			case 1:
				q.MaxItems = int(v)
			case 2:
				q.MaxTools = int(v)
			case 3:
				q.MaxContentParts = int(v)
			case 4:
				q.OverrunAlertTolerancePercent = int(v)
			case 5:
				q.OverrunAlertDedupeSeconds = int(v)
			}
			if (ValidateQuotaSettings(q) == nil) != (v >= 0 && v <= max) {
				t.Fatalf("boundary %d/%d", i, v)
			}
		}
	}
	q := QuotaConfig{}
	fingerprint := QuotaBaseFingerprint(q)
	q.Settings = &QuotaSettings{MaxItems: 7, OverrunAlertTolerancePercent: 5}
	if QuotaBaseFingerprint(q) != fingerprint {
		t.Fatal("settings changed money approval fingerprint")
	}
	if (QuotaSettings{}).Effective().OverrunAlertDedupeSeconds != 0 || (QuotaSettings{}).Effective().OverrunAlertTolerancePercent != 0 {
		t.Fatal("real alert zero changed")
	}
}
