package store

import (
	"context"
	"sort"
	"strings"
)

// The organization rule of recorded data.
//
// A request, a capture, a span, a score, a comment and an experiment run
// belong to the organization they were recorded in. A team keeps its ID when
// it moves to another organization, so a filter by team alone would hand the
// team, and the administrators of its new organization, what it recorded
// under the former one. Every team-scoped read of recorded data therefore
// also asks that the row's organization is the team's current one. A row
// with no organization recorded (organizations off when it was written, or
// written before the column existed) counts: it stays with its team.
//
// An unscoped read (a global administrator, who stands above every
// organization) is not narrowed: the fragments below are only joined to a
// team scope.
//
// The fragments are SQL text built from fixed column names, never from a
// request value.

// noOrganization matches a row that records no organization.
func noOrganization(column string) string {
	return column + ` IS NULL OR ` + column + `=''`
}

// inCurrentOrganization limits one team's recorded rows to its current
// organization. $1 is the team; column is the row's organization_id. The
// team's organization is read once for the statement (an uncorrelated
// subquery), so the filter costs one comparison per row.
func inCurrentOrganization(column string) string {
	return ` AND ` + inOrganizationOf(column, "$1")
}

// recordedIn is the organization rule of a read of one team's rows that an
// organization administrator may make for a team that left: with no
// organization named (an empty parameter) the team's rows of its current
// organization, as inOrganizationOf; with one, the rows the team recorded
// in that organization and no other (a row that records none stays with
// the team).
func recordedIn(column, team, organization string) string {
	qualified(organization)
	return `(CASE WHEN ` + organization + `='' THEN ` + inOrganizationOf(column, team) + ` ELSE ` + column + `=` + organization + ` END)`
}

// inOrganizationOf is inCurrentOrganization's condition for a team held by
// another bind parameter or by the row (a qualified column).
func inOrganizationOf(column, team string) string {
	qualified(team)
	return `(` + noOrganization(column) + ` OR ` + column + `=COALESCE((SELECT organization_id FROM gateway_teams WHERE id=` + team + `),''))`
}

// teamsCurrentOrganization is the same rule for a list of teams: team and
// column are the row's team and organization_id, teams the bind parameter
// holding the reader's teams (a text[]). The pairs are read once for the
// statement and hashed, so a scan pays one hash probe per row that records
// an organization, and none for the rows that do not.
func teamsCurrentOrganization(team, column, teams string) string {
	return `(` + noOrganization(column) + ` OR (` + team + `,` + column + `) IN (SELECT id,organization_id FROM gateway_teams WHERE id = ANY(` + teams + `::text[])))`
}

// teamScopeRows is the reader's team scope of a recorded table: every row
// for an unscoped reader (a NULL teams parameter), else teamRows.
func teamScopeRows(team, column, teams string) string {
	return `(` + teams + `::text[] IS NULL OR ` + teamRows(team, column, teams) + `)`
}

// A reader scope is a list of teams, and for an organization-scoped reader
// (an organization administrator) also names what it reads through the
// organization on the row, as two more kinds of entry in the same list:
//
//   - OrganizationScope(X): every row recorded in organization X,
//     whichever team recorded it and wherever that team is now;
//   - OrganizationTeamScope(X, T): the rows team T recorded in X.
//
// A team keeps its ID when it moves, so its former organization cannot
// reach what the team recorded there through the team: the team is no
// longer one of its teams, and following the team would hand over what it
// records elsewhere. The row's own organization is the path. The entries
// travel in the list because the list is the one parameter every scoped
// read already binds; they can never match a team (IDs hold no ":"), so a
// statement that reads team configuration by `team = ANY(list)` is not
// widened by them. Writes never take a list with these entries.
func OrganizationScope(organization string) string { return "org:" + organization }

// OrganizationTeamScope is the reader scope entry for one team's rows of
// one organization.
func OrganizationTeamScope(organization, team string) string {
	return "org:" + organization + "/" + team
}

