package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
)

var (
	ErrFederatedMFAInvalid          = errors.New("invalid federated MFA policy")
	ErrFederatedMFABaseChanged      = errors.New("federated MFA base changed")
	ErrFederatedMFAOverrideNotFound = errors.New("federated MFA override not found")
	ErrFederatedMFAAuthority        = errors.New("federated MFA authority unavailable")
	ErrFederatedMFARequired         = errors.New("configured federated MFA is unavailable")
	ErrFederatedMFAProof            = errors.New("federated MFA proof rejected")
	ErrFederatedMFADisabled         = ErrFederatedMFARequired
)

type FederatedMFACatalog struct {
	Version               int64                        `json:"version"`
	BaseFingerprint       string                       `json:"base_fingerprint"`
	StoredBaseFingerprint string                       `json:"stored_base_fingerprint"`
	BaseMismatch          bool                         `json:"base_mismatch"`
	Source                string                       `json:"source"`
	Declared              []config.FederatedMFAPolicy  `json:"declared"`
	Effective             []config.FederatedMFAPolicy  `json:"effective"`
	Override              *[]config.FederatedMFAPolicy `json:"override"`
	Epochs                map[string]int64             `json:"epochs"`
}
type federatedMFAContextKey struct{}
type federatedMFAContext struct {
	current *config.Config
	version int64
	base    []config.FederatedMFAPolicy
}

