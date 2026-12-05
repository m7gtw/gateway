package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/store"
)

// Prompt revision on traffic (features.prompt_tracking).
//
// A request names the prompt revision it was built from in one of two
// ways. The render token is the observed one: POST /v1/prompts/{id}/render
// answers it in X-Gateway-Prompt-Render, signed by the gateway for the
// key's team, the prompt and the revision it rendered, valid for
// prompt_tracking.render_token_ttl; the client sends it back on the
// inference request. The declared one is the client's claim in
// X-Gateway-Prompt-Id and X-Gateway-Prompt-Revision, recorded as declared
// (prompt_tracking.declared_headers). A request carrying neither keeps the
// required system prompt the gateway applied, recorded as system. The
// three end on the request log row and the request span; never the
// prompt's text or variables.

const (
	promptRenderHeader   = "X-Gateway-Prompt-Render"
	promptIDHeader       = "X-Gateway-Prompt-Id"
	promptRevisionHeader = "X-Gateway-Prompt-Revision"
	// promptTrackingHeader says on an answer why its prompt headers were
	// not recorded (or why a render answered no token).
	promptTrackingHeader = "X-Gateway-Prompt-Tracking"
	promptRenderPrefix   = "gpr_"
	// maxPromptRenderToken bounds the header before any decoding.
	maxPromptRenderToken = 512
)

// trackedPrompt is the prompt revision a request named.
type trackedPrompt struct {
	id       string
	revision int
	source   string
	// label is the prompt label the render resolved.
	label string
}

// promptRenderClaims are the signed facts of a render token.
type promptRenderClaims struct {
	Prompt   string `json:"p"`
	Revision int    `json:"r"`
	Team     string `json:"t"`
	Exp      int64  `json:"e"`
	Nonce    string `json:"n"`
	// Label is the prompt label the render resolved
	// (prompt_labels); omitted otherwise, so a token without one is the
	// token of before.
	Label string `json:"l,omitempty"`
}

// promptRenderKeys are the keys a render token is signed with (the first)
// and verified with: the console session key's (admin.session_key_env),
// derived for this use, so every replica that shares the session key
// accepts the tokens of the others. Without a session key there is none,
// and no token is issued: a process-local key would make a token rendered
// on one replica, or before a restart, unknown on the next.
func (s *Server) promptRenderKeys(now time.Time) [][]byte {
	const domain = "gateway-prompt-render:"
	keys := [][]byte{}
	if key := s.base.SessionSigningKey(); len(key) > 0 {
		keys = append(keys, derivedSessionKey(key, domain))
	}
	if s.base.Features["session_key_rotation"] {
		for _, key := range s.base.SessionVerificationKeys(now) {
			if d := derivedSessionKey(key, domain); len(d) > 0 && (len(keys) == 0 || !hmac.Equal(d, keys[0])) {
				keys = append(keys, d)
			}
		}
	}
	return keys
}

