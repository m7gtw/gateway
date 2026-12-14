package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Artifacts (flag artifacts, Enterprise, operator control): pages that
// agents publish through the gateway's own MCP tools (server m7gtw), which
// the gateway stores, serves in a sandboxed viewer and shares by visibility
// inside an organization. The YAML block `artifacts` is the base of a
// runtime policy the API and the console replace as a whole, from the next
// request; artifacts.storage is read at start only, because it names the
// egress endpoint and credential source of an object store.

// Audiences, from the narrowest: none (the owner alone), users (invited
// console users), team, organization and public (a link anyone can open).
const (
	ArtifactAudienceNone         = "none"
	ArtifactAudienceUsers        = "users"
	ArtifactAudienceTeam         = "team"
	ArtifactAudienceOrganization = "organization"
	ArtifactAudiencePublic       = "public"
)

// artifactAudiences are the audiences in order, narrowest first.
var artifactAudiences = []string{ArtifactAudienceNone, ArtifactAudienceUsers, ArtifactAudienceTeam, ArtifactAudienceOrganization, ArtifactAudiencePublic}

// ArtifactAudienceRank is an audience's place in the order, -1 for none
// known.
func ArtifactAudienceRank(audience string) int { return slices.Index(artifactAudiences, audience) }

// Where artifact content is kept: in the database, or in an object store.
const (
	ArtifactStorageDatabase    = "database"
	ArtifactStorageObjectStore = "object_store"
)

// Bounds and defaults of the artifacts settings.
const (
	ArtifactsDefaultMaxContentBytes      = 3 << 20
	ArtifactsMinMaxContentBytes          = 1 << 10
	ArtifactsMaxMaxContentBytes          = 10 << 20
	ArtifactsDefaultMaxTitleChars        = 200
	ArtifactsMaxMaxTitleChars            = 1000
	ArtifactsDefaultMaxPerUser           = 200
	ArtifactsMaxMaxPerUser               = 100000
	ArtifactsDefaultMaxInvites           = 100
	ArtifactsMaxMaxInvites               = 1000
	ArtifactsDefaultCallsPerMinute       = 60
	ArtifactsMaxCallsPerMinute           = 10000
	ArtifactsDefaultPublicViewsPerMinute = 60
	ArtifactsMaxPublicViewsPerMinute     = 100000
	// A publish message past 72 KiB is held in memory while it is read and
	// decoded: at most this many at once in one process.
	ArtifactsDefaultMaxConcurrentLargePublishes = 4
	ArtifactsMaxMaxConcurrentLargePublishes     = 64
	// One key holds at most this many of those slots at once, and never more
	// than half of them, rounded up (ArtifactsPolicy.LargePublishesPerKey).
	ArtifactsDefaultMaxLargePublishesPerKey = 2
	ArtifactsMaxMaxLargePublishesPerKey     = 32
	// ArtifactsMaxCaps bounds the entries of each audience_caps map.
	ArtifactsMaxCaps = 1000
)

