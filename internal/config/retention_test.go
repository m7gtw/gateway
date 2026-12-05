package config

import "testing"

func TestMetadataRetentionPreservesByDefaultAndBoundsLatentPolicy(t *testing.T) {
	empty := MetadataRetentionConfig{}
	if err := empty.Validate(); err != nil || empty.Policy().RetainDays != 0 || empty.Policy().BatchSize != 250 {
		t.Fatal("empty retention must preserve")
	}
	for _, c := range []MetadataRetentionConfig{{Revision: 0, RetainDays: 7}, {Revision: 1, RetainDays: 1}, {Revision: 1, RetainDays: -1}, {Revision: 1, RetainDays: 3651}, {Revision: 1, BatchSize: 1001}, {Revision: 1, Interval: "0s"}, {Revision: 1, Interval: "25h"}, {Revision: -1}} {
		if c.Validate() == nil {
			t.Fatalf("invalid latent policy %+v", c)
		}
	}
	good := MetadataRetentionConfig{Revision: 1, RetainDays: 90, BatchSize: 1000, Interval: "1m"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	next := good
	next.Revision++
	if good.Fingerprint() == next.Fingerprint() {
		t.Fatal("base epoch missing from fingerprint")
	}
}

func TestApplicationRetentionRawDefaultsAndUncappedSpelling(t *testing.T) {
	long := "00000000000000000000000000000000000000000000000000000000000000000000000000000000001m"
	p := MetadataRetentionConfig{Interval: long}
	if p.Validate() != nil || p.Policy().Interval != long || p.Policy().BatchSize != 250 {
		t.Fatal("raw defaults/spelling changed")
	}
	empty := MetadataRetentionConfig{}
	if empty.Policy().Interval != "10m" {
		t.Fatal("interval fallback")
	}
	for _, d := range []int{0, 7, 3650} {
		if (MetadataRetentionConfig{Revision: 1, RetainDays: d}).Validate() != nil {
			t.Fatal("valid day")
		}
	}
	for _, d := range []int{-1, 1, 6, 3651} {
		if (MetadataRetentionConfig{Revision: 1, RetainDays: d}).Validate() == nil {
			t.Fatal("invalid day")
		}
	}
}
