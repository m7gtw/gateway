package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/m7gtw/gateway/internal/config"

	"github.com/jackc/pgx/v5"
)

// migration195RenamedFeatures is frozen: the flags renamed so their
// names say what they do, not which engine serves them. The snapshot loader
// refuses an override for an unknown flag, so without the rename a
// database holding one of these would stop the gateway. Later renames get
// their own migration; this list never grows.
var migration195RenamedFeatures = []struct{ old, new string }{
	{"clickhouse_analytics", "analytics_store_usage"},
	{"clickhouse_request_logs", "analytics_store_request_logs"},
	{"prometheus_metrics", "metrics_endpoint"},
}

// v195: overrides saved under a renamed flag move to its new id, keeping the
// value and updated_at. An override already saved under the new id (only
// possible if a newer replica wrote it first) wins, and the old row goes.
// Audit rows keep the id they were written with.
func migrateRenamedFeatureOverrides(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=195)`).Scan(&exists); e != nil || exists {
		return e
	}
	for _, r := range migration195RenamedFeatures {
		if _, err := renameFeatureOverride(ctx, tx, r.old, r.new); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(195)`)
	return err
}

// v196: the entitlement base approval records the classified flags it
// approved (feature_grants), compared at every control refresh; a row written
// before the rename still names the old ids, and a build whose catalog classifies a renamed
// flag would read the new id as a new grant. Same frozen pairs as v195.
func migrateRenamedFeatureGrants(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=196)`).Scan(&exists); e != nil || exists {
		return e
	}
	for _, r := range migration195RenamedFeatures {
		if _, err := renameFeatureGrant(ctx, tx, r.old, r.new); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO gateway_schema_migrations(version) VALUES(196)`)
	return err
}

// renameFeatureOverride moves one stored override from old to new. A row
// already under new wins and the old one is deleted. It reports whether a
// row named old existed.
func renameFeatureOverride(ctx context.Context, tx pgx.Tx, old, new string) (bool, error) {
	deleted, err := tx.Exec(ctx, `DELETE FROM gateway_feature_overrides o WHERE o.id=$1 AND EXISTS(SELECT 1 FROM gateway_feature_overrides n WHERE n.id=$2)`, old, new)
	if err != nil {
		return false, err
	}
	updated, err := tx.Exec(ctx, `UPDATE gateway_feature_overrides SET id=$2 WHERE id=$1`, old, new)
	if err != nil {
		return false, err
	}
	return deleted.RowsAffected()+updated.RowsAffected() > 0, nil
}