var artifactCapID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// ArtifactsConfig is the YAML block. Zero fields take the defaults.
type ArtifactsConfig struct {
	// PublicLinks allows the public visibility: a link anyone can open
	// without signing in. Off, no page can be made public and existing
	// public links stop opening.
	PublicLinks bool `yaml:"public_links" json:"public_links,omitempty"`
	// MaxContentBytes bounds the UTF-8 bytes of one page's content.
	MaxContentBytes int `yaml:"max_content_bytes" json:"max_content_bytes,omitempty"`
	// MaxTitleChars bounds a title, in characters.
	MaxTitleChars int `yaml:"max_title_chars" json:"max_title_chars,omitempty"`
	// MaxPerUser bounds the pages one console user owns.
	MaxPerUser int `yaml:"max_per_user" json:"max_per_user,omitempty"`
	// MaxInvites bounds the users one page is shared with.
	MaxInvites *int `yaml:"max_invites" json:"max_invites,omitempty"`
	// MaxAudience is the widest audience any page may have.
	MaxAudience string `yaml:"max_audience" json:"max_audience,omitempty"`
	// AudienceCaps narrows the widest audience per organization and team.
	AudienceCaps ArtifactAudienceCaps `yaml:"audience_caps" json:"audience_caps,omitempty"`
	// CallsPerMinute bounds the artifact tool calls of one key, on every
	// replica together, on top of the key's own limits.
	CallsPerMinute int `yaml:"calls_per_minute" json:"calls_per_minute,omitempty"`
	// PublicViewsPerMinute bounds the views of public links from one
	// client address (an IPv6 client by its /64), on each replica.
	PublicViewsPerMinute int `yaml:"public_views_per_minute" json:"public_views_per_minute,omitempty"`
	// MaxConcurrentLargePublishes bounds the artifact_publish messages past
	// 72 KiB that one process reads at once; one more waits briefly, then is
	// refused.
	MaxConcurrentLargePublishes int `yaml:"max_concurrent_large_publishes" json:"max_concurrent_large_publishes,omitempty"`
	// MaxLargePublishesPerKey bounds those messages one key has in flight on
	// one process, so one key cannot take every slot.
	MaxLargePublishesPerKey int `yaml:"max_large_publishes_per_key" json:"max_large_publishes_per_key,omitempty"`
	// Storage is where content is kept; read at start.
	Storage ArtifactStorage `yaml:"storage" json:"storage"`
	// override is the runtime policy, nil while the YAML is in force. It is
	// not serialized: the configuration copy carries it over by hand.
	override *ArtifactsPolicy
}

// ArtifactAudienceCaps maps organization and team IDs to the widest
// audience a page of theirs may have.
type ArtifactAudienceCaps struct {
	Organizations map[string]string `yaml:"organizations" json:"organizations"`
	Teams         map[string]string `yaml:"teams" json:"teams"`
}

func (a ArtifactAudienceCaps) clone() ArtifactAudienceCaps {
	return ArtifactAudienceCaps{Organizations: maps.Clone(a.Organizations), Teams: maps.Clone(a.Teams)}
}

// ArtifactStorage is where page content is kept: the database (the
// default), or an object store the gateway reads and writes itself, with
// the bucket private.
type ArtifactStorage struct {
	Location    string              `yaml:"location" json:"location,omitempty"`
	ObjectStore ArtifactObjectStore `yaml:"object_store" json:"object_store"`
}

// ArtifactObjectStore names the bucket or container and how the gateway
// authenticates to it; credentials come from the environment, never from
// this block.
type ArtifactObjectStore struct {
	// Engine is s3 (or an S3-compatible store with endpoint), gcs or
	// azure_blob.
	Engine            string `yaml:"engine" json:"engine,omitempty"`
	Bucket            string `yaml:"bucket" json:"bucket,omitempty"`
	Region            string `yaml:"region" json:"region,omitempty"`
	Prefix            string `yaml:"prefix" json:"prefix,omitempty"`
	Credential        string `yaml:"credential" json:"credential,omitempty"`
	Profile           string `yaml:"profile" json:"profile,omitempty"`
	AccountURL        string `yaml:"account_url" json:"account_url,omitempty"`
	Container         string `yaml:"container" json:"container,omitempty"`
	Endpoint          string `yaml:"endpoint" json:"endpoint,omitempty"`
	AllowInsecureHTTP bool   `yaml:"allow_insecure_http" json:"allow_insecure_http,omitempty"`
}

// EffectiveLocation is database unless the block names the object store.
func (s ArtifactStorage) EffectiveLocation() string {
	return orText(s.Location, ArtifactStorageDatabase)
}

