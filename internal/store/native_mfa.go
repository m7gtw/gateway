package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

// Native console MFA. SQL owns every single-use decision:
// consumed TOTP timesteps, recovery codes, fresh-action credits, the shared
// failure window and the reset enrollment latch, so replicas agree.

var (
	ErrNativeMFANotFound      = errors.New("native MFA record not found")
	ErrNativeMFAStale         = errors.New("native MFA state changed")
	ErrNativeMFACapacity      = errors.New("native MFA pending capacity reached")
	ErrNativeMFALimit         = errors.New("native MFA factor limit reached")
	ErrNativeMFANotEnrolled   = errors.New("native MFA is not enrolled")
	ErrNativeMFAPolicyMissing = errors.New("native MFA override not found")
	ErrNativeMFADuplicate     = errors.New("native MFA credential already registered")
)

func migrateNativeMFA(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `
CREATE TABLE gateway_native_mfa_principals(
 principal TEXT PRIMARY KEY CHECK(principal ~ '^(usr_[A-Za-z0-9_-]{1,120}|shared:admin|shared:viewer)$'),
 epoch BIGINT NOT NULL DEFAULT 0 CHECK(epoch>=0),
 user_handle BYTEA NOT NULL CHECK(octet_length(user_handle)=32),
 latched BOOLEAN NOT NULL DEFAULT false,
 ticket_hash BYTEA CHECK(ticket_hash IS NULL OR octet_length(ticket_hash)=32),
 ticket_expires_at TIMESTAMPTZ,
 unprotected_not_before TIMESTAMPTZ,
 failures INT NOT NULL DEFAULT 0 CHECK(failures>=0),
 failure_window_start TIMESTAMPTZ,
 locked_until TIMESTAMPTZ,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE gateway_native_mfa_factors(
 id TEXT PRIMARY KEY CHECK(id ~ '^mfaf_[a-f0-9]{32}$'),
 principal TEXT NOT NULL REFERENCES gateway_native_mfa_principals(principal) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN('totp','webauthn')),
 active BOOLEAN NOT NULL DEFAULT false,
 name TEXT NOT NULL CHECK(octet_length(name) BETWEEN 1 AND 80),
 secret_ciphertext BYTEA NOT NULL CHECK(octet_length(secret_ciphertext) BETWEEN 1 AND 65536),
 credential_id_hash BYTEA UNIQUE CHECK(credential_id_hash IS NULL OR octet_length(credential_id_hash)=32),
 totp_algorithm TEXT CHECK(totp_algorithm IS NULL OR totp_algorithm IN('SHA1','SHA256','SHA512')),
 totp_digits INT CHECK(totp_digits IS NULL OR totp_digits IN(6,8)),
 totp_period INT CHECK(totp_period IS NULL OR totp_period BETWEEN 15 AND 120),
 last_step BIGINT NOT NULL DEFAULT 0,
 sign_count BIGINT NOT NULL DEFAULT 0 CHECK(sign_count>=0),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 confirmed_at TIMESTAMPTZ,
 last_used_at TIMESTAMPTZ,
 CHECK((kind='totp')=(totp_algorithm IS NOT NULL AND totp_digits IS NOT NULL AND totp_period IS NOT NULL)),
 CHECK((kind='webauthn')=(credential_id_hash IS NOT NULL)));
CREATE INDEX gateway_native_mfa_factors_principal_idx ON gateway_native_mfa_factors(principal);
CREATE UNIQUE INDEX gateway_native_mfa_one_totp_idx ON gateway_native_mfa_factors(principal) WHERE kind='totp' AND active;
CREATE TABLE gateway_native_mfa_recovery_codes(
 code_hash BYTEA PRIMARY KEY CHECK(octet_length(code_hash)=32),
 principal TEXT NOT NULL REFERENCES gateway_native_mfa_principals(principal) ON DELETE CASCADE,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 used_at TIMESTAMPTZ);
CREATE INDEX gateway_native_mfa_recovery_principal_idx ON gateway_native_mfa_recovery_codes(principal) WHERE used_at IS NULL;
CREATE TABLE gateway_native_mfa_flows(
 binding_hash BYTEA PRIMARY KEY CHECK(octet_length(binding_hash)=32),
 kind TEXT NOT NULL CHECK(kind IN('login','session')),
 principal TEXT NOT NULL CHECK(principal ~ '^(usr_[A-Za-z0-9_-]{1,120}|shared:admin|shared:viewer)$'),
 epoch BIGINT NOT NULL CHECK(epoch>=0),
 stage TEXT NOT NULL CHECK(stage IN('verify','enroll','ticket','session')),
 challenge_hash BYTEA CHECK(challenge_hash IS NULL OR octet_length(challenge_hash)=32),
 inner_marker TEXT CHECK(inner_marker IS NULL OR octet_length(inner_marker) BETWEEN 1 AND 4096),
 session_expiry BIGINT,
 cookie_secure BOOLEAN NOT NULL DEFAULT true,
 ceremony_kind TEXT CHECK(ceremony_kind IS NULL OR ceremony_kind IN('webauthn_register','webauthn_login')),
 ceremony JSONB CHECK(ceremony IS NULL OR octet_length(ceremony::text)<=65536),
 credit_until TIMESTAMPTZ,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 expires_at TIMESTAMPTZ NOT NULL,
 CHECK((kind='login')=(inner_marker IS NOT NULL AND session_expiry IS NOT NULL AND challenge_hash IS NOT NULL)));
CREATE INDEX gateway_native_mfa_flows_principal_idx ON gateway_native_mfa_flows(principal);
CREATE INDEX gateway_native_mfa_flows_expiry_idx ON gateway_native_mfa_flows(expires_at);
CREATE TABLE gateway_native_mfa_requirements(
 subject TEXT PRIMARY KEY CHECK(subject IN('admin','viewer','operator','user','team_viewer','team_admin','shared:admin','shared:viewer')),
 required BOOLEAN NOT NULL,
 not_before TIMESTAMPTZ NOT NULL);
INSERT INTO gateway_schema_migrations(version) VALUES(140)`)
	return e
}

