package store

import (
	"context"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"slices"
	"strings"
	"time"
)

// These exact predicates are shared by every analytics aggregation, comparison
// and recent-event query. Authorization resolves Team before reaching the store.
var whereUsage = `occurred_at >= $1 AND occurred_at < $2 AND ($3 = '' OR principal = $3) AND ($4 = '' OR model = $4) AND ` + teamPredicate("team", "organization_id", "$5") + ` AND ($6 = '' OR provider = $6) AND ($7 = '' OR key_id = $7) AND ($8 = '' OR operation = $8) AND ($9::jsonb='{}'::jsonb OR tags @> $9::jsonb) AND ($10 = '' OR end_user = $10)`

// usageAggregates count requests, success, errors and latency over client
// requests only (countedRequest: helper calls and fallback attempts are
// left out); token sums and token reports cover every row.
var usageAggregates = `count(*) FILTER (WHERE ` + countedRequest("") + `), count(*) FILTER (WHERE ` + countedRequest("") + ` AND ` + succeededRow + `), count(*) FILTER (WHERE ` + countedRequest("") + ` AND ` + failedRow + `), coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0), count(*) FILTER (WHERE input_tokens IS NOT NULL OR output_tokens IS NOT NULL), coalesce(avg(duration_ms) FILTER (WHERE ` + countedRequest("") + `),0), coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE ` + countedRequest("") + `),0), count(*)`

// callAggregates are the same aggregates over every row: the by_origin and
// by_helper_kind rankings count the calls of each origin, so a helper
// sub-kind or an origin's fallback attempts show what they did.
const callAggregates = `count(*), count(*) FILTER (WHERE ` + succeededRow + `), count(*) FILTER (WHERE ` + failedRow + `), coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0), count(*) FILTER (WHERE input_tokens IS NOT NULL OR output_tokens IS NOT NULL), coalesce(avg(duration_ms),0), coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms),0), count(*)`

// UsageOrigins are the origins of a request, in display order.
var UsageOrigins = []string{"app", "evaluation", "experiment", "playground", "helper", "shadow", "replay"}

// originExpr reads a row's origin: a row written before the column, or
// with evaluation_tracing off, is app.
func originExpr(column string) string { return "coalesce(" + column + ",'app')" }

// originClause is the origin filter as a fixed SQL fragment: the value is
// one of UsageOrigins, never text from a request, so it needs no bind
// parameter (the shared predicates keep their parameter numbers).
func originClause(column, origin string) string {
	if origin == "" || !slices.Contains(UsageOrigins, origin) {
		return ""
	}
	return " AND " + originExpr(column) + "='" + origin + "'"
}

// originPredicate is the same filter over a bind parameter.
func originPredicate(column, param string) string {
	return "(" + param + " = '' OR " + originExpr(column) + " = " + param + ")"
}

func whereUsageOf(f Filter) string {
	return whereUsage + originClause("origin", f.Origin) + helperKindClause("helper_kind", f.HelperKind)
}

func usageArgs(f Filter) []any {
	tags, _ := usageTagsJSON(f.Tags)
	return []any{f.From, f.To, f.Principal, f.Model, f.Team, f.Provider, f.KeyID, f.Operation, tags, f.EndUser}
}

func analyticsGranularity(f Filter) string {
	if f.To.Sub(f.From) > 7*24*time.Hour {
		return "day"
	}
	return "hour"
}

func (s *Store) Summary(ctx context.Context, f Filter) (Summary, error) {
	var v Summary
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil {
		return v, ErrConflict
	}
	coverage, err := s.rollupSpan(ctx, f)
	if err != nil {
		return v, err
	}
	if coverage != nil {
		return s.mixedSummary(ctx, f, coverage)
	}
	err = s.pool.QueryRow(ctx, `SELECT `+usageAggregates+` FROM gateway_usage_events WHERE `+whereUsageOf(f), usageArgs(f)...).Scan(&v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls)
	return v, err
}

func (s *Store) usageBreakdown(ctx context.Context, f Filter, column string) ([]Breakdown, error) {
	return s.usageBreakdownOf(ctx, f, column, usageAggregates, "")
}

