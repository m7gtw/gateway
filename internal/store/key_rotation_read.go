package store

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

type KeyCredential = identityrepo.KeyCredential

type KeyCredentialHistory = identityrepo.KeyCredentialHistory

// lookupManagedCredential is the only managed digest lookup after migration18.
// Never fall back to the legacy parent hash; doing so bypasses retirement.
// Keys owned by a disabled user are refused while the owner is disabled
// ; revocation stays a separate, permanent state.
func (s *Store) lookupManagedCredential(ctx context.Context, digest []byte) (*config.Key, error) {
	var key config.Key
	var notAfter *time.Time
	var observedAt time.Time
	var ownerKind, ownerID string
	var require requirementColumns
	var sourceCIDRs []string
	err := s.pool.QueryRow(ctx, `SELECT k.id,k.principal,k.team_id,k.kind,k.allowed_models,k.scopes,coalesce(k.owner_kind,''),coalesce(k.owner_id,''),`+requirementSelect+`,k.allowed_source_cidrs,k.stream_settle_on_disconnect,k.cache_only,k.cache_group,t.organization_id,coalesce(k.project_id,''),k.created_by,LEAST(c.expires_at,c.retire_at),statement_timestamp() FROM gateway_key_credentials c JOIN gateway_managed_keys k ON k.id=c.key_id JOIN gateway_teams t ON t.id=k.team_id WHERE c.secret_sha256=$1 AND c.revoked_at IS NULL AND NOT c.pending_activation AND (c.expires_at IS NULL OR c.expires_at>now()) AND (c.retire_at IS NULL OR c.retire_at>now()) AND k.revoked_at IS NULL AND k.deleted_at IS NULL AND t.deleted_at IS NULL AND k.disabled_at IS NULL AND t.disabled_at IS NULL AND NOT EXISTS (SELECT 1 FROM gateway_console_users ou WHERE k.owner_kind='user' AND ou.id=k.owner_id AND ou.disabled_at IS NOT NULL)`, digest).Scan(append([]any{&key.ID, &key.Principal, &key.Team, &key.Kind, &key.AllowedModels, &key.Scopes, &ownerKind, &ownerID}, append(require.targets(), &sourceCIDRs, &key.StreamSettleOnDisconnect, &key.CacheOnly, &key.CacheGroup, &key.OrganizationID, &key.ProjectID, &key.CreatedBy, &notAfter, &observedAt)...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := applyManagedSourceCIDRs(&key, sourceCIDRs); err != nil {
		return nil, err
	}
	key.ManagedCredentialProof = true
	key.ManagedObservedAt = observedAt
	if notAfter != nil {
		key.ManagedNotAfter = *notAfter
	}
	key.Owner = ownerFromColumns(ownerKind, ownerID)
	require.apply(&key)
	return &key, nil
}

func (s *Store) ManagedKeyCredentials(ctx context.Context, keyID string, teamIDs []string, limit int, before *int64) (KeyCredentialHistory, error) {
	out := KeyCredentialHistory{KeyID: keyID, Items: []KeyCredential{}}
	if limit < 1 || limit > 100 || (before != nil && *before < 0) {
		return out, ErrRotationInput
	}
	// One statement keeps identity/version/history within the same snapshot. The
	// scope predicate applies before the lateral page, even for guessed key IDs.
	rows, err := s.pool.Query(ctx, `SELECT k.credential_version,c.id,c.version,c.created_at,c.expires_at,c.retire_at,c.revoked_at,c.replaces_id,c.request_id,
 CASE WHEN k.revoked_at IS NOT NULL THEN 'key_revoked' WHEN c.revoked_at IS NOT NULL THEN 'retired' WHEN c.retire_at<=now() AND (c.expires_at IS NULL OR c.retire_at<c.expires_at) THEN 'retired' WHEN c.expires_at<=now() THEN 'expired' WHEN c.retire_at<=now() THEN 'retired' WHEN c.retire_at IS NOT NULL THEN 'retiring' ELSE 'active' END
 FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id LEFT JOIN LATERAL (SELECT * FROM gateway_key_credentials WHERE key_id=k.id AND ($3::bigint IS NULL OR version<$3) ORDER BY version DESC LIMIT $4) c ON true
 WHERE k.id=$1 AND k.deleted_at IS NULL AND t.deleted_at IS NULL AND ($2::text[] IS NULL OR k.team_id=ANY($2)) ORDER BY c.version DESC`, keyID, teamIDs, before, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		found = true
		var id *string
		var version *int64
		var created *time.Time
		var c KeyCredential
		var replaces, requestID *string
		if err := rows.Scan(&out.Version, &id, &version, &created, &c.ExpiresAt, &c.RetireAt, &c.RevokedAt, &replaces, &requestID, &c.Status); err != nil {
			return out, err
		}
		if id == nil {
			continue
		}
		c.ID, c.Version, c.CreatedAt = *id, *version, *created
		if requestID != nil {
			c.RequestID = *requestID
		}
		if replaces != nil {
			c.ReplacesID = *replaces
		}
		out.Items = append(out.Items, c)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if !found {
		return out, ErrIdentityNotFound
	}
	if len(out.Items) > limit {
		out.HasMore = true
		out.Items = out.Items[:limit]
		v := out.Items[len(out.Items)-1].Version
		out.NextBeforeVersion = &v
	}
	return out, nil
}
