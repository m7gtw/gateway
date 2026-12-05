package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

func (s *Server) quotaTemporaryHistory(w http.ResponseWriter, r *http.Request) {
	if !s.quotaReady(w, r, false) {
		return
	}
	values, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		problem(w, 400, "invalid_page", "Invalid history query")
		return
	}
	policyID := ""
	limit, offset := 25, 0
	for key, entries := range values {
		if len(entries) != 1 {
			problem(w, 400, "invalid_page", "History page fields must appear once")
			return
		}
		switch key {
		case "policy_id":
			policyID = entries[0]
		case "limit":
			limit, e = strconv.Atoi(entries[0])
		case "offset":
			offset, e = strconv.Atoi(entries[0])
		default:
			problem(w, 400, "invalid_page", "Unsupported history page field")
			return
		}
		if e != nil {
			problem(w, 400, "invalid_page", "Invalid history page")
			return
		}
	}
	if !store.ValidQuotaTemporaryHistoryPage(policyID, limit, offset) {
		problem(w, 400, "invalid_page", "History limit must be 1–100, offset 0–10000 and policy ID canonical")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	page, e := s.store.QuotaTemporaryHistory(ctx, policyID, limit, offset)
	if e != nil {
		s.quotaError(w, r, e)
		return
	}
	adminJSONResponse(w, page)
}
