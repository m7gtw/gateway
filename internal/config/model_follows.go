package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Moving model aliases: a models[] entry with follows is a model
// alias whose canonical model is not named but chosen: the newest
// version of a model family that the operator declared on one provider.
// It is resolved once per validated configuration, never per request and
// never from a remote catalog read on the request path: the candidates are
// the operator's own declared, enabled canonical models, each of whose
// targets is on the follows provider and names one upstream model of the
// family. A catalog update reaches the alias only when it reaches the
// declared models (an onboarded entry is enabled, a new one is declared),
// and every change of resolution is logged and recorded as an operational
// event by the gateway. Everything else is alias_of: access through the
// alias name only, policies and prices of the resolved canonical model,
// requested_model on usage.

// ModelFollows names the family a moving alias follows on one provider.
type ModelFollows struct {
	// Family is the upstream model ID pattern of the family. One "*" marks
	// where the version goes ("gemini-*-flash"); without it the version
	// follows the family after a dash ("claude-sonnet" is "claude-sonnet-*").
	Family string `yaml:"family" json:"family"`
	// Provider is the providers[] ID every target of a candidate uses.
	Provider string `yaml:"provider" json:"provider"`
}

// CloneModelFollows copies a follows declaration.
func CloneModelFollows(f *ModelFollows) *ModelFollows {
	if f == nil {
		return nil
	}
	out := *f
	return &out
}

// FollowCandidate is one declared model considered for a moving alias.
type FollowCandidate struct {
	Model         string `json:"model"`
	UpstreamModel string `json:"upstream_model,omitempty"`
	Version       string `json:"version,omitempty"`
	// Skipped says why a model of the provider is not a candidate; empty
	// for an eligible one.
	Skipped string `json:"skipped,omitempty"`
}

// FollowResolution is what a moving alias serves in one configuration.
type FollowResolution struct {
	Alias    string `json:"alias"`
	Family   string `json:"family"`
	Provider string `json:"provider"`
	// Model is the resolved canonical model; empty when nothing qualifies,
	// and the alias then serves nothing.
	Model         string            `json:"model,omitempty"`
	UpstreamModel string            `json:"upstream_model,omitempty"`
	Version       string            `json:"version,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Candidates    []FollowCandidate `json:"candidates"`
	// Enabled is whether the alias may serve: model_aliases and
	// model_follows on and the alias not disabled. Serving adds that a
	// model resolved, so requests to the alias reach Model now.
	Enabled bool `json:"enabled"`
	Serving bool `json:"serving"`
}

// followFamilyPattern bounds a family: an upstream model ID with at most
// one "*" for the version.
var followFamilyPattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/@+*-]{0,199}$`)

// followVersionPattern is the version part of an upstream model ID: dotted
// or dashed numbers of up to three digits ("4-5", "2.5"), then an optional
// date stamp ("20250929", "2024-07-18"), then an optional revision
// ("-v1:0"). At least the version or the date is present. Words (latest,
// preview, exp, mini) never match, so a moving name is never a candidate
// and a preview never outranks a stable release.
// A date stamp is a real calendar shape (20YY, month 01-12, day 01-31), and
// at most six version numbers are read.
var followVersionPattern = lazyregexp.New(`^([0-9]{1,3}(?:[-._][0-9]{1,3}){0,5})?(?:(?:^|[-._@])(20[0-9]{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12][0-9]|3[01])|20[0-9]{2}-(?:0[1-9]|1[0-2])-(?:0[1-9]|[12][0-9]|3[01])))?(?:[-:@]v([0-9]{1,4})(?::([0-9]{1,4}))?)?$`)

// followStarBoundary: the "*" of a family stands for a whole version, so it
// sits at the start or after a separator, and ends the pattern or precedes
// one ("gpt-4*" would read gpt-45 as version 5).
func followStarBoundary(family string) bool {
	i := strings.Index(family, "*")
	if i < 0 {
		return true
	}
	if i > 0 && !strings.ContainsRune("-._@:/", rune(family[i-1])) {
		return false
	}
	return i == len(family)-1 || strings.ContainsRune("-._@:", rune(family[i+1]))
}

// followVersion is the parsed version of an upstream model in a family.
type followVersion struct {
	raw      string
	numbers  []int
	date     string // YYYYMMDD, or empty
	revision []int
}

func parseFollowVersion(family, upstream string) (followVersion, bool) {
	if !strings.Contains(family, "*") {
		family += "-*"
	}
	prefix, suffix, _ := strings.Cut(family, "*")
	if len(upstream) <= len(prefix)+len(suffix) || !strings.HasPrefix(upstream, prefix) || !strings.HasSuffix(upstream, suffix) {
		return followVersion{}, false
	}
	raw := upstream[len(prefix) : len(upstream)-len(suffix)]
	match := followVersionPattern.FindStringSubmatch(raw)
	if match == nil || match[1] == "" && match[2] == "" {
		return followVersion{}, false
	}
	v := followVersion{raw: raw, date: strings.ReplaceAll(match[2], "-", "")}
	if match[1] != "" {
		for _, part := range strings.FieldsFunc(match[1], func(r rune) bool { return r == '-' || r == '.' || r == '_' }) {
			n, _ := strconv.Atoi(part)
			v.numbers = append(v.numbers, n)
		}
	}
	for _, part := range match[3:] {
		if part != "" {
			n, _ := strconv.Atoi(part)
			v.revision = append(v.revision, n)
		}
	}
	return v, true
}

func compareInts(a, b []int) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return len(a) - len(b)
}

// newer orders versions: version numbers first (4-5 after 4, 5 after
// 4-5-20250929), then the date stamp (a dated snapshot after the undated
// name), then the revision.
func (v followVersion) compare(o followVersion) int {
	if c := compareInts(v.numbers, o.numbers); c != 0 {
		return c
	}
	if c := strings.Compare(v.date, o.date); c != 0 {
		return c
	}
	return compareInts(v.revision, o.revision)
}

