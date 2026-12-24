package store

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Origin links (flag evaluation_tracing). Three columns sit
// next to gateway_usage_events.origin, all set by the gateway from its own
// call path and never from a client:
//
//   - helper_kind: the closed sub-kind of a helper call, the gateway's own
//     feature call (a moderation guardrail, the routing classifier, a
//     context summary, m7 ai, a semantic cache embedding, an MCP tool
//     search embedding, a vector store embedding or OCR call, an
//     administrator's model connection test);
//   - parent_request_id: the client request a helper call or a request-level
//     fallback attempt was made for. A row with it is not a client request
//     of its own: it stays out of request, success and latency counts, and
//     its cost is counted;
//   - batch_id: the batch a batch line belongs to. A line is the
//     submitter's own request (origin app) and is counted.

// HelperKinds are the sub-kinds of a helper call, in display order. The
// list is closed: the CHECK below holds the same values, widened by
// migrateTopicHelperKinds (v256) for the three kinds of Topics and by
// migratePromptImprove (v276) for Improve.
var HelperKinds = []string{"guardrail", "classifier", "summary", "ask_ai", "cache_embedding", "tool_search", "vector_store", "model_test", "topic_summary", "topic_embedding", "topic_naming", "prompt_improve", "experiment_summary"}

// ValidHelperKind accepts one of HelperKinds.
func ValidHelperKind(v string) bool { return slices.Contains(HelperKinds, v) }

// migrateUsageOriginLinks (v204) adds the three columns. The CHECK is added
// NOT VALID, as the origin's was: existing rows hold NULL, which it
// accepts, and the table is not scanned under the lock. No index: the
// columns are read with the time and team predicates every read has.
func migrateUsageOriginLinks(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=204)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_usage_events ADD COLUMN IF NOT EXISTS helper_kind TEXT, ADD COLUMN IF NOT EXISTS parent_request_id TEXT, ADD COLUMN IF NOT EXISTS batch_id TEXT;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_helper_kind_check CHECK(helper_kind IS NULL OR (origin='helper' AND helper_kind IN ('guardrail','classifier','summary','ask_ai','cache_embedding','tool_search','vector_store','model_test'))) NOT VALID;
ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_origin_links_check CHECK((parent_request_id IS NULL OR length(parent_request_id) BETWEEN 1 AND 256) AND (batch_id IS NULL OR length(batch_id) BETWEEN 1 AND 256)) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(204)`)
	return e
}

// countedRequest is the predicate of a client request: every row but a
// helper call or a fallback attempt (a row with a parent request). Request,
// success, error and latency aggregates count only these rows, so each
// client request counts once; token sums and cost count every row. A row
// written before v204, or with evaluation_tracing off, has neither and is
// counted, as before.
// CutAnswerCodes are the error codes of an answer that had already started,
// with a success status, and did not reach its end: the provider cut
// it, the gateway aborted it, or the client stopped reading. The status of
// such a row is the one the client received, usually 200, so every count of
// errors and successes reads the code as well as the status.
var CutAnswerCodes = []string{"stream_interrupted", "stream_aborted", "client_closed_stream"}

const cutAnswerList = `'stream_interrupted','stream_aborted','client_closed_stream'`

// failedRow and succeededRow are the two halves of a request's outcome for
// counts, on unprefixed columns; failedRequest and succeededRequest take a
// table alias.
const (
	failedRow    = `(status >= 400 OR coalesce(error_code,'') IN (` + cutAnswerList + `))`
	succeededRow = `(status BETWEEN 200 AND 399 AND coalesce(error_code,'') NOT IN (` + cutAnswerList + `))`
)

func failedRequest(prefix string) string {
	return "(" + prefix + "status >= 400 OR coalesce(" + prefix + "error_code,'') IN (" + cutAnswerList + "))"
}

func succeededRequest(prefix string) string {
	return "(" + prefix + "status BETWEEN 200 AND 399 AND coalesce(" + prefix + "error_code,'') NOT IN (" + cutAnswerList + "))"
}

func countedRequest(prefix string) string {
	return "(" + prefix + "origin IS DISTINCT FROM 'helper' AND " + prefix + "parent_request_id IS NULL)"
}

// helperKindClause narrows the origin filter to one helper sub-kind. The
// value is one of HelperKinds, never request text, so it needs no bind
// parameter; anything else adds nothing (the HTTP layer refuses it).
func helperKindClause(column, kind string) string {
	if !ValidHelperKind(kind) {
		return ""
	}
	return " AND " + column + "='" + kind + "'"
}

// helperKindExpr groups helper rows by sub-kind; a helper row written
// before v204 has none and reads as unspecified.
func helperKindExpr(column string) string { return "coalesce(" + column + ",'unspecified')" }

// PlaygroundTeam reads the organization of a team the console Playground
// may send as. found is false for a team that is not stored,
// is deleted or is disabled: the session route then refuses it without
// saying which.
func (s *Store) PlaygroundTeam(ctx context.Context, team string) (organization string, found bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT organization_id FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL AND disabled_at IS NULL`, team).Scan(&organization)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return organization, err == nil, err
}

// PlaygroundTeams lists active teams in the session's scope as of one query.
func (s *Store) PlaygroundTeams(ctx context.Context, all bool, organization string, members []string) ([]PlaygroundTeamOption, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,name FROM gateway_teams
 WHERE deleted_at IS NULL AND disabled_at IS NULL
 AND ($1::boolean OR ($2<>'' AND organization_id=$2) OR ($2='' AND id=ANY($3::text[])))
 ORDER BY name,id LIMIT 500`, all, organization, members)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	teams := []PlaygroundTeamOption{}
	for rows.Next() {
		var team PlaygroundTeamOption
		if err := rows.Scan(&team.ID, &team.Name); err != nil {
			return nil, err
		}
		teams = append(teams, team)
	}
	return teams, rows.Err()
}

type PlaygroundTeamOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
