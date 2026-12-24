package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

const modelNotListed = "model_not_listed"

type modelListingWarning struct {
	TargetIndex int    `json:"target_index"`
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Code        string `json:"code"`
	Message     string `json:"message"`
}

// A check remembers the result (including an unavailable listing) once per
// connection for the current write or configuration scan.
type modelListingCheck struct {
	providers map[string]*config.Provider
	listed    map[string]map[string]struct{}
}

func newModelListingCheck(c *config.Config) modelListingCheck {
	check := modelListingCheck{
		providers: make(map[string]*config.Provider, len(c.Providers)),
		listed:    make(map[string]map[string]struct{}),
	}
	for i := range c.Providers {
		p := &c.Providers[i]
		if providerListsModels(p) {
			check.providers[p.ID] = p
		}
	}
	return check
}

type quietModelListingKey struct{}

func quietModelListing(ctx context.Context) bool {
	quiet, _ := ctx.Value(quietModelListingKey{}).(bool)
	return quiet
}

func (check modelListingCheck) provider(target config.Target) *config.Provider {
	if target.Model == "" || target.Model == "*" {
		return nil
	}
	return check.providers[target.Provider]
}

func (check modelListingCheck) warnings(ctx context.Context, s *Server, model config.Model) []modelListingWarning {
	if model.Passthrough != nil || len(model.Targets) == 0 {
		return nil
	}
	ctx = context.WithValue(ctx, quietModelListingKey{}, true)
	deadline, bounded := ctx.Deadline()
	var remaining int
	if bounded {
		pending := make(map[string]struct{})
		for _, target := range model.Targets {
			if p := check.provider(target); p != nil {
				if _, seen := check.listed[p.ID]; !seen {
					pending[p.ID] = struct{}{}
				}
			}
		}
		remaining = len(pending)
	}
	var warnings []modelListingWarning
	for i, target := range model.Targets {
		if ctx.Err() != nil {
			break
		}
		p := check.provider(target)
		if p == nil {
			continue
		}
		ids, seen := check.listed[p.ID]
		if !seen {
			listingCtx := ctx
			cancel := func() {}
			if bounded {
				// Share the remaining advisory budget so an unavailable connection leaves time for the others.
				listingCtx, cancel = context.WithTimeout(ctx, time.Until(deadline)/time.Duration(remaining))
				remaining--
			}
			listing, stale, err := s.discoverConnection(listingCtx, p)
			cancel()
			if err == nil && !stale {
				ids = make(map[string]struct{}, len(listing.Models))
				for _, entry := range listing.Models {
					ids[entry.ID] = struct{}{}
				}
			}
			check.listed[p.ID] = ids
		}
		if _, listed := ids[target.Model]; ids != nil && !listed {
			warnings = append(warnings, modelListingWarning{
				TargetIndex: i,
				Provider:    target.Provider,
				Model:       target.Model,
				Code:        modelNotListed,
				Message:     target.Provider + " does not list this model",
			})
		}
	}
	return warnings
}

func modelListingEnabled(c *config.Config) bool {
	return c.Features["external_model_catalog"] && c.Features["provider_model_discovery"]
}

func (s *Server) writeModelUpdateResult(w http.ResponseWriter, r *http.Request, c *config.Config, version int64, model config.Model) {
	out := struct {
		Version  int64                 `json:"version"`
		Model    config.Model          `json:"model"`
		Warnings []modelListingWarning `json:"warnings,omitempty"`
	}{Version: version, Model: model}

	const catalogRoute = "GET /api/admin/catalog/models"
	session, ok := r.Context().Value(adminSessionContextKey{}).(adminSession)
	access, _ := r.Context().Value(scopedFeatureKey{}).(*scopedFeatureRights)
	if len(model.Targets) > 0 && model.Passthrough == nil && modelListingEnabled(c) && ok &&
		sessionRouteAllowed(session, catalogRoute) && planAdmitsRoute(access, session, catalogRoute) {
		// timeout-policy:outbound one advisory budget across all of this write's provider listings
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		out.Warnings = newModelListingCheck(c).warnings(ctx, s, model)
	}
	corekit.WriteJSON(w, http.StatusOK, out)
}

// StartModelListingChecks reviews the effective boot configuration and later
// publications. One worker coalesces pending publications to the latest
// version. No provider I/O runs on the publication path or under controlMu.
func (s *Server) StartModelListingChecks(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "modelListingChecks")
		var checkedVersion int64 = -1
		for ctx.Err() == nil {
			s.controlMu.Lock()
			c, network := s.providerNetworkSnapshot()
			version := s.version.Load()
			s.controlMu.Unlock()
			if version != checkedVersion && modelListingEnabled(c) {
				checkedVersion = version
				check := newModelListingCheck(c)
				captured := context.WithValue(ctx, providerNetworkContextKey{}, network)
				for _, model := range c.Models {
					if ctx.Err() != nil || s.version.Load() != version {
						break
					}
					for _, warning := range check.warnings(captured, s, model) {
						if ctx.Err() != nil || s.version.Load() != version {
							break
						}
						s.log.WarnContext(ctx, modelNotListed,
							"alias", redactCredentials(model.ID),
							"provider", redactCredentials(warning.Provider),
							"model", redactCredentials(warning.Model))
						s.recordModelNotListed(ctx, c, version, model.ID, warning)
					}
				}
			}

			select {
			case <-ctx.Done():
				return
			case <-s.modelListingChanged:
			}
		}
	}()
	return done
}
