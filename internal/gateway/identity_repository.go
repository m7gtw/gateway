package gateway

import "github.com/m7gtw/gateway/internal/identityrepo"

// SetIdentityRepository installs the internal identity component before serving.
// poolCapacity is the selected pool's applied maximum, not another engine's YAML.
// It supplies authentication/session authority; administrative writers and the
// public engine selector remain on the existing store until full conformance.
func (s *Server) SetIdentityRepository(repository identityrepo.Repository, poolCapacity int32) {
	s.identity = repository
	s.managedKeys.reset()
	s.identityKeys = nil
	if repository != nil {
		s.identityKeys = newUnknownKeyCache(repository, keyLookupSlots(poolCapacity))
	}
}

func (s *Server) identityRepository() identityrepo.Repository {
	if s.identity != nil {
		return s.identity
	}
	if s.store != nil {
		return s.store
	}
	return nil
}