func migrateLocalMFAPolicy(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_local_mfa_override(id SMALLINT PRIMARY KEY CHECK(id=1),body JSONB NOT NULL CHECK(jsonb_typeof(body)='object' AND octet_length(body::text)<=8192),base_fingerprint TEXT NOT NULL CHECK(base_fingerprint ~ '^[a-f0-9]{64}$')); INSERT INTO gateway_schema_migrations(version) VALUES(141)`)
	return e
}

func localMFAOverride(ctx context.Context, tx pgx.Tx) (*config.LocalMFAOverride, error) {
	var raw []byte
	var out config.LocalMFAOverride
	e := tx.QueryRow(ctx, `SELECT body,base_fingerprint FROM gateway_local_mfa_override WHERE id=1`).Scan(&raw, &out.BaseFingerprint)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	p, e := config.DecodeLocalMFAPolicyJSON(raw)
	if e != nil || p.Validate() != nil {
		return nil, errors.New("invalid persisted local MFA policy")
	}
	out.Policy = p
	return &out, nil
}

// SetLocalMFAPolicy replaces (value non-nil) or removes the console policy
// under the global control version, and records which subjects became
// required so sessions issued before that moment never revive later.
func (s *Store) SetLocalMFAPolicy(ctx context.Context, value *config.LocalMFAPolicy, base string, expected int64, requestID string, required map[string]bool) (int64, error) {
	if value != nil {
		if e := value.Validate(); e != nil {
			return 0, e
		}
	}
	action := "local_mfa.set"
	if value == nil {
		action = "local_mfa.revert"
	}
	return s.controlMutation(ctx, expected, requestID, action, "local_mfa", func(tx pgx.Tx) error {
		if value == nil {
			tag, e := tx.Exec(ctx, `DELETE FROM gateway_local_mfa_override WHERE id=1`)
			if e == nil && tag.RowsAffected() == 0 {
				return ErrNativeMFAPolicyMissing
			}
			if e != nil {
				return e
			}
		} else {
			raw, e := json.Marshal(value.Effective())
			if e != nil {
				return e
			}
			if _, e = tx.Exec(ctx, `INSERT INTO gateway_local_mfa_override(id,body,base_fingerprint)VALUES(1,$1,$2)ON CONFLICT(id)DO UPDATE SET body=EXCLUDED.body,base_fingerprint=EXCLUDED.base_fingerprint`, raw, base); e != nil {
				return e
			}
		}
		return reconcileNativeMFARequirements(ctx, tx, required)
	})
}

// ReconcileNativeMFARequirements marks every subject that newly became
// required with the database clock. It runs at boot (YAML base) and on each
// policy write; an unchanged requirement keeps its original instant.
func (s *Store) ReconcileNativeMFARequirements(ctx context.Context, required map[string]bool) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = reconcileNativeMFARequirements(ctx, tx, required); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func reconcileNativeMFARequirements(ctx context.Context, tx pgx.Tx, required map[string]bool) error {
	for _, subject := range append(append([]string{}, config.LocalMFARoles...), config.LocalMFAPrincipalSharedAdmin, config.LocalMFAPrincipalSharedViewer) {
		if _, e := tx.Exec(ctx, `INSERT INTO gateway_native_mfa_requirements(subject,required,not_before) VALUES($1,$2,CASE WHEN $2 THEN clock_timestamp() ELSE timestamptz '1970-01-01T00:00:00Z' END)
ON CONFLICT(subject) DO UPDATE SET required=EXCLUDED.required,not_before=CASE WHEN EXCLUDED.required AND NOT gateway_native_mfa_requirements.required THEN clock_timestamp() ELSE gateway_native_mfa_requirements.not_before END
WHERE gateway_native_mfa_requirements.required<>EXCLUDED.required`, subject, required[subject]); e != nil {
			return e
		}
	}
	return nil
}

// NativeMFAState is the per-request authority read for one principal.
type NativeMFAState struct {
	Exists               bool
	Epoch                int64
	Enrolled             bool
	Latched              bool
	UnprotectedNotBefore *time.Time
	RequirementNotBefore *time.Time
	TOTP                 bool
	Passkeys             int
	RecoveryRemaining    int
	UserHandle           []byte
}

func (s *Store) NativeMFAState(ctx context.Context, principal, subject string) (NativeMFAState, error) {
	var st NativeMFAState
	var epoch *int64
	var latched *bool
	e := s.pool.QueryRow(ctx, `SELECT p.epoch,p.latched,p.unprotected_not_before,p.user_handle,
 (SELECT r.not_before FROM gateway_native_mfa_requirements r WHERE r.subject=$2),
 COALESCE((SELECT bool_or(kind='totp') FROM gateway_native_mfa_factors f WHERE f.principal=$1 AND f.active),false),
 (SELECT count(*) FROM gateway_native_mfa_factors f WHERE f.principal=$1 AND f.active AND kind='webauthn'),
 (SELECT count(*) FROM gateway_native_mfa_recovery_codes c WHERE c.principal=$1 AND c.used_at IS NULL)
FROM (SELECT 1) x LEFT JOIN gateway_native_mfa_principals p ON p.principal=$1`, principal, subject).Scan(&epoch, &latched, &st.UnprotectedNotBefore, &st.UserHandle, &st.RequirementNotBefore, &st.TOTP, &st.Passkeys, &st.RecoveryRemaining)
	if e != nil {
		return st, e
	}
	if epoch != nil {
		st.Exists, st.Epoch, st.Latched = true, *epoch, *latched
	}
	st.Enrolled = st.TOTP || st.Passkeys > 0
	return st, nil
}

// EnsureNativeMFAPrincipal creates the principal row with a random WebAuthn
// user handle and returns its current state.
func (s *Store) EnsureNativeMFAPrincipal(ctx context.Context, principal string) error {
	handle := make([]byte, 32)
	if _, e := rand.Read(handle); e != nil {
		return e
	}
	_, e := s.pool.Exec(ctx, `INSERT INTO gateway_native_mfa_principals(principal,user_handle) VALUES($1,$2) ON CONFLICT(principal) DO NOTHING`, principal, handle)
	return e
}

type NativeMFAFactor struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Name        string     `json:"name"`
	CreatedAt   time.Time  `json:"created_at"`
	ConfirmedAt *time.Time `json:"confirmed_at,omitempty"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	Ciphertext  []byte     `json:"-"`
	Algorithm   string     `json:"algorithm,omitempty"`
	Digits      int        `json:"digits,omitempty"`
	Period      int        `json:"period_seconds,omitempty"`
	SignCount   int64      `json:"-"`
}

