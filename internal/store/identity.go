package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrIdentityExists = identityrepo.ErrIdentityExists
var ErrIdentityNotFound = identityrepo.ErrIdentityNotFound
var ErrIdentityDeclared = identityrepo.ErrIdentityDeclared
var ErrTeamForbidden = controlrepo.ErrTeamForbidden

// ErrActionNotDelegated: the user belongs to the key's team, so the key is
// not hidden, but the team does not delegate this action.
// It wraps ErrTeamForbidden: callers that only refuse keep working.
var ErrActionNotDelegated = identityrepo.ErrActionNotDelegated
var ErrTeamPolicyRequired = identityrepo.ErrTeamPolicyRequired

type Team = identityrepo.Team

type TeamPolicyView = identityrepo.TeamPolicyView

type ManagedKey = identityrepo.ManagedKey

const managedKeyColumns = `id,alias,kind,principal,team_id,allowed_models,scopes,created_at,updated_at,expires_at,revoked_at,coalesce(owner_kind,''),coalesce(owner_id,''),owner_version,require_end_user,required_tags,require_version,allowed_source_cidrs,source_cidr_version,tags,tags_version,disabled_at,stream_settle_on_disconnect,stream_settle_version,cache_only,cache_only_version,cache_group,cache_group_version,created_by,reason,coalesce(project_id,'')`

func scanManagedKey(row pgx.Row, ownership bool) (ManagedKey, error) {
	var k ManagedKey
	var ownerKind, ownerID string
	var requireEndUser bool
	var requiredTags []string
	dest := []any{&k.ID, &k.Alias, &k.Kind, &k.Principal, &k.Team, &k.AllowedModels, &k.Scopes, &k.CreatedAt, &k.UpdatedAt, &k.ExpiresAt, &k.RevokedAt, &ownerKind, &ownerID, &k.OwnerVersion, &requireEndUser, &requiredTags, &k.RequireVersion, &k.AllowedSourceCIDRs, &k.SourceCIDRVersion, &k.Tags, &k.TagsVersion, &k.DisabledAt, &k.StreamSettleOnDisconnect, &k.StreamSettleVersion, &k.CacheOnly, &k.CacheOnlyVersion, &k.CacheGroup, &k.CacheGroupVersion, &k.CreatedBy, &k.Reason, &k.ProjectID}
	if ownership {
		dest = append(dest, keyOwnershipTargets(&k)...)
	}
	if err := row.Scan(dest...); err != nil {
		return k, err
	}
	var sourceErr error
	k.AllowedSourceCIDRs, sourceErr = config.NormalizeSourceCIDRs(k.AllowedSourceCIDRs)
	if sourceErr != nil {
		return k, errors.New("invalid persisted key source policy")
	}
	k.Require = requirementFromColumns(requireEndUser, requiredTags)
	if ownerKind != "" {
		k.Owner = &config.KeyOwner{Kind: ownerKind, ID: ownerID}
	}
	k.Source = "console"
	return k, nil
}

// uniqueViolation reports a lost race on a unique index: two callers passed
// the existence check and the second insert hit the constraint.
func uniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func duplicate(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrIdentityExists
	}
	return err
}

// EnsureDeclaredTeams reconciles YAML identities into the shared team directory.
// UI-created teams are never overwritten by a config reload.
// It is one statement whatever the number of keys: against a database a
// few round trips away, one insert per key ran out of the boot's time
// with a few dozen keys.
func (s *Store) EnsureDeclaredTeams(ctx context.Context, keys []config.Key) error {
	teams := make([]string, 0, len(keys))
	for _, k := range keys {
		teams = append(teams, k.Team)
	}
	return insertDeclaredTeams(ctx, s.pool, teams)
}

// insertDeclaredTeams creates the named teams that do not exist yet, in one
// statement, in id order so concurrent boots lock rows in the same order.
// An empty name is skipped; an existing team is left as it is.
func insertDeclaredTeams(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, teams []string) error {
	ids := sortedDistinct(teams)
	if len(ids) == 0 {
		return nil
	}
	_, err := db.Exec(ctx, `INSERT INTO gateway_teams (id,name,source) SELECT id,id,'yaml' FROM unnest($1::text[]) AS declared(id) ORDER BY id ON CONFLICT (id) DO NOTHING`, ids)
	return err
}

// declaredSeedingLock serializes the boot's declared-configuration
// transactions across replicas that start together. Two of them inserting
// the same new organization, vector store or workload could otherwise
// collide on a unique index other than the one ON CONFLICT names (an
// organization's name) and stop one boot; a replica waits for the other's
// short transaction instead, bounded by its startup_timeout.
const declaredSeedingLock int64 = 714662109

