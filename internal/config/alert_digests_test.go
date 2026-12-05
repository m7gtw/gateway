package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAlertDigestPolicyDefaultsBoundsAndCanonicalInput(t *testing.T) {
	if interval, max := (AlertDigestPolicy{}).Applied(); interval != 24*time.Hour || max != 100 {
		t.Fatal("defaults")
	}
	for _, raw := range []string{`{}`, `{"enabled":true,"interval":"","max_alerts":0}`, `{"enabled":false,"interval":"1m","max_alerts":500}`} {
		var p AlertDigestPolicy
		if json.Unmarshal([]byte(raw), &p) != nil || p.Validate() != nil {
			t.Fatal("valid raw sentinel", raw)
		}
	}
	for _, raw := range []string{`null`, `{"Enabled":true}`, `{"enabled":null}`, `{"interval":null}`, `{"max_alerts":null}`, `{"enabled":true,"enabled":false}`, `{"max_alerts":1.5}`, `{"unknown":true}`} {
		var p AlertDigestPolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatal("ambiguous policy", raw)
		}
	}
	for _, p := range []AlertDigestPolicy{{Interval: "59s"}, {Interval: "169h"}, {Interval: "60.5s"}, {Interval: "bad"}, {MaxAlerts: -1}, {MaxAlerts: 501}} {
		if p.Validate() == nil {
			t.Fatal("invalid limit", p)
		}
	}
	for _, value := range []string{"null", "~", "", "{enabled: null}", "{Enabled: true}", "{extra: true}", "{max_alerts: 1.5}"} {
		raw := "alerting:\n  channels:\n    - id: ops\n      name: Ops\n      kind: webhook\n      url_env: TEST_URL\n      events: [key_created]\n      digest: " + value + "\n"
		if _, err := decodeConfig([]byte(raw), true); err == nil {
			t.Fatal("YAML digest ambiguity", value)
		}
	}
	var ch AlertChannel
	if json.Unmarshal([]byte(`{"id":"ops","Digest":{}}`), &ch) == nil {
		t.Fatal("channel policy case alias")
	}
	if json.Unmarshal([]byte(`{"id":"ops","digest":{},"digest":{}}`), &ch) == nil {
		t.Fatal("duplicate channel policy")
	}
	if json.Unmarshal([]byte(`{"id":"ops","digest":null}`), &ch) == nil {
		t.Fatal("null channel policy")
	}
	old := AlertChannel{ID: "ops", Name: "Ops", Kind: "webhook", Events: []string{"key_created"}}
	body, _ := json.Marshal(old)
	if strings.Contains(string(body), "digest") {
		t.Fatal("omission changed old wire")
	}
	for _, events := range [][]string{{"alert_digest"}, {"alert_digest", "key_created"}} {
		old.Events = events
		if old.ValidateShape() == nil {
			t.Fatal("recursive subscription")
		}
	}
}
