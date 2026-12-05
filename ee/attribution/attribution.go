// Package attribution is the Enterprise attribution requirements
// (attribution_requirements), under the m7gtw Enterprise License.
//
// A key, its team or both can require every inference request to declare
// an end user (X-Gateway-End-User) and usage tags with given names, so
// end-user and tag budgets cannot be skipped by leaving the attribution out.
// The effective requirement is the union of the key's own, its console
// team's (read with the key on each lookup) and the team's
// team_requirements entry: a key cannot relax its team.
//
// The gateway checks it for every request admitted under an inference route
// scope (the same requests rate policies count), before rate limits,
// guardrails, routing classifiers, quota reservation and any provider call.
package attribution

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
)

type module struct{ h eehooks.AttributionHost }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.AttributionRoute {
		return eehooks.AttributionRoute{Pattern: pattern, Handler: func(h eehooks.AttributionHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.AttributionRoutes = append(eehooks.AttributionRoutes,
		route("PUT /api/admin/keys/{id}/require", func(m *module) http.HandlerFunc { return m.setKeyRequire }),
		route("PUT /api/admin/teams/{id}/require", func(m *module) http.HandlerFunc { return m.setTeamRequire }),
	)
	eehooks.AdmitAttribution = func(h eehooks.AttributionHost, w http.ResponseWriter, r *http.Request, k *config.Key) bool {
		return (&module{h: h}).admitAttribution(w, r, k)
	}
	eehooks.AdmitBatchAttribution = func(h eehooks.AttributionHost, w http.ResponseWriter, r *http.Request, k *config.Key) bool {
		return (&module{h: h}).admitBatchAttribution(w, r, k)
	}
}

// attributionRequirements are the key's own and its team's requirements.
func attributionRequirements(c *config.Config, k *config.Key) (key, team config.AttributionRequirement) {
	return k.Require, k.TeamRequire.Union(c.TeamRequirementFor(k.Team))
}

func requiredBy(team, key bool) string {
	switch {
	case team && key:
		return "the team and the key policy"
	case team:
		return "the team policy"
	default:
		return "the key policy"
	}
}

// missingAttribution names what the request lacks, each item with the
// policy that requires it. endUser and tags are what the request declares.
// A requirement that the current flags or taxonomy make impossible to meet
// says so, since sending the header would not help.
func missingAttribution(c *config.Config, key, team config.AttributionRequirement, endUser string, tags map[string]string) []string {
	var missing []string
	if (key.EndUser || team.EndUser) && endUser == "" {
		item := "the X-Gateway-End-User header (required by " + requiredBy(team.EndUser, key.EndUser) + ")"
		if !c.Features["end_user_tracking"] {
			item += "; end_user_tracking is off, so the gateway cannot record one"
		}
		missing = append(missing, item)
	}
	for _, name := range key.Union(team).Tags {
		if _, ok := tags[name]; ok {
			continue
		}
		item := "usage tag " + name + " (required by " + requiredBy(slices.Contains(team.Tags, name), slices.Contains(key.Tags, name)) + ")"
		if _, known := c.UsageTags.AllowedValues[name]; !c.Features["usage_tags"] {
			item += "; usage_tags is off, so the gateway cannot record it"
		} else if !known {
			item += "; it is not in usage_tags.allowed_values, so no request can carry it"
		}
		missing = append(missing, item)
	}
	return missing
}

func (m *module) refuseMissingAttribution(w http.ResponseWriter, missing []string) {
	m.h.Problem(w, 400, "missing_attribution", "This request lacks attribution that its policy requires: "+strings.Join(missing, "; "))
}

// admitAttribution refuses a request of k that does not declare what its
// key and team require. The end user is the X-Gateway-End-User header only:
// it is what every end-user control reads at admission (the OpenAI body
// field is provider-owned and read later, by some routes). Tags are the
// merged request tags: X-Gateway-Tags plus the team's defaults.
func (m *module) admitAttribution(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	c := m.h.Config(r)
	if !c.Features["attribution_requirements"] || k.GuardrailCall || !m.h.ClientAttributionRequest(r) {
		return true
	}
	key, team := attributionRequirements(c, k)
	stored, ok := m.storedTeamRequire(w, r, k)
	if !ok {
		return false
	}
	team = team.Union(stored)
	if key.Empty() && team.Empty() {
		return true
	}
	endUser := m.h.EndUser(r)
	var tags map[string]string
	if len(key.Tags)+len(team.Tags) > 0 {
		if tags, ok = m.h.UsageTags(w, r); !ok {
			return false
		}
	}
	if missing := missingAttribution(c, key, team, endUser, tags); len(missing) > 0 {
		m.refuseMissingAttribution(w, missing)
		return false
	}
	return true
}

// storedTeamRequire reads the stored requirement of a YAML key's team. A
// managed key already carries it from its lookup; a YAML key may name a
// console team, whose requirement must bind it too. A read failure refuses
// the request: the requirement cannot be shown to be met.
func (m *module) storedTeamRequire(w http.ResponseWriter, r *http.Request, k *config.Key) (config.AttributionRequirement, bool) {
	st := m.h.Store()
	if k.Team == "" || (k.SHA256 == "" && k.SHA256Env == "") || st == nil {
		return config.AttributionRequirement{}, true
	}
	ctx, cancel := m.h.AdmissionContext(r.Context())
	defer cancel()
	stored, err := st.TeamRequire(ctx, k.Team)
	if err != nil {
		m.h.FailAs(w, r, "attribution_lookup_failed", 503, "attribution_unavailable", "Team attribution requirement unavailable; provider was not called", err)
		return config.AttributionRequirement{}, false
	}
	return stored, true
}

// admitBatchAttribution refuses a batch whose lines could never meet the
// requirement of the key that creates it: a batch line carries no client
// headers, so it has no end user and only the team's default tags. Lines run
// later as the gateway's own work and are not checked one by one.
func (m *module) admitBatchAttribution(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	c := m.h.Config(r)
	if !c.Features["attribution_requirements"] {
		return true
	}
	key, team := attributionRequirements(c, k)
	stored, ok := m.storedTeamRequire(w, r, k)
	if !ok {
		return false
	}
	team = team.Union(stored)
	if key.Empty() && team.Empty() {
		return true
	}
	// A batch is checked before its lines name their models, so only the
	// team and key defaults count here; each line is admitted again.
	defaults := m.h.BatchTagDefaults(c, k)
	if missing := missingAttribution(c, key, team, "", defaults); len(missing) > 0 {
		for i := range missing {
			missing[i] = strings.Replace(missing[i], "the X-Gateway-End-User header", "an end user, which batch lines cannot declare", 1)
		}
		m.refuseMissingAttribution(w, missing)
		return false
	}
	return true
}

type requireInput struct {
	Require *config.AttributionRequirement `json:"require"`
	Version *int64                         `json:"version"`
}

// decodeRequire reads {require, version} and checks the requirement against
// the current flags and tag taxonomy. Clearing is always accepted, so a
// requirement can be removed after its flag was turned off.
func (m *module) decodeRequire(w http.ResponseWriter, r *http.Request) (config.AttributionRequirement, int64, bool) {
	var in requireInput
	if !m.h.DecodeJSON(w, r, &in) {
		return config.AttributionRequirement{}, 0, false
	}
	if in.Require == nil || in.Version == nil || *in.Version < 0 {
		m.h.Problem(w, 400, "invalid_require", "Send require {end_user, tags} and the current version")
		return config.AttributionRequirement{}, 0, false
	}
	require := in.Require.Clone()
	if err := m.h.Config(r).AttributionRequirementUsable(require); err != nil {
		m.h.Problem(w, 400, "invalid_require", "Invalid require: "+err.Error())
		return config.AttributionRequirement{}, 0, false
	}
	return require, *in.Version, true
}

// setKeyRequire replaces a managed key's own requirement. The team's
// requirement still applies on top of it: a key can only add to it.
func (m *module) setKeyRequire(w http.ResponseWriter, r *http.Request) {
	if !m.h.IdentityEnabled(w, r, "identity_management", true) {
		return
	}
	id := r.PathValue("id")
	if len(id) > 64 || !(strings.HasPrefix(id, "vk_") || strings.HasPrefix(id, "sa_")) {
		m.h.Problem(w, 400, "invalid_key", "Invalid managed key ID; YAML keys take require from the configuration")
		return
	}
	require, version, ok := m.decodeRequire(w, r)
	if !ok {
		return
	}
	userID, _, ok := m.h.Session(r)
	if !ok {
		m.h.Problem(w, 401, "unauthorized", "Admin session required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	k, err := m.h.Store().SetManagedKeyRequire(ctx, id, require, version, m.h.RequestID(r), userID)
	switch {
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 404, "key_not_found", "Managed key not found")
	case errors.Is(err, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Key requirement changed; reload before saving")
	case err != nil:
		m.h.Fail(w, r, 503, "storage_unavailable", "Key requirement could not be changed", err)
	default:
		m.h.ForgetUnknownKeys()
		m.h.JSON(w, 200, k)
	}
}

// setTeamRequire replaces a console team's requirement. It binds every key
// of the team at its next request, keys issued before it included.
func (m *module) setTeamRequire(w http.ResponseWriter, r *http.Request) {
	if !m.h.IdentityEnabled(w, r, "team_management", true) {
		return
	}
	id := r.PathValue("id")
	if !m.h.ValidIdentityID(id) {
		m.h.Problem(w, 400, "invalid_team", "Invalid team ID")
		return
	}
	require, version, ok := m.decodeRequire(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	t, err := m.h.Store().SetTeamRequire(ctx, id, require, version, m.h.RequestID(r))
	switch {
	case errors.Is(err, store.ErrIdentityDeclared):
		m.h.Problem(w, 409, "yaml_owned", "YAML teams take their requirement from team_requirements in the configuration")
	case errors.Is(err, store.ErrConflict):
		m.h.Problem(w, 409, "version_conflict", "Team changed; reload before saving")
	case errors.Is(err, store.ErrIdentityNotFound):
		m.h.Problem(w, 404, "team_not_found", "Team not found")
	case err != nil:
		m.h.Fail(w, r, 503, "storage_unavailable", "Team requirement could not be changed", err)
	default:
		m.h.WithYAMLRequire(m.h.Config(r), &t)
		m.h.JSON(w, 200, t)
	}
}