// usageBreakdownOf groups by column with the given aggregates; extra is a
// fixed predicate. Both come from the fixed internal lists, never input.
func (s *Store) usageBreakdownOf(ctx context.Context, f Filter, column, aggregates, extra string) ([]Breakdown, error) {
	result := []Breakdown{}
	rows, err := s.pool.Query(ctx, `SELECT `+column+`, `+aggregates+` FROM gateway_usage_events WHERE `+whereUsageOf(f)+extra+` GROUP BY 1 ORDER BY 2 DESC,count(*) DESC,1 LIMIT 21`, usageArgs(f)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Breakdown
		if err := rows.Scan(&v.Name, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func (s *Store) StatusBreakdown(ctx context.Context, f Filter) ([]Breakdown, error) {
	items, err := s.usageBreakdown(ctx, f, "status::text")
	if len(items) > 20 {
		items = items[:20]
	}
	return items, err
}

// AttachStatusBreakdown keeps truncation metadata beside the optional groups.
func (s *Store) AttachStatusBreakdown(ctx context.Context, f Filter, r *Report) error {
	items, err := s.usageBreakdown(ctx, f, "status::text")
	if len(items) > 20 {
		items = items[:20]
		r.TruncatedDimensions = append(r.TruncatedDimensions, "by_status")
	}
	r.ByStatus = items
	return err
}

// AttachOriginBreakdown adds by_origin: the requests of the
// filter by how they entered the gateway.
func (s *Store) AttachOriginBreakdown(ctx context.Context, f Filter, r *Report) error {
	items, err := s.usageBreakdownOf(ctx, f, originExpr("origin"), callAggregates, "")
	if err != nil {
		return err
	}
	r.ByOrigin = items
	// The helper calls by sub-kind, counted as calls.
	r.ByHelperKind, err = s.usageBreakdownOf(ctx, f, helperKindExpr("helper_kind"), callAggregates, " AND origin='helper'")
	return err
}

func (s *Store) Analytics(ctx context.Context, f Filter) (Report, error) {
	r := Report{BucketSeconds: 3600, DimensionLimit: 20, TruncatedDimensions: []string{}, From: f.From, To: f.To, Timeline: []Point{}, ByModel: []Breakdown{}, ByProvider: []Breakdown{}, ByPrincipal: []Breakdown{}, ByTeam: []Breakdown{}, ByKey: []Breakdown{}, ByOperation: []Breakdown{}, Recent: []UsageEvent{}}
	if analyticsGranularity(f) == "day" {
		r.BucketSeconds = 86400
	}
	var err error
	if config.ValidateUsageTags(f.Tags, config.MaxUsageTagFilters) != nil || f.TagDimension != "" && !config.ValidUsageTagToken(f.TagDimension) {
		return r, ErrConflict
	}
	if r.RollupCoverage, err = s.rollupSpan(ctx, f); err != nil {
		return r, err
	}
	if r.RollupCoverage != nil {
		return s.rollupAnalytics(ctx, f, r)
	}
	if r.Summary, err = s.Summary(ctx, f); err != nil {
		return r, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT date_trunc('%s', occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket, `+usageAggregates+` FROM gateway_usage_events WHERE `+whereUsageOf(f)+` GROUP BY bucket ORDER BY bucket`, analyticsGranularity(f)), usageArgs(f)...)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var v Point
		if err := rows.Scan(&v.Time, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls); err != nil {
			rows.Close()
			return r, err
		}
		r.Timeline = append(r.Timeline, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return r, err
	}
	for _, g := range []struct {
		column string
		name   string
		out    *[]Breakdown
	}{{"model", "by_model", &r.ByModel}, {"provider", "by_provider", &r.ByProvider}, {"principal", "by_principal", &r.ByPrincipal}, {"team", "by_team", &r.ByTeam}, {"key_id", "by_key", &r.ByKey}, {"operation", "by_operation", &r.ByOperation}} {
		*g.out, err = s.usageBreakdown(ctx, f, g.column)
		if len(*g.out) > 20 {
			*g.out = (*g.out)[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, g.name)
		}
		if err != nil {
			return r, err
		}
	}
	if f.EndUserBreakdown {
		// Events without a declared end user are excluded from the ranking
		// instead of being shown as one anonymous bucket.
		r.ByEndUser, err = s.endUserBreakdown(ctx, f)
		if err != nil {
			return r, err
		}
		if len(r.ByEndUser) > 20 {
			r.ByEndUser = r.ByEndUser[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, "by_end_user")
		}
	}
	if f.TagDimension != "" {
		r.TagDimension = f.TagDimension
		r.ByTag, err = s.usageTagBreakdown(ctx, f)
		if err != nil {
			return r, err
		}
		if len(r.ByTag) > 20 {
			r.ByTag = r.ByTag[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, "by_tag")
		}
	}
	return r, s.recentEvents(ctx, f, &r)
}

func (s *Store) recentEvents(ctx context.Context, f Filter, r *Report) error {
	rows, err := s.pool.Query(ctx, `SELECT occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(project_id,''),coalesce(key_created_by,''),coalesce(end_user,''),ttfb_ms FROM gateway_usage_events WHERE `+whereUsageOf(f)+` ORDER BY occurred_at DESC,id DESC LIMIT 50`, usageArgs(f)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e UsageEvent
		if err := rows.Scan(&e.At, &e.RequestID, &e.TraceID, &e.Principal, &e.KeyID, &e.Team, &e.Operation, &e.Model, &e.Provider, &e.Status, &e.DurationMS, &e.InputTokens, &e.OutputTokens, &e.Tags, &e.OwnerKind, &e.OwnerID, &e.ProjectID, &e.KeyCreatedBy, &e.EndUser, &e.TTFBMS); err != nil {
			return err
		}
		r.Recent = append(r.Recent, e)
	}
	return rows.Err()
}

// rollupAnalytics answers summary, daily timeline and the dimension rankings
// from rollups plus raw edges. Rankings rollups do not carry (end user, tag
// dimension) and the 50 recent events still read raw events, which stay cheap
// because they are bounded.
func (s *Store) rollupAnalytics(ctx context.Context, f Filter, r Report) (Report, error) {
	c := r.RollupCoverage
	var err error
	if r.Summary, err = s.mixedSummary(ctx, f, c); err != nil {
		return r, err
	}
	if r.Timeline, err = s.mixedTimeline(ctx, f, c); err != nil {
		return r, err
	}
	for _, g := range []struct {
		column string
		name   string
		out    *[]Breakdown
	}{{"model", "by_model", &r.ByModel}, {"provider", "by_provider", &r.ByProvider}, {"principal", "by_principal", &r.ByPrincipal}, {"team", "by_team", &r.ByTeam}, {"key_id", "by_key", &r.ByKey}, {"operation", "by_operation", &r.ByOperation}} {
		if *g.out, err = s.mixedBreakdown(ctx, f, c, g.column); err != nil {
			return r, err
		}
		if len(*g.out) > 20 {
			*g.out = (*g.out)[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, g.name)
		}
	}
	if f.EndUserBreakdown {
		if r.ByEndUser, err = s.endUserBreakdown(ctx, f); err != nil {
			return r, err
		}
		if len(r.ByEndUser) > 20 {
			r.ByEndUser = r.ByEndUser[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, "by_end_user")
		}
	}
	if f.TagDimension != "" {
		r.TagDimension = f.TagDimension
		if r.ByTag, err = s.usageTagBreakdown(ctx, f); err != nil {
			return r, err
		}
		if len(r.ByTag) > 20 {
			r.ByTag = r.ByTag[:20]
			r.TruncatedDimensions = append(r.TruncatedDimensions, "by_tag")
		}
	}
	return r, s.recentEvents(ctx, f, &r)
}

func (s *Store) usageTagBreakdown(ctx context.Context, f Filter) ([]Breakdown, error) {
	result := []Breakdown{}
	rows, err := s.pool.Query(ctx, `SELECT coalesce(tags->>$11,''),`+usageAggregates+` FROM gateway_usage_events WHERE `+whereUsageOf(f)+` GROUP BY 1 ORDER BY 2 DESC,count(*) DESC,1 LIMIT 21`, append(usageArgs(f), f.TagDimension)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Breakdown
		if err = rows.Scan(&v.Name, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func (s *Store) endUserBreakdown(ctx context.Context, f Filter) ([]Breakdown, error) {
	result := []Breakdown{}
	rows, err := s.pool.Query(ctx, `SELECT end_user, `+usageAggregates+` FROM gateway_usage_events WHERE `+whereUsageOf(f)+` AND end_user IS NOT NULL GROUP BY 1 ORDER BY 2 DESC,count(*) DESC,1 LIMIT 21`, usageArgs(f)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Breakdown
		if err := rows.Scan(&v.Name, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.P95LatencyMS, &v.Calls); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// OrganizationTeamFilter is the Team filter value that selects the rows of
// an organization. Team and organization IDs never contain ":" or "/"
// (lowercase words, digits, "_" and "-"), so the forms below cannot collide
// with a team.
func OrganizationTeamFilter(organizationID string) string { return "org:" + organizationID }

// RecordedTeamFilter is the Team filter value that selects what one team
// recorded in one organization: the read of an organization-scoped reader
// (an organization administrator), who reads through the organization on
// the row and so keeps reading a team's rows after the team left.
func RecordedTeamFilter(organizationID, team string) string {
	return "org:" + organizationID + "/" + team
}

// SplitTeamFilter reads a Team filter value: one team in its current
// organization (organization empty), an organization's rows (team empty),
// or one team's rows of one organization.
func SplitTeamFilter(filter string) (organization, team string) {
	rest, ok := strings.CutPrefix(filter, "org:")
	if !ok {
		return "", filter
	}
	organization, team, _ = strings.Cut(rest, "/")
	return organization, team
}

// teamPredicate is the Team filter of every read of recorded usage: the
// request log, its totals, the daily rollups and the valuation. A request
// belongs to the organization it ran in: past spend
// stays with the former organization when a team moves, and is never
// rewritten. column and organization are the row's team and organization;
// param holds one of three forms:
//
//   - a team: its rows of its current organization. A team-scoped reader
//     follows the team, and does not read what it recorded elsewhere.
//   - OrganizationTeamFilter: the rows recorded in that organization,
//     whichever team recorded them and wherever that team is now.
//   - RecordedTeamFilter: the same, of one team.
//
// A row with no organization recorded (organizations off when it was
// written, or written before the column existed) stays with its team: it
// counts for the organization its team is in now. One expression for
// events, rollups and valuation keeps a report's rollup days and its raw
// edges in agreement.
func teamPredicate(column, organization, param string) string {
	named := "split_part(" + param + ",'/',2)"
	org := "split_part(substr(" + param + ",5),'/',1)"
	return "(" + param + " = '' OR (NOT starts_with(" + param + ",'org:') AND " + column + " = " + param + " AND " + inOrganizationOf(organization, param) + ") OR (starts_with(" + param + ",'org:') AND (" + named + " = '' OR " + column + " = " + named + ") AND (" + organization + " = " + org + " OR ((" + noOrganization(organization) + ") AND " + column + " IN (SELECT id FROM gateway_teams WHERE organization_id = " + org + ")))))"
}

// TeamScope is a Team filter resolved against the team catalogue, for a
// store that cannot join it (the analytics store). All is no filter. A
// row passes when its team is Team (or any, when Team is empty) and its
// organization is Organization, or it records none and its team is one of
// Current. For the first form of teamPredicate (one team, followed to its
// current organization) Organization is that organization and Current
// holds the team.
type TeamScope struct {
	All          bool
	Team         string
	Organization string
	Current      []string
}

// ResolveTeamFilter reads what teamPredicate reads from gateway_teams, in
// one statement.
func (s *Store) ResolveTeamFilter(ctx context.Context, filter string) (TeamScope, error) {
	if filter == "" {
		return TeamScope{All: true}, nil
	}
	organization, team := SplitTeamFilter(filter)
	scope := TeamScope{Team: team, Organization: organization, Current: []string{}}
	if organization == "" {
		// One team: the organization is the team's own. A team with no
		// stored row has none, and reads only rows that record none.
		orgs, err := s.CurrentOrganizations(ctx, []string{team})
		if err != nil {
			return scope, err
		}
		scope.Organization, scope.Current = orgs[team], []string{team}
		return scope, nil
	}
	teams, err := s.OrganizationTeams(ctx, organization)
	if err != nil {
		return scope, err
	}
	for _, id := range teams {
		if team == "" || id == team {
			scope.Current = append(scope.Current, id)
		}
	}
	return scope, nil
}
