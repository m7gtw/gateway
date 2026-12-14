package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// The defaults, the bounds of every setting and the whole-policy rule.
func TestArtifactsDefaultsAndBounds(t *testing.T) {
	base := ArtifactsConfig{}.Base()
	if base.PublicLinks || base.MaxContentBytes != 3<<20 || base.MaxTitleChars != 200 || base.MaxPerUser != 200 || base.MaxInvites != 100 || base.MaxAudience != "organization" || base.CallsPerMinute != 60 || base.PublicViewsPerMinute != 60 || base.MaxConcurrentLargePublishes != 4 || base.MaxLargePublishesPerKey != 2 {
		t.Fatalf("defaults: %+v", base)
	}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	zero := 0
	for _, bad := range []ArtifactsConfig{{MaxContentBytes: 1023}, {MaxContentBytes: 10<<20 + 1}, {MaxTitleChars: 1001}, {MaxPerUser: 100001}, {MaxInvites: func() *int { n := 1001; return &n }()},
		{MaxAudience: "everyone"}, {CallsPerMinute: 10001}, {PublicViewsPerMinute: 100001}, {MaxConcurrentLargePublishes: 65}, {MaxLargePublishesPerKey: 33}, {AudienceCaps: ArtifactAudienceCaps{Teams: map[string]string{"t": "gateway"}}},
		{Storage: ArtifactStorage{Location: "disk"}}, {Storage: ArtifactStorage{Location: "object_store", ObjectStore: ArtifactObjectStore{Engine: "s3", Bucket: "pages-bucket"}}},
		{Storage: ArtifactStorage{ObjectStore: ArtifactObjectStore{Engine: "s3"}}}, {Storage: ArtifactStorage{Location: "object_store", ObjectStore: ArtifactObjectStore{Engine: "gcs", Bucket: "pages-bucket", Endpoint: "http://storage.example.com"}}}} {
		if bad.Validate() == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if (ArtifactsConfig{MaxInvites: &zero}).Validate() != nil || (ArtifactsConfig{MaxInvites: &zero}).Base().MaxInvites != 0 {
		t.Fatal("max_invites 0 is a value, not the default")
	}
	for _, good := range []ArtifactStorage{{Location: "object_store", ObjectStore: ArtifactObjectStore{Engine: "s3", Bucket: "pages-bucket", Region: "eu-west-1", Endpoint: "http://127.0.0.1:9000", AllowInsecureHTTP: true}},
		{Location: "object_store", ObjectStore: ArtifactObjectStore{Engine: "gcs", Bucket: "pages-bucket"}},
		{Location: "object_store", ObjectStore: ArtifactObjectStore{Engine: "azure_blob", AccountURL: "https://acct.blob.core.windows.net", Container: "pages"}}} {
		if err := (ArtifactsConfig{Storage: good}).Validate(); err != nil {
			t.Fatal(good.ObjectStore.Engine, err)
		}
	}
	// A policy is whole: a missing or null setting is refused.
	var p ArtifactsPolicy
	if err := json.Unmarshal([]byte(`{"public_links":false}`), &p); err == nil || !strings.Contains(err.Error(), "every setting") {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(base)
	if err := json.Unmarshal([]byte(strings.Replace(string(raw), `"max_per_user":200`, `"max_per_user":null`, 1)), &p); err == nil {
		t.Fatal("a null setting was accepted")
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.Validate() != nil {
		t.Fatal(err)
	}
}

// The cap of a page is the narrowest of max_audience, its organization's and
// its team's caps, and organization while public links are off.
func TestArtifactsCap(t *testing.T) {
	p := ArtifactsConfig{}.Base()
	if p.Cap("org", "team") != "organization" {
		t.Fatal(p.Cap("org", "team"))
	}
	p.MaxAudience = "public"
	if p.Cap("org", "team") != "organization" {
		t.Fatal("public without public_links")
	}
	p.PublicLinks = true
	if p.Cap("org", "team") != "public" {
		t.Fatal("public links on")
	}
	p.AudienceCaps.Organizations["org"] = "team"
	p.AudienceCaps.Teams["team"] = "users"
	if p.Cap("org", "team") != "users" || p.Cap("org", "other") != "team" || p.Cap("other", "other") != "public" || p.Cap("", "") != "public" {
		t.Fatal(p.Cap("org", "team"), p.Cap("org", "other"))
	}
}

// The flag needs the ingress, named users and ownership, and the gateway's
// own server may then be a guardrail target.
func TestArtifactsRequires(t *testing.T) {
	c := &Config{Features: map[string]bool{"artifacts": true}}
	if err := c.validateArtifacts(); err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatal(err)
	}
	for _, f := range []string{"mcp_ingress", "console_users", "identity_ownership"} {
		c.Features[f] = true
	}
	if err := c.validateArtifacts(); err != nil {
		t.Fatal(err)
	}
	if !c.GuardrailTargets(nil)["mcp:"+GatewayMCPServerID] {
		t.Fatal("mcp:m7gtw is not a guardrail target with artifacts on")
	}
	c.Features["artifacts"] = false
	if c.GuardrailTargets(nil)["mcp:"+GatewayMCPServerID] {
		t.Fatal("mcp:m7gtw is a guardrail target with the flag off")
	}
}

// One key holds at most max_large_publishes_per_key of the large-publish
// slots, and never more than half of them, rounded up.
func TestArtifactsLargePublishesPerKey(t *testing.T) {
	for _, tc := range []struct{ all, perKey, want int }{{4, 2, 2}, {4, 3, 2}, {2, 2, 1}, {1, 2, 1}, {5, 32, 3}, {64, 32, 32}, {64, 1, 1}} {
		if got := (ArtifactsPolicy{MaxConcurrentLargePublishes: tc.all, MaxLargePublishesPerKey: tc.perKey}).LargePublishesPerKey(); got != tc.want {
			t.Errorf("%d slots, %d per key: %d", tc.all, tc.perKey, got)
		}
	}
}
