package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var errPromptDelegationAuthority = errors.New("persisted prompt delegation authority is invalid")

var ErrPromptDelegationInvalid = errors.New("invalid prompt delegation")
var ErrPromptDelegationBaseChanged = errors.New("prompt delegation base changed")
var ErrPromptDelegationDenied = errors.New("prompt action is not delegated")
var ErrPromptProtected = errors.New("prompt publication is protected by operator policy")
var ErrPromptDraftOnly = errors.New("scoped prompt authoring only permits active drafts")
var ErrPromptDelegationManagementDisabled = errors.New("prompt delegation management is disabled")

type PromptDelegationCatalog struct {
	AdoptRequiresPublish  bool                      `json:"-"`
	Version               int64                     `json:"version"`
	BaseFingerprint       string                    `json:"base_fingerprint"`
	StoredBaseFingerprint string                    `json:"stored_base_fingerprint"`
	BaseMismatch          bool                      `json:"base_mismatch"`
	Source                string                    `json:"source"`
	Declared              config.PromptDelegations  `json:"declared"`
	Effective             config.PromptDelegations  `json:"effective"`
	Override              *config.PromptDelegations `json:"override"`
}
type PromptActions struct {
	Write   bool `json:"write"`
	Publish bool `json:"publish"`
	Delete  bool `json:"delete"`
}
type PromptDelegatedAccess struct {
	Teams   []string
	Prompts map[PromptRef]PromptActions
}
type promptDelegationContextKey struct{}
type promptDelegationContext struct {
	config      *config.Config
	version     int64
	base        config.PromptDelegations
	fingerprint string
}