// NativeMFAFactors lists active factors; withSecrets includes ciphertext.
func (s *Store) NativeMFAFactors(ctx context.Context, principal string, kind string, withSecrets bool) ([]NativeMFAFactor, error) {
	rows, e := s.pool.Query(ctx, `SELECT id,kind,name,created_at,confirmed_at,last_used_at,CASE WHEN $3 THEN secret_ciphertext ELSE NULL END,COALESCE(totp_algorithm,''),COALESCE(totp_digits,0),COALESCE(totp_period,0),sign_count
FROM gateway_native_mfa_factors WHERE principal=$1 AND active AND ($2='' OR kind=$2) ORDER BY created_at,id`, principal, kind, withSecrets)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []NativeMFAFactor{}
	for rows.Next() {
		var f NativeMFAFactor
		if e = rows.Scan(&f.ID, &f.Kind, &f.Name, &f.CreatedAt, &f.ConfirmedAt, &f.LastUsedAt, &f.Ciphertext, &f.Algorithm, &f.Digits, &f.Period, &f.SignCount); e != nil {
			return nil, e
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

type NativeMFATicketState struct {
	Latched   bool       `json:"latched"`
	ExpiresAt *time.Time `json:"ticket_expires_at,omitempty"`
}

func (s *Store) NativeMFATicketState(ctx context.Context, principal string) (NativeMFATicketState, error) {
	var t NativeMFATicketState
	e := s.pool.QueryRow(ctx, `SELECT latched,ticket_expires_at FROM gateway_native_mfa_principals WHERE principal=$1`, principal).Scan(&t.Latched, &t.ExpiresAt)
	if errors.Is(e, pgx.ErrNoRows) {
		return t, nil
	}
	return t, e
}

// NativeMFAFlow is a restricted pending sign-in or an authenticated
// session's ceremony/credit record. It never carries administrative authority.
type NativeMFAFlow struct {
	BindingHash   []byte
	Kind          string
	Principal     string
	Epoch         int64
	Stage         string
	ChallengeHash []byte
	InnerMarker   string
	SessionExpiry int64
	CookieSecure  bool
	CeremonyKind  string
	Ceremony      []byte
	CreditUntil   *time.Time
	ExpiresAt     time.Time
}

// CreateNativeMFAFlow inserts a flow after removing expired rows, the
// principal's oldest flows beyond its bound, and refusing at total capacity.
func (s *Store) CreateNativeMFAFlow(ctx context.Context, f NativeMFAFlow, ttl time.Duration, perPrincipal, total int) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `DELETE FROM gateway_native_mfa_flows WHERE binding_hash IN (SELECT binding_hash FROM gateway_native_mfa_flows WHERE expires_at<clock_timestamp() LIMIT 200)`); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `DELETE FROM gateway_native_mfa_factors WHERE id IN (SELECT id FROM gateway_native_mfa_factors WHERE NOT active AND created_at<clock_timestamp()-interval '1 hour' LIMIT 200)`); e != nil {
		return e
	}
	// Both kinds are bounded per principal, so neither pending sign-ins nor
	// session ceremonies of one identity can exhaust the global capacity.
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('gateway_native_mfa_flow:'||$1))`, f.Principal); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `DELETE FROM gateway_native_mfa_flows WHERE binding_hash IN (SELECT binding_hash FROM gateway_native_mfa_flows WHERE principal=$1 AND kind=$2 AND binding_hash<>$3 ORDER BY created_at DESC OFFSET $4)`, f.Principal, f.Kind, f.BindingHash, perPrincipal-1); e != nil {
		return e
	}
	var n int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_native_mfa_flows`).Scan(&n); e != nil {
		return e
	}
	if n >= total {
		return ErrNativeMFACapacity
	}
	var marker, ceremonyKind *string
	var expiry *int64
	if f.Kind == "login" {
		marker, expiry = &f.InnerMarker, &f.SessionExpiry
	}
	if f.CeremonyKind != "" {
		ceremonyKind = &f.CeremonyKind
	}
	_, e = tx.Exec(ctx, `INSERT INTO gateway_native_mfa_flows(binding_hash,kind,principal,epoch,stage,challenge_hash,inner_marker,session_expiry,cookie_secure,ceremony_kind,ceremony,expires_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,clock_timestamp()+($12::float8*interval '1 second'))
ON CONFLICT(binding_hash) DO UPDATE SET credit_until=CASE WHEN gateway_native_mfa_flows.epoch=EXCLUDED.epoch THEN gateway_native_mfa_flows.credit_until ELSE NULL END,epoch=EXCLUDED.epoch,ceremony_kind=EXCLUDED.ceremony_kind,ceremony=EXCLUDED.ceremony,expires_at=GREATEST(gateway_native_mfa_flows.expires_at,EXCLUDED.expires_at)
WHERE gateway_native_mfa_flows.kind='session' AND EXCLUDED.kind='session' AND gateway_native_mfa_flows.principal=EXCLUDED.principal`,
		f.BindingHash, f.Kind, f.Principal, f.Epoch, f.Stage, f.ChallengeHash, marker, expiry, f.CookieSecure, ceremonyKind, mfaNullJSON(f.Ceremony), intervalText(ttl))
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func mfaNullJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return string(b)
}
func intervalText(d time.Duration) float64 { return d.Seconds() }

