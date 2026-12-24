package store

import (
	"context"
	"reflect"
	"testing"
)

func TestIdentityInventorySortRejectsSQLAndInvalidDirectionBeforeDatabase(t *testing.T) {
	for _, f := range []InventoryFilter{
		{Limit: 1, Sort: "name desc;drop table gateway_teams"},
		{Limit: 1, Sort: "alias"},
		{Limit: 1, Sort: "NAME"},
		{Limit: 1, Sort: "updated_at"},
		{Limit: 1, Order: "ASC"},
		{Limit: 1, Order: "asc nulls first"},
	} {
		if _, err := (*Store)(nil).ListTeamInventory(context.Background(), f, nil); err != ErrInventoryFilter {
			t.Fatalf("invalid sort reached database: %+v: %v", f, err)
		}
	}
}

func TestIdentityInventorySortPostgresUsesWholeAuthorizedSetAndStableTies(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_teams(id,name,source,created_at) VALUES
	('team_a','Zulu','console','2025-01-02'),
	('team_b','Alpha','console','2025-01-01'),
	('team_c','Alpha','console','2025-01-01'),
	('team_foreign','AAA foreign','console','2025-01-03')`)
	if err != nil {
		t.Fatal(err)
	}
	scope := []string{"team_a", "team_b", "team_c"}
	for _, tc := range []struct {
		sort, order string
		want        []string
	}{
		{"name", "asc", []string{"team_b", "team_c", "team_a"}},
		{"name", "desc", []string{"team_a", "team_c", "team_b"}},
		{"id", "asc", []string{"team_a", "team_b", "team_c"}},
		{"created_at", "asc", []string{"team_b", "team_c", "team_a"}},
		{"", "", []string{"team_a", "team_c", "team_b"}},
	} {
		var got []string
		for offset := range 3 {
			page, err := s.ListTeamInventory(ctx, InventoryFilter{Limit: 1, Offset: offset, Sort: tc.sort, Order: tc.order}, scope)
			if err != nil || len(page.Items) != 1 || page.Total != 3 || page.Truncated != (offset < 2) {
				t.Fatalf("%s/%s offset %d: %+v %v", tc.sort, tc.order, offset, page, err)
			}
			got = append(got, page.Items[0].ID)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s/%s: %v != %v", tc.sort, tc.order, got, tc.want)
		}
	}
	// The name field maps to alias for keys, and never substitutes a principal.
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_managed_keys(id,alias,kind,principal,team_id,secret_sha256,allowed_models,scopes)
	VALUES ('key_a','Zulu','virtual','AAA','team_a',decode(repeat('ab',32),'hex'),ARRAY['chat'],ARRAY['route:chat']),
	('key_b','Alpha','virtual','ZZZ','team_a',decode(repeat('cd',32),'hex'),ARRAY['chat'],ARRAY['route:chat'])`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := s.ListManagedKeyInventory(ctx, InventoryFilter{Limit: 1, Sort: "name", Order: "asc"}, scope)
	if err != nil || len(keys.Items) != 1 || keys.Items[0].ID != "key_b" {
		t.Fatalf("key alias sort: %+v %v", keys, err)
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_console_users(id,name,role,token_sha256)
	VALUES ('usr_sort_a','Zulu','viewer',decode(repeat('ef',32),'hex')),
	('usr_sort_b','Alpha','viewer',decode(repeat('aa',32),'hex'))`)
	if err != nil {
		t.Fatal(err)
	}
	users, err := s.ListConsoleUserInventory(ctx, InventoryFilter{Limit: 1, Sort: "name", Order: "asc"})
	if err != nil || len(users.Items) != 1 || users.Items[0].ID != "usr_sort_b" {
		t.Fatalf("user name sort: %+v %v", users, err)
	}
}