func promptRenderMAC(key []byte, body string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// mintPromptRender signs a render token; empty when no key is available.
func (s *Server) mintPromptRender(c *config.Config, team, prompt string, revision int, label string, now time.Time) (string, time.Time) {
	keys := s.promptRenderKeys(now)
	if len(keys) == 0 || len(keys[0]) == 0 {
		return "", time.Time{}
	}
	nonce := make([]byte, 9)
	_, _ = rand.Read(nonce)
	exp := now.Add(c.PromptTracking.TokenTTL()).UTC().Truncate(time.Second)
	payload, _ := json.Marshal(promptRenderClaims{Prompt: prompt, Revision: revision, Team: team, Exp: exp.Unix(), Nonce: base64.RawURLEncoding.EncodeToString(nonce), Label: label})
	body := base64.RawURLEncoding.EncodeToString(payload)
	return promptRenderPrefix + body + "." + promptRenderMAC(keys[0], body), exp
}

// verifyPromptRender checks a render token's signature and expiry.
func (s *Server) verifyPromptRender(token string, now time.Time) (promptRenderClaims, string) {
	rest, ok := strings.CutPrefix(token, promptRenderPrefix)
	if !ok || len(token) > maxPromptRenderToken {
		return promptRenderClaims{}, "malformed"
	}
	body, sig, ok := strings.Cut(rest, ".")
	if !ok || body == "" || sig == "" {
		return promptRenderClaims{}, "malformed"
	}
	valid := false
	for _, key := range s.promptRenderKeys(now) {
		if len(key) > 0 && hmac.Equal([]byte(sig), []byte(promptRenderMAC(key, body))) {
			valid = true
		}
	}
	if !valid {
		return promptRenderClaims{}, "invalid_signature"
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	var c promptRenderClaims
	if err != nil || json.Unmarshal(raw, &c) != nil || !config.ValidPromptID(c.Prompt) || c.Revision < 1 || c.Revision > config.MaxPromptRevisions || c.Team == "" || (c.Label != "" && !config.ValidPromptLabel(c.Label)) {
		return promptRenderClaims{}, "malformed"
	}
	if now.Unix() >= c.Exp {
		return promptRenderClaims{}, "expired"
	}
	return c, ""
}

// captureHeaderPrompt reads the prompt headers of an inference request
// once its key is known. With the flag off they are ignored, as before.
// The revision is attribution, never a reason to refuse the model call: a
// render token the gateway cannot use (expired, signed by a key it no
// longer has, issued to another team, malformed) records nothing from the
// token, and so does a team whose plan lacks the right or a plan lookup
// that fails; X-Gateway-Prompt-Tracking says why on the answer and a
// warning is logged. Only a request that contradicts itself (a token and a
// declaration of another prompt or revision) or declares a malformed ID or
// revision is refused, as a malformed X-Gateway-Feedback-Key is.
func (s *Server) captureHeaderPrompt(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	tokens, ids, revisions := r.Header.Values(promptRenderHeader), r.Header.Values(promptIDHeader), r.Header.Values(promptRevisionHeader)
	c := s.current(r)
	if len(tokens)+len(ids)+len(revisions) == 0 || !evaltypes.PromptTrackingOn(c) {
		return true
	}
	u := usageFor(r)
	if u == nil || k == nil {
		return true
	}
	ignore := func(reason string) bool {
		w.Header().Set(promptTrackingHeader, reason)
		s.log.WarnContext(r.Context(), "prompt_tracking_ignored", "reason", reason, "team_id", k.Team)
		return true
	}
	// A declaration, when one is read: validated before anything else.
	declared := (len(ids) > 0 || len(revisions) > 0) && (c.PromptTracking.AcceptsDeclared() || len(tokens) > 0)
	revision := 0
	if declared {
		if len(ids) != 1 || !config.ValidPromptID(ids[0]) || len(revisions) > 1 {
			problem(w, 400, "invalid_prompt_declaration", "X-Gateway-Prompt-Id must be one prompt ID, with at most one X-Gateway-Prompt-Revision")
			return false
		}
		if len(revisions) == 1 {
			n, err := strconv.Atoi(revisions[0])
			if err != nil || n < 1 || n > config.MaxPromptRevisions || strconv.Itoa(n) != revisions[0] {
				problem(w, 400, "invalid_prompt_declaration", "X-Gateway-Prompt-Revision must be a revision from 1 to 100")
				return false
			}
			revision = n
		}
	}
	var tracked *trackedPrompt
	switch {
	case len(tokens) > 1:
		problem(w, 400, "invalid_prompt_render", "X-Gateway-Prompt-Render must be one value")
		return false
	case len(tokens) == 1:
		claims, reason := s.verifyPromptRender(tokens[0], time.Now())
		if reason == "" && claims.Team != k.Team {
			reason = "other_team"
		}
		if reason != "" {
			// The token is unusable; a declaration sent with it is still
			// the client's claim, recorded as such when claims are read.
			ignore(reason)
			if !declared || !c.PromptTracking.AcceptsDeclared() {
				return true
			}
			tracked = &trackedPrompt{id: ids[0], revision: revision, source: config.PromptSourceDeclared}
			break
		}
		if declared && (ids[0] != claims.Prompt || revision != 0 && revision != claims.Revision) {
			problem(w, 400, "invalid_prompt_declaration", "X-Gateway-Prompt-Id or X-Gateway-Prompt-Revision differs from the render token's prompt and revision")
			return false
		}
		tracked = &trackedPrompt{id: claims.Prompt, revision: claims.Revision, source: config.PromptSourceRendered, label: claims.Label}
	case !c.PromptTracking.AcceptsDeclared():
		return true
	default:
		tracked = &trackedPrompt{id: ids[0], revision: revision, source: config.PromptSourceDeclared}
	}
	entitled, err := s.promptTrackingEntitled(r.Context(), c, k.Team)
	if err != nil {
		return ignore("entitlement_unavailable")
	}
	if !entitled {
		return ignore("not_entitled")
	}
	u.tracked = tracked
	return true
}

// promptTrackingEntitled reports whether a team's plan includes
// prompt_tracking: the feature plans (feature_plan_entitlements), else the
// team plans (plan_entitlements), else every team.
func (s *Server) promptTrackingEntitled(ctx context.Context, c *config.Config, team string) (bool, error) {
	return s.teamFeatureEntitled(ctx, c, team, config.PromptTrackingFlag)
}

// teamFeatureEntitled reports whether the team's plan includes a tenant
// feature (prompt_tracking, prompt_improve), with whichever plan store is
// on; with none, every team has it.
func (s *Server) teamFeatureEntitled(ctx context.Context, c *config.Config, team, flag string) (bool, error) {
	if team == "" {
		return false, nil
	}
	if c.Features["feature_plan_entitlements"] {
		// Bounded as every admission lookup: a slow plan store records
		// nothing rather than holding the request.
		actx, cancel := s.admissionContext(ctx)
		defer cancel()
		teams, err := s.teamsWithPlanFeature(actx, c, flag, []string{team})
		return len(teams) == 1, err
	}
	if !c.Features["plan_entitlements"] {
		return true, nil
	}
	if s.identityRepository() == nil {
		return false, errNoStorage
	}
	actx, cancel := s.admissionContext(ctx)
	defer cancel()
	return s.identityRepository().TeamEntitled(actx, c.EntitlementPolicy(), team, flag)
}

// promptTeamsEntitled keeps the teams whose plan includes prompt_tracking.
func (s *Server) promptTeamsEntitled(ctx context.Context, c *config.Config, teams []string) ([]string, error) {
	if c.Features["feature_plan_entitlements"] {
		return s.teamsWithPlanFeature(ctx, c, config.PromptTrackingFlag, teams)
	}
	out := []string{}
	for _, team := range teams {
		ok, err := s.promptTrackingEntitled(ctx, c, team)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, team)
		}
	}
	return out, nil
}

