package quotarepo

import (
	"github.com/m7gtw/gateway/internal/config"
	"strings"
)

// AlertApplies retains the expanded end-user counter identity and exact team
// boundary; a team prefix without an end-user suffix never grants a match.
func AlertApplies(p config.QuotaPolicy, c Charge) bool {
	if len(p.Clients) > 0 {
		// A clients policy alerts on each listed client's own
		// counter, never on the subject's counter of another policy.
		if c.Subject != config.QuotaClientSubject || c.Dimension != p.BudgetPeriod {
			return false
		}
		for _, client := range p.Clients {
			if c.SubjectID == config.QuotaClientCounterID(p, client) {
				return true
			}
		}
		return false
	}
	if c.Subject != p.Subject || c.Dimension != p.BudgetPeriod {
		return false
	}
	if p.Subject == "end_user" {
		prefix := p.SubjectID + "/"
		return p.SubjectID != "" && strings.HasPrefix(c.SubjectID, prefix) && len(c.SubjectID) > len(prefix)
	}
	return c.SubjectID == p.SubjectID
}
