package store

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func keySecurityOverride(ctx context.Context, tx pgx.Tx) (*config.KeySecurityPolicyOverride, error) {
	var raw []byte
	v := new(config.KeySecurityPolicyOverride)
	e := tx.QueryRow(ctx, `SELECT body,base_fingerprint FROM gateway_key_security_override WHERE id=1`).Scan(&raw, &v.BaseFingerprint)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if json.Unmarshal(raw, &v.Policy) != nil || v.Policy.Validate() != nil {
		return nil, ErrKeyPolicy
	}
	return v, nil
}
func (s *Store) SetKeySecurityPolicy(ctx context.Context, value *config.KeySecurityPolicy, base string, expected int64, requestID string) (int64, error) {
	if value != nil && value.Validate() != nil {
		return 0, ErrKeyPolicy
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
	if expected != version {
		return version, ErrConflict
	}
	v, ok := keySecurityPolicy(ctx)
	if !ok {
		return version, ErrKeyPolicy
	}
	if base != v.config.KeySecurityBaseFingerprint {
		return version, ErrConflict
	}
	candidate := *v.config
	after := v.base.Normalized()
	if value != nil {
		after = value.Normalized()
	}
	candidate.Security = candidate.Security.Clone()
	candidate.Security.KeyPolicy = &after.KeyPolicy
	candidate.Security.KeyLifecycle = &after.KeyLifecycle
	if candidate.ValidateKeySecurity() != nil {
		return version, ErrKeyPolicy
	}
	actions := []string{"key_policies", "key_expiry_warnings"}
	if e = checkEntitlementGrant(ctx, tx, nil, actions); e != nil {
		return version, e
	}
	if value == nil {
		tag, err := tx.Exec(ctx, `DELETE FROM gateway_key_security_override WHERE id=1`)
		if err != nil {
			return version, err
		}
		if tag.RowsAffected() == 0 {
			return version, ErrIdentityNotFound
		}
	} else {
		raw, _ := json.Marshal(value)
		if _, e = tx.Exec(ctx, `INSERT INTO gateway_key_security_override(id,body,base_fingerprint)VALUES(1,$1,$2)ON CONFLICT(id)DO UPDATE SET body=EXCLUDED.body,base_fingerprint=EXCLUDED.base_fingerprint`, raw, base); e != nil {
			return version, e
		}
	}
	version++
	if _, e = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); e != nil {
		return 0, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES($1,'key_security',$2,$3,$4)`, map[bool]string{true: "key_security.revert", false: "key_security.set"}[value == nil], auditActor(ctx), requestID, version); e != nil {
		return 0, e
	}
	return version, tx.Commit(ctx)
}
func keySecurityAdmin(ctx context.Context, tx pgx.Tx) error {
	user := auditActor(ctx)
	if user == "" || user == "admin" || user == "bootstrap" || user == "bootstrap_admin" {
		return nil
	}
	var role string
	e := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, user).Scan(&role)
	if errors.Is(e, pgx.ErrNoRows) {
		return ErrTeamForbidden
	}
	if e != nil {
		return e
	}
	if role != "admin" {
		return ErrTeamForbidden
	}
	return nil
}
