package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stage denominators (stage_denominators): how many inference
// requests reached each stage, counted in memory on the request path and
// added here per minute by each replica's flusher. Refusals before any
// usage row is written are counted too, so persisted rows can be read
// against what was received.

// Stages in request order.
var Stages = []string{"received", "authenticated", "admitted", "responded", "persisted", "valued", "reconciled"}

// ErrStageRange refuses a stage report range.
var ErrStageRange = errors.New("stage range must be at most 31 days, from before to")

// StageCount is one stage's count in a report, with its share of the
// received requests.
type StageCount struct {
	Stage    string   `json:"stage"`
	Count    int64    `json:"count"`
	Coverage *float64 `json:"coverage"`
}

// StageReport is the stage counts of a range of whole minutes.
type StageReport struct {
	From   time.Time    `json:"from"`
	To     time.Time    `json:"to"`
	Stages []StageCount `json:"stages"`
}

func migrateStageCounts(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=181)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_stage_counts(
 bucket TIMESTAMPTZ NOT NULL CHECK(date_trunc('minute',bucket)=bucket),
 stage TEXT NOT NULL CHECK(stage IN('received','authenticated','admitted','responded','persisted','valued','reconciled')),
 count BIGINT NOT NULL CHECK(count>=0),
 PRIMARY KEY(bucket,stage));
INSERT INTO gateway_schema_migrations(version) VALUES(181)`)
	return e
}

// AddStageCounts adds one flush of counts to their minute, in one
// statement: replicas flushing the same minute add up.
func (s *Store) AddStageCounts(ctx context.Context, bucket time.Time, counts map[string]int64) error {
	stages, values := []string{}, []int64{}
	for _, stage := range Stages {
		if n := counts[stage]; n > 0 {
			stages, values = append(stages, stage), append(values, n)
		}
	}
	if len(stages) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_stage_counts(bucket,stage,count) SELECT date_trunc('minute',$1::timestamptz),s,c FROM unnest($2::text[],$3::bigint[]) AS t(s,c) ON CONFLICT(bucket,stage) DO UPDATE SET count=gateway_stage_counts.count+EXCLUDED.count`, bucket.UTC(), stages, values)
	return err
}

// StageCounts sums the stages over [from, to).
func (s *Store) StageCounts(ctx context.Context, from, to time.Time) (StageReport, error) {
	r := StageReport{From: from.UTC(), To: to.UTC(), Stages: []StageCount{}}
	if !from.Before(to) || to.Sub(from) > 31*24*time.Hour {
		return r, ErrStageRange
	}
	totals := map[string]int64{}
	rows, err := s.pool.Query(ctx, `SELECT stage,sum(count)::bigint FROM gateway_stage_counts WHERE bucket>=$1 AND bucket<$2 GROUP BY stage`, from.UTC(), to.UTC())
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var stage string
		var n int64
		if err = rows.Scan(&stage, &n); err != nil {
			rows.Close()
			return r, err
		}
		totals[stage] = n
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return r, err
	}
	received := totals["received"]
	for _, stage := range Stages {
		c := StageCount{Stage: stage, Count: totals[stage]}
		if received > 0 {
			share := float64(c.Count) / float64(received)
			c.Coverage = &share
		}
		r.Stages = append(r.Stages, c)
	}
	return r, nil
}

// PruneStageCounts deletes minutes older than the retention.
func (s *Store) PruneStageCounts(ctx context.Context, keep time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_stage_counts WHERE bucket<clock_timestamp()-make_interval(secs=>$1)`, keep.Seconds())
	return tag.RowsAffected(), err
}