// renameFeatureGrant replaces old with new in the approved feature grants,
// once: when new is already granted the old entry is only removed.
func renameFeatureGrant(ctx context.Context, tx pgx.Tx, old, new string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE gateway_entitlement_base_approval SET feature_grants=CASE WHEN $2=ANY(feature_grants) THEN array_remove(feature_grants,$1) ELSE array_replace(feature_grants,$1,$2) END WHERE $1=ANY(feature_grants)`, old, new)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// unsupportedFeatureOverrideError refuses a stored override the snapshot
// loader cannot apply. For a flag renamed it names the new id and
// the fix: a pre-rename replica wrote it after this replica booted, and the
// next boot of any replica of this release, or `gateway migrate`, moves it.
func unsupportedFeatureOverrideError(id string) error {
	if renamed, ok := config.RetiredFeatureID(id); ok {
		return fmt.Errorf("persisted feature override %q was renamed to %q (written by a replica from before the rename during the rollout); restart one replica of this release or run gateway migrate with it, either of which renames it", id, renamed)
	}
	return fmt.Errorf("unsupported persisted feature override %q", id)
}

// RenamedFeatureID is one retired flag id the boot pass moved.
type RenamedFeatureID struct {
	Old, New string
	// Override: a stored override moved or was dropped; Grant: the
	// entitlement base approval's feature_grants named the old id.
	Override, Grant bool
	// Discarded is the value of the override that lost a collision (both
	// ids had one; the older updated_at loses), nil without a collision.
	Discarded *bool
	// Kept names the id whose row won the collision ("old" or "new").
	Kept string
}

// renameRetiredFeatureIDs is the boot pass of OpenConfigured and
// MigrateConfigured (never of the read-only OpenVerifiedSchema), after the
// schema is current; migrations 195 and 196 did the first pass. During a
// rolling upgrade a pre-rename replica can still write an override under an
// old id after those migrations ran; without this pass every new replica
// would then refuse to boot on it.
//
//   - A clean database is never written: a read-only query looks for the
//     old ids first.
//   - Collision rule: when both ids have an override, the one with the
//     greater updated_at is kept, so the operator's latest change survives
//     (a late pre-rename write is newer than the row under the new id). Migration
//     195 kept the new id instead; it ran before any pre-rename write could follow
//     it, so the two rules only differ for the late writes this pass exists
//     for.
//   - Lock order is the one of a grant-checked SetFeatureOverride (control
//     state, then the entitlement lock, then grants, then overrides), so the
//     two cannot deadlock. Each rename bumps the control version (running
//     replicas refresh) and writes a gateway_control_audit row, actor system.
//
// Remove this pass once upgrades from builds before the rename are no
// longer supported.
func (s *Store) renameRetiredFeatureIDs(ctx context.Context) ([]RenamedFeatureID, error) {
	pairs := config.RetiredFeatureIDs()
	olds := make([]string, 0, len(pairs))
	for old := range pairs {
		olds = append(olds, old)
	}
	sort.Strings(olds)
	var pending bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_feature_overrides WHERE id=ANY($1)) OR EXISTS(SELECT 1 FROM gateway_entitlement_base_approval WHERE feature_grants && $1)`, olds).Scan(&pending); err != nil || !pending {
		return nil, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// A boot step, bounded by migration_timeout (ctx) like the schema step:
	// the pool's session ceilings are for request traffic, and its derived
	// lock_timeout would fail the boot with 55P03 while a console write
	// holds the control row.
	if err := relaxStatementTimeout(ctx, tx); err != nil {
		return nil, err
	}
	if err := entitlementLock(ctx, tx); err != nil {
		return nil, err
	}
	var version int64
	if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&version); err != nil {
		return nil, err
	}
	var renamed []RenamedFeatureID
	for _, old := range olds {
		r := RenamedFeatureID{Old: old, New: pairs[old]}
		if r.Grant, err = renameFeatureGrant(ctx, tx, old, r.New); err != nil {
			return nil, err
		}
		if err := renameFeatureOverrideNewerWins(ctx, tx, &r); err != nil {
			return nil, err
		}
		if r.Override || r.Grant {
			renamed = append(renamed, r)
		}
	}
	if len(renamed) == 0 {
		return nil, nil
	}
	version++
	if _, err := tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return nil, err
	}
	for _, r := range renamed {
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('feature.rename',$1,'system','startup.feature_rename',$2)`, r.Old+"->"+r.New, version); err != nil {
			return nil, err
		}
	}
	return renamed, tx.Commit(ctx)
}

// renameFeatureOverrideNewerWins moves the override under r.Old to r.New;
// when both exist the row with the greater updated_at is kept.
func renameFeatureOverrideNewerWins(ctx context.Context, tx pgx.Tx, r *RenamedFeatureID) error {
	type row struct {
		enabled bool
		at      time.Time
	}
	read := func(id string) (*row, error) {
		var v row
		err := tx.QueryRow(ctx, `SELECT enabled,updated_at FROM gateway_feature_overrides WHERE id=$1 FOR UPDATE`, id).Scan(&v.enabled, &v.at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return &v, err
	}
	oldRow, err := read(r.Old)
	if err != nil || oldRow == nil {
		return err
	}
	r.Override = true
	newRow, err := read(r.New)
	if err != nil {
		return err
	}
	if newRow != nil && !oldRow.at.After(newRow.at) {
		r.Kept, r.Discarded = "new", &oldRow.enabled
		_, err = tx.Exec(ctx, `DELETE FROM gateway_feature_overrides WHERE id=$1`, r.Old)
		return err
	}
	if newRow != nil {
		r.Kept, r.Discarded = "old", &newRow.enabled
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_feature_overrides WHERE id=$1`, r.New); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE gateway_feature_overrides SET id=$2 WHERE id=$1`, r.Old, r.New)
	return err
}
