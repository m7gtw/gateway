package config

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestApplicationAlertKindsAndRuneNameBoundary(t *testing.T) {
	c := AlertChannel{ID: "ops", Name: strings.Repeat("😀", 80), Kind: "webhook", Events: []string{"quota_budget_threshold"}}
	if c.ValidateShape() != nil {
		t.Fatal("80 runes must be accepted")
	}
	c.Name += "😀"
	if c.ValidateShape() == nil {
		t.Fatal("81 runes must be denied")
	}
	c.Name = "Ops"
	for _, k := range AlertChannelKinds {
		c.Kind = k
		if c.ValidateShape() != nil {
			t.Fatal("served kind validation drift", k)
		}
	}
	c.Kind = "invented"
	if c.ValidateShape() == nil {
		t.Fatal("unknown kind")
	}
}

// A channel with rule owners and custom headers survives the JSON copy the
// gateway makes of a configuration (cloneConfig) and a console write: the
// strict decoder knew neither field (found by the follow-up).
func TestAlertChannelJSONKeepsRuleOwnersAndHeaders(t *testing.T) {
	in := AlertChannel{ID: "hook", Name: "Hook", Kind: "webhook", URLEnv: "HOOK_URL", Events: []string{AlertRuleEvent}, RuleTeams: []string{"team-a"}, RuleOrganizations: []string{"org-a"}, Headers: []AlertHeader{{Name: "X-Tenant", Value: "acme"}, {Name: "Authorization", ValueEnv: "HOOK_TOKEN"}}}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out AlertChannel
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err, string(raw))
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("%+v != %+v", out, in)
	}
}

// Custom webhook headers: webhook channels only, at
// most ten, HTTP names, not the gateway's or HTTP's own, a credential only
// by value_env, values safe on the wire.
func TestAlertChannelHeaderValidation(t *testing.T) {
	base := AlertChannel{ID: "hook", Name: "Hook", Kind: "webhook", URLEnv: "HOOK_URL", Events: []string{"key_created"}}
	ok := base
	ok.Headers = []AlertHeader{{Name: "X-Tenant", Value: "acme corp"}, {Name: "Authorization", ValueEnv: "HOOK_TOKEN"}, {Name: "X-Api-Key", ValueEnv: "HOOK_KEY"}}
	if err := ok.ValidateShape(); err != nil {
		t.Fatal(err)
	}
	many := make([]AlertHeader, MaxAlertHeaders+1)
	for i := range many {
		many[i] = AlertHeader{Name: "X-H" + strconv.Itoa(i), Value: "1"}
	}
	for name, headers := range map[string][]AlertHeader{
		"too many":        many,
		"bad name":        {{Name: "X Tenant", Value: "a"}},
		"repeated":        {{Name: "X-A", Value: "a"}, {Name: "x-a", Value: "b"}},
		"reserved":        {{Name: "Content-Type", Value: "text/plain"}},
		"gateway":         {{Name: "X-Gateway-Signature", Value: "x"}},
		"traceparent":     {{Name: "traceparent", Value: "x"}},
		"neither":         {{Name: "X-A"}},
		"both":            {{Name: "X-A", Value: "a", ValueEnv: "A"}},
		"plain secret":    {{Name: "Authorization", Value: "Bearer abc"}},
		"plain token":     {{Name: "X-Auth-Token", Value: "abc"}},
		"line break":      {{Name: "X-A", Value: "a\r\nX-B: b"}},
		"non ascii":       {{Name: "X-A", Value: "açaí"}},
		"padded":          {{Name: "X-A", Value: " a"}},
		"long":            {{Name: "X-A", Value: strings.Repeat("a", MaxAlertHeaderValue+1)}},
		"bad environment": {{Name: "Authorization", ValueEnv: "1BAD"}},
	} {
		ch := base
		ch.Headers = headers
		if ch.ValidateShape() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	slack := base
	slack.Kind, slack.Headers = "slack", []AlertHeader{{Name: "X-A", Value: "a"}}
	if slack.ValidateShape() == nil {
		t.Fatal("headers on a slack channel")
	}
	if !(AlertingConfig{WebhookHeaderEnvs: []string{"HOOK_TOKEN"}}).HeaderEnvAllowed("HOOK_TOKEN") || (AlertingConfig{}).HeaderEnvAllowed("HOOK_TOKEN") {
		t.Fatal("allow list")
	}
	c := &Config{Version: 1, Features: map[string]bool{"alert_webhook_headers": true}}
	if err := c.validateAlerting(); err == nil || !strings.Contains(err.Error(), "alert_channels") {
		t.Fatal("flag dependency", err)
	}
	c.Features["alert_channels"] = true
	c.Alerting.WebhookHeaderEnvs = []string{"bad name"}
	if err := c.validateAlerting(); err == nil {
		t.Fatal("bad variable name accepted")
	}
}
