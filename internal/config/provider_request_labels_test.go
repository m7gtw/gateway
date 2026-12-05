package config

import (
	"fmt"
	"strings"
	"testing"
)

func TestProviderRequestLabelsDefaultsAndBounds(t *testing.T) {
	var l ProviderRequestLabelsConfig
	if l.OrganizationLabel() != "organization" || l.TeamLabel() != "team" || l.KeyIDLabel() != "key_id" || l.ValuesMode() != "policy" {
		t.Fatalf("defaults: %s %s %s %s", l.OrganizationLabel(), l.TeamLabel(), l.KeyIDLabel(), l.ValuesMode())
	}
	if !KnownFeature("provider_request_labels") || !RuntimeMutableFeature("provider_request_labels") || (&Config{}).FeatureOn("provider_request_labels") {
		t.Fatal("provider_request_labels must be a runtime flag that is off by default")
	}
	for name, bad := range map[string]ProviderRequestLabelsConfig{
		"uppercase":         {Team: "Team"},
		"digit first":       {Team: "1team"},
		"dash first":        {KeyID: "-key"},
		"dot":               {Organization: "gw.org"},
		"space":             {Team: "cost center"},
		"64 characters":     {Team: "a" + strings.Repeat("b", 63)},
		"same as other":     {Team: "owner", KeyID: "owner"},
		"same as a default": {Organization: "team"},
		"unknown values":    {Values: "plain"},
	} {
		c := Config{ProviderRequestLabels: bad}
		if c.ValidateProviderRequestLabels() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	ok := Config{ProviderRequestLabels: ProviderRequestLabelsConfig{Organization: "gw-org", Team: "a" + strings.Repeat("b", 62), KeyID: "gw_key_1", Values: "hashed"}}
	if err := ok.ValidateProviderRequestLabels(); err != nil {
		t.Fatal(err)
	}
}

func TestContentCapturePolicyIdentifiers(t *testing.T) {
	for value, hashed := range map[string]bool{"": false, "plain": false, "hashed": true} {
		p := ContentCapturePolicy{Team: "support", Identifiers: value}
		if err := p.Validate(); err != nil || p.HashesIdentifiers() != hashed || p.Normalized().Identifiers != value {
			t.Fatalf("identifiers %q: %v hashed=%v", value, err, p.HashesIdentifiers())
		}
	}
	for _, value := range []string{"Hashed", "hash", "none", "true"} {
		if err := (ContentCapturePolicy{Team: "support", Identifiers: value}).Validate(); err == nil || !strings.Contains(err.Error(), "identifiers must be plain or hashed") {
			t.Fatalf("identifiers %q accepted: %v", value, err)
		}
	}
}

// Static request_labels are a configuration error on a connection
// whose API cannot carry labels, and keys and values follow the provider's
// rule without taking one of the gateway's own label keys.
func TestProviderStaticLabelsValidation(t *testing.T) {
	vertex := Provider{ID: "vx", Protocol: "gemini", BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/my-project/locations/us-central1/publishers/google", RequestLabels: map[string]string{"app": "m7gtw", "env": ""}}
	if !vertex.VertexGemini() {
		t.Fatal("fixture is not a Vertex AI connection")
	}
	ok := &Config{Providers: []Provider{vertex}}
	if err := ok.ValidateProviderRequestLabels(); err != nil {
		t.Fatal(err)
	}
	many := map[string]string{}
	for i := range ProviderStaticLabelMaxCount + 1 {
		many[fmt.Sprintf("l%02d", i)] = "v"
	}
	for name, p := range map[string]Provider{
		"gemini api":      {ID: "g", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com", RequestLabels: map[string]string{"app": "m7gtw"}},
		"vertex openai":   {ID: "o", Protocol: "openai", Preset: "vertex_openai", BaseURL: "https://example.com/v1", RequestLabels: map[string]string{"app": "m7gtw"}},
		"bad key":         {ID: vertex.ID, Protocol: vertex.Protocol, BaseURL: vertex.BaseURL, RequestLabels: map[string]string{"App": "m7gtw"}},
		"bad value":       {ID: vertex.ID, Protocol: vertex.Protocol, BaseURL: vertex.BaseURL, RequestLabels: map[string]string{"app": "M7GTW"}},
		"reserved key":    {ID: vertex.ID, Protocol: vertex.Protocol, BaseURL: vertex.BaseURL, RequestLabels: map[string]string{"team": "x"}},
		"too many labels": {ID: vertex.ID, Protocol: vertex.Protocol, BaseURL: vertex.BaseURL, RequestLabels: many},
	} {
		c := &Config{Providers: []Provider{p}}
		err := c.ValidateProviderRequestLabels()
		if err == nil {
			t.Fatalf("%s accepted", name)
		}
		if (name == "gemini api" || name == "vertex openai") && !strings.Contains(err.Error(), "cannot") && !strings.Contains(err.Error(), "has none") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
