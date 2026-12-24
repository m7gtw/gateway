package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Disable and trash. Disabling a key or a team is the reversible
// action: the row keeps everything and simply stops authenticating until
// enabled. Deleting keeps its tombstone (deleted_at) for audit. Restore,
// behind its own flag and inside a retention window, brings a tombstone
// back; a restored key never authenticates with its old secret again.

var (
	ErrDisableState    = errors.New("object is not in a state that allows this action")
	ErrRestoreExpired  = errors.New("tombstone is outside the restore window")
	ErrRestoreBlocked  = errors.New("restore is blocked by a deleted parent")
	ErrRestoreSCIMUser = errors.New("the user is managed by SCIM")
	ErrRestoreRevoked  = errors.New("the key was revoked before it was deleted")
	ErrRestoreJITUser  = errors.New("the user awaits a JIT decision")
)

func migrateTrash(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=185)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_managed_keys ADD COLUMN disabled_at TIMESTAMPTZ;
ALTER TABLE gateway_teams ADD COLUMN disabled_at TIMESTAMPTZ;
INSERT INTO gateway_schema_migrations(version) VALUES(185)`)
	return e
}

func identityAudit(ctx context.Context, tx pgx.Tx, action, target, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ($1,$2,$3,$4)`, action, target, auditActor(ctx), requestID)
	return err
}