func lockDeclaredSeeding(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, declaredSeedingLock)
	return err
}

// sortedDistinct returns the non-empty values once each, sorted.
func sortedDistinct(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Store) ListTeams(ctx context.Context) ([]Team, error) {
	return s.listTeams(ctx, nil)
}

func (s *Store) ListTeamsInScope(ctx context.Context, teamIDs []string) ([]Team, error) {
	return s.listTeams(ctx, teamIDs)
}

func (s *Store) listTeams(ctx context.Context, teamIDs []string) ([]Team, error) {
	items := []Team{}
	rows, err := s.pool.Query(ctx, `SELECT id,name,source,version,created_at,organization_id,require_end_user,required_tags,disabled_at FROM gateway_teams WHERE deleted_at IS NULL AND ($1::text[] IS NULL OR id=ANY($1)) ORDER BY name,id LIMIT 500`, teamIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t Team
		var requireEndUser bool
		var requiredTags []string
		if err := rows.Scan(&t.ID, &t.Name, &t.Source, &t.Version, &t.CreatedAt, &t.OrganizationID, &requireEndUser, &requiredTags, &t.DisabledAt); err != nil {
			return nil, err
		}
		t.Require = requirementFromColumns(requireEndUser, requiredTags)
		items = append(items, t)
	}
	return items, rows.Err()
}

func (s *Store) CreateTeam(ctx context.Context, name, requestID string) (Team, error) {
	return s.CreateTeamInOrganization(ctx, name, config.DefaultOrganizationID, requestID)
}