// SplitReaderScope separates a reader scope into its teams, the
// organizations read whole and the (organization, team) pairs, for a store
// that cannot evaluate the entries in SQL (the analytics store) and for
// checks made in Go. A nil scope stays nil teams (an unscoped reader).
func SplitReaderScope(scope []string) (teams, organizations []string, pairs [][2]string) {
	if scope == nil {
		return nil, nil, nil
	}
	teams = []string{}
	for _, entry := range scope {
		rest, ok := strings.CutPrefix(entry, "org:")
		if !ok {
			teams = append(teams, entry)
			continue
		}
		if organization, team, found := strings.Cut(rest, "/"); found {
			pairs = append(pairs, [2]string{organization, team})
		} else {
			organizations = append(organizations, rest)
		}
	}
	return teams, organizations, pairs
}

// recordedForReader matches a row whose organization the reader reads by
// organization (the two entries above). A row that records none never
// matches: it stays with its team.
func recordedForReader(team, column, teams string) string {
	return `(('org:'||` + column + `) = ANY(` + teams + `::text[]) OR ('org:'||` + column + `||'/'||` + team + `) = ANY(` + teams + `::text[]))`
}

// teamRows is a reader scope over a recorded table (teams is never NULL
// here): the rows of the reader's teams recorded in each team's current
// organization, and the rows recorded in an organization the reader reads
// by organization.
func teamRows(team, column, teams string) string {
	return `((` + team + ` = ANY(` + teams + `::text[]) AND ` + teamsCurrentOrganization(team, column, teams) + `) OR ` + recordedForReader(team, column, teams) + `)`
}

// requestRowWindow is how far from a capture, a receipt or a step its
// request log row may be for a read through the organization: they are
// written within the request, and the longest request is hours.
const requestRowWindow = `interval '6 hours'`

// requestRows is teamRows for a row that records no organization and names
// a request (a capture, a receipt, a reservation, an agent step): the
// request log row nearest to it answers for both halves. For the
// organization half a request with no request log row matches nothing: the
// row cannot be shown to be the organization's.
//
// organization is the row's own organization_id (migration 270): when
// recorded it decides alone, as teamRows; the request log is asked only for
// a row that records none (see recordedOrganization).
func requestRows(team, request, at, organization, teams string) string {
	qualified(team, request, at, organization)
	// Only a request log row close to the row itself answers for the
	// organization half: a request ID the team uses again in another
	// organization has, until its own request log row is written (or for
	// good, when the request is refused), only the earlier row, and that
	// one must not make the new capture the former organization's.
	recorded := `COALESCE((SELECT ` + recordedForReader("ue.team", "ue.organization_id", teams) + ` FROM gateway_usage_events ue WHERE ue.request_id=` + request + ` AND ue.team=` + team + ` AND ue.occurred_at BETWEEN ` + at + `-` + requestRowWindow + ` AND ` + at + `+` + requestRowWindow + ` ORDER BY abs(extract(epoch FROM ue.occurred_at-` + at + `)),ue.id LIMIT 1),false)`
	return recordedOrganization(organization, teamRows(team, organization, teams), `((`+team+` = ANY(`+teams+`::text[]) AND `+requestInCurrentOrganization(team, request, at, "NULL")+`) OR `+recorded+`)`)
}

// recordedOrganization is the choice every row of migration 270 makes: the
// organization it recorded at write time when it has one, else fallback,
// the nearest-in-time rule its readers applied before. That rule compares
// the request log's time (the gateway's clock) with the row's (often the
// database's), so only rows that record no organization still depend on
// the two clocks agreeing: rows written before migration 270 that its
// backfill could not place, and request-bound rows of a request that
// recorded none. organization "NULL" is a row with no such column.
func recordedOrganization(organization, recorded, fallback string) string {
	if organization == "NULL" {
		return fallback
	}
	return `(CASE WHEN ` + organization + ` IS NOT NULL THEN ` + recorded + ` ELSE ` + fallback + ` END)`
}