// promptRecord is the prompt revision a request records: the one it
// named, else the required system prompt the gateway applied. system is
// the system prompt when the named one took the fields.
type promptRecord struct {
	id, source string
	label      string
	revision   int
	systemID   string
	systemRev  int
}

func (u *usageState) promptRecord() promptRecord {
	if u == nil {
		return promptRecord{}
	}
	if u.tracked != nil {
		p := promptRecord{id: u.tracked.id, revision: u.tracked.revision, source: u.tracked.source, label: u.tracked.label}
		if u.promptID != "" {
			p.systemID, p.systemRev = u.promptID, u.promptRevision
		}
		return p
	}
	if u.promptID != "" {
		return promptRecord{id: u.promptID, revision: u.promptRevision, source: config.PromptSourceSystem}
	}
	return promptRecord{}
}

// applyPromptRevision stamps the prompt revision on a usage event: empty
// with prompt_tracking off, so a row is exactly the row of before.
func applyPromptRevision(e *store.UsageEvent, c *config.Config, u *usageState) {
	if !evaltypes.PromptTrackingOn(c) {
		return
	}
	p := u.promptRecord()
	e.PromptID, e.PromptRevision, e.PromptSource, e.PromptLabel = p.id, p.revision, p.source, p.label
}

// issuePromptRender sets the render token on a render answer when the
// flag and the team's plan admit it; a failed plan lookup only leaves the
// token out (the render itself was authorized).
func (s *Server) issuePromptRender(w http.ResponseWriter, r *http.Request, k *config.Key, prompt string, revision int, label string) {
	c := s.current(r)
	if !evaltypes.PromptTrackingOn(c) || k == nil || k.Team == "" {
		return
	}
	entitled, err := s.promptTrackingEntitled(r.Context(), c, k.Team)
	if err != nil {
		w.Header().Set(promptTrackingHeader, "entitlement_unavailable")
		s.log.WarnContext(r.Context(), "prompt_render_token_skipped", "reason", "entitlement_unavailable")
		return
	}
	if !entitled {
		w.Header().Set(promptTrackingHeader, "not_entitled")
		return
	}
	token, exp := s.mintPromptRender(c, k.Team, prompt, revision, label, time.Now())
	if token == "" {
		w.Header().Set(promptTrackingHeader, "no_session_key")
		s.log.WarnContext(r.Context(), "prompt_render_token_skipped", "reason", "no_session_key")
		return
	}
	w.Header().Set(promptRenderHeader, token)
	w.Header().Set("X-Gateway-Prompt-Render-Expires", exp.Format(time.RFC3339))
}
