package clickhousestore

import (
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// columnsReadable lists the fields of a scope without a column in the map.
func columnsReadable(scope string, columns map[string]store.TraceColumn) []string {
	var missing []string
	for _, f := range store.TraceFields(scope) {
		if _, ok := columns[f.Name]; !ok {
			missing = append(missing, f.Name)
		}
	}
	return missing
}

// Every field of the catalogue has a column on this engine in each scope
// it filters, and the engine reads no field the catalogue lacks: a field
// added in one place cannot be forgotten in another. The database has the
// same test over its own columns.
func TestQueryColumnsCoverCatalogue(t *testing.T) {
	for scope, columns := range map[string]map[string]store.TraceColumn{store.TraceScopeTraces: chTraceColumns, store.TraceScopeSpans: chSpanColumns, querylang.ScopeLogs: chLogColumns} {
		if len(columns) == 0 {
			t.Fatalf("%s: no columns", scope)
		}
		if missing := columnsReadable(scope, columns); len(missing) > 0 {
			t.Errorf("%s: no column for %v", scope, missing)
		}
		for name := range columns {
			if _, _, ok := querylang.FieldOf(scope, strings.Replace(strings.Replace(name, "guardrail.outcome", "guardrail.x.outcome", 1), "tag", "tag.x", 1)); !ok && name != "tag" && name != "guardrail.outcome" {
				t.Errorf("%s: column %q is not a field", scope, name)
			}
		}
	}
}
