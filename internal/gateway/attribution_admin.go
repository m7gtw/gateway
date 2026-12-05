package gateway

import (
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// withYAMLRequire shows a team's team_requirements entry next to its
// stored requirement; every key of the team gets their union.
func withYAMLRequire(c *config.Config, t *store.Team) {
	t.Require = t.Require.Clone()
	if yaml := c.TeamRequirementFor(t.ID); !yaml.Empty() {
		view := yaml.Clone()
		t.YAMLRequire = &view
	}
}