// NativeMFAFlow returns a live flow by binding hash.
func (s *Store) NativeMFAFlow(ctx context.Context, binding []byte) (NativeMFAFlow, error) {
	f := NativeMFAFlow{BindingHash: binding}
	var marker, ceremonyKind *string
	var expiry *int64
	var ceremony []byte
	e := s.pool.QueryRow(ctx, `SELECT kind,principal,epoch,stage,challenge_hash,inner_marker,session_expiry,cookie_secure,ceremony_kind,ceremony::text,credit_until,expires_at FROM gateway_native_mfa_flows WHERE binding_hash=$1 AND expires_at>clock_timestamp()`, binding).Scan(&f.Kind, &f.Principal, &f.Epoch, &f.Stage, &f.ChallengeHash, &marker, &expiry, &f.CookieSecure, &ceremonyKind, &ceremony, &f.CreditUntil, &f.ExpiresAt)
	if errors.Is(e, pgx.ErrNoRows) {
		return f, ErrNativeMFANotFound
	}
	if e != nil {
		return f, e
	}
	if marker != nil {
		f.InnerMarker = *marker
	}
	if expiry != nil {
		f.SessionExpiry = *expiry
	}
	if ceremonyKind != nil {
		f.CeremonyKind = *ceremonyKind
	}
	f.Ceremony = ceremony
	return f, nil
}

// SetNativeMFAFlowCeremony stores a WebAuthn ceremony on a live flow of the
// same principal and epoch.
func (s *Store) SetNativeMFAFlowCeremony(ctx context.Context, binding []byte, principal string, epoch int64, kind string, data []byte) error {
	tag, e := s.pool.Exec(ctx, `UPDATE gateway_native_mfa_flows SET ceremony_kind=$4,ceremony=$5 WHERE binding_hash=$1 AND principal=$2 AND epoch=$3 AND expires_at>clock_timestamp()`, binding, principal, epoch, kind, string(data))
	if e == nil && tag.RowsAffected() == 0 {
		return ErrNativeMFAStale
	}
	return e
}

// TakeNativeMFACeremony atomically reads and clears a ceremony so one
// challenge can be answered once.
func (s *Store) TakeNativeMFACeremony(ctx context.Context, binding []byte, principal string, epoch int64, kind string) ([]byte, error) {
	var raw []byte
	e := s.pool.QueryRow(ctx, `UPDATE gateway_native_mfa_flows f SET ceremony=NULL,ceremony_kind=NULL FROM (SELECT binding_hash,ceremony FROM gateway_native_mfa_flows WHERE binding_hash=$1 AND principal=$2 AND epoch=$3 AND ceremony_kind=$4 AND expires_at>clock_timestamp() FOR UPDATE) old WHERE f.binding_hash=old.binding_hash RETURNING old.ceremony::text`, binding, principal, epoch, kind).Scan(&raw)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, ErrNativeMFAStale
	}
	return raw, e
}

func (s *Store) SetNativeMFAFlowStage(ctx context.Context, binding []byte, principal string, epoch int64, from, to string) error {
	tag, e := s.pool.Exec(ctx, `UPDATE gateway_native_mfa_flows SET stage=$5 WHERE binding_hash=$1 AND principal=$2 AND epoch=$3 AND stage=$4 AND kind='login' AND expires_at>clock_timestamp()`, binding, principal, epoch, from, to)
	if e == nil && tag.RowsAffected() == 0 {
		return ErrNativeMFAStale
	}
	return e
}

