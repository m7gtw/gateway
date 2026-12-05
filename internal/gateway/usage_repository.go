package gateway

import "github.com/m7gtw/gateway/internal/usagerepo"

// SetUsageRepository installs the event/valuation/receipt writer before serving.
// It does not select a public engine or replace filtered history/session stores.
func (s *Server) SetUsageRepository(repository usagerepo.Repository) { s.usageWriter = repository }

func (s *Server) usageRepository() usagerepo.Repository {
	if s.usageWriter != nil {
		return s.usageWriter
	}
	if s.store != nil {
		return s.store
	}
	return nil
}