// CreateTeamInOrganization creates a console team directly inside an
// organization, so it is never visible under the wrong ceiling.
func (s *Store) CreateTeamInOrganization(ctx context.Context, name, organizationID, requestID string) (Team, error) {
	var t Team
	t.Name, t.Source, t.OrganizationID = name, "console", organizationID
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer tx.Rollback(ctx)
	var targetOrganization string
	// Serialize linking a team with logical deletion of the target tenant.
	if scope := organizationScope(ctx); scope != "" && scope != organizationID {
		return Team{}, ErrOrganizationScope
	}
	if err = tx.QueryRow(ctx, `SELECT id FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, organizationID).Scan(&targetOrganization); errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	} else if err != nil {
		return t, err
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_teams (name,source,organization_id) VALUES ($1,'console',$2) RETURNING id,version,created_at`, name, organizationID).Scan(&t.ID, &t.Version, &t.CreatedAt); err != nil {
		return t, duplicate(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('team.create',$1,$2,$3)`, t.ID, auditActor(ctx), requestID); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}

// UpdateTeam changes the display name without changing the stable team ID or
// its references in keys and usage. The row lock serializes concurrent edits.
func (s *Store) UpdateTeam(ctx context.Context, id, name string, version int64, requestID string) (Team, error) {
	var t Team
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return t, err
	}
	defer tx.Rollback(ctx)
	if err = tx.QueryRow(ctx, `SELECT id,source,version,created_at FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL AND ($2='' OR organization_id=$2) FOR UPDATE`, id, organizationScope(ctx)).Scan(&t.ID, &t.Source, &t.Version, &t.CreatedAt); errors.Is(err, pgx.ErrNoRows) {
		return t, ErrIdentityNotFound
	} else if err != nil {
		return t, err
	}
	if t.Source != "console" {
		return t, ErrIdentityDeclared
	}
	if t.Version != version {
		return t, ErrConflict
	}
	var requireEndUser bool
	var requiredTags []string
	if err = tx.QueryRow(ctx, `UPDATE gateway_teams SET name=$2,version=version+1 WHERE id=$1 RETURNING name,version,require_end_user,required_tags`, id, name).Scan(&t.Name, &t.Version, &requireEndUser, &requiredTags); err != nil {
		return t, err
	}
	t.Require = requirementFromColumns(requireEndUser, requiredTags)
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('team.update',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return t, err
	}
	return t, tx.Commit(ctx)
}

// DeleteTeam retains the identity row for historical usage and revokes its keys atomically.
func (s *Store) DeleteTeam(ctx context.Context, id, requestID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var source string
	if err := tx.QueryRow(ctx, `SELECT source FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL AND ($2='' OR organization_id=$2) FOR UPDATE`, id, organizationScope(ctx)).Scan(&source); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	if source != "console" {
		return ErrIdentityDeclared
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_managed_keys SET revoked_at=now(),updated_at=clock_timestamp() WHERE team_id=$1 AND deleted_at IS NULL AND revoked_at IS NULL`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_teams SET deleted_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_workloads SET deleted_at=now(),version=version+1,updated_at=now() WHERE team_id=$1 AND deleted_at IS NULL`, id); err != nil {
		return err
	}
	// The team's replay keys go with it (replay_claims.go).
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_request_replay_claims WHERE team_id=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('team.delete',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ListManagedKeys(ctx context.Context) ([]ManagedKey, error) {
	return s.listManagedKeys(ctx, nil)
}

func (s *Store) ListManagedKeysInScope(ctx context.Context, teamIDs []string) ([]ManagedKey, error) {
	return s.listManagedKeys(ctx, teamIDs)
}

func (s *Store) listManagedKeys(ctx context.Context, teamIDs []string) ([]ManagedKey, error) {
	items := []ManagedKey{}
	rows, err := s.pool.Query(ctx, `SELECT `+managedKeyColumns+`,`+keyOwnershipColumns+` FROM gateway_managed_keys JOIN gateway_key_ownership own ON own.key_id=id AND own.key_team_id=team_id WHERE deleted_at IS NULL AND ($1::text[] IS NULL OR team_id=ANY($1)) AND ($2='' OR own.organization_id=$2) ORDER BY created_at DESC,id DESC LIMIT 500`, teamIDs, organizationScope(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		k, err := scanManagedKey(rows, true)
		if err != nil {
			return nil, err
		}
		items = append(items, k)
	}
	return items, rows.Err()
}

// A scoped console user is locked before the control and team rows. Membership
// edits lock that same user first, so a removed membership cannot race a write.
func authorizeScopedKey(ctx context.Context, tx pgx.Tx, userID, teamID string) (string, error) {
	return authorizeScopedKeyAction(ctx, tx, userID, teamID, "")
}

// MemberKeyActions are the key actions a team may delegate to its plain
// members.
var MemberKeyActions = []string{"keys:create", "keys:rotate", "keys:revoke", "keys:delete"}

// authorizeScopedKeyAction is authorizeScopedKey for one key action: a plain
// member of the team passes when the team delegates that action to members.
// It then acts with a team administrator's limits, so the caller's checks
// (explicit models, no wildcard routes, team policy, no owner) still apply.
func authorizeScopedKeyAction(ctx context.Context, tx pgx.Tx, userID, teamID, action string) (string, error) {
	if userID == "" {
		return "admin", nil
	}
	var role string
	if err := tx.QueryRow(ctx, `SELECT role FROM gateway_console_users WHERE id=$1 AND disabled_at IS NULL FOR UPDATE`, userID).Scan(&role); errors.Is(err, pgx.ErrNoRows) {
		return "", ErrTeamForbidden
	} else if err != nil {
		return "", err
	}
	if err := checkCustomKeyAction(ctx, tx, userID, action); err != nil {
		return "", err
	}
	if role == "admin" {
		return role, nil
	}
	// The team row is locked (as the key writes lock it later, so no lock is
	// upgraded) before reading the membership, so a
	// concurrent move to another organization or a delete waits for
	// this write or is seen by it.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM gateway_teams WHERE id=$1 FOR UPDATE`, teamID); err != nil {
		return "", err
	}
	if role == "team_admin" {
		var member bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1 AND m.team_id=$2 AND t.deleted_at IS NULL AND (NOT $3 OR m.role='admin'))`, userID, teamID, membershipRolesEnabled(ctx)).Scan(&member); err != nil {
			return "", err
		}
		if member {
			return role, nil
		}
	}
	if action == "" || (role != "team_admin" && role != "user" && role != "team_viewer") {
		return "", ErrTeamForbidden
	}
	var member, delegated bool
	if err := tx.QueryRow(ctx, `SELECT count(*)>0, COALESCE(bool_or($3 = ANY(t.member_permissions)),false) FROM gateway_effective_user_teams m JOIN gateway_teams t ON t.id=m.team_id WHERE m.user_id=$1 AND m.team_id=$2 AND t.deleted_at IS NULL`, userID, teamID, action).Scan(&member, &delegated); err != nil {
		return "", err
	}
	if !member {
		return "", ErrTeamForbidden
	}
	if !delegated {
		return "", ErrActionNotDelegated
	}
	return "team_admin", nil
}

func (s *Store) CreateManagedKey(ctx context.Context, k ManagedKey, digest []byte, requestID string, expectedVersion int64, scopedUserID ...string) error {
	userID := ""
	if len(scopedUserID) != 0 {
		userID = scopedUserID[0]
	}
	return s.createManagedKey(ctx, k, digest, requestID, expectedVersion, userID, nil, false)
}

func (s *Store) CreateManagedKeyWithTeamPolicy(ctx context.Context, k ManagedKey, digest []byte, requestID string, expectedVersion int64, userID string, basePolicy *config.TeamPolicy, policyEnabled bool) error {
	return s.createManagedKey(ctx, k, digest, requestID, expectedVersion, userID, basePolicy, policyEnabled)
}

func (s *Store) createManagedKey(ctx context.Context, k ManagedKey, digest []byte, requestID string, expectedVersion int64, userID string, basePolicy *config.TeamPolicy, policyEnabled bool) error {
	_, e := s.CreateManagedKeyResolved(ctx, k, digest, requestID, expectedVersion, userID, basePolicy, policyEnabled, "")
	return e
}

func (s *Store) CreateManagedKeyResolved(ctx context.Context, k ManagedKey, digest []byte, requestID string, expectedVersion int64, userID string, basePolicy *config.TeamPolicy, policyEnabled bool, expiresIn string) (out ManagedKey, resultErr error) {
	var err error
	if !config.ValidKeyReason(k.Reason) {
		return out, ErrKeyPolicy
	}
	k.CreatedBy = auditActor(ctx)
	if userID != "" {
		k.CreatedBy = userID
	}
	k.AllowedSourceCIDRs, err = config.NormalizeSourceCIDRs(k.AllowedSourceCIDRs)
	if err != nil {
		return out, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	role := "admin"
	if userID != "" {
		if role, err = authorizeScopedKeyAction(ctx, tx, userID, k.Team, "keys:create"); err != nil {
			return out, err
		}
	}
	if role == "team_admin" {
		for _, model := range k.AllowedModels {
			if model == "*" {
				return out, ErrTeamForbidden
			}
		}
		for _, scope := range k.Scopes {
			if scope == "route:*" || scope == "mcp:read" || scope == "mcp:execute" || scope == "metrics:read" {
				return out, ErrTeamForbidden
			}
		}
	}
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return out, err
	}
	if version != expectedVersion {
		return out, ErrConflict
	}
	if err = keySecurityControl(ctx, tx); err != nil {
		return out, err
	}
	if config.ValidateKeyTags(k.Tags) != nil {
		return out, ErrKeyPolicy
	}
	var active bool
	var organization string
	if err = tx.QueryRow(ctx, `SELECT deleted_at IS NULL,organization_id FROM gateway_teams WHERE id=$1 FOR UPDATE`, k.Team).Scan(&active, &organization); errors.Is(err, pgx.ErrNoRows) || !active {
		return out, ErrIdentityNotFound
	} else if err != nil {
		return out, err
	}
	if (k.OrganizationID != "" && k.OrganizationID != organization) || (organizationScope(ctx) != "" && organizationScope(ctx) != organization) {
		return out, ErrTeamForbidden
	}
	k.OrganizationID = organization
	if err = checkKeyProject(ctx, tx, k.Team, k.ProjectID); err != nil {
		return out, err
	}
	if k.Tags != nil {
		if err = keySecurityAction(ctx, tx, k.Team, "key_metadata_tags"); err != nil {
			return out, err
		}
	}
	// Only a global administrator can issue on behalf of another owner.
	if k.Owner != nil && role != "admin" && (k.Owner.Kind != config.OwnerKindUser || k.Owner.ID != userID) {
		return out, ErrTeamForbidden
	}
	if err = validateOwnerTx(ctx, tx, k.Team, k.Owner); err != nil {
		return out, err
	}
	if policyEnabled && role == "team_admin" {
		policy := basePolicy
		var override config.TeamPolicy
		override.Team = k.Team
		err := tx.QueryRow(ctx, `SELECT allowed_models,scopes FROM gateway_team_policy_overrides WHERE team_id=$1`, k.Team).Scan(&override.AllowedModels, &override.Scopes)
		if err == nil {
			policy = &override
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		if policy == nil {
			return out, ErrTeamPolicyRequired
		}
		for _, model := range k.AllowedModels {
			if !containsPolicyValue(policy.AllowedModels, model) {
				return out, ErrTeamForbidden
			}
		}
		for _, scope := range k.Scopes {
			if !containsPolicyValue(policy.Scopes, scope) {
				return out, ErrTeamForbidden
			}
		}
	}
	if err = enforceKeyPolicy(ctx, k.Owner, k.Tags, false, false); err != nil {
		return out, err
	}
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return out, err
	}
	var policy *config.KeyPolicy
	if v, ok := keySecurityPolicy(ctx); ok && v.config.Features["key_policies"] {
		policy = &v.policy.KeyPolicy
	}
	var at time.Time
	if k.ExpiresAt != nil {
		at = *k.ExpiresAt
	}
	k.ExpiresAt, err = resolveKeyExpiry(at, expiresIn, now, policy)
	if err != nil {
		return out, err
	}
	if k.CreatedAt.IsZero() {
		k.CreatedAt = now
	}
	if k.Tags == nil {
		k.Tags = map[string]string{}
	}
	ownerKind, ownerID := "", ""
	if k.Owner != nil {
		ownerKind, ownerID = k.Owner.Kind, k.Owner.ID
	}
	// A creation time chosen by the caller is stored as is, so the answer that
	// shows the key once carries the same time the inventory will.
	var createdAt any
	if !k.CreatedAt.IsZero() {
		createdAt = k.CreatedAt
	}
	if err = tx.QueryRow(ctx, `INSERT INTO gateway_managed_keys (id,alias,kind,principal,team_id,secret_sha256,allowed_models,scopes,expires_at,owner_kind,owner_id,created_at,require_end_user,required_tags,allowed_source_cidrs,tags,updated_at,created_by,reason,project_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''),NULLIF($11,''),COALESCE($12::timestamptz,now()),$13,$14,$15,$16,COALESCE($12::timestamptz,now()),$17,$18,NULLIF($19,'')) RETURNING created_at,updated_at,expires_at`, k.ID, k.Alias, k.Kind, k.Principal, k.Team, digest, k.AllowedModels, k.Scopes, k.ExpiresAt, ownerKind, ownerID, createdAt, k.Require.EndUser, requiredTagsColumn(k.Require), k.AllowedSourceCIDRs, k.Tags, k.CreatedBy, k.Reason, k.ProjectID).Scan(&k.CreatedAt, &k.UpdatedAt, &k.ExpiresAt); err != nil {
		return out, duplicate(err)
	}
	origin := keyLifecycleOrigin(ctx)
	if _, err = tx.Exec(ctx, `UPDATE gateway_key_credentials SET origin_trace_id=$2,origin_span_id=$3,request_id=$4 WHERE key_id=$1 AND version=0`, k.ID, origin.TraceID, origin.SpanID, requestID); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id,organization_id) VALUES ('key.create',$1,$2,$3,NULLIF($4,''))`, k.ID, k.CreatedBy, requestID, k.OrganizationID); err != nil {
		return out, err
	}
	return k, tx.Commit(ctx)
}

