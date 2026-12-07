package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Configuration reconstruction and replay.
//
// Reconstruction: every stored request span carries the fingerprint and
// the control version of the configuration it was served with. The
// fingerprint is computed once per configuration load, never per request,
// from a hash of each section; the hashes (never the configuration) are
// kept by fingerprint, so a trace can later say whether the configuration
// changed since, and which sections.
//
// Replay (ee/requestreplay): an operator resends the sent view of a captured request as a
// new request, under the operator's own identity and limits, with
// origin=replay and a link to the request it replays. Behind its own flag
// (request_replay) and permission (requests:replay); it never reuses the
// original caller's key, IDs or budget.

const (
	requestReplayFlag = "request_replay"
	permRequestReplay = "requests:replay"
)

// configPrint is the fingerprint of one configuration snapshot.
type configPrint struct {
	cfg         *config.Config
	fingerprint string
	version     int64
	sections    map[string]string
	// stored says the section list reached the database; lastTry is when
	// that was last attempted, so a failed write is tried again.
	stored  atomic.Bool
	lastTry atomic.Int64
}

// configPrintCache keeps the prints of the newest configurations: the
// live one (read without a lock) and the few snapshots requests that
// began before a reload still hold.
type configPrintCache struct {
	latest  atomic.Pointer[configPrint]
	mu      sync.Mutex
	entries []*configPrint
}

const configPrintsKept = 4