// validateModelFollows checks the shape of every follows entry, whatever
// the model_follows flag says. validateModelAliases has already refused
// own targets and policies.
func (c *Config) validateModelFollows() error {
	providers := make(map[string]bool, len(c.Providers))
	for _, p := range c.Providers {
		providers[p.ID] = true
	}
	for _, m := range c.Models {
		f := m.Follows
		if f == nil {
			continue
		}
		if m.AliasOf != "" {
			return fmt.Errorf("model %q declares both alias_of and follows; a moving alias chooses its canonical model", m.ID)
		}
		if !geminiModelID.MatchString(m.ID) {
			return fmt.Errorf("moving alias %q needs an ID of letters, digits, dot, dash or underscore", m.ID)
		}
		if !followFamilyPattern.MatchString(f.Family) || strings.Count(f.Family, "*") > 1 || strings.Contains(f.Family, "..") {
			return fmt.Errorf("moving alias %q: follows.family must be an upstream model ID pattern of up to 200 characters with at most one \"*\"", m.ID)
		}
		if !followStarBoundary(f.Family) {
			return fmt.Errorf("moving alias %q: the \"*\" of follows.family must stand alone between separators (-, ., _, @, :), as in gemini-*-flash", m.ID)
		}
		if !providers[f.Provider] {
			return fmt.Errorf("moving alias %q follows unknown provider %q", m.ID, f.Provider)
		}
	}
	return nil
}

// ResolveModelFollows records the resolutions on a copy that is published
// without validation (a JSON clone), so it serves from the cache as well.
func (c *Config) ResolveModelFollows() { c.resolveModelFollows() }

// resolveModelFollows records on each follows entry the canonical model it
// serves in this configuration. Called on every validation, so a published
// configuration always carries its own resolution.
func (c *Config) resolveModelFollows() {
	for i := range c.Models {
		if c.Models[i].Follows == nil {
			c.Models[i].followed, c.Models[i].followDone = "", false
			continue
		}
		c.Models[i].followed, c.Models[i].followDone = c.followResolution(c.Models[i]).Model, true
	}
}

// FollowResolutions lists the resolution of every moving alias, with the
// candidates considered, for the administration view and change logs.
func (c *Config) FollowResolutions() []FollowResolution {
	var out []FollowResolution
	for _, m := range c.Models {
		if m.Follows != nil {
			out = append(out, c.followResolution(m))
		}
	}
	return out
}

// FollowResolutionFor is the resolution of one moving alias.
func (c *Config) FollowResolutionFor(id string) (FollowResolution, bool) {
	for _, m := range c.Models {
		if m.ID == id && m.Follows != nil {
			return c.followResolution(m), true
		}
	}
	return FollowResolution{}, false
}

// followResolution picks, deterministically, the newest eligible declared
// model: highest version, then the lowest models[] ID among equal versions.
// Only models of the follows provider are listed as candidates, so the
// view never shows anything the alias could not reach.
func (c *Config) followResolution(alias Model) FollowResolution {
	f := alias.Follows
	out := FollowResolution{Alias: alias.ID, Family: f.Family, Provider: f.Provider, Candidates: []FollowCandidate{}, Enabled: c.followsActive() && !alias.Disabled}
	type eligible struct {
		model, upstream string
		version         followVersion
	}
	var best *eligible
	for _, m := range c.Models {
		if m.IsAlias() || IsWildcardAlias(m.ID) || len(m.Targets) == 0 {
			continue
		}
		// A model is listed when one of its targets names a family member
		// on the follows provider; it is eligible only when all of them do
		// and name the same upstream model, so no fallback or retry of the
		// resolved model can leave the provider or the version.
		upstream, version, member, uniform := "", followVersion{}, false, true
		for _, t := range m.Targets {
			v, ok := parseFollowVersion(f.Family, t.Model)
			ok = ok && t.Provider == f.Provider
			if ok && !member {
				upstream, version, member = t.Model, v, true
			}
			uniform = uniform && ok && t.Model == m.Targets[0].Model
		}
		if !member {
			continue
		}
		candidate := FollowCandidate{Model: m.ID, UpstreamModel: upstream, Version: version.raw}
		switch {
		case !uniform:
			candidate.Skipped = "targets_outside_provider_or_version"
		case m.Disabled:
			candidate.Skipped = "disabled"
		case m.AutoRoute != nil:
			candidate.Skipped = "auto_route"
		case m.Passthrough != nil:
			candidate.Skipped = "passthrough"
		case m.ContextWindowFallback != "" || m.ContentPolicyFallback != "":
			// A semantic fallback sends a refused request to another
			// model, which may be on another provider or version.
			candidate.Skipped = "semantic_fallback"
		}
		out.Candidates = append(out.Candidates, candidate)
		if candidate.Skipped != "" {
			continue
		}
		e := eligible{model: m.ID, upstream: upstream, version: version}
		if best == nil {
			best = &e
			continue
		}
		if cmp := e.version.compare(best.version); cmp > 0 || cmp == 0 && e.model < best.model {
			best = &e
		}
	}
	sort.SliceStable(out.Candidates, func(i, j int) bool { return out.Candidates[i].Model < out.Candidates[j].Model })
	if best == nil {
		out.Reason = "no_eligible_model"
		return out
	}
	out.Model, out.UpstreamModel, out.Version = best.model, best.upstream, best.version.raw
	out.Serving = out.Enabled
	return out
}

// followsActive reports whether moving aliases may serve.
func (c *Config) followsActive() bool {
	return c.FeatureOn("model_aliases") && c.FeatureOn("model_follows")
}