func containsPolicyValue(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func (s *Store) RevokeManagedKey(ctx context.Context, id, requestID string, scopedUserID ...string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if len(scopedUserID) != 0 {
		if err := authorizeScopedKeyTarget(ctx, tx, scopedUserID[0], id, "keys:revoke"); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_managed_keys SET revoked_at=now(),updated_at=clock_timestamp() WHERE id=$1 AND revoked_at IS NULL AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.revoke',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteManagedKey(ctx context.Context, id, requestID string, scopedUserID ...string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if len(scopedUserID) != 0 {
		if err := authorizeScopedKeyTarget(ctx, tx, scopedUserID[0], id, "keys:delete"); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE gateway_managed_keys SET revoked_at=COALESCE(revoked_at,now()), deleted_at=now(),updated_at=clock_timestamp() WHERE id=$1 AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrIdentityNotFound
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_identity_audit (action,target_id,actor,request_id) VALUES ('key.delete',$1,$2,$3)`, id, auditActor(ctx), requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Hide foreign key IDs, including their existence, from team administrators.
func authorizeScopedKeyTarget(ctx context.Context, tx pgx.Tx, userID, keyID, action string) error {
	var teamID string
	if err := tx.QueryRow(ctx, `SELECT team_id FROM gateway_managed_keys WHERE id=$1 AND deleted_at IS NULL`, keyID).Scan(&teamID); errors.Is(err, pgx.ErrNoRows) {
		return ErrIdentityNotFound
	} else if err != nil {
		return err
	}
	if _, err := authorizeScopedKeyAction(ctx, tx, userID, teamID, action); errors.Is(err, ErrTeamForbidden) && !errors.Is(err, ErrActionNotDelegated) {
		return ErrIdentityNotFound
	} else {
		return err
	}
}

func (s *Store) LookupManagedKey(ctx context.Context, digest []byte) (*config.Key, error) {
	return s.lookupManagedCredential(ctx, digest)
}
