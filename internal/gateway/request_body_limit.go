package gateway

import (
	"net/http"
	"strconv"

	"github.com/m7gtw/gateway/internal/config"
)

// mibText names a body limit for a refusal, in whole MiB.
func mibText(limit int64) string {
	return strconv.FormatInt(limit>>20, 10) + " MiB"
}

// withinModelBodyLimit applies the body limit of the model the request
// names. The route has already read the body up to its ceiling,
// which may be an override of another alias; a body above this model's own
// limit is refused with 413 before any provider work.
func (s *Server) withinModelBodyLimit(w http.ResponseWriter, r *http.Request, m *config.Model, chat bool, size int) bool {
	limit := s.current(r).RequestBodyLimit(m, chat)
	if int64(size) <= limit {
		return true
	}
	problem(w, http.StatusRequestEntityTooLarge, "request_too_large", "Request body exceeds the "+mibText(limit)+" limit of this model")
	return false
}
