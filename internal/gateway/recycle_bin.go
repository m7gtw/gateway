package gateway

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// listRecycleBin shows soft-deleted keys, teams and workloads. It is a global
// read: team-scoped roles never see other teams' tombstones.
func (s *Server) listRecycleBin(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	if !s.current(r).Features["recycle_bin"] {
		problem(w, 404, "feature_disabled", "Recycle bin is disabled")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Identity storage unavailable", errNoStorage)
		return
	}
	q := r.URL.Query()
	limit, offset := 50, 0
	var err error
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil {
			problem(w, 400, "invalid_page", "Invalid limit")
			return
		}
	}
	if v := q.Get("offset"); v != "" {
		if offset, err = strconv.Atoi(v); err != nil {
			problem(w, 400, "invalid_page", "Invalid offset")
			return
		}
	}
	if limit < 1 || limit > 100 {
		problem(w, 400, "invalid_page", "limit must be 1-100")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListDeleted(ctx, q.Get("kind"), limit+1, offset)
	if errors.Is(err, store.ErrInventoryFilter) {
		problem(w, 400, "invalid_filter", "kind must be key, team, workload or user; offset 0-10000")
		return
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Recycle bin unavailable", err)
		return
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	// Trash_restore: keys, teams and users inside the window can be
	// restored; workloads cannot.
	c := s.current(r)
	restore := c.Features["trash_restore"] && c.Features["reversible_disable"]
	if restore {
		now := time.Now()
		for i := range items {
			until := items[i].DeletedAt.Add(c.Trash.Window())
			if items[i].Kind != "workload" && until.After(now) {
				items[i].RestorableUntil = &until
			}
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"items": items, "has_more": more, "next_offset": offset + len(items), "restore": restore, "trash": map[string]any{"retention_days": int(c.Trash.Window().Hours() / 24)}})
}