// targetRows is teamRows for a row that names a target (a comment, a
// mention): targetInCurrentOrganization for the reader's teams, and for the
// organization half the organization recorded on the target itself (the
// request log row the note was written about, or the run). A prompt is
// team configuration and is never read by organization.
func targetRows(team, kind, id, at, organization, teams string) string {
	qualified(team, kind, id, at, organization)
	ledger := func(column string) string {
		// A row that records no organization answers false, not NULL: it
		// must end the lookup, not pass it on to the next row.
		row := `SELECT COALESCE(` + recordedForReader("ue.team", "ue.organization_id", teams) + `,false) FROM gateway_usage_events ue WHERE ue.` + column + `=` + id + ` AND ue.team=` + team
		return `COALESCE((` + row + ` AND ue.occurred_at<=` + at + ` ORDER BY ue.occurred_at DESC LIMIT 1),(` + row + ` AND ue.occurred_at>` + at + ` ORDER BY ue.occurred_at LIMIT 1),false)`
	}
	run := func(runID string) string {
		return `EXISTS(SELECT 1 FROM gateway_eval_runs er WHERE er.id=` + runID + ` AND er.team_id=` + team + ` AND ` + recordedForReader("er.team_id", "er.organization_id", teams) + `)`
	}
	recorded := `(CASE ` + kind + ` WHEN 'request' THEN ` + ledger("request_id") + ` WHEN 'session' THEN ` + ledger("session_id") + ` WHEN 'run_item' THEN ` + run(`split_part(`+id+`,'/',1)`) + ` WHEN 'run' THEN ` + run(id) + ` ELSE false END)`
	return recordedOrganization(organization, teamRows(team, organization, teams), `((`+team+` = ANY(`+teams+`::text[]) AND `+targetInCurrentOrganization(team, kind, id, at, "NULL")+`) OR `+recorded+`)`)
}

// qualified refuses a column named without its table or alias. The
// fragments below read another table in a subquery, where a bare
// "request_id" or "team_id" would name that table's own column and turn
// the comparison into one that is always true: a filter that filters
// nothing. The names are fixed in the source, so this fails the first time
// the statement is built, never on a request.
func qualified(columns ...string) {
	for _, column := range columns {
		if !strings.Contains(column, ".") && !strings.HasPrefix(column, "$") {
			panic("store: column " + column + " must be qualified in an organization scope")
		}
	}
}

// currentOrganizationOf is the current organization of the team a row
// names, for the fragments that read another table by the row's key. A team
// with no row has none, as in the other fragments.
func currentOrganizationOf(team string) string {
	qualified(team)
	return `COALESCE((SELECT organization_id FROM gateway_teams WHERE id=` + team + `),'')`
}

// requestInCurrentOrganization says whether what a row holds about a
// request (a capture, a receipt, a reservation, an agent step: rows that
// record no organization) was recorded in the team's current organization,
// from the request log: the request log row of the team's request names
// the organization it ran in. A client may use a request ID again, also
// after its team moved, so the row asked is the one nearest in time to at,
// the instant the row itself was recorded: an earlier capture is never
// read through a later request that happens to carry its ID. A request
// with no request log row (a capture kept longer than its usage row, a
// refused request) records none and stays with its team. team, request and
// at are the row's columns. One probe of the request ID index per row.
func requestInCurrentOrganization(team, request, at, organization string) string {
	qualified(team, request, at)
	return recordedOrganization(organization, inOrganizationOf(organization, team), `COALESCE((SELECT `+noOrganization(`ue.organization_id`)+` OR ue.organization_id=`+currentOrganizationOf(team)+` FROM gateway_usage_events ue WHERE ue.request_id=`+request+` AND ue.team=`+team+` ORDER BY abs(extract(epoch FROM ue.occurred_at-`+at+`)),ue.id LIMIT 1),true)`)
}

// traceInCurrentOrganization is requestInCurrentOrganization for a row
// that names only a trace (an alert raised about one): the request log row
// of the team's trace nearest in time to at says where it was recorded. A
// trace with no request log row records none and stays with its team.
func traceInCurrentOrganization(team, trace, at string) string {
	qualified(team, trace, at)
	return `COALESCE((SELECT ` + noOrganization(`ue.organization_id`) + ` OR ue.organization_id=` + currentOrganizationOf(team) + ` FROM gateway_usage_events ue WHERE ue.trace_id=` + trace + ` AND ue.team=` + team + ` ORDER BY abs(extract(epoch FROM ue.occurred_at-` + at + `)),ue.id LIMIT 1),true)`
}