// FinishNativeMFALogin removes a login flow exactly once, returning it only
// when the principal epoch still matches. Two replicas cannot both finish.
func (s *Store) FinishNativeMFALogin(ctx context.Context, binding []byte) (NativeMFAFlow, int64, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return NativeMFAFlow{}, 0, e
	}
	defer tx.Rollback(ctx)
	f := NativeMFAFlow{BindingHash: binding}
	// Lock order matches removal and reset: principal first, then flows.
	var epoch int64
	e = tx.QueryRow(ctx, `SELECT p.epoch FROM gateway_native_mfa_principals p JOIN gateway_native_mfa_flows f ON f.principal=p.principal WHERE f.binding_hash=$1 FOR SHARE OF p`, binding).Scan(&epoch)
	if errors.Is(e, pgx.ErrNoRows) {
		return f, 0, ErrNativeMFAStale
	}
	if e != nil {
		return f, 0, e
	}
	e = tx.QueryRow(ctx, `DELETE FROM gateway_native_mfa_flows WHERE binding_hash=$1 AND kind='login' AND expires_at>clock_timestamp() RETURNING principal,epoch,stage,inner_marker,session_expiry,cookie_secure`, binding).Scan(&f.Principal, &f.Epoch, &f.Stage, &f.InnerMarker, &f.SessionExpiry, &f.CookieSecure)
	if errors.Is(e, pgx.ErrNoRows) {
		return f, 0, ErrNativeMFAStale
	}
	if e != nil {
		return f, 0, e
	}
	if epoch != f.Epoch {
		return f, 0, ErrNativeMFAStale
	}
	return f, epoch, tx.Commit(ctx)
}

// CancelNativeMFAFlow removes one flow by binding.
func (s *Store) CancelNativeMFAFlow(ctx context.Context, binding []byte) error {
	_, e := s.pool.Exec(ctx, `DELETE FROM gateway_native_mfa_flows WHERE binding_hash=$1`, binding)
	return e
}

// ReserveNativeMFAAttempt counts one attempt before verification. A
// success later clears the counter; a locked principal is refused with the
// remaining lockout, so parallel guesses cannot exceed the bound.
func (s *Store) ReserveNativeMFAAttempt(ctx context.Context, principal string, max int, window, lockout time.Duration) (bool, time.Duration, error) {
	var lockedFor float64
	var failures int
	e := s.pool.QueryRow(ctx, `UPDATE gateway_native_mfa_principals SET
 failures=CASE WHEN locked_until>clock_timestamp() THEN failures WHEN failure_window_start IS NULL OR failure_window_start<clock_timestamp()-($2::float8*interval '1 second') THEN 1 ELSE failures+1 END,
 failure_window_start=CASE WHEN locked_until>clock_timestamp() THEN failure_window_start WHEN failure_window_start IS NULL OR failure_window_start<clock_timestamp()-($2::float8*interval '1 second') THEN clock_timestamp() ELSE failure_window_start END,
 locked_until=CASE WHEN locked_until>clock_timestamp() THEN locked_until ELSE NULL END
WHERE principal=$1 RETURNING failures,COALESCE(EXTRACT(EPOCH FROM locked_until-clock_timestamp()),0)`, principal, intervalText(window)).Scan(&failures, &lockedFor)
	if errors.Is(e, pgx.ErrNoRows) {
		return false, 0, ErrNativeMFANotFound
	}
	if e != nil {
		return false, 0, e
	}
	if lockedFor > 0 {
		return false, time.Duration(lockedFor * float64(time.Second)), nil
	}
	if failures > max {
		if _, e = s.pool.Exec(ctx, `UPDATE gateway_native_mfa_principals SET locked_until=clock_timestamp()+($2::float8*interval '1 second'),failures=0,failure_window_start=NULL WHERE principal=$1 AND (locked_until IS NULL OR locked_until<=clock_timestamp())`, principal, intervalText(lockout)); e != nil {
			return false, 0, e
		}
		return false, lockout, nil
	}
	return true, 0, nil
}

func (s *Store) ClearNativeMFAFailures(ctx context.Context, principal string) error {
	_, e := s.pool.Exec(ctx, `UPDATE gateway_native_mfa_principals SET failures=0,failure_window_start=NULL WHERE principal=$1`, principal)
	return e
}

func newFactorID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	const hexd = "0123456789abcdef"
	out := []byte("mfaf_")
	for _, c := range b {
		out = append(out, hexd[c>>4], hexd[c&15])
	}
	return string(out)
}

