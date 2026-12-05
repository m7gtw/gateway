package gateway

import "testing"

func TestIdentityInventorySortHTTPClosedEnum(t *testing.T) {
	for _, kind := range []string{"keys", "teams", "users"} {
		for _, query := range []string{"sort=name&sort=id", "order=asc&order=desc", "sort=name%20desc", "order=ASC", "sort=principal", "sort=created_at%3Bdrop", "order=%00"} {
			if _, err := parseInventoryQuery(query, kind); err == nil {
				t.Fatalf("%s accepted %q", kind, query)
			}
		}
		for _, sort := range []string{"created_at", "name", "id"} {
			for _, order := range []string{"asc", "desc"} {
				f, err := parseInventoryQuery("sort="+sort+"&order="+order, kind)
				if err != nil || f.Sort != sort || f.Order != order {
					t.Fatalf("%s inverse %s/%s: %+v %v", kind, sort, order, f, err)
				}
			}
		}
	}
}
