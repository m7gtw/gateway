// Package auditexplorer is the Enterprise audit explorer and its CSV
// export (audit_explorer, audit_export), under the m7gtw Enterprise License:
// reading the administrative audit trail by window, actor, action,
// target and request. Writing the trail stays in the core.
package auditexplorer

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

type module struct{ h eehooks.AuditExplorerHost }

var errNoStorage = errors.New("no database configured")

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.AuditExplorerRoute {
		return eehooks.AuditExplorerRoute{Pattern: pattern, Handler: func(h eehooks.AuditExplorerHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.AuditExplorerRoutes = append(eehooks.AuditExplorerRoutes,
		route("GET /api/admin/audit", func(m *module) http.HandlerFunc { return m.adminAudit }),
		route("GET /api/admin/audit/export", func(m *module) http.HandlerFunc { return m.adminAuditExport }),
	)
}

func (m *module) adminAudit(w http.ResponseWriter, r *http.Request) {
	if !m.h.RequireSession(w, r, false) {
		return
	}
	if !m.h.Config(r).Features["audit_explorer"] {
		m.h.Problem(w, 404, "feature_disabled", "Audit explorer is disabled")
		return
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Audit storage unavailable", errNoStorage)
		return
	}
	filter, ok := m.parseAuditFilter(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	var err error
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			m.h.Problem(w, 400, "invalid_limit", "Limit must be 1–100")
			return
		}
	}
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 || offset > 10000 {
			m.h.Problem(w, 400, "invalid_offset", "Offset must be 0–10000")
			return
		}
	}
	filter.Limit, filter.Offset = limit, offset
	if own := m.h.SessionOrganization(r); own != "" {
		// An organization admin sees only its organization's events.
		filter.OrganizationID = own
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	page, err := m.h.Store().ListAudit(ctx, filter)
	if err != nil {
		m.h.FailAs(w, r, "audit_query_failed", 503, "storage_unavailable", "Audit temporarily unavailable", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

func (m *module) parseAuditFilter(w http.ResponseWriter, r *http.Request) (store.AuditFilter, bool) {
	from, to, err := m.h.AdminRange(r)
	if err != nil {
		m.h.Problem(w, 400, "invalid_range", "Range must be valid and within 90 days")
		return store.AuditFilter{}, false
	}
	q := r.URL.Query()
	for _, name := range []string{"request_id", "actor", "action", "target_id"} {
		if len(q.Get(name)) > 128 {
			m.h.Problem(w, 400, "invalid_filter", "Filter is too long")
			return store.AuditFilter{}, false
		}
	}
	if id := q.Get("request_id"); id != "" && !m.h.ValidRequestID(id) {
		m.h.Problem(w, 400, "invalid_request_id", "Invalid request ID")
		return store.AuditFilter{}, false
	}
	// Audit rows carry the database clock. Without an explicit "to" the
	// window stays open at the top: an upper bound from this process's clock
	// would hide a mutation committed a moment ago whenever the database
	// clock runs slightly ahead of it.
	if q.Get("to") == "" {
		to = openAuditEnd
	}
	return store.AuditFilter{From: from, To: to, RequestID: q.Get("request_id"), Actor: q.Get("actor"), Action: q.Get("action"), TargetID: q.Get("target_id")}, true
}

// openAuditEnd is the upper bound of an audit window the caller left open.
var openAuditEnd = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

const maxAuditExportRows = 10000

func (m *module) adminAuditExport(w http.ResponseWriter, r *http.Request) {
	if !m.h.RequireSession(w, r, false) {
		return
	}
	if !m.h.Config(r).Features["audit_explorer"] || !m.h.Config(r).Features["audit_export"] {
		m.h.Problem(w, 404, "feature_disabled", "Audit export is disabled")
		return
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, 503, "storage_unavailable", "Audit storage unavailable", errNoStorage)
		return
	}
	filter, ok := m.parseAuditFilter(w, r)
	if !ok {
		return
	}
	filter.Limit = maxAuditExportRows
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 15*time.Second)
	defer cancel()
	page, err := m.h.Store().ListAudit(ctx, filter)
	if err != nil {
		m.h.FailAs(w, r, "audit_export_failed", 503, "storage_unavailable", "Audit export unavailable", err)
		return
	}
	var output bytes.Buffer
	writer := csv.NewWriter(&output)
	_ = writer.Write([]string{"at", "source", "action", "target_id", "actor", "request_id", "version", "key_ownership"})
	for _, event := range page.Items {
		version := ""
		if event.Version != nil {
			version = strconv.FormatInt(*event.Version, 10)
		}
		_ = writer.Write([]string{event.At.UTC().Format(time.RFC3339Nano), m.h.CSVCell(event.Source), m.h.CSVCell(event.Action), m.h.CSVCell(event.TargetID), m.h.CSVCell(event.Actor), m.h.CSVCell(event.RequestID), version, m.h.CSVCell(string(event.KeyOwnership))})
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		m.h.Fail(w, r, 500, "export_failed", "Cannot create CSV", err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"m7gtw-audit.csv\"")
	w.Header().Set("Cache-Control", "no-store")
	if page.HasMore {
		w.Header().Set("X-Export-Truncated", "true")
	}
	_, _ = w.Write(output.Bytes())
}