// ArtifactsPolicy is the runtime half: what the API and the console
// replace as a whole.
type ArtifactsPolicy struct {
	PublicLinks          bool                 `json:"public_links"`
	MaxContentBytes      int                  `json:"max_content_bytes"`
	MaxTitleChars        int                  `json:"max_title_chars"`
	MaxPerUser           int                  `json:"max_per_user"`
	MaxInvites           int                  `json:"max_invites"`
	MaxAudience          string               `json:"max_audience"`
	AudienceCaps         ArtifactAudienceCaps `json:"audience_caps"`
	CallsPerMinute       int                  `json:"calls_per_minute"`
	PublicViewsPerMinute int                  `json:"public_views_per_minute"`
	// MaxConcurrentLargePublishes is artifacts.max_concurrent_large_publishes.
	MaxConcurrentLargePublishes int `json:"max_concurrent_large_publishes"`
	// MaxLargePublishesPerKey is artifacts.max_large_publishes_per_key.
	MaxLargePublishesPerKey int `json:"max_large_publishes_per_key"`
}

// LargePublishesPerKey is how many of the large-publish slots one key may
// hold at once: max_large_publishes_per_key, and never more than half of
// max_concurrent_large_publishes rounded up, so a key alone never takes
// every slot while there are two or more.
func (p ArtifactsPolicy) LargePublishesPerKey() int {
	return max(1, min(p.MaxLargePublishesPerKey, (p.MaxConcurrentLargePublishes+1)/2))
}

var artifactsPolicyFields = []string{"public_links", "max_content_bytes", "max_title_chars", "max_per_user", "max_invites", "max_audience", "audience_caps", "calls_per_minute", "public_views_per_minute", "max_concurrent_large_publishes", "max_large_publishes_per_key"}

// UnmarshalJSON accepts exactly the settings, each once and none null: an
// override is a whole policy, never a partial patch.
func (p *ArtifactsPolicy) UnmarshalJSON(raw []byte) error {
	fields, err := realtimeObject(raw)
	if err != nil {
		return errors.New("artifacts must be one JSON object")
	}
	for name, value := range fields {
		if !slices.Contains(artifactsPolicyFields, name) {
			return fmt.Errorf("unknown artifacts setting %q", name)
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("artifacts.%s must not be null", name)
		}
	}
	if len(fields) != len(artifactsPolicyFields) {
		return errors.New("artifacts requires every setting")
	}
	type plain ArtifactsPolicy
	var v plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return errors.New("artifacts settings have the wrong types")
	}
	*p = ArtifactsPolicy(v)
	if p.AudienceCaps.Organizations == nil {
		p.AudienceCaps.Organizations = map[string]string{}
	}
	if p.AudienceCaps.Teams == nil {
		p.AudienceCaps.Teams = map[string]string{}
	}
	return nil
}

// Validate checks a whole policy: every setting explicit and in bounds.
func (p ArtifactsPolicy) Validate() error {
	invites := p.MaxInvites
	return ArtifactsConfig{PublicLinks: p.PublicLinks, MaxContentBytes: p.MaxContentBytes, MaxTitleChars: p.MaxTitleChars, MaxPerUser: p.MaxPerUser, MaxInvites: &invites,
		MaxAudience: p.MaxAudience, AudienceCaps: p.AudienceCaps, CallsPerMinute: p.CallsPerMinute, PublicViewsPerMinute: p.PublicViewsPerMinute, MaxConcurrentLargePublishes: p.MaxConcurrentLargePublishes,
		MaxLargePublishesPerKey: p.MaxLargePublishesPerKey}.validate(true)
}

// Cap is the widest audience a page of the organization and team may have
// now: the narrowest of max_audience, the organization's and the team's
// caps, and organization while public links are off.
func (p ArtifactsPolicy) Cap(organization, team string) string {
	widest := ArtifactAudienceRank(p.MaxAudience)
	if !p.PublicLinks {
		widest = min(widest, ArtifactAudienceRank(ArtifactAudienceOrganization))
	}
	if v, ok := p.AudienceCaps.Organizations[organization]; ok && organization != "" {
		widest = min(widest, ArtifactAudienceRank(v))
	}
	if v, ok := p.AudienceCaps.Teams[team]; ok && team != "" {
		widest = min(widest, ArtifactAudienceRank(v))
	}
	return artifactAudiences[max(widest, 0)]
}

