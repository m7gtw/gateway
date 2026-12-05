package quotarepo

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/m7gtw/gateway/internal/config"
	"testing"
)

func TestModelRateFingerprintsPreserveLegacyAndFencePolicyEdits(t *testing.T) {
	legacy := config.RatePolicy{ID: "policy", Subject: "key", SubjectID: "key-id", RPM: 60}
	digest := sha256.Sum256([]byte("policy\x00key\x00key-id\x0060"))
	if RateCounterID(legacy) != hex.EncodeToString(digest[:16]) {
		t.Fatal("existing minute counter identity changed")
	}
	p := config.RatePolicy{ID: "policy", Subject: "key_model", SubjectID: "key-id", ModelID: "public", RequestsPerWindow: 60}
	base := RateCounterID(p)
	p.Window = "1m"
	if RateCounterID(p) != base {
		t.Fatal("explicit default reset the current request counter")
	}
	for _, change := range []func(*config.RatePolicy){func(p *config.RatePolicy) { p.Window = "1h" }, func(p *config.RatePolicy) { p.SubjectID = "other-key" }, func(p *config.RatePolicy) { p.ModelID = "other-model" }, func(p *config.RatePolicy) { p.RequestsPerWindow = 61 }} {
		copy := p
		change(&copy)
		if RateCounterID(copy) == base {
			t.Fatal("policy edit retained obsolete counter identity")
		}
	}
	p.Source = "console"
	p.Disabled = true
	if RateCounterID(p) != base {
		t.Fatal("source/temporary disable silently reset usage")
	}
}
