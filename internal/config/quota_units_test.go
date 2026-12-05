package config

import "testing"

func TestQuotaUnitsExactPhysicalMeasurementAndLegacyBoundaries(t *testing.T) {
	rate := QuotaRate{Unit: "audio_second", Variant: "whisper_duration", UnitUSD: "0.0001"}
	for _, item := range []struct{ count, want int64 }{{1000000, 100000000}, {500000, 50000000}, {333333, 33333300}, {0, 0}} {
		got, err := QuotaRateCost(rate, 0, 0, rate.Unit, item.count)
		if err != nil || got != item.want {
			t.Fatal(got, err, item)
		}
	}
	for _, bad := range []struct {
		unit                 string
		input, output, count int64
	}{{"", 0, 0, 1000000}, {"image", 0, 0, 1000000}, {"audio_second", 1, 0, 1000000}, {"audio_second", 0, 0, -1}, {"audio_second", 0, 0, 1000000000001}} {
		if _, err := QuotaRateCost(rate, bad.input, bad.output, bad.unit, bad.count); err == nil {
			t.Fatal("mixed billing unit accepted", bad)
		}
	}
	if _, err := QuotaCost(rate, 2, 1); err == nil {
		t.Fatal("media rate priced as text tokens")
	}
	rate.UnitUSD = "0.0000001"
	if err := ValidateQuotaRateUnit(rate); err == nil {
		t.Fatal("excess decimal accepted")
	}
	rate.UnitUSD = "1"
	rate.InputUSDPerMillion = "1"
	if err := ValidateQuotaRateUnit(rate); err == nil {
		t.Fatal("double price dimension accepted")
	}
}