// BeginNativeTOTP stores an inactive factor, replacing earlier inactive TOTP
// enrollments of the principal. id is chosen by the caller so the
// ciphertext can bind it as associated data.
func (s *Store) BeginNativeTOTP(ctx context.Context, principal, id, name string, ciphertext []byte, algorithm string, digits, period int) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `DELETE FROM gateway_native_mfa_factors WHERE principal=$1 AND kind='totp' AND NOT active`, principal); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_native_mfa_factors(id,principal,kind,name,secret_ciphertext,totp_algorithm,totp_digits,totp_period) VALUES($1,$2,'totp',$3,$4,$5,$6,$7)`, id, principal, name, ciphertext, algorithm, digits, period); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func NewNativeMFAFactorID() string { return newFactorID() }

// PendingNativeTOTP returns an inactive enrollment younger than ttl.
func (s *Store) PendingNativeTOTP(ctx context.Context, principal, id string, ttl time.Duration) (NativeMFAFactor, error) {
	f := NativeMFAFactor{ID: id, Kind: "totp"}
	e := s.pool.QueryRow(ctx, `SELECT name,created_at,secret_ciphertext,totp_algorithm,totp_digits,totp_period FROM gateway_native_mfa_factors WHERE id=$1 AND principal=$2 AND kind='totp' AND NOT active AND created_at>clock_timestamp()-($3::float8*interval '1 second')`, id, principal, intervalText(ttl)).Scan(&f.Name, &f.CreatedAt, &f.Ciphertext, &f.Algorithm, &f.Digits, &f.Period)
	if errors.Is(e, pgx.ErrNoRows) {
		return f, ErrNativeMFANotFound
	}
	return f, e
}

// ConsumeNativeTOTPStep records a verified timestep once. A code that was
// already accepted, or any earlier step, is refused across replicas.
func (s *Store) ConsumeNativeTOTPStep(ctx context.Context, principal, id string, step int64) (bool, error) {
	tag, e := s.pool.Exec(ctx, `UPDATE gateway_native_mfa_factors SET last_step=$3,last_used_at=clock_timestamp() WHERE id=$1 AND principal=$2 AND active AND kind='totp' AND last_step<$3`, id, principal, step)
	return e == nil && tag.RowsAffected() == 1, e
}

// NativeMFAActivation describes the transactional activation of a factor.
type NativeMFAActivation struct {
	Principal      string
	Epoch          int64
	FactorID       string
	TOTPStep       int64
	WebAuthn       *NativeWebAuthnCredential
	MaxPasskeys    int
	RecoveryHashes [][]byte
	ClearLatch     bool
	// LoginEnroll marks an activation from a pending sign-in: it may only
	// create the identity's first factor (sibling flows cannot add more).
	LoginEnroll bool
	Actor       string
	RequestID   string
}

type NativeWebAuthnCredential struct {
	ID               string
	Name             string
	Ciphertext       []byte
	CredentialIDHash []byte
	SignCount        int64
}

// ActivateNativeMFAFactor activates a pending TOTP or inserts a passkey
// under the expected epoch. The first active factor marks earlier
// unprotected sessions as permanently invalid. Recovery hashes, when given,
// replace any previous batch in the same transaction. It returns whether
// this was the principal's first factor.
func (s *Store) ActivateNativeMFAFactor(ctx context.Context, a NativeMFAActivation) (bool, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return false, e
	}
	defer tx.Rollback(ctx)
	var epoch int64
	var latched bool
	if e = tx.QueryRow(ctx, `SELECT epoch,latched FROM gateway_native_mfa_principals WHERE principal=$1 FOR UPDATE`, a.Principal).Scan(&epoch, &latched); e != nil || epoch != a.Epoch {
		return false, ErrNativeMFAStale
	}
	if latched && !a.ClearLatch {
		return false, ErrNativeMFAStale
	}
	var active int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_native_mfa_factors WHERE principal=$1 AND active`, a.Principal).Scan(&active); e != nil {
		return false, e
	}
	if a.LoginEnroll && active > 0 {
		return false, ErrNativeMFAStale
	}
	action := "native_mfa.totp_enroll"
	if a.WebAuthn != nil {
		action = "native_mfa.passkey_enroll"
		var passkeys int
		if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_native_mfa_factors WHERE principal=$1 AND active AND kind='webauthn'`, a.Principal).Scan(&passkeys); e != nil {
			return false, e
		}
		if passkeys >= a.MaxPasskeys {
			return false, ErrNativeMFALimit
		}
		_, e = tx.Exec(ctx, `INSERT INTO gateway_native_mfa_factors(id,principal,kind,active,name,secret_ciphertext,credential_id_hash,sign_count,confirmed_at,last_used_at) VALUES($1,$2,'webauthn',true,$3,$4,$5,$6,clock_timestamp(),clock_timestamp())`, a.WebAuthn.ID, a.Principal, a.WebAuthn.Name, a.WebAuthn.Ciphertext, a.WebAuthn.CredentialIDHash, a.WebAuthn.SignCount)
		if e != nil {
			if isUniqueViolation(e) {
				return false, ErrNativeMFADuplicate
			}
			return false, e
		}
	} else {
		tag, e := tx.Exec(ctx, `UPDATE gateway_native_mfa_factors SET active=true,confirmed_at=clock_timestamp(),last_used_at=clock_timestamp(),last_step=$3 WHERE id=$1 AND principal=$2 AND kind='totp' AND NOT active`, a.FactorID, a.Principal, a.TOTPStep)
		if e != nil {
			if isUniqueViolation(e) {
				return false, ErrNativeMFALimit
			}
			return false, e
		}
		if tag.RowsAffected() != 1 {
			return false, ErrNativeMFAStale
		}
	}
	if a.RecoveryHashes != nil {
		if e = replaceRecoveryCodes(ctx, tx, a.Principal, a.RecoveryHashes); e != nil {
			return false, e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_native_mfa_principals SET latched=false,ticket_hash=NULL,ticket_expires_at=NULL,unprotected_not_before=CASE WHEN $2 THEN clock_timestamp() ELSE unprotected_not_before END,updated_at=now() WHERE principal=$1`, a.Principal, active == 0); e != nil {
		return false, e
	}
	if e = nativeMFAAudit(ctx, tx, action, a.Principal, a.Actor, a.RequestID); e != nil {
		return false, e
	}
	return active == 0, tx.Commit(ctx)
}

