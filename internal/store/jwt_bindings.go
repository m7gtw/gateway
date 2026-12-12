package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type JWTBinding = identityrepo.JWTBinding

func migrateJWTBindings(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=21)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	for _, sql := range []string{
		`CREATE TABLE gateway_jwt_bindings (trust_fingerprint TEXT NOT NULL, subject TEXT NOT NULL, key_id TEXT REFERENCES gateway_managed_keys(id), disabled BOOLEAN NOT NULL, is_override BOOLEAN NOT NULL, version BIGINT NOT NULL CHECK(version>0), PRIMARY KEY(trust_fingerprint,subject),CHECK(NOT is_override OR key_id IS NOT NULL))`,
		`CREATE INDEX gateway_jwt_binding_key_idx ON gateway_jwt_bindings(key_id)`,
		`INSERT INTO gateway_schema_migrations(version) VALUES(21)`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) JWTBindings(ctx context.Context, fingerprint string, base []config.JWTSubjectBinding) ([]JWTBinding, error) {
	bindings := map[string]JWTBinding{}
	for _, b := range base {
		bindings[b.Subject] = JWTBinding{Subject: b.Subject, KeyID: b.KeyID, Source: "yaml"}
	}
	rows, err := s.pool.Query(ctx, `SELECT subject,coalesce(key_id,''),disabled,is_override,version FROM gateway_jwt_bindings WHERE trust_fingerprint=$1 ORDER BY subject LIMIT 1001`, fingerprint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item JWTBinding
		var override bool
		if err = rows.Scan(&item.Subject, &item.KeyID, &item.Disabled, &override, &item.Version); err != nil {
			return nil, err
		}
		if override {
			item.Source = "console"
		} else {
			if yaml, ok := bindings[item.Subject]; ok {
				item.KeyID, item.Disabled, item.Source = yaml.KeyID, false, "yaml"
			} else {
				item.Source, item.Disabled = "none", true
			}
		}
		bindings[item.Subject] = item
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(bindings) > 1000 {
		return nil, ErrConflict
	}
	out := make([]JWTBinding, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Subject < out[j].Subject })
	return out, nil
}

