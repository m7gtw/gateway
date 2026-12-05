package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Score analytics: statistics, distribution and trend of one score
// of a team, exact: every bin is a count of rows.

// v67. Analytics read one score of a team over a period; the target index of
// v57 does not serve that shape.
func migrateEvalsAnalytics(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=67)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE INDEX gateway_eval_scores_analytics_idx ON gateway_eval_scores(team_id,name,created_at);
INSERT INTO gateway_schema_migrations(version) VALUES(67)`)
	return e
}

// ErrEvalMixedTypes means a score name has values of several data types (no
// config fixed it) and the caller did not choose one.
var ErrEvalMixedTypes = errors.New("score has several data types")

type ScoreAnalyticsFilter struct {
	Team string
	// Organization, when set, reads what the team recorded in that
	// organization and no other (a team that left it, read by the
	// organization's administrator); empty: the team's rows of its current
	// organization.
	Organization string
	Name         string
	DataType     string
	TargetType   string
	Source       string
	From         time.Time // zero: To minus 30 days
	To           time.Time // zero: the database clock
	Interval     string    // "": chosen from the period
}

type ScoreBin struct {
	Lower float64 `json:"lower"`
	Upper float64 `json:"upper"`
	Count int64   `json:"count"`
}

type ScoreLabelCount struct {
	Label string `json:"label"`
	Count int64  `json:"count"`
}

type ScoreBucket struct {
	At    time.Time `json:"at"`
	Count int64     `json:"count"`
	Avg   *float64  `json:"avg"`
}

type ScoreAnalytics struct {
	Name       string            `json:"name"`
	TeamID     string            `json:"team_id"`
	DataType   string            `json:"data_type,omitempty"`
	DataTypes  map[string]int64  `json:"data_types"`
	From       time.Time         `json:"from"`
	To         time.Time         `json:"to"`
	Interval   string            `json:"interval"`
	Count      int64             `json:"count"`
	Mean       *float64          `json:"mean,omitempty"`
	Std        *float64          `json:"std,omitempty"`
	Min        *float64          `json:"min,omitempty"`
	Max        *float64          `json:"max,omitempty"`
	Mode       string            `json:"mode,omitempty"`
	Histogram  []ScoreBin        `json:"histogram,omitempty"`
	Categories []ScoreLabelCount `json:"categories,omitempty"`
	BySource   map[string]int64  `json:"by_source"`
	Trend      []ScoreBucket     `json:"trend"`
}

// AnalyticsInterval picks the trend bucket for a period, keeping the series
// short enough to read: hours up to two days, days up to four months, weeks
// beyond.
func AnalyticsInterval(d time.Duration) string {
	switch {
	case d <= 48*time.Hour:
		return "hour"
	case d <= 120*24*time.Hour:
		return "day"
	default:
		return "week"
	}
}

// IntervalBuckets is how many buckets of interval a period spans.
func IntervalBuckets(d time.Duration, interval string) int64 {
	step := map[string]time.Duration{"hour": time.Hour, "day": 24 * time.Hour, "week": 7 * 24 * time.Hour}[interval]
	if step == 0 {
		return 0
	}
	return int64(d/step) + 1
}

var analyticsWhere = ` FROM gateway_eval_scores WHERE team_id=$1 AND ` + recordedIn("organization_id", "$1", "$7") + ` AND name=$2 AND created_at>=$3 AND created_at<$4 AND ($5='' OR target_type=$5) AND ($6='' OR source=$6 OR $6='eval' AND source IN('llm','code') OR $6 IN('llm','code') AND source='eval' OR $6 IN('annotation','human') AND source IN('annotation','human')) AND status='ok' AND valid`

// ScoreAnalytics reads every figure in one repeatable-read snapshot, so the
// count, the histogram and the trend always describe the same rows.
func (s *Store) ScoreAnalytics(ctx context.Context, f ScoreAnalyticsFilter) (ScoreAnalytics, error) {
	out := ScoreAnalytics{Name: f.Name, TeamID: f.Team, DataTypes: map[string]int64{}, BySource: map[string]int64{}, Trend: []ScoreBucket{}}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// The period defaults come from the database clock, never the gateway's
	//.
	if err := tx.QueryRow(ctx, `SELECT COALESCE($1::timestamptz,now()),COALESCE($2::timestamptz,COALESCE($1::timestamptz,now())-interval '30 days')`, nullTime(f.To), nullTime(f.From)).Scan(&out.To, &out.From); err != nil {
		return out, err
	}
	if !out.From.Before(out.To) {
		return out, ErrEvalInvalid
	}
	out.Interval = f.Interval
	if out.Interval == "" {
		out.Interval = AnalyticsInterval(out.To.Sub(out.From))
	}
	args := []any{f.Team, f.Name, out.From, out.To, f.TargetType, f.Source, f.Organization}
	rows, err := tx.Query(ctx, `SELECT data_type,count(*)`+analyticsWhere+` GROUP BY data_type`, args...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var dt string
		var n int64
		if err := rows.Scan(&dt, &n); err != nil {
			rows.Close()
			return out, err
		}
		out.DataTypes[dt] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	switch {
	case f.DataType != "":
		out.DataType = f.DataType
	case len(out.DataTypes) > 1:
		return out, ErrEvalMixedTypes
	default:
		for dt := range out.DataTypes {
			out.DataType = dt
		}
	}
	where := analyticsWhere + ` AND data_type=$8`
	args = append(args, out.DataType)
	var trueCount int64
	if err := tx.QueryRow(ctx, `SELECT count(*),avg(value),stddev_samp(value),min(value),max(value),count(*) FILTER (WHERE value=1)`+where, args...).Scan(&out.Count, &out.Mean, &out.Std, &out.Min, &out.Max, &trueCount); err != nil {
		return out, err
	}
	switch out.DataType {
	case "numeric":
		if out.Count > 0 {
			if out.Histogram, err = scoreHistogram(ctx, tx, where, args, *out.Min, *out.Max); err != nil {
				return out, err
			}
		}
	case "boolean":
		out.Categories = []ScoreLabelCount{{Label: "true", Count: trueCount}, {Label: "false", Count: out.Count - trueCount}}
	case "categorical", "text":
		labels, err := tx.Query(ctx, `SELECT string_value,count(*)`+where+` GROUP BY string_value ORDER BY count(*) DESC,string_value LIMIT 50`, args...)
		if err != nil {
			return out, err
		}
		for labels.Next() {
			var l ScoreLabelCount
			if err := labels.Scan(&l.Label, &l.Count); err != nil {
				labels.Close()
				return out, err
			}
			out.Categories = append(out.Categories, l)
		}
		labels.Close()
		if err := labels.Err(); err != nil {
			return out, err
		}
	}
	if out.DataType == "text" {
		// Free text has no meaningful mode or distribution.
		out.Categories = nil
	}
	if len(out.Categories) > 0 {
		mode := out.Categories[0]
		for _, c := range out.Categories {
			if c.Count > mode.Count {
				mode = c
			}
		}
		if mode.Count > 0 {
			out.Mode = mode.Label
		}
	}
	if out.DataType != "numeric" && out.DataType != "boolean" {
		out.Mean, out.Std, out.Min, out.Max = nil, nil, nil, nil
	}
	src, err := tx.Query(ctx, `SELECT source,count(*)`+where+` GROUP BY source`, args...)
	if err != nil {
		return out, err
	}
	for src.Next() {
		var name string
		var n int64
		if err := src.Scan(&name, &n); err != nil {
			src.Close()
			return out, err
		}
		out.BySource[name] = n
	}
	src.Close()
	if err := src.Err(); err != nil {
		return out, err
	}
	// The series is zero-filled in SQL: an empty bucket is a bucket with no
	// scores, never a gap that a chart would interpolate over.
	trend, err := tx.Query(ctx, `SELECT b.at,COALESCE(t.n,0),t.avg_value FROM generate_series(date_trunc($9,$3::timestamptz,'UTC'),$4::timestamptz-interval '1 microsecond',('1 '||$9)::interval) AS b(at)