// current is an immutable admitted control snapshot, never a client policy.
func WithPromptDelegationContext(ctx context.Context, current *config.Config, version int64, base config.PromptDelegations) context.Context {
	return context.WithValue(ctx, promptDelegationContextKey{}, promptDelegationContext{current, version, base.Clone(), base.Fingerprint()})
}
func migratePromptDelegations(ctx context.Context, tx pgx.Tx) error {
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_prompt_delegation_policy(id SMALLINT PRIMARY KEY CHECK(id=1),initialized BOOLEAN NOT NULL DEFAULT false,base_fingerprint TEXT NOT NULL DEFAULT '',base_body JSONB NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(base_body)='array' AND jsonb_array_length(base_body)<=500 AND octet_length(base_body::text)<=262144),override_body JSONB CHECK(override_body IS NULL OR (jsonb_typeof(override_body)='array' AND jsonb_array_length(override_body)<=500 AND octet_length(override_body::text)<=262144)));INSERT INTO gateway_prompt_delegation_policy(id)VALUES(1);INSERT INTO gateway_schema_migrations(version)VALUES(127)`)
	return e
}

type promptDelegationState struct {
	base        config.PromptDelegations
	override    *config.PromptDelegations
	fingerprint string
	initialized bool
}

func readPromptDelegation(ctx context.Context, tx pgx.Tx) (promptDelegationState, error) {
	var out promptDelegationState
	var raw, over []byte
	if e := tx.QueryRow(ctx, `SELECT initialized,base_fingerprint,base_body,override_body FROM gateway_prompt_delegation_policy WHERE id=1`).Scan(&out.initialized, &out.fingerprint, &raw, &over); e != nil {
		return out, e
	}
	if json.Unmarshal(raw, &out.base) != nil {
		return out, errPromptDelegationAuthority
	}
	if out.initialized && out.base.Fingerprint() != out.fingerprint {
		return out, errPromptDelegationAuthority
	}
	if over != nil {
		var v config.PromptDelegations
		if json.Unmarshal(over, &v) != nil {
			return out, errPromptDelegationAuthority
		}
		out.override = &v
	}
	return out, nil
}
func (s promptDelegationState) effective() config.PromptDelegations {
	if s.override != nil {
		return (*s.override).Clone()
	}
	return s.base.Clone()
}
func (s *Store) PromptDelegationCatalog(ctx context.Context, base config.PromptDelegations) (PromptDelegationCatalog, error) {
	out := PromptDelegationCatalog{BaseFingerprint: base.Fingerprint(), Declared: base.Clone(), Effective: config.PromptDelegations{}, Source: "default"}
	tx, e := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	state, e := readPromptDelegation(ctx, tx)
	if e != nil {
		return out, e
	}
	if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&out.Version); e != nil {
		return out, e
	}
	out.StoredBaseFingerprint = state.fingerprint
	out.BaseMismatch = state.initialized && state.fingerprint != out.BaseFingerprint
	out.Effective = state.effective()
	afterAdopt := base.Clone()
	if state.override != nil {
		afterAdopt = state.effective()
	}
	out.AdoptRequiresPublish = promptPublisherTransition(append(state.base.Clone(), state.effective()...), append(base.Clone(), afterAdopt...))
	if len(state.base) > 0 {
		out.Source = "yaml"
	}
	if state.override != nil {
		v := (*state.override).Clone()
		out.Override = &v
		out.Source = "console"
	}
	return out, tx.Commit(ctx)
}
func validatePromptDelegationOwners(ctx context.Context, tx pgx.Tx, value config.PromptDelegations) error {
	if value.Validate() != nil {
		return ErrPromptDelegationInvalid
	}
	teams := []string{}
	for _, v := range value {
		teams = append(teams, v.Team)
	}
	teams = sortedDistinct(teams)
	if len(teams) == 0 {
		return nil
	}
	// Policy writers already hold global control. Do not lock named users
	// here. Every owner is locked by one statement, in id order, like
	// lockPromptOwner one at a time: the round trips do not grow with the
	// policy.
	var found int
	if e := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT id FROM gateway_teams WHERE id=ANY($1) AND deleted_at IS NULL ORDER BY id FOR SHARE) owners`, teams).Scan(&found); errors.Is(e, pgx.ErrNoRows) {
		return ErrPromptDelegationInvalid
	} else if e != nil {
		// A storage failure is not an invalid policy.
		return e
	}
	if found != len(teams) {
		return ErrPromptDelegationInvalid
	}
	return nil
}
func (s *Store) EnsurePromptDelegationBase(ctx context.Context, base config.PromptDelegations) error {
	if base.Validate() != nil {
		return ErrPromptDelegationInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`); e != nil {
		return e
	}
	state, e := readPromptDelegation(ctx, tx)
	if e != nil {
		return e
	}
	if !state.initialized {
		if e = validatePromptDelegationOwners(ctx, tx, base); e != nil {
			return e
		}
		raw, _ := json.Marshal(base.Clone())
		if _, e = tx.Exec(ctx, `UPDATE gateway_prompt_delegation_policy SET initialized=true,base_fingerprint=$1,base_body=$2 WHERE id=1`, base.Fingerprint(), raw); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}
func promptDelegationManagementLock(ctx context.Context, tx pgx.Tx, expected int64) (promptDelegationContext, promptDelegationState, error) {
	v, ok := ctx.Value(promptDelegationContextKey{}).(promptDelegationContext)
	if !ok || v.config == nil {
		return v, promptDelegationState{}, ErrPromptDelegationInvalid
	}
	if e := keySecurityAdmin(ctx, tx); e != nil {
		return v, promptDelegationState{}, e
	}
	var version int64
	if e := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); e != nil {
		return v, promptDelegationState{}, e
	}
	if version != expected || version != v.version {
		return v, promptDelegationState{}, ErrConflict
	}
	if !v.config.Features["prompt_delegation_management"] {
		return v, promptDelegationState{}, ErrPromptDelegationManagementDisabled
	}
	state, e := readPromptDelegation(ctx, tx)
	return v, state, e
}
func promptPublisherTransition(before, after config.PromptDelegations) bool {
	publisherTeams := func(v config.PromptDelegations) map[string]bool {
		out := map[string]bool{}
		for _, row := range v {
			for _, a := range row.Actions {
				if a == "prompts:publish" {
					out[row.Team] = true
				}
			}
		}
		return out
	}
	prior, next := publisherTeams(before), publisherTeams(after)
	if len(prior) != len(next) {
		return true
	}
	for team := range prior {
		if !next[team] {
			return true
		}
	}
	return false
}
func promptDelegationPolicyLicense(ctx context.Context, tx pgx.Tx, before, after config.PromptDelegations) error {
	actions := []string{"prompt_delegation_management", "prompt_scoped_write"}
	if promptPublisherTransition(before, after) {
		actions = append(actions, "prompt_scoped_publish")
	}
	return checkEntitlementGrant(ctx, tx, nil, actions)
}

func promptDelegationFinish(ctx context.Context, tx pgx.Tx, version int64, action, request string) (int64, error) {
	version++
	if _, e := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return 0, e
	}
	if _, e := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,'prompt_delegations',$2,$3,$4)`, action, auditActor(ctx), request, version); e != nil {
		return 0, e
	}
	return version, tx.Commit(ctx)
}
func (s *Store) SetPromptDelegations(ctx context.Context, value *config.PromptDelegations, expected int64, request string) (int64, error) {
	if value != nil && value.Validate() != nil {
		return 0, ErrPromptDelegationInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	v, state, e := promptDelegationManagementLock(ctx, tx, expected)
	if e != nil {
		return 0, e
	}
	if !state.initialized || state.fingerprint != v.fingerprint {
		return expected, ErrPromptDelegationBaseChanged
	}
	after := state.base.Clone()
	if value != nil {
		after = value.Clone()
	}
	if e = validatePromptDelegationOwners(ctx, tx, after); e != nil {
		return expected, e
	}
	if e = promptDelegationPolicyLicense(ctx, tx, state.effective(), after); e != nil {
		return expected, e
	}
	action := "prompt_delegations.revert"
	if value == nil {
		if state.override == nil {
			return expected, ErrIdentityNotFound
		}
		_, e = tx.Exec(ctx, `UPDATE gateway_prompt_delegation_policy SET override_body=NULL WHERE id=1`)
	} else {
		action = "prompt_delegations.set"
		raw, _ := json.Marshal(after)
		_, e = tx.Exec(ctx, `UPDATE gateway_prompt_delegation_policy SET override_body=$1 WHERE id=1`, raw)
	}
	if e != nil {
		return expected, e
	}
	return promptDelegationFinish(ctx, tx, expected, action, request)
}
func (s *Store) AdoptPromptDelegationBase(ctx context.Context, base config.PromptDelegations, expected int64, request string) (int64, error) {
	if base.Validate() != nil {
		return 0, ErrPromptDelegationInvalid
	}
	tx, e := s.pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	v, state, e := promptDelegationManagementLock(ctx, tx, expected)
	if e != nil {
		return 0, e
	}
	if base.Fingerprint() != v.fingerprint {
		return expected, ErrPromptDelegationBaseChanged
	}
	if e = validatePromptDelegationOwners(ctx, tx, base); e != nil {
		return expected, e
	}
	after := base.Clone()
	if state.override != nil {
		after = state.effective()
		if e = validatePromptDelegationOwners(ctx, tx, after); e != nil {
			return expected, e
		}
	}
	// Hidden declared grants are classified too; adoption never erases their source.
	if e = promptDelegationPolicyLicense(ctx, tx, append(state.base.Clone(), state.effective()...), append(base.Clone(), after...)); e != nil {
		return expected, e
	}
	raw, _ := json.Marshal(base.Clone())
	if _, e = tx.Exec(ctx, `UPDATE gateway_prompt_delegation_policy SET initialized=true,base_fingerprint=$1,base_body=$2 WHERE id=1`, v.fingerprint, raw); e != nil {
		return expected, e
	}
	return promptDelegationFinish(ctx, tx, expected, "prompt_delegations.base_adopt", request)
}
