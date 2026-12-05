package clickhousestore

import "github.com/m7gtw/gateway/internal/store"

// The organization rule of recorded data, for the
// analytics store. A span, a trace summary row and an evaluation result name
// the organization they were recorded in; a team keeps its ID when it moves
// to another organization, so a team-scoped read also asks that a row's
// organization is the team's current one (store/organization_scope.go has
// the rule). The analytics store holds no team catalogue: the reader's
// teams arrive with their current organizations (store.TeamOrganizations,
// read from the database for the request) on the sink, through In.

// In returns the sink reading for a reader whose teams are in these
// organizations. A team-scoped read through a sink that was given none
// returns only rows that record no organization: it fails closed.
func (k SpanSink) In(orgs store.TeamOrganizations) SpanSink {
	k.orgs = orgs
	return k
}

// In is SpanSink.In for the evaluation result tables.
func (k ResultSink) In(orgs store.TeamOrganizations) ResultSink {
	k.orgs = orgs
	return k
}

// currentOrganization is the clause that limits rows already filtered by
// team to each team's current organization: a row that records none, or
// whose organization is the one its team is in now. transform looks the
// team up in two constant arrays, a hash probe per row.
func currentOrganization(orgs store.TeamOrganizations, args *[]any) string {
	teams, organizations := orgs.Lists()
	if len(teams) == 0 {
		return ` AND organization_id = ''`
	}
	*args = append(*args, teams, organizations)
	return ` AND (organization_id = '' OR organization_id = transform(toString(team_id), ?, ?, ''))`
}

// teamScope is the reader's team scope of a table that names the
// organization: nothing for an unscoped reader (nil teams), else the
// reader's teams and, of each, the rows of its current organization.
func teamScope(teams []string, orgs store.TeamOrganizations, args *[]any) string {
	if teams == nil {
		return ""
	}
	// The reader's teams in their current organizations, and what an
	// organization-scoped reader reads through the organization on the
	// row (store.OrganizationScope, store.OrganizationTeamScope): the
	// same rule as PostgreSQL's teamRows, with the entries taken out of
	// the list here because no statement of this store could.
	plain, organizations, pairs := store.SplitReaderScope(teams)
	*args = append(*args, plain)
	clause := `(has(?, team_id)` + currentOrganization(orgs, args) + `)`
	if len(organizations) > 0 {
		*args = append(*args, organizations)
		clause += ` OR has(?, organization_id)`
	}
	for _, pair := range pairs {
		*args = append(*args, pair[0], pair[1])
		clause += ` OR (organization_id = ? AND team_id = ?)`
	}
	return ` AND (` + clause + `)`
}