// LookupJWTIdentity reads binding + active identity/team in one DB snapshot for
// every token presentation. No credential digest or claims authorize this join.
func (s *Store) LookupJWTIdentity(ctx context.Context, fingerprint, subject, baseKeyID string) (*config.Key, error) {
	var key config.Key
	var ownerKind, ownerID string
	var require requirementColumns
	var sourceCIDRs []string
	err := s.pool.QueryRow(ctx, `SELECT k.id,k.principal,k.team_id,k.kind,k.allowed_models,k.scopes,coalesce(k.owner_kind,''),coalesce(k.owner_id,''),`+requirementSelect+`,k.allowed_source_cidrs,k.stream_settle_on_disconnect,k.cache_only,k.cache_group FROM (SELECT CASE WHEN coalesce(b.is_override,false) THEN b.key_id ELSE $3 END key_id,coalesce(b.is_override AND b.disabled,false) disabled FROM (SELECT 1) seed LEFT JOIN gateway_jwt_bindings b ON b.trust_fingerprint=$1 AND b.subject=$2) binding JOIN gateway_managed_keys k ON k.id=binding.key_id JOIN gateway_teams t ON t.id=k.team_id WHERE NOT binding.disabled AND k.revoked_at IS NULL AND k.deleted_at IS NULL AND k.disabled_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>now()) AND t.deleted_at IS NULL AND t.disabled_at IS NULL AND NOT EXISTS (SELECT 1 FROM gateway_console_users ou WHERE k.owner_kind='user' AND ou.id=k.owner_id AND ou.disabled_at IS NOT NULL)`, fingerprint, subject, baseKeyID).Scan(append([]any{&key.ID, &key.Principal, &key.Team, &key.Kind, &key.AllowedModels, &key.Scopes, &ownerKind, &ownerID}, append(require.targets(), &sourceCIDRs, &key.StreamSettleOnDisconnect, &key.CacheOnly, &key.CacheGroup)...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := applyManagedSourceCIDRs(&key, sourceCIDRs); err != nil {
		return nil, err
	}
	key.Owner = ownerFromColumns(ownerKind, ownerID)
	require.apply(&key)
	return &key, nil
}

// SetJWTBinding uses a short transaction. Lock order: named admin, team, key,
// then subject. Revocation/deletion cannot publish a newly active stale grant.
func (s *Store) SetJWTBinding(ctx context.Context, fingerprint string, in JWTBinding, revert bool, userID, requestID string, base []config.JWTSubjectBinding) (JWTBinding, error) {
	if !config.ValidJWTSubject(in.Subject) || in.Version < 0 || len(fingerprint) != 64 {
		return in, ErrConflict
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return in, err
	}
	defer tx.Rollback(ctx)
	role, err := authorizeScopedKey(ctx, tx, userID, "")
	if err != nil {
		return in, err
	}
	if role != "admin" {
		return in, ErrTeamForbidden
	}
	if !revert {
		var team string
		if err = tx.QueryRow(ctx, `SELECT team_id FROM gateway_managed_keys WHERE id=$1`, in.KeyID).Scan(&team); errors.Is(err, pgx.ErrNoRows) {
			return in, ErrIdentityNotFound
		} else if err != nil {
			return in, err
		}
		var active bool
		if err = tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_teams WHERE id=$1 FOR UPDATE`, team).Scan(&active); err != nil {
			return in, err
		}
		if !active && !in.Disabled {
			return in, ErrIdentityNotFound
		}
		if err = tx.QueryRow(ctx, `SELECT revoked_at IS NULL AND deleted_at IS NULL AND (expires_at IS NULL OR expires_at>now()) FROM gateway_managed_keys WHERE id=$1 FOR UPDATE`, in.KeyID).Scan(&active); err != nil {
			return in, err
		}
		if !active && !in.Disabled {
			return in, ErrIdentityNotFound
		}
	}
	// The trust lock serializes first creation and the 1000-subject limit.
	// Versions remain per subject; no authorization result is cached.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,714662121))`, "jwt-bindings:"+fingerprint); err != nil {
		return in, err
	}
	var version int64
	var overriding bool
	err = tx.QueryRow(ctx, `SELECT version,is_override FROM gateway_jwt_bindings WHERE trust_fingerprint=$1 AND subject=$2 FOR UPDATE`, fingerprint, in.Subject).Scan(&version, &overriding)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return in, err
	}
	if revert && !overriding {
		return in, ErrIdentityNotFound
	}
	if version != in.Version {
		return in, ErrConflict
	}
	if version == 0 {
		var count int
		subjects := make([]string, 0, len(base))
		for _, b := range base {
			subjects = append(subjects, b.Subject)
		}
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_jwt_bindings WHERE trust_fingerprint=$1 AND NOT(subject=ANY($2::text[]))`, fingerprint, subjects).Scan(&count); err != nil {
			return in, err
		}
		count += len(base)
		if !slices.Contains(subjects, in.Subject) && count >= 1000 {
			return in, ErrConflict
		}
	}
	version++
	var keyID any = in.KeyID
	if revert {
		keyID = nil
		in.Disabled = false
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_jwt_bindings(trust_fingerprint,subject,key_id,disabled,is_override,version) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(trust_fingerprint,subject) DO UPDATE SET key_id=EXCLUDED.key_id,disabled=EXCLUDED.disabled,is_override=EXCLUDED.is_override,version=EXCLUDED.version`, fingerprint, in.Subject, keyID, in.Disabled, !revert, version); err != nil {
		return in, err
	}
	action := "jwt_binding.upsert"
	if revert {
		action = "jwt_binding.revert"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, fmt.Sprintf("%s:%s", fingerprint[:16], in.Subject), auditActor(ctx), requestID, version); err != nil {
		return in, err
	}
	in.Version = version
	return in, tx.Commit(ctx)
}