// SetManagedKeyDisabled disables or enables a live key. A team-scoped
// administrator acts only on keys of its teams; another organization's key
// is not found.
func (s *Store) SetManagedKeyDisabled(ctx context.Context, id string, disabled bool, requestID string, scopedUserID ...string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if len(scopedUserID) != 0 && scopedUserID[0] != "" {
		if err := authorizeScopedKeyTarget(ctx, tx, scopedUserID[0], id, "keys:revoke"); err != nil {
			return err
		}
	}
	var team string
	var recorded *string
	if err := tx.QueryRow(ctx, `SELECT k.team_id,k.disabled_scope FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=$1 AND k.deleted_at IS NULL AND ($2='' OR t.organization_id=$2) FOR UPDATE OF k`, id, organizationScope(ctx)).Scan(&team, &recorded); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	user := ""
	if len(scopedUserID) != 0 {
		user = scopedUserID[0]
	}
	actor, err := actorDisableScope(ctx, tx, user)
	if err != nil {
		return err
	}
	sql, action := `UPDATE gateway_managed_keys SET disabled_at=clock_timestamp(),disabled_scope=$2,updated_at=clock_timestamp() WHERE id=$1 AND disabled_at IS NULL AND revoked_at IS NULL`, "key.disable"
	if !disabled {
		// Only an actor of at least the disabling scope enables.
		var state bool
		if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM gateway_managed_keys WHERE id=$1`, id).Scan(&state); err != nil {
			return err
		}
		if state {
			if err := checkEnableScope(actor, recorded); err != nil {
				return err
			}
		}
		sql, action = `UPDATE gateway_managed_keys SET disabled_at=NULL,disabled_scope=NULL,updated_at=clock_timestamp() WHERE id=$1 AND disabled_at IS NOT NULL AND revoked_at IS NULL AND $2<>''`, "key.enable"
	}
	tag, err := tx.Exec(ctx, sql, id, actor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDisableState
	}
	if err := identityAudit(ctx, tx, action, id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetTeamDisabled disables or enables a console team: while disabled none
// of its keys authenticate; nothing else changes.
func (s *Store) SetTeamDisabled(ctx context.Context, id string, disabled bool, requestID string, actorUserID ...string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var source string
	var recorded *string
	var isDisabled bool
	if err := tx.QueryRow(ctx, `SELECT source,disabled_scope,disabled_at IS NOT NULL FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL AND ($2='' OR organization_id=$2) FOR UPDATE`, id, organizationScope(ctx)).Scan(&source, &recorded, &isDisabled); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	if source != "console" {
		return ErrIdentityDeclared
	}
	user := ""
	if len(actorUserID) != 0 {
		user = actorUserID[0]
	}
	actor, err := actorDisableScope(ctx, tx, user)
	if err != nil {
		return err
	}
	sql, action := `UPDATE gateway_teams SET disabled_at=clock_timestamp(),disabled_scope=$2,version=version+1 WHERE id=$1 AND disabled_at IS NULL`, "team.disable"
	if !disabled {
		if isDisabled {
			if err := checkEnableScope(actor, recorded); err != nil {
				return err
			}
		}
		sql, action = `UPDATE gateway_teams SET disabled_at=NULL,disabled_scope=NULL,version=version+1 WHERE id=$1 AND disabled_at IS NOT NULL AND $2<>''`, "team.enable"
	}
	tag, err := tx.Exec(ctx, sql, id, actor)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDisableState
	}
	if err := identityAudit(ctx, tx, action, id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// EnableConsoleUser reverses a disable. Sessions issued before the disable
// stay invalid (sessions_not_before is kept). A SCIM-managed user follows
// its IdP and is refused.
func (s *Store) EnableConsoleUser(ctx context.Context, id string, within time.Duration, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var disabledAt time.Time
	var scim bool
	var origin string
	err = tx.QueryRow(ctx, `SELECT u.disabled_at,EXISTS(SELECT 1 FROM gateway_scim_users s WHERE s.user_id=u.id) OR COALESCE(u.disabled_by,'')='scim',COALESCE(u.disabled_by,'') FROM gateway_console_users u WHERE u.id=$1 AND u.disabled_at IS NOT NULL AND ($2='' OR (u.organization_id=$2 AND NOT u.organization_admin AND u.role IN('user','team_viewer','team_admin'))) FOR UPDATE OF u`, id, organizationScope(ctx)).Scan(&disabledAt, &scim, &origin)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	if scim {
		return ErrRestoreSCIMUser
	}
	if origin == "jit" {
		// A pending JIT user is decided by approve or reject.
		return ErrRestoreJITUser
	}
	if within > 0 {
		var expired bool
		if err := tx.QueryRow(ctx, `SELECT $1::timestamptz < clock_timestamp() - make_interval(secs => $2)`, disabledAt, within.Seconds()).Scan(&expired); err != nil {
			return err
		}
		if expired {
			return ErrRestoreExpired
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE gateway_console_users SET disabled_at=NULL,disabled_by=NULL,version=version+1 WHERE id=$1`, id); err != nil {
		return err
	}
	if err := identityAudit(ctx, tx, "console_user.enable", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RestoreManagedKey brings a deleted key back inside the retention window
// with a new secret: every earlier credential is revoked, so the old
// secret never authenticates again. The key's team must be live.
func (s *Store) RestoreManagedKey(ctx context.Context, id string, digest []byte, within time.Duration, requestID string) (ManagedKey, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ManagedKey{}, err
	}
	defer tx.Rollback(ctx)
	var expired, teamDeleted, revokedFirst, wasDisabled bool
	var recorded *string
	// Delete sets revoked_at and deleted_at in one statement; a revoked_at
	// before deleted_at was an explicit revoke, which stays final.
	err = tx.QueryRow(ctx, `SELECT k.deleted_at < clock_timestamp() - make_interval(secs => $3),t.deleted_at IS NOT NULL,k.revoked_at < k.deleted_at,k.disabled_at IS NOT NULL,k.disabled_scope FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=$1 AND k.deleted_at IS NOT NULL AND ($2='' OR t.organization_id=$2) FOR UPDATE OF k`, id, organizationScope(ctx), within.Seconds()).Scan(&expired, &teamDeleted, &revokedFirst, &wasDisabled, &recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return ManagedKey{}, ErrIdentityNotFound
	} else if err != nil {
		return ManagedKey{}, err
	}
	if expired {
		return ManagedKey{}, ErrRestoreExpired
	}
	if teamDeleted {
		return ManagedKey{}, ErrRestoreBlocked
	}
	if revokedFirst {
		return ManagedKey{}, ErrRestoreRevoked
	}
	// A key disabled by a wider scope than the restoring actor comes back
	// still disabled: delete and restore never undo that disable.
	keepDisabled := false
	if wasDisabled {
		actor := DisableScopeGlobal
		if organizationScope(ctx) != "" {
			actor = DisableScopeOrganization
		}
		keepDisabled = checkEnableScope(actor, recorded) != nil
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_key_credentials SET revoked_at=COALESCE(revoked_at,clock_timestamp()) WHERE key_id=$1`, id); err != nil {
		return ManagedKey{}, err
	}
	var credentialVersion int64
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_key_credentials(key_id,version,secret_sha256,expires_at,request_id) SELECT id,(SELECT COALESCE(max(version),0)+1 FROM gateway_key_credentials WHERE key_id=$1),$2,expires_at,$3 FROM gateway_managed_keys WHERE id=$1 RETURNING version`, id, digest, requestID).Scan(&credentialVersion); err != nil {
		return ManagedKey{}, err
	}
	// A rotation prepared before the delete can never activate the old
	// lineage, and further rotations start from the new credential.
	if _, err = tx.Exec(ctx, `UPDATE gateway_key_rotation_schedules SET status='cancelled',cancelled_at=clock_timestamp() WHERE key_id=$1 AND status IN('prepared','armed','blocked')`, id); err != nil {
		return ManagedKey{}, err
	}
	// JWT bindings named the key before its delete; they must be bound
	// again on purpose.
	if _, err = tx.Exec(ctx, `UPDATE gateway_jwt_bindings SET disabled=true,version=version+1 WHERE key_id=$1 AND is_override AND NOT disabled`, id); err != nil {
		return ManagedKey{}, err
	}
	k, err := scanManagedKey(tx.QueryRow(ctx, `UPDATE gateway_managed_keys SET deleted_at=NULL,revoked_at=NULL,disabled_at=CASE WHEN $4 THEN disabled_at END,disabled_scope=CASE WHEN $4 THEN disabled_scope END,secret_sha256=$2,credential_version=$3,updated_at=clock_timestamp() WHERE id=$1 RETURNING `+managedKeyColumns, id, digest, credentialVersion, keepDisabled), false)
	if err != nil {
		return ManagedKey{}, err
	}
	if err := identityAudit(ctx, tx, "key.restore", id, requestID); err != nil {
		return ManagedKey{}, err
	}
	return k, tx.Commit(ctx)
}

// RestoreTeam brings a deleted console team back inside the retention
// window. Keys and workloads removed with it stay removed: each key is
// restored on its own, with a new secret.
func (s *Store) RestoreTeam(ctx context.Context, id string, within time.Duration, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var expired, orgDeleted bool
	var source string
	err = tx.QueryRow(ctx, `SELECT t.deleted_at < clock_timestamp() - make_interval(secs => $3),t.source,EXISTS(SELECT 1 FROM gateway_organizations o WHERE o.id=t.organization_id AND o.deleted_at IS NOT NULL) FROM gateway_teams t WHERE t.id=$1 AND t.deleted_at IS NOT NULL AND ($2='' OR t.organization_id=$2) FOR UPDATE OF t`, id, organizationScope(ctx), within.Seconds()).Scan(&expired, &source, &orgDeleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	switch {
	case source != "console":
		return ErrIdentityDeclared
	case expired:
		return ErrRestoreExpired
	case orgDeleted:
		return ErrRestoreBlocked
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_teams SET deleted_at=NULL,version=version+1 WHERE id=$1`, id); err != nil {
		return duplicate(err)
	}
	if err := identityAudit(ctx, tx, "team.restore", id, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