func WithFederatedMFAContext(ctx context.Context, current *config.Config, version int64, base []config.FederatedMFAPolicy) context.Context {
	return context.WithValue(ctx, federatedMFAContextKey{}, federatedMFAContext{current, version, config.CloneFederatedMFAPolicies(base)})
}
func migrateFederatedMFA(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE SEQUENCE gateway_federated_mfa_sequence AS BIGINT;
 CREATE TABLE gateway_federated_mfa_policy(id SMALLINT PRIMARY KEY CHECK(id=1),initialized BOOLEAN NOT NULL DEFAULT false,base_fingerprint TEXT NOT NULL DEFAULT '',base_body JSONB NOT NULL DEFAULT '[]',override_body JSONB,CHECK(jsonb_typeof(base_body)='array' AND jsonb_array_length(base_body)<=10 AND octet_length(base_body::text)<=131072),CHECK(override_body IS NULL OR (jsonb_typeof(override_body)='array' AND jsonb_array_length(override_body)<=10 AND octet_length(override_body::text)<=131072)));
 INSERT INTO gateway_federated_mfa_policy(id)VALUES(1);
 CREATE TABLE gateway_federated_mfa_epochs(provider_id TEXT PRIMARY KEY CHECK(length(provider_id) BETWEEN 1 AND 64),epoch BIGINT NOT NULL CHECK(epoch>=0),policy_fingerprint TEXT NOT NULL);
 INSERT INTO gateway_schema_migrations(version)VALUES(137)`)
	return e
}

type federatedMFAState struct {
	initialized bool
	fingerprint string
	base        []config.FederatedMFAPolicy
	override    *[]config.FederatedMFAPolicy
}

func readFederatedMFA(ctx context.Context, tx pgx.Tx) (federatedMFAState, error) {
	var s federatedMFAState
	var raw, over []byte
	if e := tx.QueryRow(ctx, `SELECT initialized,base_fingerprint,base_body,override_body FROM gateway_federated_mfa_policy WHERE id=1`).Scan(&s.initialized, &s.fingerprint, &raw, &over); e != nil {
		return s, e
	}
	var p config.FederatedMFAPolicies
	if json.Unmarshal(raw, &p) != nil {
		return s, ErrFederatedMFAAuthority
	}
	s.base = config.CloneFederatedMFAPolicies(p)
	if s.initialized && config.FederatedMFAFingerprint(s.base) != s.fingerprint {
		return s, ErrFederatedMFAAuthority
	}
	if over != nil {
		if json.Unmarshal(over, &p) != nil {
			return s, ErrFederatedMFAAuthority
		}
		value := config.CloneFederatedMFAPolicies(p)
		s.override = &value
	}
	return s, nil
}
func (s federatedMFAState) effective(base []config.FederatedMFAPolicy) []config.FederatedMFAPolicy {
	if s.override != nil {
		return config.CloneFederatedMFAPolicies(*s.override)
	}
	return config.CloneFederatedMFAPolicies(base)
}
func federatedMFASnapshot(ctx context.Context, tx pgx.Tx) (*controlrepo.FederatedMFASnapshot, error) {
	s, e := readFederatedMFA(ctx, tx)
	if e != nil {
		return nil, e
	}
	return &controlrepo.FederatedMFASnapshot{Override: s.override}, nil
}
func federatedMFAHash(policy *config.FederatedMFAPolicy, enabled bool) string {
	if policy == nil {
		return "none"
	}
	return config.FederatedMFAFingerprint([]config.FederatedMFAPolicy{*policy}) + ":" + strconv.FormatBool(enabled)
}
func reconcileFederatedMFA(ctx context.Context, tx pgx.Tx, policies []config.FederatedMFAPolicy, providers []config.FederatedMFAProvider, enabled bool) error {
	ids := []string{"oidc", "saml"}
	for _, p := range providers {
		if p.ID != "oidc" && p.ID != "saml" {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) > 10 {
		return ErrFederatedMFAInvalid
	}
	for _, id := range ids {
		policy := config.FederatedMFAPolicyFor(policies, id)
		hash := federatedMFAHash(policy, enabled)
		initial := int64(0)
		if policy != nil {
			if e := tx.QueryRow(ctx, `SELECT nextval('gateway_federated_mfa_sequence')`).Scan(&initial); e != nil {
				return e
			}
		}
		if _, e := tx.Exec(ctx, `INSERT INTO gateway_federated_mfa_epochs(provider_id,epoch,policy_fingerprint)VALUES($1,$2,$3) ON CONFLICT(provider_id)DO UPDATE SET epoch=nextval('gateway_federated_mfa_sequence'),policy_fingerprint=EXCLUDED.policy_fingerprint WHERE gateway_federated_mfa_epochs.policy_fingerprint<>EXCLUDED.policy_fingerprint`, id, initial, hash); e != nil {
			return e
		}
	}
	_, e := tx.Exec(ctx, `DELETE FROM gateway_federated_mfa_epochs WHERE NOT(provider_id=ANY($1::text[]))`, ids)
	return e
}
func (s *Store) EnsureFederatedMFABase(ctx context.Context, base []config.FederatedMFAPolicy, providers []config.FederatedMFAProvider, expected int64, enabled bool) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var v int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&v); e != nil {
		return e
	}
	if v != expected {
		return ErrConflict
	}
	state, e := readFederatedMFA(ctx, tx)
	if e != nil {
		return e
	}
	if !state.initialized {
		raw, _ := json.Marshal(config.CloneFederatedMFAPolicies(base))
		if _, e = tx.Exec(ctx, `UPDATE gateway_federated_mfa_policy SET initialized=true,base_fingerprint=$1,base_body=$2 WHERE id=1`, config.FederatedMFAFingerprint(base), raw); e != nil {
			return e
		}
	}
	if e = reconcileFederatedMFA(ctx, tx, state.effective(base), providers, enabled); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (s *Store) FederatedMFACatalog(ctx context.Context, base []config.FederatedMFAPolicy) (FederatedMFACatalog, error) {
	out := FederatedMFACatalog{BaseFingerprint: config.FederatedMFAFingerprint(base), Declared: config.CloneFederatedMFAPolicies(base), Epochs: map[string]int64{}}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&out.Version); e != nil {
		return out, e
	}
	state, e := readFederatedMFA(ctx, tx)
	if e != nil {
		return out, e
	}
	out.StoredBaseFingerprint = state.fingerprint
	out.BaseMismatch = state.initialized && state.fingerprint != out.BaseFingerprint
	out.Override = state.override
	out.Effective = state.effective(state.base)
	out.Source = "default"
	if len(state.base) > 0 {
		out.Source = "yaml"
	}
	if state.override != nil {
		out.Source = "console"
	}
	rows, e := tx.Query(ctx, `SELECT provider_id,epoch FROM gateway_federated_mfa_epochs ORDER BY provider_id LIMIT 11`)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var epoch int64
		if e = rows.Scan(&id, &epoch); e != nil {
			return out, e
		}
		out.Epochs[id] = epoch
	}
	if e = rows.Err(); e != nil {
		return out, e
	}
	if len(out.Epochs) > 10 {
		return out, ErrFederatedMFAAuthority
	}
	return out, tx.Commit(ctx)
}
func (s *Store) SetFederatedMFA(ctx context.Context, value *[]config.FederatedMFAPolicy, expected int64, expectedBase, request string) (int64, error) {
	return s.writeFederatedMFA(ctx, value, expected, expectedBase, request, false)
}
func (s *Store) AdoptFederatedMFABase(ctx context.Context, base []config.FederatedMFAPolicy, expected int64, expectedBase, request string) (int64, error) {
	v, ok := ctx.Value(federatedMFAContextKey{}).(federatedMFAContext)
	if !ok || config.FederatedMFAFingerprint(base) != config.FederatedMFAFingerprint(v.base) {
		return 0, ErrFederatedMFAInvalid
	}
	return s.writeFederatedMFA(ctx, nil, expected, expectedBase, request, true)
}
func (s *Store) writeFederatedMFA(ctx context.Context, value *[]config.FederatedMFAPolicy, expected int64, expectedBase, request string, adopt bool) (int64, error) {
	v, ok := ctx.Value(federatedMFAContextKey{}).(federatedMFAContext)
	if !ok || v.current == nil {
		return 0, ErrFederatedMFAInvalid
	}
	if value != nil && config.ValidateFederatedMFAPolicies(*value) != nil {
		return 0, ErrFederatedMFAInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	if e = keySecurityAdmin(ctx, tx); e != nil {
		return 0, e
	}
	var version int64
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); e != nil {
		return 0, e
	}
	if version != expected || version != v.version {
		return version, ErrConflict
	}
	state, e := readFederatedMFA(ctx, tx)
	if e != nil {
		return version, e
	}
	fp := config.FederatedMFAFingerprint(v.base)
	if fp != expectedBase || !adopt && state.fingerprint != fp {
		return version, ErrFederatedMFABaseChanged
	}
	before := state.effective(state.base)
	action := "federated_mfa.set"
	if adopt {
		state.base = config.CloneFederatedMFAPolicies(v.base)
		state.fingerprint = fp
		state.initialized = true
		action = "federated_mfa.adopt_base"
	} else if value == nil {
		if state.override == nil {
			return version, ErrFederatedMFAOverrideNotFound
		}
		state.override = nil
		action = "federated_mfa.revert"
	} else {
		x := config.CloneFederatedMFAPolicies(*value)
		state.override = &x
	}
	after := state.effective(v.base)
	candidate := *v.current
	candidate.Admin = v.current.Admin
	candidate.Admin.FederatedMFA = after
	if candidate.ValidateFederatedMFA() != nil {
		return version, ErrFederatedMFAInvalid
	}
	rights := func(p []config.FederatedMFAPolicy) []string {
		if len(p) > 0 {
			return []string{"federated_mfa"}
		}
		return nil
	}
	if e = checkEntitlementGrant(ctx, tx, rights(before), rights(after)); e != nil {
		return version, e
	}
	raw, _ := json.Marshal(config.CloneFederatedMFAPolicies(state.base))
	var over []byte
	if state.override != nil {
		over, _ = json.Marshal(*state.override)
	}
	if _, e = tx.Exec(ctx, `UPDATE gateway_federated_mfa_policy SET initialized=true,base_fingerprint=$1,base_body=$2,override_body=$3 WHERE id=1`, fp, raw, over); e != nil {
		return version, e
	}
	if e = reconcileFederatedMFA(ctx, tx, after, config.FederatedMFAProviders(v.current), v.current.Features["federated_mfa"]); e != nil {
		return version, e
	}
	version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return version, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,'federated_mfa',$2,$3,$4)`, action, auditActor(ctx), request, version); e != nil {
		return version, e
	}
	return version, tx.Commit(ctx)
}

