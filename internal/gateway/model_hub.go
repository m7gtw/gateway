package gateway

import (
	"net/http"
	"sort"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

type publicHubModel struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Tags         []string `json:"tags"`
	Capabilities []string `json:"capabilities"`
}

// A public hub is an explicit disclosure, not inference authorization. Build an
// allowlisted DTO; never marshal the model or attach provider/catalog metadata.
func (s *Server) publicModelHub(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	c := s.current(r)
	if !c.Features["public_model_hub"] || !c.Features["ui"] {
		problem(w, 404, "feature_disabled", "Public model hub is disabled")
		return
	}
	out := []publicHubModel{}
	for _, m := range c.Models {
		if m.Hub == nil || !m.Hub.Published || m.Disabled || config.IsWildcardAlias(m.ID) {
			continue
		}
		capabilities := m.Capabilities
		if len(capabilities) == 0 {
			capabilities = []string{"chat"}
		}
		active := []string{}
		for _, capability := range capabilities {
			if config.InferenceEnabled(c.Features, capability) {
				active = append(active, capability)
			}
		}
		if len(active) == 0 {
			continue
		}
		title := m.Hub.Title
		if title == "" {
			title = m.ID
		}
		out = append(out, publicHubModel{ID: m.ID, Title: title, Description: m.Hub.Description, Tags: append([]string{}, m.Hub.Tags...), Capabilities: active})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	corekit.WriteManagedJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Server) servePublicModelHub(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	c := s.current(r)
	if !c.Features["public_model_hub"] || !c.Features["ui"] {
		problem(w, 404, "feature_disabled", "Public model hub is disabled")
		return
	}
	// Reuse the verified embedded SPA, while preserving the browser's /hub URL.
	copy := r.Clone(r.Context())
	u := *r.URL
	u.Path = "/ui"
	copy.URL = &u
	s.serveUI(w, copy)
}
