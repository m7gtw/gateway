package store

import (
	"context"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The end user rollup: summing the trace summaries of a range
// by end user on every read took 0.4 s for a week and 2 s for 30 days at a
// million traces (https://m7gtw.com/docs/performance/sessions-and-users/), so the database
// engine keeps gateway_end_user_hours, the trace summaries summed by team,
// organization, end user and the hour a trace began. The span writer keeps
// it exact in the batch's own transaction: it reads the summaries of the
// batch's traces before and after their upsert and applies the difference
// in one statement in the rollup's key order (a trace that changes hour,
// end user or organization leaves its old row and joins the new one). Every
// other change to the trace summaries (retention, the summary rebuild, an
// erasure, and a replica of the previous release during a rolling upgrade)
// reaches the rollup through the row trigger gateway_end_user_hours_follow,
// which the span writer turns off for its own transaction. A read takes the whole hours of its range from the
// rollup and the two partial hours at its ends from the trace summaries, so
// its figures equal the trace summaries'; an erasure deletes the end user's
// rows in the erasure's transaction, so the end user is gone from every page
// at once. The analytics store engine sums its trace rows on read, which it
// does fast enough (same document).

// migrateEndUserHours (282) creates the rollup and fills it from the trace
// summaries.
func migrateEndUserHours(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=282)`).Scan(&exists); e != nil || exists {
		return e
	}
	// The trace summaries do not change while the rollup is filled and its
	// trigger installed (span writes wait for the migration, seconds per
	// million traces).
	_, e := tx.Exec(ctx, `LOCK TABLE gateway_trace_summaries IN SHARE ROW EXCLUSIVE MODE;
CREATE TABLE gateway_end_user_hours(
 end_user TEXT NOT NULL,
 team_id TEXT NOT NULL,
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=256),
 hour TIMESTAMPTZ NOT NULL,
 traces BIGINT NOT NULL DEFAULT 0,
 requests BIGINT NOT NULL DEFAULT 0,
 errors BIGINT NOT NULL DEFAULT 0,
 n_known BIGINT NOT NULL DEFAULT 0, n_partial BIGINT NOT NULL DEFAULT 0, n_unknown BIGINT NOT NULL DEFAULT 0, n_none BIGINT NOT NULL DEFAULT 0,
 priced BIGINT NOT NULL DEFAULT 0, cost_usd NUMERIC NOT NULL DEFAULT 0,
 tokened BIGINT NOT NULL DEFAULT 0, tokens BIGINT NOT NULL DEFAULT 0,
 first_at TIMESTAMPTZ NOT NULL, last_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY(end_user,team_id,organization_id,hour));
