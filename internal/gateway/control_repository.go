package gateway

import "github.com/m7gtw/gateway/internal/controlrepo"

// SetControlRepository installs the internal control component before serving.
// It supplies refresh/validation only; admin writers and full engine selection
// are exposed after all persistence responsibilities exist.
func (s *Server) SetControlRepository(repository controlrepo.Repository) { s.control = repository }
func (s *Server) controlRepository() controlrepo.Repository {
	if s.control != nil {
		return s.control
	}
	if s.store != nil {
		return s.store
	}
	return nil
}
