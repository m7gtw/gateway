package clickhousestore

import (
	"context"
	"errors"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Request logs, the same rows as ListUsage in
// internal/store/postgres.go for the same filter. LIMIT 1 BY id hides a
// duplicate a lost copy session may leave until ReplacingMergeTree merges
// it. Request lookups stay on PostgreSQL: a reused request ID's latest
// event may be newer than the copy, and exact lookups are faster there.

// ErrUnsupportedFilter: a filter only PostgreSQL answers (the client
// address filter reads a table that is not copied).
var ErrUnsupportedFilter = errors.New("filter is answered by PostgreSQL only")

func logOrder(sort, order string) (string, error) {
	if sort == "" {
		sort = "at"
	}
	if order == "" {
		order = "desc"
	}
	column := map[string]string{"at": "occurred_at", "duration_ms": "duration_ms", "status": "status"}[sort]
	direction := map[string]string{"asc": "ASC", "desc": "DESC"}[order]
	if column == "" || direction == "" {
		return "", store.ErrLogOrdering
	}
	return column + " " + direction + ", id " + direction, nil
}

// ListUsage is one page of the request log. scope is the filter's Team
// value resolved against the team catalogue (store.ResolveTeamFilter, by
// the caller).
func (s *Store) ListUsage(ctx context.Context, f store.LogFilter, scope store.TeamScope) (store.LogPage, error) {
	page := store.LogPage{Items: []store.UsageEvent{}}
	ordering, err := logOrder(f.Sort, f.Order)
	if err != nil {
		return page, err
	}
	where, args, err := s.logWhere(ctx, f, scope)
	if err != nil {
		return page, err
	}
	args = append(args, f.Limit+1, f.Offset)
	items, ids, err := scanEvents(s, ctx, `SELECT `+eventColumns+` FROM `+s.qualified()+` WHERE `+where+` ORDER BY `+ordering+` LIMIT 1 BY id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return page, err
	}
	if len(items) > f.Limit {
		page.HasMore, items = true, items[:f.Limit]
	}
	page.Items, page.RowIDs = items, ids[:len(items)]
	if page.HasMore && f.Offset+len(page.Items) <= 10000 {
		page.NextOffset = f.Offset + len(page.Items)
	} else {
		page.HasMore = false
	}
	return page, nil
}

// logWhere is the predicate of a request log read, bound in text order.
func (s *Store) logWhere(ctx context.Context, f store.LogFilter, scope store.TeamScope) (string, []any, error) {
	if (f.OwnerKind == "") != (f.OwnerID == "") || (f.OwnerKind != "" && config.ValidateOwnerShape(&config.KeyOwner{Kind: f.OwnerKind, ID: f.OwnerID}) != nil) {
		return "", nil, store.ErrConflict
	}
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil {
		return "", nil, store.ErrConflict
	}
	if f.ClientPrefix != "" {
		return "", nil, ErrUnsupportedFilter
	}
	a := Analytics{Store: s, Scope: func(context.Context, string) (store.TeamScope, error) { return scope, nil }}
	// The analytics predicate covers the window, principal, model, team or
	// organization, provider, key, operation, end user and tags.
	base := f.Filter
	w, args, err := a.where(ctx, base)
	if err != nil {
		return "", nil, err
	}
	parts := []string{w}
	add := func(cond string, v ...any) {
		parts = append(parts, cond)
		args = append(args, v...)
	}
	if f.RequestID != "" {
		add("request_id = ?", f.RequestID)
	}
	if f.TraceID != "" {
		add("trace_id = ?", f.TraceID)
	}
	switch f.Status {
	case "all":
	// An answer the provider cut after it started keeps the status the
	// client received (usually 200) and one of the cut answer codes:
	// it is an error, as in PostgreSQL.
	case "success":
		add("NOT " + failedRow)
	case "error":
		add(failedRow)
	default:
		// PostgreSQL matches nothing for an unknown status word.
		add("0")
	}
	if f.StatusCode != 0 {
		add("status = ?", int32(f.StatusCode)) // #nosec G115 -- filter validated as an HTTP status code
	}
	if f.ProjectID != "" {
		add("project_id = ?", f.ProjectID)
	}
	if f.OwnerKind != "" {
		add("owner_kind = ? AND owner_id = ?", f.OwnerKind, f.OwnerID)
	}
	if f.SessionID != "" {
		add("session_id = ?", f.SessionID)
	}
	if f.Query != nil {
		// The query of the logs scope: bound in text order.
		p, err := store.CompileTraceExpr(querylang.ScopeLogs, f.Query, chLogDialect(&args))
		if err != nil {
			return "", nil, err
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, " AND "), args, nil
}

// LogFacet counts the rows of a request log filter by the values of one
// field, as the database's LogFacet does.
func (s *Store) LogFacet(ctx context.Context, f store.LogFilter, field string, scope store.TeamScope) ([]store.FacetCount, error) {
	// The facet's own bound value (a tag name) comes first in the text.
	args := []any{}
	expr, array, err := store.FacetExpr(querylang.ScopeLogs, field, chLogDialect(&args))
	if err != nil {
		return nil, err
	}
	// One row per request first (the copy may hold a twin until it is
	// merged), then the values: an array is unfolded after that.
	value := "toString(v0)"
	if array {
		value = "arrayJoin(v0)"
	}
	where, more, err := s.logWhere(ctx, f, scope)
	if err != nil {
		return nil, err
	}
	args = append(args, more...)
	out := []store.FacetCount{}
	rows, err := s.conn.Query(ctx, `SELECT v, toInt64(count()) AS n FROM (SELECT `+value+` AS v FROM (SELECT `+expr+` AS v0 FROM `+s.qualified()+` WHERE `+where+` LIMIT 1 BY id)) WHERE v != '' GROUP BY v ORDER BY n DESC, v LIMIT 50`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c store.FacetCount
		if err := rows.Scan(&c.Value, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
