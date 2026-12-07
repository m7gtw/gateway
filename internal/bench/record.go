package bench

import (
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// The performance pages are generated from JSON files
// (the recorded results files the published tables are generated from); Record writes a measured scenario into it, so published numbers come
// from a run and never from hand-typed tables. Fields the record does not
// own (highlights, competitors, hardware) are kept as they are.

var scenarioID = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}$`)

type Scenario struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	MeasuredAt  string `json:"measured_at"`
	Source      string `json:"source"`
	// Commit is the gateway commit this scenario measured. The document's
	// gateway_commit names only the latest recording, so a page with
	// scenarios from several sessions would otherwise attribute all of
	// them to it.
	Commit  string   `json:"commit,omitempty"`
	Reports []Report `json:"reports,omitempty"`
	// LoadReports are open-model runs (load.go): a scenario holds either
	// kind, or both for a profile published beside its fixed-concurrency
	// baseline.
	LoadReports []LoadReport `json:"load_reports,omitempty"`
}

func Record(path string, s Scenario, commit string, now time.Time) error {
	if !scenarioID.MatchString(s.ID) || s.Title == "" || len(s.Reports)+len(s.LoadReports) == 0 {
		return errors.New("record needs a scenario id (lowercase, digits, dashes), a title and at least one report")
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- benchmark record path given by the operator on the command line
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	var scenarios []json.RawMessage
	if err := json.Unmarshal(doc["scenarios"], &scenarios); err != nil {
		return errors.New("results file has no scenarios list")
	}
	// Published records state UTC, so a date says nothing about where
	// the run was made.
	s.MeasuredAt = now.UTC().Format("2006-01-02")
	if s.Source == "" {
		s.Source = "gwbench"
	}
	if commit != "" {
		s.Commit = commit
	}
	entry, _ := json.Marshal(s)
	replaced := false
	for i, existing := range scenarios {
		var head struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(existing, &head) == nil && head.ID == s.ID {
			scenarios[i], replaced = entry, true
		}
	}
	if !replaced {
		scenarios = append(scenarios, entry)
	}
	doc["scenarios"], _ = json.Marshal(scenarios)
	doc["updated_at"], _ = json.Marshal(now.UTC().Format(time.RFC3339))
	if commit != "" {
		doc["gateway_commit"], _ = json.Marshal(commit)
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644) // #nosec G306 -- benchmark results are published reports, not secrets
}
