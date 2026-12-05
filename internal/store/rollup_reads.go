package store

import (
	"context"
	"strings"
	"time"
)

// RollupCoverage is the span of complete UTC days a report read from rollups;
// everything outside it came from raw events.
type RollupCoverage struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Days    int       `json:"days"`
	BuiltAt time.Time `json:"built_at"`
}

// A day is trusted only when its rollup was built this long after it ended,
// so usage persisted a little late is already inside it.
const rollupSettle = "10 minutes"

// rollupSpan picks the longest run of consecutive complete days inside the
// filter with a settled rollup. Filters rollups do not carry (tags, end user)
// keep the whole report on raw events.
func (s *Store) rollupSpan(ctx context.Context, f Filter) (*RollupCoverage, error) {
	if !f.RollupReads || analyticsGranularity(f) != "day" || len(f.Tags) > 0 || f.EndUser != "" || f.Origin != "" {
		return nil, nil
	}
	first := f.From.UTC().Truncate(24 * time.Hour)
	if first.Before(f.From) {
		first = first.Add(24 * time.Hour)
	}
	last := f.To.UTC().Truncate(24 * time.Hour)
	if !first.Before(last) {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT day::timestamp AT TIME ZONE 'UTC',built_at FROM gateway_usage_rollup_days
		WHERE day>=($1::timestamptz AT TIME ZONE 'UTC')::date AND day<($2::timestamptz AT TIME ZONE 'UTC')::date
		AND built_at>=(day::timestamp AT TIME ZONE 'UTC')+interval '1 day'+$3::interval ORDER BY day`, first, last, rollupSettle)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var best, run *RollupCoverage
	for rows.Next() {
		var day, built time.Time
		if err := rows.Scan(&day, &built); err != nil {
			return nil, err
		}
		if run == nil || !run.To.Equal(day) {
			run = &RollupCoverage{From: day, BuiltAt: built}
		}
		run.To, run.Days = day.Add(24*time.Hour), run.Days+1
		if built.Before(run.BuiltAt) {
			run.BuiltAt = built
		}
		if best == nil || run.Days > best.Days {
			copied := *run
			best = &copied
		}
	}
	return best, rows.Err()
}

var rollupWhere = `day>=($11::timestamptz AT TIME ZONE 'UTC')::date AND day<($12::timestamptz AT TIME ZONE 'UTC')::date AND ($3='' OR principal=$3) AND ($4='' OR model=$4) AND ` + teamPredicate("team", "organization_id", "$5") + ` AND ($6='' OR provider=$6) AND ($7='' OR key_id=$7) AND ($8='' OR operation=$8)`

const rollupSums = `sum(requests)::bigint,sum(success)::bigint,sum(errors)::bigint,sum(input_tokens)::bigint,sum(output_tokens)::bigint,sum(token_reports)::bigint,sum(duration_ms_sum)::bigint,sum(calls)::bigint`

// eventSums count as usageAggregates do: requests, success, errors
// and latency over client requests only, calls over
// every row.
var eventSums = `count(*) FILTER (WHERE ` + countedRequest("") + `),count(*) FILTER (WHERE ` + countedRequest("") + ` AND ` + succeededRow + `),count(*) FILTER (WHERE ` + countedRequest("") + ` AND ` + failedRow + `),coalesce(sum(input_tokens),0)::bigint,coalesce(sum(output_tokens),0)::bigint,count(*) FILTER (WHERE input_tokens IS NOT NULL OR output_tokens IS NOT NULL),coalesce(sum(duration_ms) FILTER (WHERE ` + countedRequest("") + `),0)::bigint,count(*)`

// mixedSQL adds rollups for the covered days to raw events before ($11) and
// after ($12) them. The two event ranges are separate selects so each one
// uses the time index instead of scanning the covered days and discarding them.
func mixedSQL(rollupGroup, eventGroup, tail string) string {
	rest := strings.TrimPrefix(whereUsage, "occurred_at >= $1 AND occurred_at < $2 AND ")
	return `WITH parts(g,req,suc,err,inp,outp,tr,dur,cl) AS (
SELECT ` + rollupGroup + `,` + rollupSums + ` FROM gateway_usage_rollups WHERE ` + rollupWhere + ` GROUP BY 1
UNION ALL SELECT ` + eventGroup + `,` + eventSums + ` FROM gateway_usage_events WHERE occurred_at >= $1 AND occurred_at < $11 AND ` + rest + ` GROUP BY 1
UNION ALL SELECT ` + eventGroup + `,` + eventSums + ` FROM gateway_usage_events WHERE occurred_at >= $12 AND occurred_at < $2 AND ` + rest + ` GROUP BY 1)
SELECT g,sum(req)::bigint,sum(suc)::bigint,sum(err)::bigint,sum(inp)::bigint,sum(outp)::bigint,sum(tr)::bigint,CASE WHEN sum(req)>0 THEN sum(dur)::float8/sum(req)::float8 ELSE 0 END,sum(cl)::bigint FROM parts GROUP BY g ` + tail
}

func mixedArgs(f Filter, c *RollupCoverage) []any {
	return append(usageArgs(f), c.From, c.To)
}

func (s *Store) mixedSummary(ctx context.Context, f Filter, c *RollupCoverage) (Summary, error) {
	v := Summary{P95Unavailable: true}
	rows, err := s.pool.Query(ctx, mixedSQL(`''::text`, `''::text`, ""), mixedArgs(f, c)...)
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var g string
		if err := rows.Scan(&g, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.Calls); err != nil {
			return v, err
		}
	}
	return v, rows.Err()
}

func (s *Store) mixedTimeline(ctx context.Context, f Filter, c *RollupCoverage) ([]Point, error) {
	out := []Point{}
	rows, err := s.pool.Query(ctx, mixedSQL(`day::timestamp AT TIME ZONE 'UTC'`, `date_trunc('day', occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, "ORDER BY g"), mixedArgs(f, c)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v := Point{P95Unavailable: true}
		if err := rows.Scan(&v.Time, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.Calls); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// mixedBreakdown accepts only the fixed dimension columns both tables share.
func (s *Store) mixedBreakdown(ctx context.Context, f Filter, c *RollupCoverage, column string) ([]Breakdown, error) {
	out := []Breakdown{}
	rows, err := s.pool.Query(ctx, mixedSQL(column, column, "ORDER BY 2 DESC,1 LIMIT 21"), mixedArgs(f, c)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v := Breakdown{P95Unavailable: true}
		if err := rows.Scan(&v.Name, &v.Requests, &v.Success, &v.Errors, &v.InputTokens, &v.OutputTokens, &v.TokenReports, &v.AverageLatencyMS, &v.Calls); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
