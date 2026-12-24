package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"github.com/m7gtw/gateway/internal/eehooks"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

type KeyReader interface {
	LookupManagedKey(context.Context, []byte) (*config.Key, error)
}

func (s *Server) authenticate(r *http.Request) (*config.Key, error) {
	// In-process callers (evaluation runs) carry their key in the context;
	// the context key type is unexported, so no network request can set it.
	if k, ok := r.Context().Value(internalCallerKey{}).(*config.Key); ok && k != nil {
		return k, nil
	}
	// The console Playground's session route built this
	// caller from an authenticated session; the type is unexported too.
	if k, ok := r.Context().Value(playgroundCallerKey{}).(*config.Key); ok && k != nil {
		return k, nil
	}
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	var value string
	switch {
	case strings.HasPrefix(h, prefix):
		value = strings.TrimPrefix(h, prefix)
	case ephemeralFromSubprotocol(r) != "":
		value = ephemeralFromSubprotocol(r)
	default:
		return nil, nil
	}
	// An ephemeral realtime token resolves the issuing key again
	// on every use, so revoking it revokes the token, and narrows it to the
	// realtime route and one model.
	if strings.HasPrefix(value, ephemeralPrefix) {
		if !s.current(r).Features["realtime_client_secrets"] {
			return nil, nil
		}
		claims, ok := s.verifyEphemeral(value, time.Now())
		if !ok {
			return nil, nil
		}
		digest, _ := hex.DecodeString(claims.Digest)
		k, err := s.keyByDigestMode(r, digest, false)
		if err != nil {
			return nil, err
		}
		return restrictToEphemeral(s.current(r), k, claims), nil
	}
	if s.current(r).Features["jwt_inference"] && strings.Count(value, ".") == 2 {
		k, err := s.authenticateJWT(r, value)
		return managedSourceProof(s.current(r), k, err)
	}
	if len(value) < 16 || len(value) > 512 {
		return nil, nil
	}
	digest := sha256.Sum256([]byte(value))
	return s.keyByDigest(r, digest[:])
}

// keyByDigest finds the key whose SHA-256 is digest: declared keys first,
// then managed keys (which apply revocation, expiry and owner state).
func (s *Server) keyByDigest(r *http.Request, digest []byte) (*config.Key, error) {
	return s.keyByDigestMode(r, digest, true)
}
func (s *Server) keyByDigestMode(r *http.Request, digest []byte, allowCache bool) (*config.Key, error) {
	c := s.current(r)
	for i := range c.Keys {
		hash := c.Keys[i].SHA256
		// A digest from sha256_env is read now, not from the boot snapshot, so a
		// value rotated in its <NAME>_FILE or secret manager applies without a
		// restart. A secret that disappeared matches nothing: fail closed.
		if env := c.Keys[i].SHA256Env; env != "" {
			hash = config.Secret(env)
		}
		stored, _ := hex.DecodeString(hash)
		if subtle.ConstantTimeCompare(digest, stored) == 1 {
			if c.Keys[i].ExpiresAt != nil && !time.Now().Before(*c.Keys[i].ExpiresAt) {
				return nil, nil
			}
			return &c.Keys[i], nil
		}
	}
	reader := s.keyReader
	if s.identity != nil {
		reader = s.identityKeys
	}
	if reader == nil {
		return nil, nil
	}
	k, err := s.lookupManagedKey(r.Context(), c, reader, digest, allowCache)
	return managedSourceProof(c, k, err)
}

// Bounds of the unknown-key cache. The TTL is also how long another replica
// can keep refusing a credential that became valid again without a new
// secret (a reactivated owner); new and rotated secrets were never seen
// before, and the replica that creates them clears its own cache.
const (
	unknownKeyTTL     = 5 * time.Second
	unknownKeyEntries = 4096
)

