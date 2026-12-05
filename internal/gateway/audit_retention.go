package gateway

import (
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The governance checks shared by audit retention (Enterprise, in
// ee/auditretention), audit tamper evidence and end-user deletion.

func (s *Server) governanceEnabled(w http.ResponseWriter, r *http.Request, write bool, feature, label string) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	session, ok := s.readSession(r)
	if !ok || session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Global administrator required")
		return false
	}
	if !s.current(r).Features[feature] {
		problem(w, 404, "feature_disabled", label+" is disabled")
		return false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", label+" storage unavailable", errNoStorage)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

func governanceText(v string, max int, required bool) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", !required
	}
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > max {
		return "", false
	}
	for _, c := range v {
		if unicode.IsControl(c) {
			return "", false
		}
	}
	return v, true
}
