package evals

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// An experiment_finished detail always fits the alert event's bound, as
// the database measures it, whatever the names and scores.
func TestExperimentFinishedDetailBound(t *testing.T) {
	d := map[string]string{"run_id": "run_" + strings.Repeat("a", 24), "name": strings.Repeat(`"q\\`, 40), "team": strings.Repeat("t", 256), "organization": strings.Repeat("o", 256), "status": "completed",
		"dataset_id": "ds_" + strings.Repeat("d", 24), "dataset_as_of": time.Now().Format(time.RFC3339Nano), "dataset_version": "12", "model": strings.Repeat("m", 120), "items": "2000", "done": "2000", "failed": "0",
		"duration_ms": "123456", "scores": strings.Repeat(`ev "x" mean 0.5 pass 1/2 (2 results); `, 40), "prompt_id": "p", "prompt_revision": "3", "suite_id": "suite_x", "verdict": "passed"}
	boundExperimentDetail(d)
	b, _ := json.Marshal(d)
	if len(b)+2*len(d) > 2048 || d["run_id"] == "" || d["team"] == "" {
		t.Fatalf("detail of %d bytes: %v", len(b), d)
	}
}