// unknownKeyCache remembers, briefly, the digests that matched no usable
// managed key, so a client repeating a wrong, revoked or expired bearer does
// not cost a database query on every request. Only the SHA-256 digest is
// kept, never the token. Lookup errors and found keys are never cached, so a
// database failure still fails closed with 503 and revocation stays live.
// A flood of distinct random tokens cannot be cached, so the lookups that
// do reach the database are also bounded (slots): past that, callers wait
// for a slot within their own deadline and are refused with
// errKeyLookupBusy, leaving the rest of the pool to usage, quota and
// configuration work instead of letting bad bearers take every connection.
type unknownKeyCache struct {
	reader  KeyReader
	slots   chan struct{}
	ttl     time.Duration
	max     int
	now     func() time.Time
	mu      sync.Mutex
	entries map[[sha256.Size]byte]time.Time // digest -> expiry
	// generation changes on every reset; a lookup that started before a
	// reset may predate the key it could not find, so it is not cached.
	generation uint64
}

// errKeyLookupBusy refuses a key lookup that found no free lookup slot
// before its deadline. It is load, not a storage failure: the caller answers
// 503 with Retry-After and does not log every refused request of a flood.
var errKeyLookupBusy = errors.New("key lookup capacity exhausted")

// keyLookupSlots is how many managed key lookups may use the database at
// once: half the pool, at least one.
func keyLookupSlots(poolSize int32) int {
	return max(1, int(poolSize)/2)
}

func newUnknownKeyCache(reader KeyReader, slots int) *unknownKeyCache {
	return &unknownKeyCache{reader: reader, slots: make(chan struct{}, max(1, slots)), ttl: unknownKeyTTL, max: unknownKeyEntries, now: time.Now, entries: map[[sha256.Size]byte]time.Time{}}
}

func (c *unknownKeyCache) lookup(ctx context.Context, digest []byte) (*config.Key, error) {
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, errKeyLookupBusy
	}
	defer func() { <-c.slots }()
	return c.reader.LookupManagedKey(ctx, digest)
}

func (c *unknownKeyCache) LookupManagedKey(ctx context.Context, digest []byte) (*config.Key, error) {
	if len(digest) != sha256.Size {
		return c.lookup(ctx, digest)
	}
	id := [sha256.Size]byte(digest)
	c.mu.Lock()
	if expiry, ok := c.entries[id]; ok {
		if c.now().Before(expiry) {
			c.mu.Unlock()
			return nil, nil
		}
		delete(c.entries, id)
	}
	generation := c.generation
	c.mu.Unlock()
	k, err := c.lookup(ctx, digest)
	if err != nil || k != nil {
		return k, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return nil, nil
	}
	now := c.now()
	if len(c.entries) >= c.max {
		for d, expiry := range c.entries {
			if !now.Before(expiry) {
				delete(c.entries, d)
			}
		}
		// Still full of live entries: drop arbitrary ones, so a client
		// cannot grow the map nor pin out new entries.
		for d := range c.entries {
			if len(c.entries) < c.max {
				break
			}
			delete(c.entries, d)
		}
	}
	c.entries[id] = now.Add(c.ttl)
	return nil, nil
}

func (c *unknownKeyCache) reset() {
	c.mu.Lock()
	c.generation++
	clear(c.entries)
	c.mu.Unlock()
}

// forgetUnknownKeys clears this replica's authentication caches and fences
// in-flight positive fills after credential, owner, team or attribution changes.
func (s *Server) forgetUnknownKeys() {
	s.managedKeys.reset()
	if c, ok := s.keyReader.(*unknownKeyCache); ok {
		c.reset()
	}
	if s.identityKeys != nil {
		s.identityKeys.reset()
	}
}

