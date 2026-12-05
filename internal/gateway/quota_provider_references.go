package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
)

func (s *Server) validateQuotaProviderRegistry(ctx context.Context, c *config.Config, version int64) error {
	if s.store == nil {
		for _, p := range c.Quotas.Policies {
			if p.Subject == "provider" {
				return errNoStorage
			}
		}
		return nil
	}
	return s.store.ValidateQuotaProviderRegistry(ctx, c.Quotas, config.QuotaProviderIDs(c.Providers), version)
}
