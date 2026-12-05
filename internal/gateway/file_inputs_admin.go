package gateway

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// adminFileInputs is the read-only view of file inputs: the three
// flags, the effective file_inputs block (YAML) and the aliases with a
// default slice. The defaults themselves are edited on the model.
func (s *Server) adminFileInputs(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	c := s.current(r)
	if !c.Features["gemini_file_inputs"] && !c.Features["gemini_file_defaults"] && !c.Features["gemini_interactions"] {
		problem(w, 404, "feature_disabled", "File inputs are disabled")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(fileInputsSummary(c))
}

// fileInputsSummary is the view: the block under its YAML name with YAML
// leaf names, defaults applied.
func fileInputsSummary(c *config.Config) map[string]any {
	aliases := []map[string]any{}
	for _, m := range c.Models {
		if m.FileDefaults != nil {
			aliases = append(aliases, map[string]any{"id": m.ID, "file_defaults": config.CloneFileDefaults(m.FileDefaults)})
		}
	}
	sort.Slice(aliases, func(i, j int) bool { return aliases[i]["id"].(string) < aliases[j]["id"].(string) })
	return map[string]any{
		"gemini_file_inputs": c.Features["gemini_file_inputs"], "gemini_file_defaults": c.Features["gemini_file_defaults"], "gemini_interactions": c.Features["gemini_interactions"],
		"file_inputs": map[string]any{
			"reference_prefixes": append([]string{}, c.FileInputs.ReferencePrefixes...),
			"page_tokens":        c.FileInputs.EffectivePageTokens(),
		},
		// Organizations share the provider project: Files API references
		// are refused whatever the prefixes say.
		"files_api_references": !corekit.OrganizationAdminsEnabled(c),
		"aliases":              aliases,
	}
}
