package gateway

import (
	"net/http"

	"github.com/m7gtw/gateway/internal/store"
)

// noteSessionStorage records, for the request, a console session lookup
// that failed because the database did not answer (store.Unavailable): the
// request is then refused with 503 storage_unavailable instead of 401, so a
// slow database never sends a signed-in person back to the sign-in page. A
// lookup that answered (no such user, a revoked session) records nothing
// and keeps its 401.
func (s *Server) noteSessionStorage(r *http.Request, err error) {
	if !store.Unavailable(err) {
		return
	}
	if u := usageFor(r); u != nil && u.sessionStorageUnavailable == nil {
		u.sessionStorageUnavailable = err
	}
}

// refuseSession answers a request whose console session was not admitted:
// 503 when a lookup of it could not be answered (the database, or native
// MFA state), 401 otherwise. Every place that answers "session required"
// after readSession goes through it.
func (s *Server) refuseSession(w http.ResponseWriter, r *http.Request, message string) {
	if u := usageFor(r); u != nil {
		if u.sessionStorageUnavailable != nil {
			s.fail(w, r, 503, "storage_unavailable", "Console session storage unavailable; sign-in is kept, retry shortly", u.sessionStorageUnavailable)
			return
		}
		if u.mfaStateUnavailable != nil {
			s.fail(w, r, 503, "authentication_state_unavailable", "Console authentication state unavailable", u.mfaStateUnavailable)
			return
		}
	}
	problem(w, 401, "unauthorized", message)
}
