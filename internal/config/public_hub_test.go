package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestPublicHubListingsCanonicalDecodingAndBounds(t *testing.T) {
	good := `{"mcp_servers":[{"id":"docs","published":true,"title":"Docs","tags":["search"]}],"agents":[],"skills":[{"id":"hello","published":false}]}`
	var p PublicHubListings
	if err := json.Unmarshal([]byte(good), &p); err != nil || len(p.MCPServers) != 1 || !p.MCPServers[0].Published || p.Skills[0].Published || p.Agents == nil {
		t.Fatal("canonical listings", err, p)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := p.Published(HubKindMCPServers); len(got) != 1 || got["docs"].Title != "Docs" {
		t.Fatal("published index", got)
	}
	// Case aliases, nulls, unknown or missing members never become a
	// different reviewed publication decision.
	for _, bad := range []string{
		strings.Replace(good, `"published":true`, `"Published":true`, 1),
		strings.Replace(good, `"published":true`, `"published":null`, 1),
		strings.Replace(good, `"title":"Docs"`, `"url":"https://internal.example"`, 1),
		strings.Replace(good, `"agents":[],`, ``, 1),
		strings.Replace(good, `"agents":[]`, `"agents":null`, 1),
		strings.Replace(good, `"agents":[]`, `"Agents":[]`, 1),
		strings.Replace(good, `"id":"docs"`, `"id":null`, 1),
		strings.Replace(good, `"id":"docs",`, ``, 1),
		strings.Replace(good, `"id":"docs","published":true`, `"id":"docs","published":true,"published":false`, 1),
	} {
		var v PublicHubListings
		if json.Unmarshal([]byte(bad), &v) == nil {
			t.Fatal("non-canonical listings accepted", bad)
		}
	}
	for _, bad := range []PublicHubListings{
		{MCPServers: []HubListing{{ID: "a"}, {ID: "a"}}},
		{Agents: []HubListing{{ID: "../x"}}},
		{Skills: []HubListing{{ID: "s", Title: strings.Repeat("t", 129)}}},
		{Skills: []HubListing{{ID: "s", Tags: []string{" "}}}},
		{Agents: []HubListing{{ID: "a", Description: "bad\x00"}}},
		{MCPServers: make([]HubListing, MaxHubListings+1)},
	} {
		if bad.Validate() == nil {
			t.Fatal("unbounded listing accepted", bad)
		}
	}
	var y struct {
		PublicHub PublicHubListings `yaml:"public_hub"`
	}
	if err := yaml.Unmarshal([]byte("public_hub:\n  agents:\n    - id: helper\n      published: true\n      description: Answers questions\n"), &y); err != nil || len(y.PublicHub.Agents) != 1 || !y.PublicHub.Agents[0].Published {
		t.Fatal("YAML listing", err, y)
	}
	if yaml.Unmarshal([]byte("public_hub:\n  agents:\n    - id: helper\n      Published: true\n"), &y) == nil {
		t.Fatal("YAML case alias accepted")
	}
	clone := p.Clone()
	clone.MCPServers[0].Tags[0] = "changed"
	if p.MCPServers[0].Tags[0] != "search" {
		t.Fatal("clone shares tags")
	}
}

func TestPublicHubCachePolicyCanonicalBoundsAndClone(t *testing.T) {
	legacy := `{"mcp_servers":[],"agents":[],"skills":[]}`
	var p PublicHubListings
	if err := json.Unmarshal([]byte(legacy), &p); err != nil {
		t.Fatal(err)
	}
	if p.Cache != nil || p.CachePolicy().TTLDuration() != 30*time.Second || p.CachePolicy().ErrorDuration() != 5*time.Second || p.CachePolicy().ReadTimeoutDuration() != 5*time.Second {
		t.Fatal("legacy defaults changed", p.CachePolicy())
	}
	raw, _ := json.Marshal(p)
	if string(raw) != legacy {
		t.Fatal("legacy JSON changed", string(raw))
	}
	good := `{"mcp_servers":[],"agents":[],"skills":[],"cache":{"ttl":"1s","error_ttl":"0s","read_timeout":"100ms"}}`
	if err := json.Unmarshal([]byte(good), &p); err != nil {
		t.Fatal(err)
	}
	if p.CachePolicy().TTLDuration() != time.Second || p.CachePolicy().ErrorDuration() != 0 || p.CachePolicy().ReadTimeoutDuration() != 100*time.Millisecond {
		t.Fatal("explicit policy lost", p)
	}
	clone := p.Clone()
	clone.Cache.TTL = "5m"
	if p.Cache.TTL != "1s" {
		t.Fatal("cache clone shares mutable policy")
	}
	for _, policy := range []string{`null`, `{"TTL":"1s"}`, `{"ttl":null}`, `{"ttl":"0s"}`, `{"ttl":"301s"}`, `{"error_ttl":"-1s"}`, `{"error_ttl":"31s"}`, `{"read_timeout":"99ms"}`, `{"read_timeout":"31s"}`, `{"ttl":"1s","ttl":"2s"}`, `{"unknown":"1s"}`} {
		input := strings.TrimSuffix(legacy, "}") + `,"cache":` + policy + `}`
		if json.Unmarshal([]byte(input), &p) == nil {
			t.Fatal("invalid cache policy accepted", policy)
		}
	}
	for _, input := range []string{"public_hub:\n  cache: null\n", "public_hub:\n  cache:\n    ttl: 1s\n    ttl: 2s\n", "public_hub:\n  Cache: {}\n"} {
		var y struct {
			PublicHub PublicHubListings `yaml:"public_hub"`
		}
		if yaml.Unmarshal([]byte(input), &y) == nil {
			t.Fatal("noncanonical YAML policy accepted", input)
		}
	}
	var y struct {
		PublicHub PublicHubListings `yaml:"public_hub"`
	}
	if err := yaml.Unmarshal([]byte("public_hub:\n  cache:\n    ttl: 5m\n    error_ttl: 30s\n    read_timeout: 30s\n"), &y); err != nil || y.PublicHub.CachePolicy().TTLDuration() != 5*time.Minute {
		t.Fatal("YAML policy", err, y)
	}
}