type FederatedMFAAuthority struct {
	ProviderID string
	Epoch      int64
	Version    int64
	Policy     *config.FederatedMFAPolicy
}

// A captured proof is server-internal, never populated from HTTP headers/body.
type federatedMFAProofKey struct{}
type federatedMFAProof struct {
	authority FederatedMFAAuthority
	verified  bool
}

func WithFederatedMFAProof(ctx context.Context, authority FederatedMFAAuthority, verified bool) context.Context {
	return context.WithValue(ctx, federatedMFAProofKey{}, federatedMFAProof{authority, verified})
}
func (s *Store) FederatedMFAAuthority(ctx context.Context, id string) (FederatedMFAAuthority, error) {
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return FederatedMFAAuthority{}, e
	}
	defer tx.Rollback(ctx)
	a, e := federatedMFAAuthorityTx(ctx, tx, id)
	if e != nil {
		return a, e
	}
	return a, tx.Commit(ctx)
}
func federatedMFAAuthorityTx(ctx context.Context, tx pgx.Tx, id string) (FederatedMFAAuthority, error) {
	a := FederatedMFAAuthority{ProviderID: id}
	v, ok := ctx.Value(federatedMFAContextKey{}).(federatedMFAContext)
	if !ok || v.current == nil {
		return a, ErrFederatedMFAAuthority
	}
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&a.Version); e != nil {
		return a, e
	}
	if a.Version != v.version {
		return a, ErrConflict
	}
	state, e := readFederatedMFA(ctx, tx)
	if e != nil {
		return a, e
	}
	if !state.initialized || state.fingerprint != config.FederatedMFAFingerprint(v.base) {
		return a, ErrFederatedMFABaseChanged
	}
	a.Policy = config.FederatedMFAPolicyFor(state.effective(state.base), id)
	var hash string
	e = tx.QueryRow(ctx, `SELECT epoch,policy_fingerprint FROM gateway_federated_mfa_epochs WHERE provider_id=$1`, id).Scan(&a.Epoch, &hash)
	if e != nil {
		return a, e
	}
	if a.Epoch < 0 || hash != federatedMFAHash(a.Policy, v.current.Features["federated_mfa"]) {
		return a, ErrFederatedMFAAuthority
	}
	if a.Policy != nil && !v.current.Features["federated_mfa"] {
		return a, ErrFederatedMFARequired
	}
	return a, nil
}