func isUniqueViolation(e error) bool {
	var pe interface{ SQLState() string }
	return errors.As(e, &pe) && pe.SQLState() == "23505"
}

func replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, principal string, hashes [][]byte) error {
	if _, e := tx.Exec(ctx, `DELETE FROM gateway_native_mfa_recovery_codes WHERE principal=$1`, principal); e != nil {
		return e
	}
	for _, h := range hashes {
		if _, e := tx.Exec(ctx, `INSERT INTO gateway_native_mfa_recovery_codes(code_hash,principal) VALUES($1,$2)`, h, principal); e != nil {
			return e
		}
	}
	return nil
}

func nativeMFAAudit(ctx context.Context, tx pgx.Tx, action, principal, actor, requestID string) error {
	if actor == "" {
		actor = principal
	}
	_, e := tx.Exec(ctx, `INSERT INTO gateway_identity_audit(action,target_id,actor,request_id) VALUES($1,$2,$3,$4)`, action, principal, actor, requestID)
	return e
}

// ReplaceNativeRecoveryCodes regenerates the batch for an enrolled principal.
func (s *Store) ReplaceNativeRecoveryCodes(ctx context.Context, principal string, epoch int64, hashes [][]byte, actor, requestID string) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var current int64
	if e = tx.QueryRow(ctx, `SELECT epoch FROM gateway_native_mfa_principals WHERE principal=$1 AND NOT latched FOR UPDATE`, principal).Scan(&current); e != nil || current != epoch {
		return ErrNativeMFAStale
	}
	var active int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_native_mfa_factors WHERE principal=$1 AND active`, principal).Scan(&active); e != nil {
		return e
	}
	if active == 0 {
		return ErrNativeMFANotEnrolled
	}
	if e = replaceRecoveryCodes(ctx, tx, principal, hashes); e != nil {
		return e
	}
	if e = nativeMFAAudit(ctx, tx, "native_mfa.recovery_regenerate", principal, actor, requestID); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// ConsumeNativeRecoveryCode marks one unused code of the principal used.
func (s *Store) ConsumeNativeRecoveryCode(ctx context.Context, principal string, hash []byte, requestID string) (bool, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return false, e
	}
	defer tx.Rollback(ctx)
	tag, e := tx.Exec(ctx, `UPDATE gateway_native_mfa_recovery_codes SET used_at=clock_timestamp() WHERE code_hash=$1 AND principal=$2 AND used_at IS NULL`, hash, principal)
	if e != nil || tag.RowsAffected() != 1 {
		return false, e
	}
	if e = nativeMFAAudit(ctx, tx, "native_mfa.recovery_used", principal, principal, requestID); e != nil {
		return false, e
	}
	return true, tx.Commit(ctx)
}

// UpdateNativeWebAuthnUse records a verified assertion's counter. A
// nonzero counter must strictly increase.
func (s *Store) UpdateNativeWebAuthnUse(ctx context.Context, principal, id string, count int64) (bool, error) {
	tag, e := s.pool.Exec(ctx, `UPDATE gateway_native_mfa_factors SET sign_count=GREATEST(sign_count,$3),last_used_at=clock_timestamp() WHERE id=$1 AND principal=$2 AND active AND kind='webauthn' AND ($3=0 AND sign_count=0 OR $3>sign_count)`, id, principal, count)
	return e == nil && tag.RowsAffected() == 1, e
}

// RemoveNativeMFAFactor deletes one owned factor under the expected epoch
// and advances the epoch, so every session proven with the old epoch ends.
// Removing the last factor also deletes the recovery batch.
func (s *Store) RemoveNativeMFAFactor(ctx context.Context, principal, id, kind string, epoch int64, actor, requestID string) (int64, int, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, 0, e
	}
	defer tx.Rollback(ctx)
	var current int64
	if e = tx.QueryRow(ctx, `SELECT epoch FROM gateway_native_mfa_principals WHERE principal=$1 AND NOT latched FOR UPDATE`, principal).Scan(&current); e != nil || current != epoch {
		return 0, 0, ErrNativeMFAStale
	}
	tag, e := tx.Exec(ctx, `DELETE FROM gateway_native_mfa_factors WHERE id=$1 AND principal=$2 AND kind=$3 AND active`, id, principal, kind)
	if e != nil {
		return 0, 0, e
	}
	if tag.RowsAffected() != 1 {
		return 0, 0, ErrNativeMFANotFound
	}
	var remaining int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_native_mfa_factors WHERE principal=$1 AND active`, principal).Scan(&remaining); e != nil {
		return 0, 0, e
	}
	if remaining == 0 {
		if _, e = tx.Exec(ctx, `DELETE FROM gateway_native_mfa_recovery_codes WHERE principal=$1`, principal); e != nil {
			return 0, 0, e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_native_mfa_principals SET epoch=epoch+1,unprotected_not_before=clock_timestamp(),updated_at=now() WHERE principal=$1`, principal); e != nil {
		return 0, 0, e
	}
	if _, e = tx.Exec(ctx, `DELETE FROM gateway_native_mfa_flows WHERE principal=$1`, principal); e != nil {
		return 0, 0, e
	}
	if e = nativeMFAAudit(ctx, tx, "native_mfa."+kind+"_remove", principal, actor, requestID); e != nil {
		return 0, 0, e
	}
	return current + 1, remaining, tx.Commit(ctx)
}

// ResetNativeMFA removes every factor, recovery code and flow, advances the
// epoch and leaves a restricted enrollment latch with a one-time ticket
// hash: the identity never becomes first-factor-only through a reset.
func (s *Store) ResetNativeMFA(ctx context.Context, principal string, ticketHash []byte, ttl time.Duration, actor, requestID string) (time.Time, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return time.Time{}, e
	}
	defer tx.Rollback(ctx)
	var latched bool
	if e = tx.QueryRow(ctx, `SELECT latched FROM gateway_native_mfa_principals WHERE principal=$1 FOR UPDATE`, principal).Scan(&latched); errors.Is(e, pgx.ErrNoRows) {
		return time.Time{}, ErrNativeMFANotEnrolled
	} else if e != nil {
		return time.Time{}, e
	}
	var active int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_native_mfa_factors WHERE principal=$1 AND active`, principal).Scan(&active); e != nil {
		return time.Time{}, e
	}
	if active == 0 && !latched {
		return time.Time{}, ErrNativeMFANotEnrolled
	}
	for _, q := range []string{`DELETE FROM gateway_native_mfa_factors WHERE principal=$1`, `DELETE FROM gateway_native_mfa_recovery_codes WHERE principal=$1`, `DELETE FROM gateway_native_mfa_flows WHERE principal=$1`} {
		if _, e = tx.Exec(ctx, q, principal); e != nil {
			return time.Time{}, e
		}
	}
	var expires time.Time
	if e = tx.QueryRow(ctx, `UPDATE gateway_native_mfa_principals SET epoch=epoch+1,latched=true,ticket_hash=$2,ticket_expires_at=clock_timestamp()+($3::float8*interval '1 second'),unprotected_not_before=clock_timestamp(),failures=0,failure_window_start=NULL,locked_until=NULL,updated_at=now() WHERE principal=$1 RETURNING ticket_expires_at`, principal, ticketHash, intervalText(ttl)).Scan(&expires); e != nil {
		return time.Time{}, e
	}
	if e = nativeMFAAudit(ctx, tx, "native_mfa.reset", principal, actor, requestID); e != nil {
		return time.Time{}, e
	}
	return expires, tx.Commit(ctx)
}