CREATE INDEX gateway_end_user_hours_hour_idx ON gateway_end_user_hours(hour);
INSERT INTO gateway_end_user_hours(end_user,team_id,organization_id,hour,traces,requests,errors,n_known,n_partial,n_unknown,n_none,priced,cost_usd,tokened,tokens,first_at,last_at)
 SELECT end_user,team_id,coalesce(organization_id,''),(date_trunc('hour',first_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'),`+endUserHourAggregates+`
 FROM gateway_trace_summaries WHERE end_user IS NOT NULL AND end_user<>'' GROUP BY 1,2,3,4;
CREATE FUNCTION gateway_end_user_hours_add(r gateway_trace_summaries, sign INT) RETURNS void LANGUAGE plpgsql AS $f$
DECLARE h TIMESTAMPTZ := (date_trunc('hour',r.first_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'); o TEXT := coalesce(r.organization_id,'');
BEGIN
 INSERT INTO gateway_end_user_hours AS t(end_user,team_id,organization_id,hour,traces,requests,errors,n_known,n_partial,n_unknown,n_none,priced,cost_usd,tokened,tokens,first_at,last_at)
 VALUES(r.end_user,r.team_id,o,h,sign,sign*r.requests,sign*(r.errors>0)::int,sign*(r.cost_state='known')::int,sign*(r.cost_state='partial')::int,sign*(r.cost_state='unknown')::int,sign*(r.cost_state='none')::int,
  sign*(r.cost_usd IS NOT NULL)::int,sign*coalesce(r.cost_usd,0),sign*(r.input_tokens IS NOT NULL OR r.output_tokens IS NOT NULL)::int,sign*(coalesce(r.input_tokens,0)+coalesce(r.output_tokens,0)),r.first_at,r.last_at)
 ON CONFLICT(end_user,team_id,organization_id,hour) DO UPDATE SET traces=t.traces+EXCLUDED.traces,requests=t.requests+EXCLUDED.requests,errors=t.errors+EXCLUDED.errors,
  n_known=t.n_known+EXCLUDED.n_known,n_partial=t.n_partial+EXCLUDED.n_partial,n_unknown=t.n_unknown+EXCLUDED.n_unknown,n_none=t.n_none+EXCLUDED.n_none,
  priced=t.priced+EXCLUDED.priced,cost_usd=t.cost_usd+EXCLUDED.cost_usd,tokened=t.tokened+EXCLUDED.tokened,tokens=t.tokens+EXCLUDED.tokens,
  first_at=CASE WHEN sign>0 THEN least(t.first_at,EXCLUDED.first_at) ELSE t.first_at END,last_at=CASE WHEN sign>0 THEN greatest(t.last_at,EXCLUDED.last_at) ELSE t.last_at END;
 DELETE FROM gateway_end_user_hours WHERE end_user=r.end_user AND team_id=r.team_id AND organization_id=o AND hour=h AND traces<=0;
END $f$;
CREATE FUNCTION gateway_end_user_hours_follow() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
 IF coalesce(current_setting('gateway.end_user_rollup',true),'')='writer' THEN
  RETURN NULL;
 END IF;
 IF TG_OP IN ('UPDATE','DELETE') AND coalesce(OLD.end_user,'')<>'' THEN
  PERFORM gateway_end_user_hours_add(OLD,-1);
 END IF;
 IF TG_OP IN ('INSERT','UPDATE') AND coalesce(NEW.end_user,'')<>'' THEN
  PERFORM gateway_end_user_hours_add(NEW,1);
 END IF;
 RETURN NULL;
END $f$;
CREATE TRIGGER gateway_end_user_hours_follow AFTER INSERT OR UPDATE OR DELETE ON gateway_trace_summaries FOR EACH ROW EXECUTE FUNCTION gateway_end_user_hours_follow();
INSERT INTO gateway_schema_migrations(version) VALUES(282)`)
	return e
}

// endUserHourAggregates sums trace summary rows into the rollup's figures.
const endUserHourAggregates = `count(*),coalesce(sum(requests),0),count(*) FILTER (WHERE errors>0),
 count(*) FILTER (WHERE cost_state='known'),count(*) FILTER (WHERE cost_state='partial'),count(*) FILTER (WHERE cost_state='unknown'),count(*) FILTER (WHERE cost_state='none'),
 count(cost_usd),coalesce(sum(cost_usd),0),count(*) FILTER (WHERE input_tokens IS NOT NULL OR output_tokens IS NOT NULL),coalesce(sum(coalesce(input_tokens,0)+coalesce(output_tokens,0)),0),
 min(first_at),max(last_at)`

// traceFact is what a trace summary gives the rollup.
type traceFact struct {
	endUser, organization string
	first, last           time.Time
	requests              int64
	errors                int
	costState             string
	cost                  *string
	tokens                *int64
}

// readTraceFacts reads the summaries of the given traces (sorted by team
// and trace), locking them when asked.
var (
	unseenFirst = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	unseenLast  = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
)

// lockTraces takes a transaction-scoped advisory lock per (team, trace),
// in hash order so writers never wait on each other in a cycle.
func lockTraces(ctx context.Context, tx pgx.Tx, keys [][2]string) error {
	if len(keys) == 0 {
		return nil
	}
	teams, traces := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		teams[i], traces[i] = k[0], k[1]
	}
	_, err := tx.Exec(ctx, `SELECT count(pg_advisory_xact_lock(h)) FROM (SELECT DISTINCT hashtextextended(t||'/'||r,186011) AS h FROM unnest($1::text[],$2::text[]) AS k(t,r) ORDER BY h) s`, teams, traces)
	return err
}

func readTraceFacts(ctx context.Context, tx pgx.Tx, keys [][2]string, lock bool) (map[[2]string]traceFact, error) {
	out := map[[2]string]traceFact{}
	if len(keys) == 0 {
		return out, nil
	}
	teams, traces := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		teams[i], traces[i] = k[0], k[1]
	}
	sql := `SELECT team_id,trace_id,coalesce(end_user,''),coalesce(organization_id,''),first_at,last_at,requests,errors,cost_state,cost_usd::text,
 CASE WHEN input_tokens IS NULL AND output_tokens IS NULL THEN NULL ELSE coalesce(input_tokens,0)+coalesce(output_tokens,0) END
 FROM gateway_trace_summaries WHERE (team_id,trace_id) IN (SELECT * FROM unnest($1::text[],$2::text[])) ORDER BY team_id,trace_id`
	if lock {
		sql += ` FOR UPDATE`
	}
	rows, err := tx.Query(ctx, sql, teams, traces)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k [2]string
		var f traceFact
		if err := rows.Scan(&k[0], &k[1], &f.endUser, &f.organization, &f.first, &f.last, &f.requests, &f.errors, &f.costState, &f.cost, &f.tokens); err != nil {
			return nil, err
		}
		out[k] = f
	}
	return out, rows.Err()
}

type hourKey struct {
	endUser, team, organization string
	hour                        time.Time
}

type hourChange struct {
	traces, requests, errors      int64
	known, partial, unknown, none int64
	priced, tokened, tokens       int64
	add, sub                      []string
	first, last                   time.Time
	seen                          bool
}

func (c *hourChange) apply(f traceFact, sign int64) {
	c.traces += sign
	c.requests += sign * f.requests
	if f.errors > 0 {
		c.errors += sign
	}
	switch f.costState {
	case "known":
		c.known += sign
	case "partial":
		c.partial += sign
	case "unknown":
		c.unknown += sign
	default:
		c.none += sign
	}
	if f.cost != nil {
		c.priced += sign
		if sign > 0 {
			c.add = append(c.add, *f.cost)
		} else {
			c.sub = append(c.sub, *f.cost)
		}
	}
	if f.tokens != nil {
		c.tokened += sign
		c.tokens += sign * *f.tokens
	}
	if sign > 0 && (!c.seen || f.first.Before(c.first)) {
		c.first = f.first
	}
	if sign > 0 && f.last.After(c.last) {
		c.last = f.last
	}
	if sign > 0 {
		c.seen = true
	}
}

// decimalDelta is the exact sum of adds minus subs, as NUMERIC text.
func decimalDelta(add, sub []string) string {
	sum, scale := new(big.Rat), 0
	for i, list := range [][]string{add, sub} {
		for _, v := range list {
			n, ok := new(big.Rat).SetString(v)
			if !ok {
				continue
			}
			if i == 0 {
				sum.Add(sum, n)
			} else {
				sum.Sub(sum, n)
			}
			if j := strings.IndexByte(v, '.'); j >= 0 && len(v)-j-1 > scale {
				scale = len(v) - j - 1
			}
		}
	}
	return sum.FloatString(scale)
}

// applyEndUserHours moves the rollup from the batch's traces as they were
// to the traces as they are, one statement in the key order (every writer
// locks the rollup's rows in the same order).
//
// Writers of this release lock each trace before the read (lockTraces), so
// a trace absent before is new. Only a replica of the previous release,
// during a rolling upgrade, can create it in between (accepted as not new,
// yet absent before): it is then taken as it is minus this batch's own
// part, the best estimate of what that writer's row trigger counted.
func applyEndUserHours(ctx context.Context, tx pgx.Tx, before, after map[[2]string]traceFact, deltas []*traceDelta, accepted map[[2]string]bool) error {
	for _, d := range deltas {
		k := [2]string{d.team, d.trace}
		f, ok := after[k]
		if _, seen := before[k]; seen || !ok || accepted[k] {
			continue
		}
		prior := f
		prior.requests -= int64(d.requests)
		if f.errors-d.errs <= 0 {
			prior.errors = 0
		}
		if len(d.costs) > 0 && f.cost != nil {
			v := decimalDelta([]string{*f.cost}, d.costs)
			prior.cost = &v
		}
		if f.tokens != nil {
			t := *f.tokens
			if d.input != nil {
				t -= *d.input
			}
			if d.output != nil {
				t -= *d.output
			}
			prior.tokens = &t
		}
		before[k] = prior
	}
	changes := map[hourKey]*hourChange{}
	add := func(team string, f traceFact, sign int64) {
		if f.endUser == "" {
			return
		}
		k := hourKey{endUser: f.endUser, team: team, organization: f.organization, hour: f.first.UTC().Truncate(time.Hour)}
		c := changes[k]
		if c == nil {
			c = &hourChange{}
			changes[k] = c
		}
		c.apply(f, sign)
	}
	for k, f := range after {
		if old, ok := before[k]; ok {
			add(k[0], old, -1)
		}
		add(k[0], f, 1)
	}
	if len(changes) == 0 {
		return nil
	}
	keys := make([]hourKey, 0, len(changes))
	for k := range changes {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		switch {
		case a.endUser != b.endUser:
			return a.endUser < b.endUser
		case a.team != b.team:
			return a.team < b.team
		case a.organization != b.organization:
			return a.organization < b.organization
		}
		return a.hour.Before(b.hour)
	})
	n := len(keys)
	users, teams, orgs, hours := make([]string, n), make([]string, n), make([]string, n), make([]time.Time, n)
	traces, requests, errs, known, partial, unknown, none, priced, tokened, tokens := make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n)
	costs, firsts, lasts := make([]string, n), make([]time.Time, n), make([]time.Time, n)
	for i, k := range keys {
		c := changes[k]
		users[i], teams[i], orgs[i], hours[i] = k.endUser, k.team, k.organization, k.hour
		traces[i], requests[i], errs[i], known[i], partial[i], unknown[i], none[i], priced[i], tokened[i], tokens[i] = c.traces, c.requests, c.errors, c.known, c.partial, c.unknown, c.none, c.priced, c.tokened, c.tokens
		costs[i] = decimalDelta(c.add, c.sub)
		firsts[i], lasts[i] = c.first, c.last
		if !c.seen {
			// A key that only loses traces keeps its first and last seen:
			// least and greatest pass over these bounds. (A row it would
			// create has no trace and is deleted below.)
			firsts[i], lasts[i] = unseenFirst, unseenLast
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO gateway_end_user_hours AS t(end_user,team_id,organization_id,hour,traces,requests,errors,n_known,n_partial,n_unknown,n_none,priced,cost_usd,tokened,tokens,first_at,last_at)
SELECT u,tm,o,h,tr,rq,er,kn,pa,un,no,pr,co,tk,tn,fi,la FROM unnest($1::text[],$2::text[],$3::text[],$4::timestamptz[],$5::bigint[],$6::bigint[],$7::bigint[],$8::bigint[],$9::bigint[],$10::bigint[],$11::bigint[],$12::bigint[],$13::numeric[],$14::bigint[],$15::bigint[],$16::timestamptz[],$17::timestamptz[])
 WITH ORDINALITY AS d(u,tm,o,h,tr,rq,er,kn,pa,un,no,pr,co,tk,tn,fi,la,ord) ORDER BY ord
ON CONFLICT(end_user,team_id,organization_id,hour) DO UPDATE SET traces=t.traces+EXCLUDED.traces,requests=t.requests+EXCLUDED.requests,errors=t.errors+EXCLUDED.errors,
 n_known=t.n_known+EXCLUDED.n_known,n_partial=t.n_partial+EXCLUDED.n_partial,n_unknown=t.n_unknown+EXCLUDED.n_unknown,n_none=t.n_none+EXCLUDED.n_none,
 priced=t.priced+EXCLUDED.priced,cost_usd=t.cost_usd+EXCLUDED.cost_usd,tokened=t.tokened+EXCLUDED.tokened,tokens=t.tokens+EXCLUDED.tokens,
 first_at=least(t.first_at,EXCLUDED.first_at),last_at=greatest(t.last_at,EXCLUDED.last_at)`,
		users, teams, orgs, hours, traces, requests, errs, known, partial, unknown, none, priced, costs, tokened, tokens, firsts, lasts); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM gateway_end_user_hours WHERE (end_user,team_id,organization_id,hour) IN (SELECT * FROM unnest($1::text[],$2::text[],$3::text[],$4::timestamptz[])) AND traces<=0`, users, teams, orgs, hours)
	return err
}
