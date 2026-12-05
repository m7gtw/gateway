package config

import (
	"testing"
	"time"
)

// An immediate approval is stamped with the database clock, which may be
// ahead of the gateway's; the snapshot marks it in effect (a model
// approved a moment ago was not routable until the local clock caught up).
func TestCatalogApprovalInEffectByTheDatabaseClock(t *testing.T) {
	now := time.Now()
	ahead := CatalogApproval{ID: 1, Kind: "model", ProviderID: "oa", ModelID: "new-model", EffectiveFrom: now.Add(2 * time.Second)}
	c := &Config{CatalogArchive: []CatalogApproval{ahead}}
	if c.CatalogModelApproved("oa", "new-model", now) {
		t.Fatal("a row the database had not reached yet is in effect")
	}
	ahead.InEffect = true
	c.CatalogArchive = []CatalogApproval{ahead}
	if !c.CatalogModelApproved("oa", "new-model", now) {
		t.Fatal("a row in effect by the database clock is not approved")
	}
	// A later in-effect row still supersedes an earlier one, and a scheduled
	// row (not in effect) waits for its time.
	retired := CatalogApproval{ID: 2, Kind: "model_retired", ProviderID: "oa", ModelID: "new-model", EffectiveFrom: now.Add(3 * time.Second), InEffect: true}
	scheduled := CatalogApproval{ID: 3, Kind: "model", ProviderID: "oa", ModelID: "new-model", EffectiveFrom: now.Add(time.Hour)}
	c.CatalogArchive = []CatalogApproval{ahead, retired, scheduled}
	if c.CatalogModelApproved("oa", "new-model", now) {
		t.Fatal("the later retirement in effect did not supersede the approval")
	}
	if !c.CatalogModelApproved("oa", "new-model", now.Add(2*time.Hour)) {
		t.Fatal("the scheduled approval did not take effect at its time")
	}
}