LEFT JOIN (SELECT date_trunc($9,created_at,'UTC') AS at,count(*) AS n,avg(value) AS avg_value`+where+` GROUP BY 1) t ON t.at=b.at ORDER BY b.at`, append(args, out.Interval)...)
	if err != nil {
		return out, err
	}
	for trend.Next() {
		var b ScoreBucket
		if err := trend.Scan(&b.At, &b.Count, &b.Avg); err != nil {
			trend.Close()
			return out, err
		}
		out.Trend = append(out.Trend, b)
	}
	trend.Close()
	if err := trend.Err(); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// scoreHistogram counts numeric values in ten equal bins between the observed
// minimum and maximum; the maximum belongs to the last bin.
func scoreHistogram(ctx context.Context, tx pgx.Tx, where string, args []any, lo, hi float64) ([]ScoreBin, error) {
	if lo == hi {
		var n int64
		if err := tx.QueryRow(ctx, `SELECT count(*)`+where, args...).Scan(&n); err != nil {
			return nil, err
		}
		return []ScoreBin{{Lower: lo, Upper: hi, Count: n}}, nil
	}
	const bins = 10
	rows, err := tx.Query(ctx, `SELECT LEAST(width_bucket(value,$9::float8,$10::float8,10),10),count(*)`+where+` GROUP BY 1`, append(args, lo, hi)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ScoreBin, bins)
	width := (hi - lo) / bins
	for i := range out {
		out[i] = ScoreBin{Lower: lo + float64(i)*width, Upper: lo + float64(i+1)*width}
	}
	out[bins-1].Upper = hi
	for rows.Next() {
		var b int
		var n int64
		if err := rows.Scan(&b, &n); err != nil {
			return nil, err
		}
		if b >= 1 && b <= bins {
			out[b-1].Count += n
		}
	}
	return out, rows.Err()
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
