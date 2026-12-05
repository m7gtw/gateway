package store

import (
	"encoding/json"
	"testing"
)

// The YAML revision of the retention blocks travels under the block's own
// name, not as a flat base_revision, so the console reads
// audit_retention.revision and metadata_retention.revision.
func TestRetentionViewsCarryRevisionUnderTheirBlock(t *testing.T) {
	for name, view := range map[string]any{
		"audit_retention":    AuditRetentionView{BaseRevision: 4, BaseFingerprint: "f", Source: "yaml"},
		"metadata_retention": RetentionView{BaseRevision: 4, BaseFingerprint: "f", Source: "yaml"},
	} {
		raw, err := json.Marshal(view)
		if err != nil {
			t.Fatal(name, err)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(name, err)
		}
		if string(got[name]) != `{"revision":4}` {
			t.Fatalf("%s: block %s in %s", name, got[name], raw)
		}
		if _, flat := got["base_revision"]; flat {
			t.Fatalf("%s: the flat base_revision is back: %s", name, raw)
		}
		if string(got["base_fingerprint"]) != `"f"` || string(got["source"]) != `"yaml"` {
			t.Fatalf("%s: the rest of the view must stay: %s", name, raw)
		}
	}
}
