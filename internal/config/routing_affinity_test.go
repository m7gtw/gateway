package config

import (
	"strings"
	"testing"
	"time"
)

func affinityModel(p *RoutingAffinityPolicy) Model {
	return Model{ID: "chat", Capabilities: []string{"chat"}, Affinity: p, Targets: []Target{{Provider: "a", Model: "m"}, {Provider: "b", Model: "m"}}}
}

func TestRoutingAffinityValidation(t *testing.T) {
	ok := []*RoutingAffinityPolicy{
		{Mode: "session"},
		{Mode: "session", Header: "x-conversation-id", TTL: "1m", MaxEntries: 100},
		{Mode: "key", TTL: "24h", MaxEntries: 100000},
	}
	for _, p := range ok {
		c := &Config{Models: []Model{affinityModel(p)}}
		if err := c.ValidateRoutingAffinity(); err != nil {
			t.Fatalf("%+v: %v", p, err)
		}
	}
	bad := map[string]func(*Model){
		"mode":           func(m *Model) { m.Affinity.Mode = "user" },
		"credential hdr": func(m *Model) { m.Affinity.Header = "Authorization" },
		"cookie hdr":     func(m *Model) { m.Affinity.Header = "cookie" },
		"api key hdr":    func(m *Model) { m.Affinity.Header = "x-api-key" },
		"bad hdr":        func(m *Model) { m.Affinity.Header = "x session" },
		"key with hdr":   func(m *Model) { m.Affinity.Mode, m.Affinity.Header = "key", "X-Session" },
		"short ttl":      func(m *Model) { m.Affinity.TTL = "59s" },
		"long ttl":       func(m *Model) { m.Affinity.TTL = "25h" },
		"few entries":    func(m *Model) { m.Affinity.MaxEntries = 99 },
		"many entries":   func(m *Model) { m.Affinity.MaxEntries = 100001 },
		"one target":     func(m *Model) { m.Targets = m.Targets[:1] },
		"wildcard":       func(m *Model) { m.ID = "openai/*" },
		"auto route":     func(m *Model) { m.AutoRoute = &AutoRoute{} },
	}
	for name, mutate := range bad {
		m := affinityModel(&RoutingAffinityPolicy{Mode: "session"})
		mutate(&m)
		c := &Config{Models: []Model{m}}
		if err := c.ValidateRoutingAffinity(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// The pins of every alias together are bounded per replica.
	c := &Config{}
	for i := 0; i < 3; i++ {
		m := affinityModel(&RoutingAffinityPolicy{Mode: "key", MaxEntries: 100000})
		m.ID = strings.Repeat("m", i+1)
		c.Models = append(c.Models, m)
	}
	if err := c.ValidateRoutingAffinity(); err == nil {
		t.Fatal("total pin bound not enforced")
	}
	p := RoutingAffinityPolicy{Mode: "session"}
	if p.HeaderName() != DefaultAffinityHeader || p.TTLDuration() != time.Hour || p.Capacity() != DefaultAffinityMaxEntries {
		t.Fatal("defaults")
	}
	if (RoutingAffinityPolicy{Header: "x-conversation-id"}).HeaderName() != "X-Conversation-Id" {
		t.Fatal("header not canonical")
	}
}
