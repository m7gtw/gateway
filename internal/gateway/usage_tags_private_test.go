package gateway

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestUsageTagTaxonomyPrivateCloneAndControlRefreshPostgres(t *testing.T) {
	f := newRotationFixture(t)
	f.server.base.UsageTags = config.UsageTagPolicy{AllowedValues: map[string][]string{"private-taxonomy": {"private-enum-value"}}}
	before, err := config.UsageTagPolicyFingerprint(f.server.base.UsageTags)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.server.config.Store(f.server.base)
		if err = f.server.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := f.server.config.Load()
		if !reflect.DeepEqual(got.UsageTags, f.server.base.UsageTags) {
			t.Fatal("control refresh lost private tag policy")
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "private-taxonomy") || strings.Contains(string(raw), "private-enum-value") {
			t.Fatal("global config JSON leaked taxonomy")
		}
		copy, err := cloneConfig(got)
		if err != nil {
			t.Fatal(err)
		}
		copy.UsageTags.AllowedValues["private-taxonomy"][0] = "changed"
		fingerprint, err := config.UsageTagPolicyFingerprint(got.UsageTags)
		if err != nil || fingerprint != before {
			t.Fatal("editing clone changed live taxonomy")
		}
	}
}
