package config

import (
	"encoding/json"
	"go.yaml.in/yaml/v3"
	"testing"
	"time"
)

func TestManagedKeyCachePolicyDefaultsStrictnessAndFingerprint(t *testing.T) {
	p := ManagedKeyCachePolicy{}
	if p.Effective() != (ManagedKeyCachePolicy{TTL: "0s", StaleOnDatabaseError: "0s", MaxEntries: 4096, MaxBytesMiB: 8}) || p.Validate() != nil {
		t.Fatal("defaults")
	}
	for _, p := range []ManagedKeyCachePolicy{{TTL: "60.001s"}, {TTL: "1ns"}, {TTL: "-1ms"}, {StaleOnDatabaseError: "300.001s"}, {MaxEntries: -1}, {MaxEntries: 65537}, {MaxBytesMiB: -1}, {MaxBytesMiB: 65}} {
		if p.Validate() == nil {
			t.Fatal("unsafe bound accepted", p)
		}
	}
	for _, p := range []ManagedKeyCachePolicy{{TTL: "60s", StaleOnDatabaseError: "5m", MaxEntries: 65536, MaxBytesMiB: 64}, {TTL: "1ms"}, {StaleOnDatabaseError: "1ms"}} {
		if p.Validate() != nil {
			t.Fatal("safe boundary rejected", p)
		}
	}
	if (SecurityConfig{}).ManagedKeyCacheFingerprint() != (SecurityConfig{ManagedKeyCache: &ManagedKeyCachePolicy{TTL: "0s", MaxEntries: 4096}}).ManagedKeyCacheFingerprint() {
		t.Fatal("semantic sentinel changed fingerprint")
	}
	for _, raw := range []string{`null`, `{"TTL":"1s"}`, `{"ttl":null}`, `{"ttl":"1s","ttl":"2s"}`, `{"max_entries":1.5}`, `{"max_entries":"1"}`, `{"extra":true}`} {
		var p ManagedKeyCachePolicy
		if json.Unmarshal([]byte(raw), &p) == nil {
			t.Fatal("ambiguous JSON accepted", raw)
		}
	}
	for _, raw := range []string{"ttl: 10", "max_entries: 1.5", "max_entries: 0x10", "max_entries: 010", "max_entries: '1'", "max_bytes_mib: null", "ttl: 1s\nttl: 2s", "TTL: 1s", "ttl: &v 1s\nstale_on_database_error: *v"} {
		var p ManagedKeyCachePolicy
		if yaml.Unmarshal([]byte(raw), &p) == nil {
			t.Fatal("ambiguous YAML accepted", raw)
		}
	}
	var p2 ManagedKeyCachePolicy
	if yaml.Unmarshal([]byte("ttl: 0.001s\nstale_on_database_error: 0s\nmax_entries: 0\nmax_bytes_mib: 0"), &p2) != nil || p2.Validate() != nil {
		t.Fatal("typed YAML")
	}
	ttl, _ := p2.Durations()
	if ttl != time.Millisecond {
		t.Fatal("duration normalization")
	}
	s := SecurityConfig{ManagedKeyCache: &p2}
	clone := s.Clone()
	clone.ManagedKeyCache.TTL = "2s"
	if s.ManagedKeyCache.TTL == "2s" {
		t.Fatal("policy alias")
	}
}
