package gateway

import "github.com/m7gtw/gateway/internal/quotarepo"

// SetQuotaRepository installs the internal financial component before serving.
// Public engine configuration and administrative writers require full-engine acceptance.
func (s *Server) SetQuotaRepository(repository quotarepo.Repository) { s.quota = repository }
func (s *Server) quotaRepository() quotarepo.Repository {
	if s.quota != nil {
		return s.quota
	}
	if s.store != nil {
		return s.store
	}
	return nil
}
