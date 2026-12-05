package gateway

import (
	"encoding/json"
	"strings"
	"testing"
)

// Closing pass: a trace explorer view keeps the Internal calls box;
// the request log has no such setting.
func TestSavedViewInternalCalls(t *testing.T) {
	def := func(scope string, internal bool) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"schema": 1, "scope": scope, "query": "status:ok", "range": "24h", "internal": internal})
		return b
	}
	for _, scope := range []string{"traces", "spans"} {
		out, _, reason := decodeSavedViewDefinition(def(scope, true))
		if reason != "" || !strings.Contains(string(out), `"internal":true`) {
			t.Fatal(scope, reason, string(out))
		}
		out, _, reason = decodeSavedViewDefinition(def(scope, false))
		if reason != "" || strings.Contains(string(out), "internal") {
			t.Fatal(scope, "off is the default and is not kept", reason, string(out))
		}
	}
	if _, _, reason := decodeSavedViewDefinition(def("logs", true)); !strings.Contains(reason, "internal") {
		t.Fatal("logs with internal accepted", reason)
	}
}
