package timeoutcheck

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// documentedKey is a YAML path in code format whose last segment names a
// timeout: `storage.database.admission_timeout`, `models[].attempt_timeout`.
var documentedKey = regexp.MustCompile("`([a-z][a-z0-9_]*(?:\\[\\])?(?:\\.[a-z][a-z0-9_]*(?:\\[\\])?)+)`")

// TestDocumentedTimeoutKeysAreRead: every timeout key the reference
// documentation names under a top-level configuration block is decoded by
// the loader and read beyond it (config_keys_test.go). A path whose first
// segment is not a configuration block (a metric attribute such as
// gateway.timeout_kind, a Helm value) is not a configuration key.
func TestDocumentedTimeoutKeysAreRead(t *testing.T) {
	top := map[string]bool{}
	ct := reflect.TypeFor[config.Config]()
	for i := 0; i < ct.NumField(); i++ {
		name, _, _ := strings.Cut(ct.Field(i).Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			top[name] = true
		}
	}
	pages, err := filepath.Glob("../../docs/*.md")
	if err != nil || len(pages) == 0 {
		t.Fatalf("no reference documentation under docs/: %v", err)
	}
	seen := map[string]bool{}
	for _, page := range pages {
		raw, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range documentedKey.FindAllStringSubmatch(string(raw), -1) {
			path := m[1]
			first, _, _ := strings.Cut(path, ".")
			if !top[strings.TrimSuffix(first, "[]")] || !strings.Contains(lastSegment(path), "timeout") {
				continue
			}
			seen[path] = true
		}
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if !containsString(keys, "storage.database.admission_timeout") {
		t.Fatalf("docs/: the scan missed storage.database.admission_timeout; it found %v", keys)
	}
	checkKeysRead(t, "docs/", keys)
}
