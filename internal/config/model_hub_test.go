package config

import (
	"encoding/json"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestModelHubPublicationValidationAndOwnership(t *testing.T) {
	m := Model{ID: "safe-alias", Hub: &ModelHubPublication{Published: true, Title: strings.Repeat("界", 128), Description: "line\nnext\tword", Tags: []string{"vision"}}}
	if err := validateModelHub(m); err != nil {
		t.Fatal(err)
	}
	clone := CloneModelHub(m.Hub)
	clone.Tags[0] = "changed"
	clone.Title = "changed"
	if m.Hub.Tags[0] != "vision" || m.Hub.Title == "changed" {
		t.Fatal("publication snapshot aliased")
	}
	for _, mutate := range []func(*Model){
		func(m *Model) { m.ID = "prefix/*" },
		func(m *Model) { m.ID = "alias\x00hidden"; m.Hub.Title = "Safe title" },
		func(m *Model) { m.Hub.Title = strings.Repeat("界", 129) },
		func(m *Model) { m.Hub.Description = strings.Repeat("x", 1025) },
		func(m *Model) { m.Hub.Title = "hidden\x00value" },
		func(m *Model) { m.Hub.Tags = []string{"x", "x"} },
		func(m *Model) { m.Hub.Tags = []string{" "} },
		func(m *Model) { m.Hub.Tags = make([]string, 17) },
	} {
		copy := m
		copy.Hub = CloneModelHub(m.Hub)
		mutate(&copy)
		if validateModelHub(copy) == nil {
			t.Fatal("invalid publication accepted")
		}
	}
	raw, _ := json.Marshal(Model{ID: "legacy"})
	if strings.Contains(string(raw), `"hub"`) {
		t.Fatal("absent metadata changed legacy JSON")
	}
	if !(&Config{}).FeatureOn("public_model_hub") || !KnownFeature("public_model_hub") || !RuntimeMutableFeature("public_model_hub") {
		t.Fatal("public hub default/flag")
	}
	if ValidateFeaturePlanCatalog() != nil || TenantPlanFeature("public_model_hub") {
		t.Fatal("public disclosure became inference entitlement")
	}
	if ValidateEditionDependencies(map[string]bool{"public_model_hub": true}) == nil {
		t.Fatal("hub without UI accepted")
	}
}

func TestModelHubPublicationRejectsAmbiguousJSON(t *testing.T) {
	for _, raw := range []string{`{"published":null}`, `{"Published":true}`, `{"published":true,"published":false}`, `{"published":"true"}`, `{"tags":[null]}`, `{"tags":null}`, `{"title":null}`, `{"provider":"private"}`} {
		var out ModelHubPublication
		if json.Unmarshal([]byte(raw), &out) == nil {
			t.Fatal("malformed metadata accepted", raw)
		}
	}
	var out ModelHubPublication
	if err := json.Unmarshal([]byte(`{"published":true,"tags":[],"title":"Public"}`), &out); err != nil || !out.Published {
		t.Fatal("canonical metadata refused", err)
	}
}

func TestModelHubPublicationYAMLTypedParityAndLongAliasTitle(t *testing.T) {
	for _, raw := range []string{"published: null", "Published: true", "published: true\npublished: false", "title: null", "tags: [null]", "provider: private", "published: 'true'"} {
		var out ModelHubPublication
		if yaml.Unmarshal([]byte(raw), &out) == nil {
			t.Fatal("malformed YAML hub accepted", raw)
		}
	}
	var out struct {
		Base ModelHubPublication `yaml:"base"`
		Hub  ModelHubPublication `yaml:"hub"`
	}
	if err := yaml.Unmarshal([]byte("base: &base\n  published: false\n  tags: [public]\nhub:\n  <<: *base\n  published: true\n  title: Published"), &out); err != nil || !out.Hub.Published || out.Hub.Tags[0] != "public" {
		t.Fatal("YAML anchor/merge parity", err)
	}
	m := Model{ID: strings.Repeat("a", 129), Hub: &ModelHubPublication{Published: true}}
	if validateModelHub(m) == nil {
		t.Fatal("overlong fallback title published")
	}
	m.Hub.Title = "Public alias"
	if err := validateModelHub(m); err != nil {
		t.Fatal("explicit valid title refused", err)
	}
}
