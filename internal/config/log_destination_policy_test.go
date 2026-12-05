package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestLogDestinationRuntimePolicyStrictTemplateAndBootOwnership(t *testing.T) {
	valid := `[{"id":"export","template_id":"template","flush_seconds":0,"max_batch":0,"prefix":"next/","service":"gw"}]`
	var p LogDestinationPolicy
	if err := json.Unmarshal([]byte(valid), &p); err != nil {
		t.Fatal(err)
	}
	base := &Config{Features: map[string]bool{"log_destinations": true}, SecretManager: SecretManagerConfig{metadata: domainOrigins{known: true}}, LogDestinations: []LogDestination{{ID: "template", Type: "http", Endpoint: "https://logs.example/private?credential=canary", AuthHeaderEnv: "PRIVATE_ENV", FlushSeconds: 23, MaxBatch: 11, Prefix: "yaml/", Service: strings.Repeat("y", 300), metadata: domainOrigins{known: true}}}}
	boot := base.IntegrationPolicySettings()
	changed := *base
	if err := changed.ApplyLogDestinationPolicy(base, &p); err != nil {
		t.Fatal(err)
	}
	if changed.LogDestinations[0].Endpoint != base.LogDestinations[0].Endpoint || changed.LogDestinations[0].AuthHeaderEnv != "PRIVATE_ENV" || changed.LogDestinations[0].Flush() != 10 || changed.LogDestinations[0].Batch() != 500 || changed.LogDestinationPolicySource() != "console" {
		t.Fatal("template trust or default selection changed")
	}
	if !reflect.DeepEqual(changed.IntegrationPolicySettings(), boot) {
		t.Fatal("runtime policy changed boot-only inspection")
	}
	p[0].Prefix = "attacker/"
	if (*changed.LogDestinationOverride())[0].Prefix == "attacker/" {
		t.Fatal("input alias")
	}
	clone := &Config{}
	CloneLogDestinationState(&changed, clone)
	clone.LogDestinations[0].AuthHeaderEnv = "changed"
	o := clone.LogDestinationOverride()
	(*o)[0].Prefix = "changed"
	if changed.LogDestinations[0].AuthHeaderEnv != "PRIVATE_ENV" || (*changed.LogDestinationOverride())[0].Prefix != "next/" {
		t.Fatal("snapshot alias")
	}
	p = LogDestinationPolicy{}
	if err := changed.ApplyLogDestinationPolicy(base, &p); err != nil || len(changed.LogDestinations) != 0 || changed.LogDestinationOverride() == nil {
		t.Fatal("empty override lost")
	}
	if err := changed.ApplyLogDestinationPolicy(base, nil); err != nil || changed.LogDestinationOverride() != nil || len(changed.LogDestinations) != 1 || len(changed.LogDestinations[0].Service) != 300 {
		t.Fatal("baseline reversion or legacy service mutated")
	}
	bad := []string{`null`, `{}`, `[null]`, `[{"id":"x"}]`, strings.Replace(valid, `"id":"export"`, `"ID":"export"`, 1), strings.Replace(valid, `"id":"export"`, `"id":"export","id":"other"`, 1), strings.Replace(valid, `"template_id":"template"`, `"template_id":null`, 1), strings.Replace(valid, `"flush_seconds":0`, `"flush_seconds":-1`, 1), strings.Replace(valid, `"max_batch":0`, `"max_batch":5001`, 1), strings.Replace(valid, `"prefix":"next/"`, `"prefix":"../secret"`, 1), strings.Replace(valid, `"service":"gw"`, `"service":"`+strings.Repeat("é", 129)+`"`, 1), strings.Replace(valid, `"service":"gw"`, `"service":"gw","auth_header_env":"PRIVATE_ENV"`, 1), strings.Replace(valid, `"id":"export"`, `"id":"../../x"`, 1), `[` + strings.Repeat(strings.Trim(valid, "[]")+",", 10) + strings.Trim(valid, "[]") + `]`, valid + `{}`}
	for _, raw := range bad {
		var got LogDestinationPolicy
		if json.Unmarshal([]byte(raw), &got) == nil {
			t.Fatal("invalid policy accepted")
		}
	}
	if err := json.Unmarshal([]byte(strings.Replace(valid, "template\"", "unknown\"", 1)), &p); err != nil {
		t.Fatal(err)
	}
	if err := changed.ApplyLogDestinationPolicy(base, &p); err == nil {
		t.Fatal("undeclared trust template accepted")
	}

}
