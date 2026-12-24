package config

import (
	"time"
)

// CatalogApproval is one row of the approved catalog archive
// (catalog_review): an administrator approved it from a reviewed draft.
// Rows are append-only; a row is in effect from EffectiveFrom until the
// next row of the same kind, provider and model, which archives it.
//
// Kind is "price" (text token rates in USD per million), "price_retired"
// (no approved price from EffectiveFrom on: the target is unpriced, never
// free), "model" (the exact model may be served through a wildcard alias)
// or "model_retired".
type CatalogApproval struct {
	ID               int64     `json:"id"`
	Kind             string    `json:"kind"`
	ProviderID       string    `json:"provider_id"`
	ModelID          string    `json:"model_id"`
	InputPerMillion  string    `json:"input_per_million,omitempty"`
	OutputPerMillion string    `json:"output_per_million,omitempty"`
	EffectiveFrom    time.Time `json:"effective_from"`
	Source           string    `json:"source"`
	SourceURL        string    `json:"source_url,omitempty"`
	DraftID          string    `json:"draft_id"`
	// InEffect says the database clock had reached EffectiveFrom when the
	// control snapshot was read. An immediate approval is stamped with the
	// database's now, which may be ahead of this process's clock: without
	// it a model approved a moment ago was not routable until the local
	// clock caught up.
	InEffect bool `json:"-"`
}

// catalogFamily is the kind family a row belongs to: a price row and a
// price retirement supersede each other, and so do the model rows.
func catalogFamily(kind string) string {
	if kind == "model" || kind == "model_retired" {
		return "model"
	}
	return "price"
}

// CatalogApprovalAt is the row in effect at now for one exact connection
// and model, if any: the latest row of that family that is in effect by the
// database clock of the control snapshot (InEffect) or whose effective date
// is not after now (ties broken by the later row). A retirement row is
// returned too, so the caller sees the target was deliberately unpriced.
// now is the current time: the snapshot holds the rows in effect and the
// scheduled ones, not the history, so a past instant is not answerable.
func (c *Config) CatalogApprovalAt(family, providerID, modelID string, now time.Time) (CatalogApproval, bool) {
	var best CatalogApproval
	found := false
	for _, row := range c.CatalogArchive {
		if catalogFamily(row.Kind) != family || row.ProviderID != providerID || row.ModelID != modelID || !row.InEffect && row.EffectiveFrom.After(now) {
			continue
		}
		if !found || row.EffectiveFrom.After(best.EffectiveFrom) || row.EffectiveFrom.Equal(best.EffectiveFrom) && row.ID > best.ID {
			best, found = row, true
		}
	}
	return best, found
}

// CatalogModelApproved says an exact model may be served through a
// wildcard alias while catalog_review is on.
func (c *Config) CatalogModelApproved(providerID, modelID string, now time.Time) bool {
	row, ok := c.CatalogApprovalAt("model", providerID, modelID, now)
	return ok && row.Kind == "model"
}

// wildcardServingApproved requires an approval for dynamic targets on
// connections that have an effective model decision in the review archive.
func (c *Config) wildcardServingApproved(concrete *Model, now time.Time) bool {
	if concrete == nil || !c.FeatureOn("catalog_review") || len(c.CatalogArchive) == 0 {
		return true
	}
	for _, target := range concrete.Targets {
		if !target.resolvedFromWildcard || c.CatalogModelApproved(target.Provider, target.Model, now) {
			continue
		}
		for _, row := range c.CatalogArchive {
			if row.ProviderID == target.Provider && catalogFamily(row.Kind) == "model" &&
				(row.InEffect || !row.EffectiveFrom.After(now)) {
				return false
			}
		}
	}
	return true
}