func hash16(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// configSections hashes a configuration by section, named as in the
// configuration file: each top-level key, one level down for objects, and
// one entry per element of a list whose elements have an id
// (models[chat-default]). Values are hashes only.
func configSections(c *config.Config) (map[string]string, error) {
	raw, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	var top map[string]any
	if err := yaml.Unmarshal(raw, &top); err != nil {
		return nil, err
	}
	hashed := func(v any) string {
		// encoding/json writes map keys in order: the same value always
		// hashes the same.
		b, err := json.Marshal(v)
		if err != nil {
			return "unhashable"
		}
		return hash16(b)
	}
	out := map[string]string{}
	for name, value := range top {
		switch v := value.(type) {
		case map[string]any:
			// An empty section has no entry: a first element then reads
			// as that element added, not as the section replaced.
			if len(v) == 0 {
				continue
			}
			if len(v) > 512 {
				out[name] = hashed(value)
				continue
			}
			for sub, item := range v {
				out[name+"."+sub] = hashed(item)
			}
		case []any:
			if len(v) == 0 {
				continue
			}
			entries := map[string]string{}
			named := len(v) <= 2000
			for _, item := range v {
				object, _ := item.(map[string]any)
				key, _ := object["id"].(string)
				if key == "" {
					key, _ = object["team"].(string)
				}
				if _, seen := entries[name+"["+key+"]"]; key == "" || len(key) > 128 || seen {
					named = false
					break
				}
				entries[name+"["+key+"]"] = hashed(item)
			}
			if !named {
				out[name] = hashed(value)
				continue
			}
			for k, h := range entries {
				out[k] = h
			}
		default:
			out[name] = hashed(value)
		}
	}
	return out, nil
}

// configPrintOf is the print of a configuration snapshot, computed once:
// when the control plane publishes it (primeConfigPrint) or, for the
// configuration the process started with, by the first request that needs
// it. version is the control version of the snapshot when the caller
// knows it.
func (s *Server) configPrintOf(c *config.Config, version *int64) *configPrint {
	if c == nil {
		return nil
	}
	if p := s.configPrints.latest.Load(); p != nil && p.cfg == c {
		s.storeConfigPrint(p)
		return p
	}
	s.configPrints.mu.Lock()
	var p *configPrint
	for _, e := range s.configPrints.entries {
		if e.cfg == c {
			p = e
			break
		}
	}
	if p == nil {
		p = &configPrint{cfg: c}
		if version != nil {
			p.version = *version
		} else {
			p.version = s.version.Load()
		}
		if sections, err := configSections(c); err == nil {
			keys := make([]string, 0, len(sections))
			for k := range sections {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var all bytes.Buffer
			for _, k := range keys {
				all.WriteString(k + "=" + sections[k] + "\n")
			}
			p.fingerprint, p.sections = hash16(all.Bytes()), sections
		}
		s.configPrints.entries = append([]*configPrint{p}, s.configPrints.entries...)
		if len(s.configPrints.entries) > configPrintsKept {
			s.configPrints.entries = s.configPrints.entries[:configPrintsKept]
		}
	}
	if c == s.config.Load() {
		s.configPrints.latest.Store(p)
	}
	s.configPrints.mu.Unlock()
	s.storeConfigPrint(p)
	return p
}

// primeConfigPrint computes the print of a configuration the control plane
// just published, so no request computes it; nothing with the flag off.
func (s *Server) primeConfigPrint(c *config.Config, version int64) {
	if c != nil && c.Features[traceExplorerFlag] {
		s.configPrintOf(c, &version)
	}
}

// storeConfigPrint keeps a print's section list in the database, once; a
// failed write is tried again after half a minute.
func (s *Server) storeConfigPrint(p *configPrint) {
	if p.fingerprint == "" || s.store == nil || p.stored.Load() {
		return
	}
	now := time.Now().Unix()
	if last := p.lastTry.Load(); now-last < 30 || !p.lastTry.CompareAndSwap(last, now) {
		return
	}
	go func() {
		defer corekit.RecoverWorker(s.log, "configFingerprint")
		ctx, cancel := s.backgroundStoreContext(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.store.PutConfigFingerprint(ctx, p.fingerprint, p.version, p.sections); err != nil {
			s.log.Warn("config_fingerprint_not_stored", "fingerprint", p.fingerprint, "error", err)
			return
		}
		p.stored.Store(true)
	}()
}

// configFingerprint is the fingerprint of the live configuration.
func (s *Server) configFingerprint() string {
	if p := s.configPrintOf(s.config.Load(), nil); p != nil {
		return p.fingerprint
	}
	return ""
}

// policySections names the sections a request of team, model and provider
// read: its team's policy, its model and its provider.
func policySections(team, model, provider string) []string {
	out := []string{}
	for _, pair := range [][2]string{{"team_policies", team}, {"models", model}, {"providers", provider}} {
		if pair[1] != "" && len(pair[1]) <= 128 {
			out = append(out, pair[0]+"["+pair[1]+"]")
		}
	}
	return out
}

// currentSections are the section hashes of the live configuration.
func (s *Server) currentSections() map[string]string {
	if p := s.configPrintOf(s.config.Load(), nil); p != nil {
		return p.sections
	}
	return nil
}

// policyRevisions are the hashes, at the time of a request, of the policy
// sections it read: three lookups in the map computed at the load. With
// team_policy_enforcement the team's policy may be a stored override the
// configuration does not hold: teamRev, computed where the request read
// it, is then the team policy's revision.
func policyRevisionsOf(sections map[string]string, team, model, provider, teamRev string) map[string]string {
	out := map[string]string{}
	for _, name := range policySections(team, model, provider) {
		if h, ok := sections[name]; ok {
			out[name] = h
		}
	}
	if teamRev != "" && team != "" && len(team) <= 128 {
		out["team_policies["+team+"]"] = teamRev
	}
	return out
}

// teamPolicyRevision is a revision of a team's effective policy: 16
// hexadecimal characters over its models and scopes, in order. A policy
// that changes in any entry changes it; it says nothing of the entries.
func teamPolicyRevision(p *config.TeamPolicy) string {
	if p == nil {
		return "none"
	}
	h := fnv.New64a()
	for _, list := range [][]string{p.AllowedModels, p.Scopes} {
		for _, v := range list {
			_, _ = io.WriteString(h, v)
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte{1})
	}
	var b [8]byte
	return hex.EncodeToString(h.Sum(b[:0]))
}

// livePolicyRevisions are the revisions in force now of the policies a
// span of team, model and provider read, computed as the request path
// computes them.
func (s *Server) livePolicyRevisions(ctx context.Context, c *config.Config, team, model, provider string) map[string]string {
	rev := ""
	if c.Features["team_policy_enforcement"] && team != "" && s.identityRepository() != nil {
		if policy, _, err := s.teamCeiling(ctx, c, team); err == nil {
			rev = teamPolicyRevision(policy)
		}
	}
	return policyRevisionsOf(s.currentSections(), team, model, provider, rev)
}

// traceConfiguration answers the configuration a request span ran with
// against the one in force now: the two fingerprints and versions and,
// for a reader of the configuration (config:read), the sections that
// differ. A fingerprint the gateway did not keep says so.
func (s *Server) traceConfiguration(w http.ResponseWriter, r *http.Request) {
	session, teams, ok := s.explorerReady(w, r)
	if !ok {
		return
	}
	traceID, spanID := r.PathValue("trace_id"), r.URL.Query().Get("span_id")
	if !telemetry.ValidTraceID(traceID) || !spanIDPattern.MatchString(spanID) {
		problem(w, 400, "invalid_span_id", "Invalid trace or span ID")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	sp, err := s.readStoredSpan(ctx, traceID, spanID, teams)
	if errors.Is(err, pgx.ErrNoRows) {
		problem(w, 404, "span_not_found", "Span not found")
		return
	}
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	var attrs struct {
		Fingerprint string            `json:"config_fingerprint"`
		Version     *int64            `json:"config_version"`
		Policies    map[string]string `json:"policy_revisions"`
		Lossy       string            `json:"translation_lossy"`
	}
	_ = json.Unmarshal(sp.Attributes, &attrs)
	current := s.configFingerprint()
	// The policies the request read, then and now: the names are the
	// span's own team, model and provider, which its reader already sees.
	type policyView struct {
		Section string `json:"section"`
		State   string `json:"state"`
	}
	policies := []policyView{}
	if attrs.Fingerprint != "" {
		live := s.livePolicyRevisions(ctx, s.current(r), sp.TeamID, sp.Model, sp.Provider)
		for _, name := range policySections(sp.TeamID, sp.Model, sp.Provider) {
			then, was := attrs.Policies[name]
			now, is := live[name]
			switch {
			case was && is && then == now:
				policies = append(policies, policyView{name, "unchanged"})
			case was && is:
				policies = append(policies, policyView{name, "changed"})
			case was:
				policies = append(policies, policyView{name, "removed"})
			case is:
				policies = append(policies, policyView{name, "added"})
			}
		}
	}
	body := map[string]any{"trace_id": traceID, "span_id": spanID, "recorded": attrs.Fingerprint != "", "fingerprint": attrs.Fingerprint, "version": attrs.Version,
		"current": map[string]any{"fingerprint": current, "version": s.version.Load()}, "same": attrs.Fingerprint != "" && attrs.Fingerprint == current, "policies": policies}
	if attrs.Lossy != "" {
		body["translation_lossy"] = strings.Split(attrs.Lossy, ",")
	}
	if attrs.Fingerprint == "" || attrs.Fingerprint == current || !effectiveConsolePermissions(session)["config:read"] || corekit.ScopedConsoleRole(session.Role) {
		// The names of the changed sections are configuration: shown to a
		// gateway-wide reader of it only.
		body["changes_shown"] = false
		corekit.WriteJSON(w, 200, body)
		return
	}
	then, _, firstSeen, found, err := s.store.ConfigFingerprint(ctx, attrs.Fingerprint)
	if err != nil {
		s.explorerFailure(w, r, err)
		return
	}
	body["changes_shown"], body["known"] = found, found
	if found {
		now := s.currentSections()
		changed, added, removed := []string{}, []string{}, []string{}
		for k, v := range then {
			if cur, ok := now[k]; !ok {
				removed = append(removed, k)
			} else if cur != v {
				changed = append(changed, k)
			}
		}
		for k := range now {
			if _, ok := then[k]; !ok {
				added = append(added, k)
			}
		}
		sort.Strings(changed)
		sort.Strings(added)
		sort.Strings(removed)
		body["changed"], body["added"], body["removed"], body["first_seen"] = changed, added, removed, firstSeen
	}
	corekit.WriteJSON(w, 200, body)
}

// spanTeams are the distinct teams of a trace's request spans.
func spanTeams(spans []store.SpanRow) []string {
	out := []string{}
	for _, sp := range spans {
		if sp.Kind == store.SpanKindRequest && !corekit.ContainsString(out, sp.TeamID) {
			out = append(out, sp.TeamID)
		}
	}
	return out
}

type replayOfKey struct{}

// replayOf is the request a replay replays, for its span.
func replayOf(ctx context.Context) string {
	v, _ := ctx.Value(replayOfKey{}).(string)
	return v
}

// replayDispatch sends a replay through the gateway's own handler as the
// operator's request in the team: the session Playground's identity (its
// own key ID, principal and owner, so quotas, rate limits, caches and the
// ledger are the operator's), origin=replay and the link to the original.
func (s *Server) replayDispatch(base context.Context, r *http.Request, team, original, route string, body []byte) (*httptest.ResponseRecorder, error) {
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		return nil, errNoStorage
	}
	session, _ := s.readSession(r)
	actor := corekit.ConsoleActor(session)
	caller := &config.Key{ID: corekit.BoundText("replay:"+team+":"+actor, 128), Principal: actor, Team: team, Kind: "virtual", AllowedModels: []string{"*"}, Scopes: []string{"route:*"}}
	if session.UserID != "" {
		caller.Owner = &config.KeyOwner{Kind: "user", ID: session.UserID}
	}
	ctx := context.WithValue(base, playgroundCallerKey{}, caller)
	ctx = context.WithValue(ctx, callLinkKey{}, &callLink{origin: "replay", parent: original})
	ctx = context.WithValue(ctx, replayOfKey{}, original)
	inner, err := http.NewRequestWithContext(ctx, "POST", route, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	inner.RemoteAddr, inner.Host, inner.RequestURI = r.RemoteAddr, r.Host, route
	inner.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, inner)
	return out, nil
}

// replaySent reveals a captured record for a replay (audited as such) and
// returns its sent view; ok is false when the response is already written,
// found is false when the record is not the reader's or is gone.
func (s *Server) replaySent(w http.ResponseWriter, r *http.Request, all bool, readable []string, captureID string) (sent eehooks.ReplaySent, found, ok bool) {
	c := s.current(r)
	session, _ := s.readSession(r)
	grant, ok := s.contentReader(w, r, session)
	if !ok {
		return sent, false, false
	}
	rec, err := s.store.RevealContentCapture(store.WithAuditActor(r.Context(), corekit.ConsoleActor(session)), store.ContentCaptureFilter{All: all, Teams: readable, ID: captureID}, requestIDOf(r), func(team string) string {
		if !contentAccessFor(c, session, grant, team).Sent {
			return ""
		}
		return "replay"
	})
	if errors.Is(err, store.ErrContentCaptureNotFound) {
		return sent, false, true
	}
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "Captured content unavailable", err)
		return sent, false, false
	}
	keys, err := config.ContentEncryptionKeys(c.Storage)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decrypted", errContentKeyMissing)
		return sent, false, false
	}
	plain, err := openContent(keys, rec)
	if err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decrypted", err)
		return sent, false, false
	}
	defer clear(plain)
	var doc contentPlain
	if err := json.Unmarshal(plain, &doc); err != nil {
		s.fail(w, r, 503, "encryption_unavailable", "Captured content cannot be decoded", errContentUndecryptable)
		return sent, false, false
	}
	side := doc.Sent
	if side != nil && side.SameAsReceived && doc.Request != nil {
		same := *doc.Request
		same.Dialect = side.Dialect
		side = &same
	}
	if side == nil {
		return sent, true, true
	}
	sent.Kept, sent.Truncated, sent.Dialect = true, side.Truncated, side.Dialect
	body, err := sideBytes(side)
	if err != nil || bytes.Contains(body, []byte(contentMediaScheme)) {
		sent.MediaApart = true
		return sent, true, true
	}
	sent.Body = body
	return sent, true, true
}

// traceReplays lists the replay links of a trace's requests for a reader
// of the trace (request_replay, ee/requestreplay).
func (s *Server) traceReplays(r *http.Request, spans []store.SpanRow) []store.RequestReplay {
	if eehooks.TraceReplays == nil || !s.current(r).Features[requestReplayFlag] || s.store == nil {
		return nil
	}
	return eehooks.TraceReplays(serverHost{s}, r, spans)
}