// targetInCurrentOrganization says whether the target a row names (a
// comment, a mention, a review queue item: rows that record no
// organization) was recorded in the team's current organization, with the
// lookups of the target checks (RequestBelongsTo, SessionBelongsTo,
// RunBelongsTo, RunItemBelongsTo). A request or a session is asked of the
// request log row the note was written about: the newest one at or before
// at, the instant the row was written (a note follows its target; failing
// that, the oldest one after it), so a
// comment left under the former organization does not come back when the
// request ID or the session is used again after the move. A prompt is team
// configuration, not something that ran, and always counts. team, kind, id
// and at are the row's columns.
func targetInCurrentOrganization(team, kind, id, at, organization string) string {
	qualified(team, kind, id, at)
	current := currentOrganizationOf(team)
	ledger := func(column string) string {
		// Two probes in index order (the request and session indexes end
		// in occurred_at): the newest row at or before the note, else the
		// oldest after it. Sorting the target's rows by distance instead
		// would read every request of a long session for each comment.
		row := `SELECT ` + noOrganization(`ue.organization_id`) + ` OR ue.organization_id=` + current + ` FROM gateway_usage_events ue WHERE ue.` + column + `=` + id + ` AND ue.team=` + team
		return `COALESCE((` + row + ` AND ue.occurred_at<=` + at + ` ORDER BY ue.occurred_at DESC LIMIT 1),(` + row + ` AND ue.occurred_at>` + at + ` ORDER BY ue.occurred_at LIMIT 1),false)`
	}
	// A trace is asked of its own request log rows, and a span
	// (<trace_id>/<span_id>) of its trace; a trace the request log does
	// not hold (uploaded spans) is scoped by the span read itself.
	trace := traceInCurrentOrganization(team, id, at)
	span := traceInCurrentOrganization(team, `split_part(`+id+`,'/',1)`, at)
	run := func(runID string) string {
		return `EXISTS(SELECT 1 FROM gateway_eval_runs er WHERE er.id=` + runID + ` AND er.team_id=` + team + ` AND (` + noOrganization(`er.organization_id`) + ` OR er.organization_id=` + current + `))`
	}
	return recordedOrganization(organization, inOrganizationOf(organization, team), `(CASE `+kind+` WHEN 'request' THEN `+ledger("request_id")+` WHEN 'session' THEN `+ledger("session_id")+` WHEN 'run_item' THEN `+run(`split_part(`+id+`,'/',1)`)+` WHEN 'run' THEN `+run(id)+` WHEN 'trace' THEN `+trace+` WHEN 'span' THEN `+span+` ELSE true END)`)
}

// TeamOrganizations is the current organization of each of a reader's
// teams, for a store that cannot join the team catalogue (the analytics
// store): its reads apply the rule above from this map. nil is an unscoped
// reader; a team missing from a non-nil map reads only rows that record no
// organization.
type TeamOrganizations map[string]string

// CurrentOrganizations reads the current organization of the listed teams
// in one statement. nil teams (an unscoped reader) give a nil map.
func (s *Store) CurrentOrganizations(ctx context.Context, teams []string) (TeamOrganizations, error) {
	if teams == nil {
		return nil, nil
	}
	out := TeamOrganizations{}
	if len(teams) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id,COALESCE(organization_id,'') FROM gateway_teams WHERE id = ANY($1::text[])`, teams)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var team, organization string
		if err := rows.Scan(&team, &organization); err != nil {
			return nil, err
		}
		out[team] = organization
	}
	return out, rows.Err()
}

// Lists returns the map as two parallel lists in a fixed order, the shape
// the analytics store binds.
func (o TeamOrganizations) Lists() (teams, organizations []string) {
	teams = make([]string, 0, len(o))
	for team := range o {
		teams = append(teams, team)
	}
	sort.Strings(teams)
	organizations = make([]string, len(teams))
	for i, team := range teams {
		organizations[i] = o[team]
	}
	return teams, organizations
}
