package config

import "testing"

// TestExplicitSettingsWinOverDefaults owns contract C3: an omitted flag takes
// the compiled edition default, and the operator's explicit value, written
// directly or through a YAML merge, always wins over it.
func TestExplicitSettingsWinOverDefaults(t *testing.T) {
	old, oldErr := compiledEdition, compiledEditionError
	defer func() { compiledEdition, compiledEditionError = old, oldErr }()
	compiledEdition = EditionManifest{Version: 1, Defaults: map[string]bool{"docs_site": false, "embeddings": true}}
	compiledEditionError = nil
	for _, tc := range []struct {
		raw  string
		want map[string]bool
	}{
		{"features: {}\n", map[string]bool{"docs_site": false, "embeddings": true}},
		{"features:\n  docs_site: true\n  embeddings: false\n", map[string]bool{"docs_site": true, "embeddings": false}},
		{"features:\n  <<: {docs_site: true, embeddings: true}\n  embeddings: false\n", map[string]bool{"docs_site": true, "embeddings": false}},
	} {
		raw, want := tc.raw, tc.want
		c, err := decodeConfig([]byte(raw), true)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		for id, on := range want {
			if c.FeatureOn(id) != on {
				t.Errorf("%q: %s is %v, want %v", raw, id, c.FeatureOn(id), on)
			}
		}
	}
}