// AcceptNativeMFATicket consumes a reset ticket for exactly one ticket-stage
// flow and moves that flow to enrollment in the same transaction. The latch
// itself stays until a new factor is activated.
func (s *Store) AcceptNativeMFATicket(ctx context.Context, binding []byte, principal string, epoch int64, hash []byte) (bool, error) {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return false, e
	}
	defer tx.Rollback(ctx)
	tag, e := tx.Exec(ctx, `UPDATE gateway_native_mfa_principals SET ticket_hash=NULL,ticket_expires_at=NULL WHERE principal=$1 AND epoch=$2 AND latched AND ticket_hash=$3 AND ticket_expires_at>clock_timestamp()`, principal, epoch, hash)
	if e != nil || tag.RowsAffected() != 1 {
		return false, e
	}
	tag, e = tx.Exec(ctx, `UPDATE gateway_native_mfa_flows SET stage='enroll' WHERE binding_hash=$1 AND principal=$2 AND epoch=$3 AND stage='ticket' AND kind='login' AND expires_at>clock_timestamp()`, binding, principal, epoch)
	if e != nil || tag.RowsAffected() != 1 {
		return false, e
	}
	return true, tx.Commit(ctx)
}

// NativeMFATicketValid checks a reset ticket hash for a latched principal.
func (s *Store) NativeMFATicketValid(ctx context.Context, principal string, hash []byte) (bool, error) {
	var ok bool
	e := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_native_mfa_principals WHERE principal=$1 AND latched AND ticket_hash=$2 AND ticket_expires_at>clock_timestamp())`, principal, hash).Scan(&ok)
	return ok, e
}

// GrantNativeMFACredit marks a session flow as freshly verified until ttl.
func (s *Store) GrantNativeMFACredit(ctx context.Context, binding []byte, principal string, epoch int64, ttl time.Duration) error {
	tag, e := s.pool.Exec(ctx, `UPDATE gateway_native_mfa_flows SET credit_until=clock_timestamp()+($4::float8*interval '1 second'),expires_at=GREATEST(expires_at,clock_timestamp()+($4::float8*interval '1 second')) WHERE binding_hash=$1 AND principal=$2 AND epoch=$3 AND kind='session'`, binding, principal, epoch, intervalText(ttl))
	if e == nil && tag.RowsAffected() == 0 {
		return ErrNativeMFAStale
	}
	return e
}

// ConsumeNativeMFACredit spends one fresh-action credit exactly once.
func (s *Store) ConsumeNativeMFACredit(ctx context.Context, binding []byte, principal string, epoch int64) (bool, error) {
	tag, e := s.pool.Exec(ctx, `UPDATE gateway_native_mfa_flows SET credit_until=NULL WHERE binding_hash=$1 AND principal=$2 AND epoch=$3 AND kind='session' AND credit_until>clock_timestamp()`, binding, principal, epoch)
	return e == nil && tag.RowsAffected() == 1, e
}
