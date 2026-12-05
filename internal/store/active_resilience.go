package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrResilienceCapacity = errors.New("resilience state capacity exceeded")

const MaxResilienceStates = 4096

func migrateActiveResilience(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=124)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_resilience_generation(id SMALLINT PRIMARY KEY CHECK(id=1),version BIGINT NOT NULL);INSERT INTO gateway_resilience_generation VALUES(1,-1);
 CREATE TABLE gateway_target_health(id TEXT PRIMARY KEY CHECK(length(id)=64),public_id TEXT NOT NULL,provider_id TEXT NOT NULL,model_id TEXT NOT NULL,namespace TEXT NOT NULL,updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),state TEXT NOT NULL DEFAULT 'unknown' CHECK(state IN('unknown','healthy','unhealthy')),failures INTEGER NOT NULL DEFAULT 0 CHECK(failures>=0),successes INTEGER NOT NULL DEFAULT 0 CHECK(successes>=0),checked_at TIMESTAMPTZ,next_probe_at TIMESTAMPTZ,lease_token TEXT,lease_until TIMESTAMPTZ,last_status INTEGER);
 CREATE TABLE gateway_shared_circuit(id TEXT PRIMARY KEY CHECK(length(id)=64),public_id TEXT NOT NULL,provider_id TEXT NOT NULL,model_id TEXT NOT NULL,namespace TEXT NOT NULL,updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),failures INTEGER NOT NULL DEFAULT 0 CHECK(failures>=0),epoch BIGINT NOT NULL DEFAULT 0,open_until TIMESTAMPTZ,lease_token TEXT,lease_until TIMESTAMPTZ);
 CREATE INDEX gateway_health_idle ON gateway_target_health(updated_at);CREATE INDEX gateway_circuit_idle ON gateway_shared_circuit(updated_at);INSERT INTO gateway_schema_migrations(version) VALUES(124)`)
	return e
}

type ResilienceDestination struct {
	ID         string        `json:"-"`
	Namespace  string        `json:"-"`
	Retention  time.Duration `json:"-"`
	ProviderID string        `json:"provider_id"`
	ModelID    string        `json:"model_id"`
}
type TargetHealthStatus struct {
	DestinationID        string     `json:"destination_id"`
	ProviderID           string     `json:"provider_id"`
	ModelID              string     `json:"model_id"`
	State                string     `json:"state"`
	ConsecutiveFailures  int        `json:"consecutive_failures"`
	ConsecutiveSuccesses int        `json:"consecutive_successes"`
	CheckedAt            *time.Time `json:"checked_at"`
	NextProbeAt          *time.Time `json:"next_probe_at"`
	LastStatus           *int       `json:"last_status"`
	ProbeInFlight        bool       `json:"probe_in_flight"`
	ID                   string     `json:"-"`
}
type SharedCircuitStatus struct {
	DestinationID string     `json:"destination_id"`
	ProviderID    string     `json:"provider_id"`
	ModelID       string     `json:"model_id"`
	State         string     `json:"state"`
	FailureCount  int        `json:"failure_count"`
	NextProbeAt   *time.Time `json:"next_probe_at,omitempty"`
	ProbeInFlight bool       `json:"probe_in_flight"`
}
type SharedCircuitAdmission struct {
	Epoch int64
	Token string
	// Pending says the row had failures or a pending cut at admission, so
	// an answer relayed whole has something to clear.
	Pending bool
	// Late is set by the caller before CompleteSharedCircuit when it will
	// report the answer's end through LateSharedCircuit: only then does a
	// success keep the failures that cut answers left pending.
	Late bool
}

func resilienceToken() (string, error) {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		return "", e
	}
	return hex.EncodeToString(b), nil
}
func (s *Store) resilienceTx(ctx context.Context, version int64) (pgx.Tx, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	abort := func(e error) (pgx.Tx, error) { _ = tx.Rollback(ctx); return nil, e }
	var current int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&current); e != nil {
		return abort(e)
	}
	if current != version {
		return abort(ErrConflict)
	}
	var generation int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_resilience_generation WHERE id=1`).Scan(&generation); e != nil {
		return abort(e)
	}
	if generation != version {
		if e = tx.QueryRow(ctx, `SELECT version FROM gateway_resilience_generation WHERE id=1 FOR UPDATE`).Scan(&generation); e != nil {
			return abort(e)
		}
		if generation != version {
			for _, query := range []string{`DELETE FROM gateway_target_health`, `DELETE FROM gateway_shared_circuit`} {
				if _, e = tx.Exec(ctx, query); e != nil {
					return abort(e)
				}
			}
			if _, e = tx.Exec(ctx, `UPDATE gateway_resilience_generation SET version=$1 WHERE id=1`, version); e != nil {
				return abort(e)
			}
		}
	}
	return tx, nil
}
func ensureResilienceRow(ctx context.Context, tx pgx.Tx, table string, d ResilienceDestination) error {
	if len(d.ID) != 64 || d.ProviderID == "" || d.ModelID == "" {
		return errors.New("invalid resilience destination")
	}
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE id=$1)`, d.ID).Scan(&exists); e != nil || exists {
		return e
	}
	var generation int64
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_resilience_generation WHERE id=1 FOR UPDATE`).Scan(&generation); e != nil {
		return e
	}
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE id=$1)`, d.ID).Scan(&exists); e != nil || exists {
		return e
	}
	var n int
	if e := tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); e != nil {
		return e
	}
	if n >= MaxResilienceStates {
		if e := pruneResilienceTx(ctx, tx, d.Retention); e != nil {
			return e
		}
		if e := tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); e != nil {
			return e
		}
		if n >= MaxResilienceStates {
			return ErrResilienceCapacity
		}
	}
	public, e := resilienceToken()
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO `+table+`(id,public_id,provider_id,model_id,namespace) VALUES($1,$2,$3,$4,$5)`, d.ID, public, d.ProviderID, d.ModelID, d.Namespace)
	return e
}
func (s *Store) ClaimTargetHealth(ctx context.Context, version int64, d ResilienceDestination, policy config.HealthCheckSettings) (string, bool, error) {
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return "", false, e
	}
	defer tx.Rollback(ctx)
	if e = ensureResilienceRow(ctx, tx, "gateway_target_health", d); e != nil {
		return "", false, e
	}
	var next, until *time.Time
	if e = tx.QueryRow(ctx, `SELECT next_probe_at,lease_until FROM gateway_target_health WHERE id=$1 FOR UPDATE`, d.ID).Scan(&next, &until); e != nil {
		return "", false, e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return "", false, e
	}
	if (next != nil && now.Before(*next)) || (until != nil && now.Before(*until)) {
		return "", false, tx.Commit(ctx)
	}
	token, e := resilienceToken()
	if e != nil {
		return "", false, e
	}
	_, e = tx.Exec(ctx, `UPDATE gateway_target_health SET updated_at=clock_timestamp(),lease_token=$2,lease_until=$3,next_probe_at=$4 WHERE id=$1`, d.ID, token, now.Add(policy.Timeout+policy.StateTimeout), now.Add(policy.Interval))
	if e != nil {
		return "", false, e
	}
	return token, true, tx.Commit(ctx)
}
func (s *Store) CompleteTargetHealth(ctx context.Context, version int64, d ResilienceDestination, token string, status int, success bool, policy config.HealthCheckSettings) error {
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var stored *string
	var until *time.Time
	var fail, pass int
	var state string
	e = tx.QueryRow(ctx, `SELECT lease_token,lease_until,failures,successes,state FROM gateway_target_health WHERE id=$1 FOR UPDATE`, d.ID).Scan(&stored, &until, &fail, &pass, &state)
	if errors.Is(e, pgx.ErrNoRows) {
		return tx.Commit(ctx)
	}
	if e != nil {
		return e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return e
	}
	if stored == nil || *stored != token || until == nil || !now.Before(*until) {
		return tx.Commit(ctx)
	}
	if success {
		pass = min(pass+1, 100)
		fail = 0
		if pass >= policy.SuccessThreshold {
			state = "healthy"
		}
	} else {
		fail = min(fail+1, 100)
		pass = 0
		if fail >= policy.FailureThreshold {
			state = "unhealthy"
		}
	}
	var code *int
	if status > 0 {
		code = &status
	}
	_, e = tx.Exec(ctx, `UPDATE gateway_target_health SET updated_at=clock_timestamp(),lease_token=NULL,lease_until=NULL,state=$2,failures=$3,successes=$4,checked_at=$5,last_status=$6 WHERE id=$1`, d.ID, state, fail, pass, now, code)
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *Store) TargetHealth(ctx context.Context, version int64, ids []string, stale time.Duration) (time.Time, []TargetHealthStatus, error) {
	if len(ids) > MaxResilienceStates {
		return time.Time{}, nil, ErrResilienceCapacity
	}
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return time.Time{}, nil, e
	}
	defer tx.Rollback(ctx)
	rows, e := tx.Query(ctx, `SELECT id,public_id,provider_id,model_id,state,failures,successes,checked_at,next_probe_at,last_status,lease_until FROM gateway_target_health WHERE id=ANY($1) ORDER BY id`, ids)
	if e != nil {
		return time.Time{}, nil, e
	}
	out := []TargetHealthStatus{}
	untils := []*time.Time{}
	for rows.Next() {
		var v TargetHealthStatus
		var until *time.Time
		if e = rows.Scan(&v.ID, &v.DestinationID, &v.ProviderID, &v.ModelID, &v.State, &v.ConsecutiveFailures, &v.ConsecutiveSuccesses, &v.CheckedAt, &v.NextProbeAt, &v.LastStatus, &until); e != nil {
			rows.Close()
			return time.Time{}, nil, e
		}
		out = append(out, v)
		untils = append(untils, until)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return time.Time{}, nil, e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return time.Time{}, nil, e
	}
	for i := range out {
		out[i].ProbeInFlight = untils[i] != nil && now.Before(*untils[i])
		if out[i].CheckedAt != nil && !now.Before(out[i].CheckedAt.Add(stale)) {
			out[i].State = "stale"
		}
	}
	return now, out, tx.Commit(ctx)
}
func (s *Store) AdmitSharedCircuit(ctx context.Context, version int64, d ResilienceDestination, lease time.Duration) (SharedCircuitAdmission, bool, error) {
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return SharedCircuitAdmission{}, false, e
	}
	defer tx.Rollback(ctx)
	if e = ensureResilienceRow(ctx, tx, "gateway_shared_circuit", d); e != nil {
		return SharedCircuitAdmission{}, false, e
	}
	var epoch int64
	var open, until *time.Time
	var pending bool
	if e = tx.QueryRow(ctx, `SELECT epoch,open_until,lease_until,failures>0 OR cut_pending FROM gateway_shared_circuit WHERE id=$1 FOR UPDATE`, d.ID).Scan(&epoch, &open, &until, &pending); e != nil {
		return SharedCircuitAdmission{}, false, e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return SharedCircuitAdmission{}, false, e
	}
	a := SharedCircuitAdmission{Epoch: epoch, Pending: pending}
	if open != nil {
		if now.Before(*open) || (until != nil && now.Before(*until)) {
			return a, false, tx.Commit(ctx)
		}
		a.Token, e = resilienceToken()
		if e != nil {
			return a, false, e
		}
		a.Epoch++
		_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),epoch=$2,lease_token=$3,lease_until=$4 WHERE id=$1`, d.ID, a.Epoch, a.Token, now.Add(lease))
		if e != nil {
			return a, false, e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp() WHERE id=$1`, d.ID); e != nil {
		return a, false, e
	}
	return a, true, tx.Commit(ctx)
}
func (s *Store) CompleteSharedCircuit(ctx context.Context, version int64, d ResilienceDestination, a SharedCircuitAdmission, failure, neutral bool, threshold int, openDuration time.Duration) error {
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var epoch int64
	var token *string
	var until *time.Time
	var failures int
	e = tx.QueryRow(ctx, `SELECT epoch,lease_token,lease_until,failures FROM gateway_shared_circuit WHERE id=$1 FOR UPDATE`, d.ID).Scan(&epoch, &token, &until, &failures)
	if errors.Is(e, pgx.ErrNoRows) {
		return tx.Commit(ctx)
	}
	if e != nil {
		return e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return e
	}
	if epoch != a.Epoch || (a.Token != "" && (token == nil || *token != a.Token || until == nil || !now.Before(*until))) {
		return tx.Commit(ctx)
	}
	if neutral {
		if a.Token != "" {
			_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),epoch=epoch+1,lease_token=NULL,lease_until=NULL WHERE id=$1`, d.ID)
		}
	} else if !failure {
		// An answer that only started does not clear the failures that cut
		// answers left pending (migration 205): its own end decides,
		// through LateSharedCircuit. A half-open probe's answer still does,
		// and so does a success whose caller reports no end (a.Late false).
		keep := a.Late && a.Token == ""
		_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),failures=CASE WHEN cut_pending AND $3 THEN failures ELSE 0 END,cut_pending=cut_pending AND $3,open_until=NULL,lease_token=NULL,lease_until=NULL,epoch=epoch+$2 WHERE id=$1`, d.ID, map[bool]int{true: 1, false: 0}[a.Token != ""], keep)
	} else {
		failures = min(failures+1, 100)
		if failures >= threshold || a.Token != "" {
			_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),failures=$2,open_until=$3,epoch=epoch+1,lease_token=NULL,lease_until=NULL WHERE id=$1`, d.ID, failures, now.Add(openDuration))
		} else {
			_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),failures=$2 WHERE id=$1`, d.ID, failures)
		}
	}
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// LateSharedCircuit records what became of an answer after its attempt was
// completed as a success: cut true when the provider cut it after it
// started, false when it was relayed whole. A cut is one more failure, kept
// pending so the next answer that merely starts does not clear it, and
// opens the circuit at threshold; a whole answer clears the count. The
// circuit must still be at the epoch that success left it at (a's epoch,
// plus one for a half-open probe), or the outcome is dropped.
func (s *Store) LateSharedCircuit(ctx context.Context, version int64, d ResilienceDestination, a SharedCircuitAdmission, cut bool, threshold int, openDuration time.Duration) error {
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var epoch int64
	var failures int
	var open bool
	e = tx.QueryRow(ctx, `SELECT epoch,failures,open_until IS NOT NULL FROM gateway_shared_circuit WHERE id=$1 FOR UPDATE`, d.ID).Scan(&epoch, &failures, &open)
	if errors.Is(e, pgx.ErrNoRows) {
		return tx.Commit(ctx)
	}
	if e != nil {
		return e
	}
	answered := a.Epoch
	if a.Token != "" {
		answered++
	}
	if epoch != answered || open {
		return tx.Commit(ctx)
	}
	switch {
	case !cut:
		_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),failures=0,cut_pending=false WHERE id=$1`, d.ID)
	// A half-open probe whose own answer was cut reopens at once.
	case min(failures+1, 100) >= threshold || a.Token != "":
		_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),failures=$2,cut_pending=true,open_until=clock_timestamp()+$3*interval '1 microsecond',epoch=epoch+1,lease_token=NULL,lease_until=NULL WHERE id=$1`, d.ID, min(failures+1, 100), openDuration.Microseconds())
	default:
		_, e = tx.Exec(ctx, `UPDATE gateway_shared_circuit SET updated_at=clock_timestamp(),failures=$2,cut_pending=true WHERE id=$1`, d.ID, failures+1)
	}
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// migrateSharedCircuitCutPending is migration 205: the mark that the
// shared circuit's latest failures came from answers cut after they started.
func migrateSharedCircuitCutPending(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=205)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_shared_circuit ADD COLUMN IF NOT EXISTS cut_pending BOOLEAN NOT NULL DEFAULT false;
INSERT INTO gateway_schema_migrations(version) VALUES(205)`)
	return e
}

func (s *Store) SharedCircuitStatus(ctx context.Context, version int64, namespaces []string) (time.Time, []SharedCircuitStatus, error) {
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return time.Time{}, nil, e
	}
	defer tx.Rollback(ctx)
	rows, e := tx.Query(ctx, `SELECT public_id,provider_id,model_id,failures,open_until,lease_until FROM gateway_shared_circuit WHERE namespace=ANY($1) ORDER BY public_id`, namespaces)
	if e != nil {
		return time.Time{}, nil, e
	}
	out := []SharedCircuitStatus{}
	untils := []*time.Time{}
	for rows.Next() {
		var v SharedCircuitStatus
		var until *time.Time
		if e = rows.Scan(&v.DestinationID, &v.ProviderID, &v.ModelID, &v.FailureCount, &v.NextProbeAt, &until); e != nil {
			rows.Close()
			return time.Time{}, nil, e
		}
		out = append(out, v)
		untils = append(untils, until)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return time.Time{}, nil, e
	}
	var now time.Time
	if e = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return time.Time{}, nil, e
	}
	for i := range out {
		out[i].State = "closed"
		if out[i].NextProbeAt != nil {
			out[i].State = "open"
			if !now.Before(*out[i].NextProbeAt) {
				out[i].State = "half_open"
			}
		}
		out[i].ProbeInFlight = untils[i] != nil && now.Before(*untils[i])
	}
	return now, out, tx.Commit(ctx)
}

func pruneResilienceTx(ctx context.Context, tx pgx.Tx, retention time.Duration) error {
	if retention < 10*time.Minute || retention > 30*24*time.Hour {
		return errors.New("invalid resilience retention")
	}
	for _, table := range []string{"gateway_target_health", "gateway_shared_circuit"} {
		_, e := tx.Exec(ctx, `DELETE FROM `+table+` WHERE id IN(SELECT id FROM `+table+` WHERE updated_at<clock_timestamp()-($1::bigint*interval '1 millisecond') AND(lease_until IS NULL OR lease_until<=clock_timestamp()) ORDER BY updated_at,id LIMIT 128 FOR UPDATE SKIP LOCKED)`, retention.Milliseconds())
		if e != nil {
			return e
		}
	}
	return nil
}
func (s *Store) PruneResilienceState(ctx context.Context, version int64, retention time.Duration) error {
	tx, e := s.resilienceTx(ctx, version)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = pruneResilienceTx(ctx, tx, retention); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
