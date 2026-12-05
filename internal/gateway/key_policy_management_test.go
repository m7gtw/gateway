package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestKeyPolicyManagementExpiryIntentAndStrictBounds(t *testing.T) {
	for _, raw := range []string{`{}`, `{"expires_at":null}`, `{"expires_in":null}`} {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal([]byte(raw), &fields)
		at, relative, err := decodeKeyExpiry(fields)
		if err != nil || at != nil || relative != "" {
			t.Fatalf("Never lost for %s", raw)
		}
	}
	for _, raw := range []string{`{"expires_at":null,"expires_in":null}`, `{"expires_at":""}`, `{"expires_in":""}`, `{"expires_at":true}`, `{"expires_in":12}`, `{"expires_in":"0s"}`, `{"expires_in":"01d"}`, `{"expires_in":"1.5h"}`, `{"expires_in":"99999999999999999w"}`, `{"expires_at":"0001-01-01T00:00:00Z"}`, `{"expires_at":"2030-02-29T00:00:00Z"}`, `{"expires_at":"2030-01-01T00:00:00"}`} {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal([]byte(raw), &fields)
		if _, _, err := decodeKeyExpiry(fields); err == nil {
			t.Fatalf("ambiguous expiry accepted: %s", raw)
		}
	}
	for _, value := range []string{"1s", "30m", "24h", "90d", "2w"} {
		raw, _ := json.Marshal(value)
		at, relative, err := decodeKeyExpiry(map[string]json.RawMessage{"expires_in": raw})
		if err != nil || at != nil || relative != value {
			t.Fatal("relative expiry was prematurely resolved", value)
		}
	}
	raw := json.RawMessage(`"2032-02-29T01:02:03.123456789+01:00"`)
	at, relative, err := decodeKeyExpiry(map[string]json.RawMessage{"expires_at": raw})
	if err != nil || relative != "" || at == nil || at.Nanosecond() != 123456789 || at.Location() != time.UTC {
		t.Fatal("absolute precision/timezone lost")
	}
}
func TestKeyPolicyManagementV24NegotiationAndLegacyPolicyProjection(t *testing.T) {
	s, cookie := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["boot_settings_view"] = true })
	for _, version := range []int{23, 24} {
		path := "/api/v1/admin/config?parameter_catalog_version=" + map[int]string{23: "23", 24: "24"}[version]
		res := adminGet(s, path, cookie)
		if res.Code != 200 {
			t.Fatalf("metadata%d=%d", version, res.Code)
		}
		var got struct {
			Infrastructure struct {
				Catalog json.RawMessage `json:"parameter_catalog"`
			} `json:"infrastructure"`
		}
		if json.Unmarshal(res.Body.Bytes(), &got) != nil {
			t.Fatal("config JSON")
		}
		expected := config.ParameterDefinitionsV23()
		if version == 24 {
			expected = config.ParameterDefinitionsV24()
		}
		wire, _ := json.Marshal(expected)
		if string(got.Infrastructure.Catalog) != string(wire) {
			t.Fatalf("metadata%d wire differs", version)
		}
		if strings.Contains(res.Body.String(), "confirmation_nonce") || strings.Contains(res.Body.String(), "secret_sha256") {
			t.Fatal("private lifecycle material escaped config")
		}
	}
	if r := adminGet(s, "/api/v1/admin/config?parameter_catalog_version=28", cookie); r.Code != 400 {
		t.Fatal("future metadata accepted")
	}
	if r := adminGet(s, "/api/v1/admin/config?parameter_catalog_version=24", ""); r.Code != 401 {
		t.Fatal("metadata before authentication")
	}
}
func TestKeyPolicyManagementNarrowCatalogDeferral(t *testing.T) {
	c := config.EnterpriseCatalog{Version: 1, Features: map[string][]string{"scheduled_key_rotation": {"keys:manage"}, "key_metadata_tags": {"keys:manage"}, "key_policies": {"features:manage"}, "unrelated": {"keys:manage"}}}
	for _, path := range []string{"POST /api/admin/keys", "POST /api/admin/keys/{id}/rotate", "PUT /api/admin/keys/{id}/tags"} {
		got := keyFieldScopedCatalog(c, path)
		if _, ok := got.Features["unrelated"]; !ok {
			t.Fatal("unrelated license dropped")
		}
		if _, ok := got.Features["key_metadata_tags"]; ok {
			t.Fatal("body-sensitive feature remained generic")
		}
	}
	if len(keyFieldScopedCatalog(c, "PUT /api/admin/features/{id}").Features) != len(c.Features) {
		t.Fatal("deferral escaped key routes")
	}
}
