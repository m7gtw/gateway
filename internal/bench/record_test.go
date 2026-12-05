package bench

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordUpsertsScenarioAndKeepsTheRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "results.json")
	seed := `{"updated_at":"old","gateway_commit":"abc","highlights":[{"label":"x"}],"competitors":{"Other":"1"},"scenarios":[{"id":"overhead-c1","title":"Old","table":{}},{"id":"other","title":"Keep"}]}`
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	report := Report{Options: Options{Concurrency: 1}, Results: []Stats{{Target: "m7gtw", LatencyMS: map[string]float64{"p50": 1.2}}}}
	now := time.Date(2026, 10, 27, 3, 0, 0, 0, time.UTC)
	if err := Record(path, Scenario{ID: "overhead-c1", Title: "New", Reports: []Report{report}}, "def", now); err != nil {
		t.Fatal(err)
	}
	if err := Record(path, Scenario{ID: "fresh", Title: "Fresh", Reports: []Report{report}}, "", now); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var doc struct {
		UpdatedAt  string            `json:"updated_at"`
		Commit     string            `json:"gateway_commit"`
		Highlights []json.RawMessage `json:"highlights"`
		Scenarios  []Scenario        `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.UpdatedAt != "2026-10-27T03:00:00Z" || doc.Commit != "def" || len(doc.Highlights) != 1 {
		t.Fatalf("document fields: %+v", doc)
	}
	if len(doc.Scenarios) != 3 || doc.Scenarios[0].Title != "New" || doc.Scenarios[0].MeasuredAt != "2026-10-27" || doc.Scenarios[0].Source != "gwbench" || doc.Scenarios[1].Title != "Keep" || doc.Scenarios[2].ID != "fresh" ||
		doc.Scenarios[0].Commit != "def" || doc.Scenarios[2].Commit != "" {
		t.Fatalf("scenarios: %+v", doc.Scenarios)
	}
	if strings.Contains(string(raw), `"table"`) {
		t.Fatal("the replaced scenario kept its old table")
	}
	for _, bad := range []Scenario{{ID: "Bad ID", Title: "x", Reports: []Report{report}}, {ID: "ok", Reports: []Report{report}}, {ID: "ok", Title: "x"}} {
		if Record(path, bad, "", now) == nil {
			t.Errorf("accepted %+v", bad.ID)
		}
	}
}
