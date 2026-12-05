package gateway

import (
	"net/http"

	"github.com/m7gtw/gateway/internal/config"
)

// authenticateJWT accepts only the inference trust domain. Returning nil,nil
// means invalid/unbound; ErrJWTUnavailable means verification/storage failed
// closed. The caller subsequently applies ordinary scopes and team policy.
func (s *Server) authenticateJWT(r *http.Request, token string) (*config.Key, error) {
	c := s.current(r)
	if !c.Features["jwt_inference"] {
		return nil, nil
	}
	if s.jwtAuth == nil || c.JWTAuth == nil || s.jwtAuth.fingerprint != c.JWTAuth.TrustFingerprint() {
		return nil, ErrJWTUnavailable
	}
	subject, err := s.jwtAuth.verify(r.Context(), token)
	if err == errJWTInvalid {
		return nil, nil
	}
	if err != nil {
		return nil, ErrJWTUnavailable
	}
	if s.identityRepository() == nil {
		return nil, ErrJWTUnavailable
	}
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	key, err := s.identityRepository().LookupJWTIdentity(ctx, s.jwtAuth.fingerprint, subject, c.JWTAuth.BaseKey(subject))
	if err != nil {
		return nil, ErrJWTUnavailable
	}
	return key, nil
}
