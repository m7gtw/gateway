package gateway

import (
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The JSON-based configuration clone drops fields that are not serialized;
// the catalog archive is copied whole so the database-clock flag survives
// every published configuration.
func TestCloneConfigKeepsCatalogArchiveInEffect(t *testing.T) {
	row := config.CatalogApproval{ID: 7, Kind: "model", ProviderID: "oa", ModelID: "m", EffectiveFrom: time.Now().Add(time.Minute), InEffect: true}
	c := &config.Config{CatalogArchive: []config.CatalogApproval{row}}
	out, err := cloneConfig(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.CatalogArchive) != 1 || !out.CatalogArchive[0].InEffect || out.CatalogArchive[0].ID != 7 {
		t.Fatalf("cloned archive %+v", out.CatalogArchive)
	}
	out.CatalogArchive[0].InEffect = false
	if !c.CatalogArchive[0].InEffect {
		t.Fatal("the clone shares the original's rows")
	}
}