func (s *Server) caller(w http.ResponseWriter, r *http.Request) *config.Key {
	k, err := s.authenticate(r)
	if errors.Is(err, errKeyLookupBusy) {
		w.Header().Set("Retry-After", "1")
		// gateway:problem-policy bounded credential lookup admission intentionally refuses excess work
		problem(w, 503, "auth_unavailable", "Key verification temporarily unavailable")
		return nil
	}
	if err != nil {
		s.failAs(w, r, "key_lookup_failed", 503, "auth_unavailable", "Key verification temporarily unavailable", err)
		return nil
	}
	if k == nil {
		problem(w, 401, "unauthorized", "Valid bearer key required")
		return nil
	}
	// Authentication has proved this identity: every refusal below
	// (source network, organization or team policy storage, an invalid
	// attribution header) keeps it on the request's log line and spans,
	// like the refusals after this function already did. Naming the caller
	// grants nothing: the key the handlers use is the one returned at the
	// end, and a usage record still needs an admitted route.
	if u := usageFor(r); u != nil {
		u.principal, u.keyID, u.team = k.Principal, k.ID, k.Team
		u.organization, u.projectID, u.keyCreatedBy = k.OrganizationID, k.ProjectID, k.CreatedBy
		if !k.ManagedCredentialProof && u.keyCreatedBy == "" {
			u.keyCreatedBy = "yaml"
		}
		if k.Owner != nil {
			u.ownerKind, u.ownerID = k.Owner.Kind, k.Owner.ID
		}
		u.syncIdentity()
	}
	if !s.enforceKeySourceIP(w, r, k) {
		return nil
	}
	// The organization is read before any model list expands: with
	// organization_model_aliases its aliases join the request's
	// configuration, and every layer below expands the same names.
	org, ok := s.readKeyOrganization(w, r, k)
	if !ok {
		return nil
	}
	expected, _ := r.Context().Value(playgroundOrganizationKey{}).(playgroundOrganizationScope)
	if expected.organization != "" && expected.team == k.Team && (!org.read || org.organization != expected.organization) {
		problem(w, 403, "team_forbidden", "This session cannot run calls as that team")
		return nil
	}
	if u := usageFor(r); u != nil && org.read {
		u.organization = org.organization
		u.syncIdentity()
	}
	// Group references expand to the current group models before the team
	// ceiling intersects them; with access_groups off they grant nothing.
	// A granted canonical model also grants its aliases, on the key,
	// the team policy and the organization ceiling alike, so each layer
	// intersects the same expanded names.
	if s.current(r).ExpandsModels(k.AllowedModels) {
		expanded := *k
		expanded.GroupRefs = s.current(r).GroupRefs(k.AllowedModels)
		expanded.AllowedModels = s.current(r).ExpandModels(k.AllowedModels)
		k = &expanded
	}
	if s.current(r).Features["team_policy_enforcement"] && k.Team != "" && !k.GuardrailCall {
		if s.identityRepository() == nil {
			s.fail(w, r, 503, "team_policy_unavailable", "Team policy storage unavailable", errNoStorage)
			return nil
		}
		ctx, cancel := s.admissionContext(r.Context())
		policy, policyRefs, err := s.teamCeiling(ctx, s.current(r), k.Team)
		cancel()
		if err != nil {
			s.failAs(w, r, "team_policy_lookup_failed", 503, "team_policy_unavailable", "Team policy storage unavailable", err)
			return nil
		}
		// The revision of the policy in force (the stored override, else
		// the declared one, groups expanded), for the request span.
		if u := usageFor(r); u != nil && u.spans != nil && s.current(r).Features[traceExplorerFlag] {
			u.teamPolicyRev = teamPolicyRevision(policy)
		}
		// A policy with no scopes grants no operation. In contrast, a policy
		// without models can still authorize an agent or MCP call.
		if policy == nil || len(policy.Scopes) == 0 {
			if selection, ok := r.Context().Value(playgroundSelectionKey{}).(playgroundSelection); ok && !isInternalCall(r) {
				selection.policyRequired(w)
				return nil
			}
		}
		refs := k.GroupRefs
		before := k.AllowedModels
		k = restrictKeyToTeamPolicy(k, policy)
		k.TeamExcluded = excludedByCeiling(before, k.AllowedModels)
		k.GroupRefs = nil
		for id := range refs {
			if policyRefs[id] {
				if k.GroupRefs == nil {
					k.GroupRefs = map[string]bool{}
				}
				k.GroupRefs[id] = true
			}
		}
	}
	// The organization ceiling is read on every request, so removing a model
	// from an organization denies the next call of every key of its teams
	// (checking it only when teams are written would leave a gap).
	if org.read {
		if u := usageFor(r); u != nil {
			u.organization = org.organization
		}
		if org.restricted {
			k = restrictKeyToOrganization(k, s.current(r).ExpandModels(org.models))
		}
	}
	if eehooks.WithoutUngrantedOrganizationAliases != nil {
		k = eehooks.WithoutUngrantedOrganizationAliases(s.current(r), k)
	}
	if !s.captureHeaderEndUser(w, r) || !s.captureHeaderSession(w, r) || !s.captureHeaderFeedbackKey(w, r) || !s.captureAgentContext(w, r) {
		return nil
	}
	if u := usageFor(r); u != nil {
		u.principal, u.keyID, u.team = k.Principal, k.ID, k.Team
		u.syncIdentity()
		u.caller = k
		if !s.captureHeaderPrompt(w, r, k) {
			return nil
		}
	}
	return k
}

