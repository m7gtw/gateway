package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestKeySecurityOptionalExpiryAndSemanticFingerprint(t *testing.T) {
	for _, raw := range []string{"1s", "500d", "1w", "9223372036s"} {
		if _, e := ParseKeyDuration(raw, false); e != nil {
			t.Fatalf("valid duration rejected %q", raw)
		}
	}
	for _, raw := range []string{"0s", "-1s", "1h2m", "1.5h", "9223372037s", "9999999999999999999w"} {
		if _, e := ParseKeyDuration(raw, false); e == nil {
			t.Fatalf("invalid accepted %q", raw)
		}
	}
	a := SecurityConfig{KeyPolicy: &KeyPolicy{MaxExpiringLifetime: "1w"}, KeyLifecycle: &KeyLifecycle{Interval: "30s", StateTimeout: "5s", WarningBefore: []string{"1d", "0w"}}}
	b := SecurityConfig{KeyPolicy: &KeyPolicy{MaxExpiringLifetime: "168h"}, KeyLifecycle: &KeyLifecycle{Interval: "30000ms", StateTimeout: "5000ms", WarningBefore: []string{"0s", "24h"}}}
	if a.KeySecurityFingerprint() != b.KeySecurityFingerprint() {
		t.Fatal("equivalent duration/order drift")
	}
	b.KeyPolicy.MaxExpiringLifetime = "169h"
	if a.KeySecurityFingerprint() == b.KeySecurityFingerprint() {
		t.Fatal("real drift hidden")
	}
	clone := a.Clone()
	clone.KeyPolicy.RequiredTags = append(clone.KeyPolicy.RequiredTags, "env")
	clone.KeyLifecycle.WarningBefore[0] = "5h"
	if a.KeyLifecycle.WarningBefore[0] != "1d" {
		t.Fatal("clone shares slices")
	}
	if ValidKeyExpiry(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("invalid UTC year")
	}
}
func TestKeySecurityStrictInput(t *testing.T) {
	for _, raw := range []string{`{"max_expiring_lifetime":null}`, `{"require_owner":true,"require_owner":false}`, `{"required_tags":[null]}`, `{"Require_owner":false}`, `{"max_expiring_lifetime":"1h2m"}`} {
		var p KeyPolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, raw := range []string{`{"batch_size":1.0}`, `{"warning_before":null}`, `{"warning_before":["1d","24h"]}`, `{"interval":"0s"}`} {
		var p KeyLifecycle
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	p := KeyLifecycle{WarningBefore: []string{}}
	if p.Normalized().WarningBefore == nil || len(p.Normalized().WarningBefore) != 0 {
		t.Fatal("empty warnings lost")
	}
	if len(ParameterDefinitionsV24().Parameters) != 115 {
		t.Fatal("catalog append count")
	}
}

func TestKeySecurityLoadedDefaultAndStrictProfiles(t *testing.T) {
	fixtureValidationDatabase(t)
	raw := []byte(`version: 1
keys:
 - id: bootstrap
   principal: fixture
   team: platform
   kind: service_account
   sha256: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
   allowed_models: [public]
providers:
 - id: origin
   protocol: openai
   base_url: https://example.invalid/v1
   auth: {type: none}
models:
 - id: public
   capabilities: [chat]
   targets: [{provider: origin, model: upstream}]
security:
 key_policy: {max_expiring_lifetime: 0s, require_owner: false, required_tags: []}
 key_lifecycle: {interval: 30s, state_timeout: 5s, batch_size: 100, warning_before: [168h, 24h, 0s]}
 managed_key_cache: {ttl: 0s, stale_on_database_error: 0s, max_entries: 4096, max_bytes_mib: 8}
`)
	c, e := LoadRaw(raw)
	if e != nil {
		t.Fatal("shipped profile rejected", e)
	}
	if c.EffectiveKeySecurity().KeyPolicy.MaxExpiringLifetime != "0s" || c.EffectiveKeySecurity().KeyLifecycle.BatchLimit() != 100 || c.Security.ManagedKeyCachePolicy().MaxEntries != 4096 {
		t.Fatal("loaded defaults not preserved")
	}
	for _, replace := range []struct{ old, new string }{{"batch_size: 100", "batch_size: 100.0"}, {"batch_size: 100", "batch_size: 0144"}, {"require_owner: false", "require_owner: 0"}, {"required_tags: []", "required_tags: null"}, {"interval: 30s", "interval: 30"}, {"key_policy:", "Key_policy:"}, {"warning_before: [168h, 24h, 0s]", "warning_before: [168h, null]"}} {
		bad := strings.Replace(string(raw), replace.old, replace.new, 1)
		if _, e := LoadRaw([]byte(bad)); e == nil {
			t.Fatalf("invalid typed profile accepted %s", replace.new)
		}
	}
}