// LinkPolicyID names the parts of a policy that decide which public links
// stand (public_links, max_audience, audience_caps): the same for two
// policies that allow the same links, whatever else they set, and for caps
// spelled as an empty map or left out.
func (p ArtifactsPolicy) LinkPolicyID() string {
	caps := func(m map[string]string) map[string]string {
		if m == nil {
			return map[string]string{}
		}
		return m
	}
	raw, _ := json.Marshal([]any{p.PublicLinks, p.MaxAudience, caps(p.AudienceCaps.Organizations), caps(p.AudienceCaps.Teams)})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Base is the YAML policy with defaults filled.
func (a ArtifactsConfig) Base() ArtifactsPolicy {
	invites := ArtifactsDefaultMaxInvites
	if a.MaxInvites != nil {
		invites = *a.MaxInvites
	}
	caps := a.AudienceCaps.clone()
	if caps.Organizations == nil {
		caps.Organizations = map[string]string{}
	}
	if caps.Teams == nil {
		caps.Teams = map[string]string{}
	}
	return ArtifactsPolicy{PublicLinks: a.PublicLinks, MaxContentBytes: orDefault(a.MaxContentBytes, ArtifactsDefaultMaxContentBytes), MaxTitleChars: orDefault(a.MaxTitleChars, ArtifactsDefaultMaxTitleChars),
		MaxPerUser: orDefault(a.MaxPerUser, ArtifactsDefaultMaxPerUser), MaxInvites: invites, MaxAudience: orText(a.MaxAudience, ArtifactAudienceOrganization), AudienceCaps: caps,
		CallsPerMinute: orDefault(a.CallsPerMinute, ArtifactsDefaultCallsPerMinute), PublicViewsPerMinute: orDefault(a.PublicViewsPerMinute, ArtifactsDefaultPublicViewsPerMinute),
		MaxConcurrentLargePublishes: orDefault(a.MaxConcurrentLargePublishes, ArtifactsDefaultMaxConcurrentLargePublishes),
		MaxLargePublishesPerKey:     orDefault(a.MaxLargePublishesPerKey, ArtifactsDefaultMaxLargePublishesPerKey)}
}

// Effective is the policy in force: the runtime policy, else the YAML
// block with its defaults.
func (a ArtifactsConfig) Effective() ArtifactsPolicy {
	if a.override != nil {
		return a.override.clone()
	}
	return a.Base()
}

func (p ArtifactsPolicy) clone() ArtifactsPolicy {
	p.AudienceCaps = p.AudienceCaps.clone()
	return p
}

// Override is the runtime policy, nil while the YAML is in force.
func (a ArtifactsConfig) Override() *ArtifactsPolicy {
	if a.override == nil {
		return nil
	}
	v := a.override.clone()
	return &v
}

// WithPolicy returns the block with p as its runtime policy, or the YAML
// alone for nil.
func (a ArtifactsConfig) WithPolicy(p *ArtifactsPolicy) (ArtifactsConfig, error) {
	a.override = nil
	if p != nil {
		if err := p.Validate(); err != nil {
			return a, err
		}
		v := p.clone()
		a.override = &v
	}
	return a, nil
}

// Sources names where each setting comes from: console, yaml or default.
// storage is always yaml or default: it is read at start.
func (a ArtifactsConfig) Sources() map[string]string {
	declared := map[string]bool{"public_links": a.PublicLinks, "max_content_bytes": a.MaxContentBytes != 0, "max_title_chars": a.MaxTitleChars != 0, "max_per_user": a.MaxPerUser != 0,
		"max_invites": a.MaxInvites != nil, "max_audience": a.MaxAudience != "", "audience_caps": a.AudienceCaps.Organizations != nil || a.AudienceCaps.Teams != nil,
		"calls_per_minute": a.CallsPerMinute != 0, "public_views_per_minute": a.PublicViewsPerMinute != 0, "max_concurrent_large_publishes": a.MaxConcurrentLargePublishes != 0,
		"max_large_publishes_per_key": a.MaxLargePublishesPerKey != 0}
	out := map[string]string{}
	for _, name := range artifactsPolicyFields {
		switch {
		case a.override != nil:
			out[name] = "console"
		case declared[name]:
			out[name] = "yaml"
		default:
			out[name] = "default"
		}
	}
	out["storage"] = "default"
	if a.Storage.Location != "" {
		out["storage"] = "yaml"
	}
	return out
}

// Validate checks the YAML block, with the flag on or off.
func (a ArtifactsConfig) Validate() error {
	if err := a.validate(false); err != nil {
		return err
	}
	return a.Storage.validate()
}

// validate checks the block; whole requires every setting (a policy).
func (a ArtifactsConfig) validate(whole bool) error {
	invites, invitesSet := 0, a.MaxInvites != nil
	if invitesSet {
		invites = *a.MaxInvites
	}
	for _, v := range []struct {
		name          string
		value         int
		set           bool
		min, max, def int
	}{
		{"max_content_bytes", a.MaxContentBytes, a.MaxContentBytes != 0, ArtifactsMinMaxContentBytes, ArtifactsMaxMaxContentBytes, ArtifactsDefaultMaxContentBytes},
		{"max_title_chars", a.MaxTitleChars, a.MaxTitleChars != 0, 1, ArtifactsMaxMaxTitleChars, ArtifactsDefaultMaxTitleChars},
		{"max_per_user", a.MaxPerUser, a.MaxPerUser != 0, 1, ArtifactsMaxMaxPerUser, ArtifactsDefaultMaxPerUser},
		{"max_invites", invites, invitesSet, 0, ArtifactsMaxMaxInvites, ArtifactsDefaultMaxInvites},
		{"calls_per_minute", a.CallsPerMinute, a.CallsPerMinute != 0, 1, ArtifactsMaxCallsPerMinute, ArtifactsDefaultCallsPerMinute},
		{"public_views_per_minute", a.PublicViewsPerMinute, a.PublicViewsPerMinute != 0, 1, ArtifactsMaxPublicViewsPerMinute, ArtifactsDefaultPublicViewsPerMinute},
		{"max_concurrent_large_publishes", a.MaxConcurrentLargePublishes, a.MaxConcurrentLargePublishes != 0, 1, ArtifactsMaxMaxConcurrentLargePublishes, ArtifactsDefaultMaxConcurrentLargePublishes},
		{"max_large_publishes_per_key", a.MaxLargePublishesPerKey, a.MaxLargePublishesPerKey != 0, 1, ArtifactsMaxMaxLargePublishesPerKey, ArtifactsDefaultMaxLargePublishesPerKey},
	} {
		if (v.set || whole) && (v.value < v.min || v.value > v.max) {
			return fmt.Errorf("artifacts.%s must be %d to %d (default %d)", v.name, v.min, v.max, v.def)
		}
	}
	if (a.MaxAudience != "" || whole) && ArtifactAudienceRank(a.MaxAudience) < 0 {
		return errors.New("artifacts.max_audience must be none, users, team, organization or public")
	}
	for name, caps := range map[string]map[string]string{"organizations": a.AudienceCaps.Organizations, "teams": a.AudienceCaps.Teams} {
		if len(caps) > ArtifactsMaxCaps {
			return fmt.Errorf("artifacts.audience_caps.%s has at most %d entries", name, ArtifactsMaxCaps)
		}
		for id, audience := range caps {
			if !artifactCapID.MatchString(id) || ArtifactAudienceRank(audience) < 0 {
				return fmt.Errorf("artifacts.audience_caps.%s maps an ID to none, users, team, organization or public", name)
			}
		}
	}
	return nil
}

func (s ArtifactStorage) validate() error {
	switch s.EffectiveLocation() {
	case ArtifactStorageDatabase:
		if s.ObjectStore != (ArtifactObjectStore{}) {
			return errors.New("artifacts.storage.object_store applies only with location object_store")
		}
		return nil
	case ArtifactStorageObjectStore:
	default:
		return errors.New("artifacts.storage.location must be database or object_store")
	}
	o := s.ObjectStore
	if !logPrefix.MatchString(o.Prefix) || len(o.Prefix) > 200 || bytes.Contains([]byte(o.Prefix), []byte("..")) || len(o.Prefix) > 0 && o.Prefix[0] == '/' {
		return errors.New("artifacts.storage.object_store.prefix must be a relative path of letters, digits, dot, dash, underscore and slash")
	}
	if o.Endpoint != "" {
		if err := httpsOrLoopback(o.Endpoint, o.AllowInsecureHTTP); err != nil {
			return errors.New("artifacts.storage.object_store.endpoint " + err.Error())
		}
	}
	switch o.Engine {
	case "s3":
		if !bucketName.MatchString(o.Bucket) || !awsRegion.MatchString(o.Region) || o.AccountURL != "" || o.Container != "" {
			return errors.New("artifacts.storage.object_store: s3 needs bucket and region, and takes no account_url or container")
		}
		if o.Credential != "" && !slices.Contains([]string{"auto", "env", "web_identity", "container", "cli"}, o.Credential) {
			return errors.New("artifacts.storage.object_store.credential is not an AWS credential source")
		}
		if o.Profile != "" && !awsProfile.MatchString(o.Profile) {
			return errors.New("artifacts.storage.object_store.profile must be a plain AWS profile name")
		}
	case "gcs":
		if !bucketName.MatchString(o.Bucket) || o.Region != "" || o.Credential != "" || o.Profile != "" || o.AccountURL != "" || o.Container != "" {
			return errors.New("artifacts.storage.object_store: gcs needs bucket and takes no region, credential, profile, account_url or container")
		}
	case "azure_blob":
		if err := httpsOrLoopback(o.AccountURL, o.AllowInsecureHTTP); err != nil || !bucketName.MatchString(o.Container) || o.Bucket != "" || o.Region != "" || o.Profile != "" || o.Endpoint != "" {
			return errors.New("artifacts.storage.object_store: azure_blob needs account_url (https://<account>.blob.core.windows.net) and container, and takes no bucket, region, profile or endpoint")
		}
		if o.Credential != "" && !slices.Contains([]string{"auto", "client_secret", "workload_identity", "managed_identity"}, o.Credential) {
			return errors.New("artifacts.storage.object_store.credential is not an Entra credential source")
		}
	default:
		return errors.New("artifacts.storage.object_store.engine must be s3, gcs or azure_blob")
	}
	return nil
}

// GatewayToolsOn reports whether a flag that serves tools of the gateway's
// own MCP server (management_mcp, artifacts) is on: the reserved server ID
// is then the gateway's.
func (c *Config) GatewayToolsOn() bool {
	return c.Features["management_mcp"] || c.Features["artifacts"]
}

// validateArtifacts checks the flag's dependencies and its block.
func (c *Config) validateArtifacts() error {
	if err := c.Artifacts.Validate(); err != nil {
		return err
	}
	if c.Features["artifacts"] && (!c.Features["mcp_ingress"] || !c.Features["console_users"] || !c.Features["identity_ownership"]) {
		return errors.New("artifacts requires mcp_ingress, console_users and identity_ownership")
	}
	return nil
}