// teamCeiling is a team's effective policy: the console override, else the
// YAML policy, with access-group references expanded to their models; the
// groups it references bound group MCP grants. A nil policy is no ceiling yet,
// which under enforcement allows nothing.
func (s *Server) teamCeiling(ctx context.Context, c *config.Config, team string) (*config.TeamPolicy, map[string]bool, error) {
	override, err := s.identityRepository().TeamPolicyOverride(ctx, team)
	if err != nil {
		return nil, nil, err
	}
	policy := baseTeamPolicy(c, team)
	if override != nil {
		policy = override
	}
	var refs map[string]bool
	if policy != nil {
		refs = c.GroupRefs(policy.AllowedModels)
	}
	if policy != nil && c.ExpandsModels(policy.AllowedModels) {
		expanded := *policy
		expanded.AllowedModels = c.ExpandModels(policy.AllowedModels)
		policy = &expanded
	}
	return policy, refs, nil
}

// excludedByCeiling lists the concrete models a key names that its team's
// ceiling removed, so a refusal can say the team policy is why.
func excludedByCeiling(requested, kept []string) []string {
	var out []string
	for _, model := range requested {
		if model == "*" || config.IsWildcardAlias(model) || corekit.ContainsString(kept, model) {
			continue
		}
		out = append(out, model)
	}
	return out
}

