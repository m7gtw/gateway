package store

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"
)

func TestManagedKeyUpdatedAtMigrationPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	team, err := s.CreateTeam(ctx, "Key update history", "key-update-team")
	if err != nil {
		t.Fatal(err)
	}

	const legacyID = "vk_before_update_time"
	created := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	legacyDigest := sha256.Sum256([]byte(legacyID))
	// Write a key in the previous schema with its original creation time.
	if _, err := s.pool.Exec(ctx, `ALTER TABLE gateway_managed_keys DROP COLUMN updated_at;
DELETE FROM gateway_schema_migrations WHERE version=460`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO gateway_managed_keys
(id, alias, kind, principal, team_id, secret_sha256, allowed_models, scopes, created_at)
VALUES ($1, 'Legacy', 'virtual', 'synthetic', $2, $3, ARRAY['model'], ARRAY['route:chat'], $4)`, legacyID, team.ID, legacyDigest[:], created); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if err := s.migrate(ctx); err != nil {
			t.Fatalf("migration run %d: %v", run, err)
		}
		keys, err := s.ListManagedKeysInScope(ctx, []string{team.ID})
		if err != nil || len(keys) != 1 || keys[0].ID != legacyID || !keys[0].CreatedAt.Equal(created) || keys[0].UpdatedAt != nil {
			t.Fatalf("run %d changed the legacy key: %+v (%v)", run, keys, err)
		}
	}

	const freshID = "vk_with_update_time"
	freshDigest := sha256.Sum256([]byte(freshID))
	fresh, err := s.CreateManagedKeyResolved(ctx, ManagedKey{
		ID: freshID, Alias: "Fresh", Kind: "virtual", Principal: "synthetic", Team: team.ID,
		AllowedModels: []string{"model"}, Scopes: []string{"route:chat"}, CreatedAt: created,
	}, freshDigest[:], "fresh-key", 0, "", nil, false, "")
	if err != nil || fresh.UpdatedAt == nil || !fresh.UpdatedAt.Equal(fresh.CreatedAt) || !fresh.CreatedAt.Equal(created) {
		t.Fatalf("creation timestamps: created=%v updated=%v (%v)", fresh.CreatedAt, fresh.UpdatedAt, err)
	}

	for _, order := range []string{"asc", "desc"} {
		page, err := s.ListManagedKeyInventory(ctx, InventoryFilter{Limit: 10, Sort: "updated_at", Order: order}, []string{team.ID})
		if err != nil || len(page.Items) != 2 || page.Items[0].ID != freshID || page.Items[1].ID != legacyID || page.Items[1].UpdatedAt != nil {
			t.Fatalf("sort %s should put the unknown update last: %+v (%v)", order, page.Items, err)
		}
	}

	same, err := s.SetManagedKeyCacheOnly(ctx, legacyID, false, 0, "unchanged-setting", "")
	if err != nil || same.UpdatedAt != nil {
		t.Fatalf("same setting recorded an update: %v (%v)", same.UpdatedAt, err)
	}
	if _, err := s.SetManagedKeyCacheOnly(ctx, legacyID, true, 0, "stale-setting", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale setting returned %v, want conflict", err)
	}
	detailFilter := IdentityDetailRead{Kind: "keys", ID: legacyID, From: created, To: created.AddDate(0, 0, 1)}
	detail, err := s.IdentityDetail(ctx, detailFilter)
	if err != nil || detail.Key == nil || detail.Key.UpdatedAt != nil {
		t.Fatalf("rejected write changed the key detail: %+v (%v)", detail.Key, err)
	}

	var before, after time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	changed, err := s.SetManagedKeyCacheOnly(ctx, legacyID, true, same.CacheOnlyVersion, "changed-setting", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if changed.UpdatedAt == nil || changed.UpdatedAt.Before(before) || changed.UpdatedAt.After(after) {
		t.Fatalf("changed setting recorded %v, want database time between %v and %v", changed.UpdatedAt, before, after)
	}
	detail, err = s.IdentityDetail(ctx, detailFilter)
	if err != nil || detail.Key == nil || detail.Key.UpdatedAt == nil || !detail.Key.UpdatedAt.Equal(*changed.UpdatedAt) {
		t.Fatalf("detail did not return the recorded update: %+v (%v)", detail.Key, err)
	}
}
