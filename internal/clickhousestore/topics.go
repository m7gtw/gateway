package clickhousestore

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/querylang"
	"github.com/m7gtw/gateway/internal/store"
)

// Topics on the analytics store engine. Topics, summaries and
// assignments live in the database; with spans.engine analytics_store the
// spans and the trace summaries live here, so the explorer's topic term
// and the per-topic figures need the assignments here too. The gateway
// mirrors each assignment into TopicAssignmentTable after it commits in
// the database (the database is the authority: a topic or a map that no
// longer exists there is never named in a read, so a stale mirror row
// matches nothing).

// TopicAssignmentTable mirrors gateway_topic_assignments.
const TopicAssignmentTable = "gateway_topic_assignments_v1"

func (k SpanSink) topicAssignments() string {
	return "`" + k.s.database + "`.`" + TopicAssignmentTable + "`"
}

// EnsureTopicSchema creates the mirror. One row per map, facet, team and
// unit survives a merge: the newest version, which is what argMax reads
// before the merge too.
func (k SpanSink) EnsureTopicSchema(ctx context.Context) error {
	return k.s.conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+k.topicAssignments()+` (
 map_id String,
 facet LowCardinality(String),
 team_id String,
 unit_id String,
 unit_type LowCardinality(String),
 organization_id LowCardinality(String),
 topic_id String,
 unit_start DateTime64(6, 'UTC'),
 version UInt64
) ENGINE = ReplacingMergeTree(version) ORDER BY (map_id, facet, team_id, unit_id)
TTL toDateTime(unit_start) + INTERVAL 400 DAY`)
}