// refusedModelName is a refused model name as the usage record keeps it:
// what the client sent, without control or invisible format characters and cut to 128
// characters (the column takes 200). It is the caller's own input, read
// back by the people who can already see the caller's requests.
func refusedModelName(name string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || !utf8.ValidRune(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	clean = strings.TrimSpace(clean)
	if n := []rune(clean); len(n) > 128 {
		clean = string(n[:128])
	}
	return clean
}

// modelForbidden answers a model the caller may not use, naming the team
// policy when that, not the key, is what excludes it. The usage record
// keeps the name asked for as requested_model: no model served the request,
// and that name is what tells an operator which alias to grant or which
// name a client picked on its own.
func modelForbidden(w http.ResponseWriter, r *http.Request, k *config.Key, model string) {
	// A caller without the request at hand records nothing here.
	if r != nil {
		if u := usageFor(r); u != nil && u.requestedModel == "" {
			u.requestedModel = refusedModelName(model)
		}
	}
	if corekit.ContainsString(k.TeamExcluded, model) {
		problem(w, 403, "model_forbidden", "Model is outside the team policy of this key")
		return
	}
	problem(w, 403, "model_forbidden", "Model is not allowed for this key")
}

func baseTeamPolicy(c *config.Config, teamID string) *config.TeamPolicy {
	for i := range c.TeamPolicies {
		if c.TeamPolicies[i].Team == teamID {
			return &c.TeamPolicies[i]
		}
	}
	return nil
}

func restrictKeyToTeamPolicy(k *config.Key, policy *config.TeamPolicy) *config.Key {
	result := *k
	result.AllowedModels = []string{}
	result.Scopes = []string{}
	if policy == nil {
		return &result
	}
	// Models are what both sides allow, the narrower entry of each pair,
	// exactly as at the organization ceiling: a concrete key entry or a
	// narrower key prefix under a policy "groq/*" stays allowed, and the
	// result is never wider than the policy or the key.
	result.AllowedModels = intersectModels(k.AllowedModels, policy.AllowedModels)
	for _, scope := range policy.Scopes {
		if hasScope(k, scope) || (strings.HasPrefix(scope, "route:") && hasScope(k, "route:*")) {
			result.Scopes = append(result.Scopes, scope)
		}
	}
	return &result
}

// teamOrganizationReader reads a team's organization ceiling and the ID of
// that organization in one query.
type teamOrganizationReader interface {
	TeamOrganizationCeiling(ctx context.Context, teamID string) (string, []string, bool, error)
}

// callerFor authenticates a key for scope and admits the request. A
// request to a route that can reach a provider is refused while the usage
// backlog is full (refuseForUsageBacklog).
func (s *Server) callerFor(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	return s.admitCaller(w, r, scope, true)
}

// callerForStored is callerFor for a read the gateway answers from its own
// records, whose only provider call is an optional refresh it skips while
// the usage backlog is full (a list of fine-tuning jobs or containers): the
// backlog does not refuse it.
func (s *Server) callerForStored(w http.ResponseWriter, r *http.Request, scope string) *config.Key {
	return s.admitCaller(w, r, scope, false)
}

func (s *Server) admitCaller(w http.ResponseWriter, r *http.Request, scope string, provider bool) *config.Key {
	k := s.caller(w, r)
	if k == nil || !s.admitScope(w, r, k, scope, provider) {
		return nil
	}
	return k
}

// admitScope admits a request of the authenticated key k under scope: the
// scope itself, the usage backlog, the team's plan and, for a scope that
// counts, the key's concurrency caps and RPM counters. Every route that
// authenticates a client key ends here, with the one scope it asks for.
func (s *Server) admitScope(w http.ResponseWriter, r *http.Request, k *config.Key, scope string, provider bool) bool {
	route := strings.HasPrefix(scope, "route:")
	if !hasScope(k, scope) && !(route && hasScope(k, "route:*")) {
		problem(w, 403, "scope_forbidden", "Key does not allow this route")
		return false
	}
	// Whether the request counts in the key's limits is decided by the
	// scope tables alone (scope_admission.go); a scope in neither is a
	// defect of the route that asked for it, and is refused.
	counts, known := scopeCounts(scope)
	if !known {
		s.fail(w, r, 500, "scope_unclassified", "This route's scope has no admission class", errScopeUnclassified)
		return false
	}
	moderation := route && guardrailModerationCall(r, strings.TrimPrefix(scope, "route:"))
	// Every route that can reach a provider, before anything is reserved
	// or counted: while charged usage records of earlier requests wait for
	// the database, a new request is refused (usage_retry.go).
	if provider && (route && counts || scope == "agents:invoke") && !moderation && s.refuseForUsageBacklog(w, r) {
		return false
	}
	if !s.admitFeaturePlan(w, r, k, scope) {
		return false
	}
	if !counts {
		return true
	}
	if route {
		if u := usageFor(r); u != nil {
			u.operation = strings.TrimPrefix(scope, "route:")
		}
		// Before the rate counters, so a refused request spends none.
		if !s.admitAttribution(w, r, k) {
			return false
		}
	} else {
		adoptControlOperation(r, scope)
	}
	if slotDeferred(r) {
		// The route counts the request itself once it has read the
		// message (deferSlot).
		return true
	}
	return s.countCaller(w, r, k, moderation)
}

// rpmPolicies are the RPM policies that count a request of k. A realtime
// session asks again for each response it admits.
func rpmPolicies(c *config.Config, k *config.Key, u *usageState) []config.RatePolicy {
	if !c.Features["rate_limits"] {
		return nil
	}
	matching := make([]config.RatePolicy, 0, 2)
	for _, p := range c.RatePolicies {
		// rpm 0 is a max_concurrent-only policy: no minute counter.
		if p.Disabled || p.RPM < 1 {
			continue
		}
		if (p.Subject == "key" && p.SubjectID == k.ID) || (p.Subject == "team" && p.SubjectID == k.Team) {
			matching = append(matching, p)
		}
		// Tenant ceiling: every key of the organization's teams shares
		// one counter; the organization was read with its model ceiling.
		if tenantPolicyCounts(c, p, u) {
			matching = append(matching, p)
		}
		// Each declared end user of the team gets its own counter. Only the
		// header is known at admission; the body "user" field is not counted.
		if p.Subject == "end_user" && p.SubjectID == k.Team && c.Features["end_user_rate_limits"] {
			if u != nil && u.endUser != "" {
				perUser := p
				perUser.SubjectID = p.SubjectID + "\x00" + u.endUser
				matching = append(matching, perUser)
			}
		}
	}
	return matching
}

// tenantPolicyCounts reports whether p is a tenant policy of the
// organization the request's key belongs to: the one read with the key's
// team at authentication. Its RPM and its max_concurrent are ceilings of
// every key of the organization's teams together.
func tenantPolicyCounts(c *config.Config, p config.RatePolicy, u *usageState) bool {
	return p.Subject == config.TenantSubject && u != nil && u.organization != "" && p.SubjectID == u.organization && c.Features["organizations"]
}

func (s *Server) enforceRPM(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	matching := rpmPolicies(s.current(r), k, usageFor(r))
	if len(matching) == 0 {
		return true
	}
	if s.quotaRepository() == nil {
		s.fail(w, r, 503, "rate_limit_unavailable", "Rate limit storage unavailable", errNoStorage)
		return false
	}
	ctx, cancel := s.admissionContext(r.Context())
	defer cancel()
	observed, err := s.admitRPMObserving(ctx, matching)
	if err == nil {
		s.reportWouldLimit(r.Context(), s.current(r), usageFor(r), matching, observed)
		return true
	}
	var exceeded *store.RateLimitExceeded
	if errors.As(err, &exceeded) {
		w.Header().Set("Retry-After", strconv.Itoa(exceeded.RetryAfter))
		problem(w, 429, "rate_limit_exceeded", rateRefusalMessage(exceeded))
		return false
	}
	s.failAs(w, r, "rate_limit_admission_failed", 503, "rate_limit_unavailable", "Rate limit storage unavailable", err)
	return false
}

// rateRefusalMessage names the enforced request-rate policy that refused,
// as quotaRefusalMessage does for budgets. Every policy that can refuse a
// caller is one that matched the caller's own key, team, end user,
// organization or model, and the message carries only the operator's policy
// ID, its limit and window and the reset: never a counter, another subject's
// ID or the end-user value. A repository that reports only the ID still gets
// it named.
func rateRefusalMessage(exceeded *store.RateLimitExceeded) string {
	msg := "Request limit exceeded"
	if exceeded.PolicyID == "" {
		return msg
	}
	msg += ": policy " + exceeded.PolicyID
	if exceeded.PerEndUser {
		msg += " (per end user)"
	}
	if exceeded.Limit > 0 {
		unit := "request"
		if exceeded.Limit != 1 {
			unit = "requests"
		}
		msg += " allows " + strconv.Itoa(exceeded.Limit) + " " + unit
		switch exceeded.Window {
		case "1m":
			msg += " per minute"
		case "1h":
			msg += " per hour"
		case "1d":
			msg += " per UTC day"
		}
	}
	if !exceeded.ResetsAt.IsZero() {
		msg += "; it resets at " + exceeded.ResetsAt.UTC().Format(time.RFC3339)
	}
	return msg
}

func allowed(k *config.Key, model string) bool {
	for _, v := range k.AllowedModels {
		if config.AllowsModel(v, model) {
			return true
		}
	}
	return false
}

func hasScope(k *config.Key, scope string) bool {
	for _, v := range k.Scopes {
		if v == scope || v == "*" {
			return true
		}
	}
	return false
}

// mcpScopeAllowed checks one registry scope requirement: team binding, a
// referenced access group that lists this server, or a key scope.
func mcpScopeAllowed(c *config.Config, k *config.Key, serverID, scope string) bool {
	switch {
	case strings.HasPrefix(scope, "team:"):
		return k.Team == strings.TrimPrefix(scope, "team:")
	case config.IsGroupRef(scope):
		return c.GroupGrantsMCP(k.GroupRefs, strings.TrimPrefix(scope, config.AccessGroupPrefix), serverID)
	}
	return hasScope(k, scope)
}