// Caller holds control before any OIDC advisory/SAML generation lock. Named
// issuance obtains that lock after its existing user lock; never reverse it.
func checkFederatedMFAProof(ctx context.Context, tx pgx.Tx) error {
	proof, ok := ctx.Value(federatedMFAProofKey{}).(federatedMFAProof)
	if !ok {
		return nil
	}
	a, e := federatedMFAAuthorityTx(ctx, tx, proof.authority.ProviderID)
	if e != nil {
		return e
	}
	if a.Epoch != proof.authority.Epoch || config.FederatedMFAFingerprint(policySlice(a.Policy)) != config.FederatedMFAFingerprint(policySlice(proof.authority.Policy)) {
		return ErrFederatedMFAAuthority
	}
	if a.Policy != nil && !proof.verified {
		return ErrFederatedMFAProof
	}
	return nil
}
func policySlice(p *config.FederatedMFAPolicy) []config.FederatedMFAPolicy {
	if p == nil {
		return nil
	}
	return []config.FederatedMFAPolicy{*p}
}
func lockFederatedMFAProof(ctx context.Context, tx pgx.Tx) error {
	if _, ok := ctx.Value(federatedMFAProofKey{}).(federatedMFAProof); !ok {
		return nil
	}
	var version int64
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR SHARE`).Scan(&version); e != nil {
		return e
	}
	return checkFederatedMFAProof(ctx, tx)
}
func advanceFederatedMFAFlag(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `UPDATE gateway_federated_mfa_epochs SET epoch=nextval('gateway_federated_mfa_sequence') WHERE policy_fingerprint<>'none'`)
	return e
}

func (s *Store) CommitFederatedMFAProof(ctx context.Context) error {
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = lockFederatedMFAProof(ctx, tx); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