// InsertTopicAssignments mirrors assignments; the version of a row is the
// instant the database assigned it, so a later change replaces it.
func (k SpanSink) InsertTopicAssignments(ctx context.Context, rows []store.TopicAssignment) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := k.s.conn.PrepareBatch(ctx, `INSERT INTO `+k.topicAssignments()+` (map_id,facet,team_id,unit_id,unit_type,organization_id,topic_id,unit_start,version)`)
	if err != nil {
		return err
	}
	for _, a := range rows {
		if err := batch.Append(a.MapID, a.Facet, a.TeamID, a.UnitID, a.UnitType, a.OrganizationID, a.TopicID, a.UnitStart.UTC(), uint64(max(a.AssignedAt.UnixMicro(), 0))); err != nil { // #nosec G115 -- a time after 1970
			_ = batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// EraseTopicAssignments applies one erasure of the database to the copy:
// every row copied before it (a reset), or the rows of some units of one
// team. Rows copied after it are newer assignments and stay.
func (k SpanSink) EraseTopicAssignments(ctx context.Context, e store.TopicMirrorErasure) error {
	before := uint64(max(e.CreatedAt.UnixMicro(), 0)) // #nosec G115 -- a time after 1970
	if e.Everything {
		return k.s.conn.Exec(ctx, `DELETE FROM `+k.topicAssignments()+` WHERE version <= ?`, before)
	}
	return k.s.conn.Exec(ctx, `DELETE FROM `+k.topicAssignments()+` WHERE team_id = ? AND has(?, unit_id) AND version <= ?`, e.TeamID, e.UnitIDs, before)
}

// PurgeTopicAssignments removes the copied rows the database no longer
// keeps: those of maps that are gone (listed at listedAt: a map made since
// has only rows assigned after it), and those of live maps older than the
// retention.
func (k SpanSink) PurgeTopicAssignments(ctx context.Context, maps, live []string, listedAt, cutoff time.Time) error {
	if err := k.s.conn.Exec(ctx, `DELETE FROM `+k.topicAssignments()+` WHERE NOT has(?, map_id) AND version < ?`, maps, uint64(max(listedAt.UnixMicro(), 0))); err != nil { // #nosec G115 -- a time after 1970
		return err
	}
	return k.s.conn.Exec(ctx, `DELETE FROM `+k.topicAssignments()+` WHERE has(?, map_id) AND unit_start < ?`, live, cutoff.UTC())
}

// latestAssignments is the newest row of each unit in the given maps: the
// subquery every topic read starts from.
func (k SpanSink) latestAssignments(mapPredicate string) string {
	return `SELECT team_id, unit_id, argMax(topic_id, version) AS topic_id, argMax(unit_type, version) AS unit_type FROM ` + k.topicAssignments() + ` WHERE ` + mapPredicate + ` GROUP BY map_id, facet, team_id, unit_id`
}

// units writes a resolved topic term as a semi-join on the mirror. trace
// and session are the row's own columns in the scope being read.
func (k SpanSink) units(trace, session string, args *[]any) func(u querylang.UnitSet) (string, error) {
	return func(u querylang.UnitSet) (string, error) {
		var inner string
		switch u.Mode {
		case querylang.TopicAny:
			if len(u.TopicIDs) == 0 {
				return "(1=0)", nil
			}
			// The maps bound the rows read; the topic is tested on each
			// unit's newest row, so a unit that moved topic is not matched
			// by the row of before.
			inner = `SELECT team_id, unit_id, unit_type FROM (` + k.latestAssignments(`has(?, map_id)`) + `) WHERE has(?, topic_id)`
			*args = append(*args, u.MapIDs, u.TopicIDs)
		case querylang.TopicOutlier:
			if len(u.MapIDs) == 0 {
				return "(1=0)", nil
			}
			inner = `SELECT team_id, unit_id, unit_type FROM (` + k.latestAssignments(`has(?, map_id) AND facet = ?`) + `) WHERE topic_id = ''`
			*args = append(*args, u.MapIDs, u.Facet)
		case querylang.TopicNone:
			if len(u.MapIDs) == 0 {
				return "(1=1)", nil
			}
			inner = `SELECT team_id, unit_id, unit_type FROM (` + k.latestAssignments(`has(?, map_id) AND facet = ?`) + `)`
			*args = append(*args, u.MapIDs, u.Facet)
		default:
			return "", fmt.Errorf("%w: unknown topic term", store.ErrTraceQuery)
		}
		// The subquery is written once per unit kind: its arguments are
		// bound again for the second.
		bound := (*args)[len(*args)-2:]
		parts := []string{}
		if u.ByTrace {
			parts = append(parts, `((toString(team_id), `+trace+`) IN (SELECT team_id, unit_id FROM (`+inner+`) WHERE unit_type = 'trace'))`)
		}
		if u.BySession {
			if u.ByTrace {
				*args = append(*args, bound...)
			}
			parts = append(parts, `(`+session+` != '' AND (toString(team_id), `+session+`) IN (SELECT team_id, unit_id FROM (`+inner+`) WHERE unit_type != 'trace'))`)
		}
		if len(parts) == 0 {
			*args = (*args)[:len(*args)-2]
			if u.Mode == querylang.TopicNone {
				return "(1=1)", nil
			}
			return "(1=0)", nil
		}
		out := parts[0]
		if len(parts) == 2 {
			out = "(" + parts[0] + " OR " + parts[1] + ")"
		}
		if u.Mode == querylang.TopicNone {
			return "(NOT " + out + ")", nil
		}
		return out, nil
	}
}

func topicUnitGroupColumn(unit string) string {
	if unit == store.TopicUnitTrace {
		return "trace_id"
	}
	return "t_session"
}

// TopicMetrics is store.TopicMetrics over the trace summaries of this
// engine. Evaluation counts come from the result table (the summaries here
// carry none).
func (k SpanSink) TopicMetrics(ctx context.Context, q store.TopicMetricsQuery) ([]store.TopicMetric, error) {
	out := []store.TopicMetric{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	groups, err := k.traceGroups(store.TraceQuery{Scope: store.TraceScopeTraces, Teams: q.Teams, From: q.From, To: q.To}, &args)
	if err != nil {
		return nil, err
	}
	d := `dateDiff('microsecond', t_first, t_last)`
	sql := `SELECT a.topic_id, uniqExact(a.team_id, a.unit_id), count(), countIf(t_cost IS NOT NULL), sum(ifNull(t_cost, 0)), ` + chDiscPercentile(d, "0.5") + `, ` + chDiscPercentile(d, "0.95") + `, countIf(t_errors > 0), toInt64(sum(ifNull(t_input, 0))), toInt64(sum(ifNull(t_output, 0)))
 FROM (` + groups + `) g INNER JOIN (` + k.latestAssignments(`map_id = ? AND facet = ?`) + `) a ON toString(g.team_id) = a.team_id AND g.` + topicUnitGroupColumn(q.Map.Unit) + ` = a.unit_id GROUP BY a.topic_id`
	args = append(args, q.Map.ID, q.Facet)
	rows, err := k.s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	index := map[string]int{}
	for rows.Next() {
		var m store.TopicMetric
		var units, traces, priced, failed uint64
		var cost float64
		if err := rows.Scan(&m.TopicID, &units, &traces, &priced, &cost, &m.DurationP50US, &m.DurationP95US, &failed, &m.InputTokens, &m.OutputTokens); err != nil {
			return nil, err
		}
		m.Units, m.Traces, m.Errors = int64(min(units, 1<<62)), int64(min(traces, 1<<62)), int64(min(failed, 1<<62)) // #nosec G115 -- bounded
		if priced > 0 {
			v := strconv.FormatFloat(cost, 'f', 12, 64)
			m.CostUSD = &v
		}
		index[m.TopicID] = len(out)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Evaluation results of the window's units, by their newest version.
	rargs := []any{q.From.UnixMicro(), q.To.Add(lateBatchWindow).UnixMicro()}
	column := "trace_id"
	if q.Map.Unit != store.TopicUnitTrace {
		column = "session_id"
	}
	rsql := `SELECT a.topic_id, countIf(r.assessment = 'pass'), countIf(r.assessment = 'fail') FROM (SELECT team_id, ` + column + ` AS unit, argMax(assessment, version) AS assessment, argMax(valid, version) AS valid FROM ` + k.s.Results().results() + `
 WHERE created_at >= ` + chMicros + ` AND created_at < ` + chMicros + teamScope(q.Teams, k.orgs, &rargs) + ` AND ` + column + ` != '' GROUP BY team_id, id, ` + column + `) r
 INNER JOIN (` + k.latestAssignments(`map_id = ? AND facet = ?`) + `) a ON toString(r.team_id) = a.team_id AND r.unit = a.unit_id WHERE r.valid GROUP BY a.topic_id`
	rargs = append(rargs, q.Map.ID, q.Facet)
	exists, err := k.s.Results().Exists(ctx)
	if err != nil || !exists {
		return out, err
	}
	results, err := k.s.conn.Query(ctx, rsql, rargs...)
	if err != nil {
		return nil, err
	}
	defer results.Close()
	for results.Next() {
		var id string
		var passed, failed uint64
		if err := results.Scan(&id, &passed, &failed); err != nil {
			return nil, err
		}
		if i, ok := index[id]; ok {
			out[i].EvalPassed, out[i].EvalFailed = int64(min(passed, 1<<62)), int64(min(failed, 1<<62)) // #nosec G115 -- bounded
		}
	}
	return out, results.Err()
}

// TopicDeployments is store.TopicDeployments over this engine's spans.
func (k SpanSink) TopicDeployments(ctx context.Context, q store.TopicMetricsQuery) ([]store.TopicDeployment, error) {
	out := []store.TopicDeployment{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{q.From.UnixMicro(), q.To.Add(store.RelatedWindow).UnixMicro()}
	where := `started_at >= ` + chMicros + ` AND started_at < ` + chMicros + teamScope(q.Teams, k.orgs, &args)
	column := "trace_id"
	if q.Map.Unit != store.TopicUnitTrace {
		column = "session_id"
	}
	args = append(args, q.Map.ID, q.Facet, q.TopicID)
	sql := `SELECT toString(model), toString(provider), count(), countIf(cost_usd IS NOT NULL), sum(toFloat64OrZero(ifNull(cost_usd, ''))), ` + chDiscPercentile("duration_us", "0.95") + `, countIf(status = 'error')
 FROM ` + k.qualified() + ` WHERE ` + where + ` AND kind = 'request' AND origin NOT IN ('helper', 'evaluation')
 AND (toString(team_id), ` + column + `) IN (SELECT team_id, unit_id FROM (` + k.latestAssignments(`map_id = ? AND facet = ?`) + `) WHERE topic_id = ?)
 GROUP BY 1, 2 ORDER BY 3 DESC, 1, 2 LIMIT 50`
	rows, err := k.s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d store.TopicDeployment
		var requests, priced, failed uint64
		var cost float64
		if err := rows.Scan(&d.Model, &d.Provider, &requests, &priced, &cost, &d.DurationP95US, &failed); err != nil {
			return nil, err
		}
		d.Requests, d.Errors = int64(min(requests, 1<<62)), int64(min(failed, 1<<62)) // #nosec G115 -- bounded
		if priced > 0 {
			total, avg := strconv.FormatFloat(cost, 'f', 12, 64), strconv.FormatFloat(cost/float64(priced), 'f', 12, 64)
			d.CostUSD, d.AvgCostUSD = &total, &avg
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
