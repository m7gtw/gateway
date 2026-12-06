package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/extensions"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Sandboxed extension runtime.
//
// The gateway stores plugin versions, verifies their signatures against the
// boot-trusted keys on every load, and runs the active approved version in a
// fresh wazero instance per call. Lifecycle: an administrator uploads a
// signed version (approved at once) or reviews a team submission and
// approves it with a trusted signature; activating a version is a hot
// install or upgrade, and rollback reactivates the previous one, on every
// replica, without a restart: each execution reads the active version and
// the team binding live. The inventory never executes code.

type extensionRuntime struct {
	once   sync.Once
	engine *extensions.Engine
	jsOnce sync.Once
	js     *extensions.JSEngine
	jsErr  error
	// code mode admission per team, separate from plugin calls.
	codeMu      sync.Mutex
	codeTeams   map[string]int
	codeTotal   int
	codeRefused int64
	// lastPrune is the unix time of this replica's last retention pass.
	lastPrune atomic.Int64
	pruning   atomic.Bool
}

// executionRecordTimeout bounds the first write of an execution audit
// record. It runs on the request path (a guardrail plugin, a code-mode
// program), so it stays short: a slow database must not hold the answer,
// and no configured bound raises it, nor does it take a slot from the
// background share the sweeps use. A write it cuts off is not lost: the
// deferred writer retries it.
const executionRecordTimeout = 2 * time.Second

// recordExecution writes the audit record of one plugin or code-mode
// execution. A write that fails for a reason that can pass goes to the
// deferred writer (usage_retry.go), which retries it in the background,
// keyed on the execution's ID, and counts and logs any record it has to
// give up (gateway_deferred_writes_dropped_total); a record the database
// refuses for good is counted as rejected. record is its class.
func (s *Server) recordExecution(parent context.Context, record string, x store.ExtensionExecution) {
	// timeout-policy:fixed the audit write on the request path stays short whatever the configured bounds; a write it cuts off goes to the deferred writer, so a longer bound only delays the answer
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), executionRecordTimeout)
	cancel = s.watchStep(ctx, "execution_record", cancel)
	err := s.store.RecordExtensionExecution(ctx, x)
	cancel()
	if err == nil {
		return
	}
	s.log.WarnContext(parent, "extension_audit_failed", "execution_id", x.ID, "error", err)
	if !retryableUsageWrite(err) {
		s.usageRetries().drop(usageRetryJob{record: record, id: x.ID}, telemetry.DropRejected)
		return
	}
	// The retry keeps the execution's time, not its own.
	x.CreatedAt = time.Now()
	s.usageRetries().addAudit(record, x.ID, func(ctx context.Context) error {
		return s.store.RecordExtensionExecution(ctx, x)
	})
}

// pruneExecutions runs one bounded retention pass at most every ten
// minutes per replica, off the request path.
func (s *Server) pruneExecutions() {
	now := time.Now().Unix()
	if now-s.ext.lastPrune.Load() < 600 || !s.ext.pruning.CompareAndSwap(false, true) {
		return
	}
	s.ext.lastPrune.Store(now)
	go func() {
		defer s.ext.pruning.Store(false)
		defer corekit.RecoverWorker(s.log, "extension_audit_prune")
		ctx, cancel := s.backgroundStoreContext(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := s.store.PruneExtensionExecutions(ctx, s.base.Extensions.Effective().AuditRetentionDays, 5000); err != nil {
			s.log.Warn("extension_audit_prune_failed", "error", err)
		}
	}()
}

func (s *Server) extensionEngine() *extensions.Engine {
	s.ext.once.Do(func() {
		x := s.base.Extensions.Effective()
		s.ext.engine = extensions.NewEngine(extensions.Ceilings{MaxModuleBytes: x.MaxModuleBytes, MaxMemoryPages: x.MaxMemoryPages, MaxTimeout: x.MaxTimeout(),
			MaxOutputBytes: x.MaxOutputBytes, MaxInputBytes: x.MaxInputBytes, MaxConcurrency: x.MaxConcurrency, TeamMaxConcurrency: x.TeamMaxConcurrency,
			MaxHTTPCalls: x.HTTP.MaxCalls, MaxHTTPBodyBytes: x.HTTP.MaxResponseBytes})
	})
	return s.ext.engine
}

func (s *Server) extensionKeys() []extensions.TrustedKey {
	keys := []extensions.TrustedKey{}
	for _, k := range s.base.Extensions.TrustedKeys {
		keys = append(keys, extensions.TrustedKey{ID: k.ID, PublicKey: k.PublicKey})
	}
	return keys
}

func newExecutionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "xe_" + hex.EncodeToString(b)
}

func (s *Server) extensionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/extensions", s.listExtensions)
	mux.HandleFunc("POST /api/admin/extensions", s.uploadExtension)
	mux.HandleFunc("POST /api/admin/extensions/submissions", s.submitExtension)
	mux.HandleFunc("GET /api/admin/extensions/executions", s.listExtensionExecutions)
	mux.HandleFunc("POST /api/admin/extensions/{id}/versions/{version}/approve", func(w http.ResponseWriter, r *http.Request) { s.reviewExtension(w, r, true) })
	mux.HandleFunc("POST /api/admin/extensions/{id}/versions/{version}/reject", func(w http.ResponseWriter, r *http.Request) { s.reviewExtension(w, r, false) })
	mux.HandleFunc("POST /api/admin/extensions/{id}/activate", s.activateExtension)
	mux.HandleFunc("POST /api/admin/extensions/{id}/rollback", s.rollbackExtension)
	mux.HandleFunc("PUT /api/admin/extensions/{id}/bindings/{team}", s.bindExtension)
	mux.HandleFunc("DELETE /api/admin/extensions/{id}/bindings/{team}", s.unbindExtension)
	mux.HandleFunc("PUT /api/admin/extensions/{id}/bindings/{team}/secrets/{name}", s.setExtensionSecret)
	mux.HandleFunc("DELETE /api/admin/extensions/{id}/bindings/{team}/secrets/{name}", s.deleteExtensionSecret)
}

func (s *Server) extensionsReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, bool) {
	if !s.requireSession(w, r, write) {
		return adminSession{}, false
	}
	if !s.current(r).Features["extensions"] {
		problem(w, 404, "feature_disabled", "Extensions are disabled")
		return adminSession{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return adminSession{}, false
	}
	session, _ := s.readSession(r)
	return session, true
}

// extensionTeams is nil for global roles; team roles see global plugins and
// those of their teams, with only their teams' bindings and executions.
func (s *Server) extensionTeams(r *http.Request, session adminSession, manage bool) []string {
	if globalMCPRole(session.Role) {
		return nil
	}
	if manage {
		return corekit.KeyAdminTeams(s.current(r), session)
	}
	return append([]string{}, session.TeamIDs...)
}

func (s *Server) extensionProblem(w http.ResponseWriter, r *http.Request, err error) {
	var refused extensions.ErrRefused
	switch {
	case errors.As(err, &refused):
		problem(w, 422, "extension_refused", refused.Error())
	case errors.Is(err, store.ErrExtensionNotFound):
		problem(w, 404, "not_found", "Extension, version, binding or secret not found")
	case errors.Is(err, store.ErrExtensionDuplicate):
		problem(w, 409, "extension_version_exists", "This version already exists; versions are immutable")
	case errors.Is(err, store.ErrExtensionOwner):
		problem(w, 409, "extension_owner", "The extension ID belongs to another owner or kind")
	case errors.Is(err, store.ErrExtensionVersion):
		problem(w, 409, "extension_version_state", "The version state does not allow this change")
	case errors.Is(err, store.ErrExtensionTeam):
		problem(w, 400, "team_not_found", "Use an active team")
	default:
		s.fail(w, r, 503, "storage_unavailable", "Extension storage unavailable", err)
	}
}

// versionView adds what can be known without executing code: the
// signature verdict against the current trusted keys and whether this
// replica has the version loaded.
type versionView struct {
	store.ExtensionVersion
	SignatureVerdict string `json:"signature_verdict"`
	LoadStatus       string `json:"load_status"`
}

type extensionView struct {
	store.Extension
	Versions []versionView `json:"versions"`
}

func (s *Server) listExtensions(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.ListExtensions(ctx, s.extensionTeams(r, session, false), "")
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	loaded := map[string]bool{}
	for _, p := range s.extensionEngine().Loaded() {
		loaded[p.Manifest.ID+"@"+p.Manifest.Version+"#"+p.Digest] = true
	}
	keys := s.extensionKeys()
	views := make([]extensionView, 0, len(items))
	for _, e := range items {
		v := extensionView{Extension: e, Versions: []versionView{}}
		for _, ver := range e.Versions {
			verdict := extensions.SignatureUnsigned
			if m, err := extensions.DecodeManifest(ver.Manifest); err != nil {
				verdict = extensions.SignatureInvalid
			} else if ver.Signature != "" {
				verdict = extensions.Verify(keys, m, ver.ModuleSHA256, &extensions.Signature{KeyID: ver.SignatureKeyID, Value: ver.Signature})
			}
			status := "not_loaded"
			if loaded[e.ID+"@"+ver.Version+"#"+ver.ModuleSHA256] {
				status = "loaded"
			}
			v.Versions = append(v.Versions, versionView{ExtensionVersion: ver, SignatureVerdict: verdict, LoadStatus: status})
		}
		views = append(views, v)
	}
	c := s.current(r)
	body := map[string]any{"data": views, "trusted_keys": s.base.Extensions.TrustedKeyFingerprints(), "extensions": extensionsView(s.base.Extensions), "counters": s.extensionEngine().Counters(),
		"abi": extensions.ABI, "host_functions": extensions.GrantableHostFunctions,
		"features": map[string]bool{"guardrails": c.Features["extension_guardrails"], "submissions": c.Features["extension_submissions"], "javascript": c.Features["extension_javascript"], "code_mode": c.Features["mcp_code_mode"]}}
	if c.Features["extension_javascript"] {
		body["javascript_runtime"] = map[string]string{"source": extensions.QuickJSSource, "sha256": extensions.QuickJSSHA256, "license": "MIT"}
	}
	corekit.WriteManagedJSON(w, 200, body)
}

type uploadInput struct {
	Manifest     json.RawMessage `json:"manifest"`
	ModuleBase64 string          `json:"module_base64"`
	// Source is the JavaScript text of a manifest with runtime
	// "javascript", in place of module_base64; its UTF-8 bytes are what the
	// signature covers.
	Source    *string               `json:"source"`
	Signature *extensions.Signature `json:"signature"`
	Activate  bool                  `json:"activate"`
	TeamID    string                `json:"team_id"`
	Notes     string                `json:"notes"`
}

// decodeUpload reads a version upload; the module is base64 in JSON, so the
// body bound follows the module ceiling.
func (s *Server) decodeUpload(w http.ResponseWriter, r *http.Request) (uploadInput, extensions.Manifest, []byte, bool) {
	var in uploadInput
	limit := int64(s.base.Extensions.Effective().MaxModuleBytes)*4/3 + 64<<10
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	decodeErr := dec.Decode(&in)
	if decodeErr == nil && dec.Decode(new(any)) != io.EOF {
		decodeErr = errors.New("trailing data")
	}
	// A body cut at the bound is a size refusal, not malformed JSON: JSON
	// escaping can make a JavaScript source longer on the wire than the
	// base64 bound expects.
	if mbe := new(http.MaxBytesError); errors.As(decodeErr, &mbe) {
		problem(w, 413, "module_too_large", "The upload body exceeds 4/3 of extensions.max_module_bytes plus 64 KiB")
		return in, extensions.Manifest{}, nil, false
	}
	if decodeErr != nil {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return in, extensions.Manifest{}, nil, false
	}
	m, err := extensions.DecodeManifest(in.Manifest)
	if err != nil {
		problem(w, 400, "invalid_manifest", err.Error())
		return in, m, nil, false
	}
	var module []byte
	if m.Runtime == extensions.RuntimeJavaScript {
		// JavaScript plugins need the JavaScript runtime flag as well as
		// the guardrail flag that runs them.
		if c := s.current(r); !c.Features["extension_javascript"] || !c.Features["extension_guardrails"] {
			problem(w, 404, "feature_disabled", "JavaScript plugins need extension_javascript and extension_guardrails")
			return in, m, nil, false
		}
		if in.Source == nil || in.ModuleBase64 != "" || *in.Source == "" || !utf8.ValidString(*in.Source) || strings.ContainsRune(*in.Source, 0) {
			problem(w, 400, "invalid_source", "A javascript manifest takes source: the plugin's JavaScript text, without module_base64")
			return in, m, nil, false
		}
		module = []byte(*in.Source)
	} else {
		var err error
		module, err = base64.StdEncoding.DecodeString(in.ModuleBase64)
		if err != nil || in.Source != nil || len(module) < 8 || !bytes.Equal(module[:4], []byte("\x00asm")) {
			problem(w, 400, "invalid_module", "module_base64 must be a base64 WebAssembly binary")
			return in, m, nil, false
		}
	}
	if len(module) > s.base.Extensions.Effective().MaxModuleBytes {
		problem(w, 413, "module_too_large", "The module exceeds extensions.max_module_bytes")
		return in, m, nil, false
	}
	if utf8.RuneCountInString(in.Notes) > 500 || strings.ContainsRune(in.Notes, 0) {
		problem(w, 400, "invalid_request", "Notes are limited to 500 characters")
		return in, m, nil, false
	}
	return in, m, module, true
}

// uploadExtension stores an administrator's signed version. The module is
// compiled and its imports checked before it is stored, so a version that
// cannot load never becomes approved.
func (s *Server) uploadExtension(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	in, m, module, ok := s.decodeUpload(w, r)
	if !ok {
		return
	}
	if in.TeamID != "" {
		problem(w, 400, "invalid_request", "team_id belongs to submissions")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 30*time.Second)
	defer cancel()
	if _, err := s.extensionEngine().Load(ctx, s.extensionKeys(), m, module, in.Signature); err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	stored := false
	defer func() {
		if !stored {
			s.extensionEngine().Release(ctx, m.ID, m.Version)
		}
	}()
	v, err := s.store.CreateExtensionVersion(ctx, store.ExtensionVersionInput{ExtensionID: m.ID, Version: m.Version, Kind: m.Kind, Manifest: m.Canonical(), Module: module,
		ModuleSHA256: extensions.ModuleDigest(module), SignatureKeyID: in.Signature.KeyID, Signature: in.Signature.Value, SubmittedBy: corekit.ConsoleActor(session), Notes: in.Notes}, requestIDOf(r))
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	if in.Activate {
		if _, err = s.store.ActivateExtensionVersion(ctx, m.ID, m.Version, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
			s.extensionProblem(w, r, err)
			return
		}
		stored = true
		s.extensionEngine().Unload(ctx, m.ID, m.Version)
	} else {
		// Loaded only to validate; the active version stays as it was.
		s.extensionEngine().Release(ctx, m.ID, m.Version)
	}
	corekit.WriteManagedJSON(w, 201, v)
}

// submitExtension lets a team administrator propose a version for a team it
// administers. It carries no signature and runs nowhere until a global
// administrator approves it with a trusted one.
func (s *Server) submitExtension(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	if !s.current(r).Features["extension_submissions"] {
		problem(w, 404, "feature_disabled", "Extension submissions are disabled")
		return
	}
	in, m, module, ok := s.decodeUpload(w, r)
	if !ok {
		return
	}
	teams := s.extensionTeams(r, session, true)
	if in.TeamID == "" || in.Signature != nil || in.Activate || teams != nil && !slices.Contains(teams, in.TeamID) {
		problem(w, 403, "team_forbidden", "Submit an unsigned version only for a team you administer")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	v, err := s.store.CreateExtensionVersion(ctx, store.ExtensionVersionInput{ExtensionID: m.ID, Version: m.Version, Kind: m.Kind, Manifest: m.Canonical(), Module: module,
		ModuleSHA256: extensions.ModuleDigest(module), SubmittedTeam: in.TeamID, SubmittedBy: corekit.ConsoleActor(session), Notes: in.Notes}, requestIDOf(r))
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, v)
}

// reviewExtension approves a pending version with a signature by a trusted
// key over the stored manifest and module, or rejects it. Approval signs
// exactly what was submitted: it cannot change egress, secrets, host
// functions or limits.
func (s *Server) reviewExtension(w http.ResponseWriter, r *http.Request, approve bool) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Signature *extensions.Signature `json:"signature"`
		Notes     string                `json:"notes"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	if utf8.RuneCountInString(in.Notes) > 500 || strings.ContainsRune(in.Notes, 0) {
		problem(w, 400, "invalid_request", "Notes are limited to 500 characters")
		return
	}
	id, version := r.PathValue("id"), r.PathValue("version")
	ctx, cancel := s.adminStoreContext(r.Context(), 30*time.Second)
	defer cancel()
	meta, err := s.store.ExtensionVersionMeta(ctx, id, version)
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	if meta.Status != "pending_review" {
		s.extensionProblem(w, r, store.ErrExtensionVersion)
		return
	}
	keyID, value := "", ""
	if approve {
		if in.Signature == nil {
			problem(w, 400, "signature_required", "Approval needs a signature by a trusted key")
			return
		}
		m, err := extensions.DecodeManifest(meta.Manifest)
		if err != nil {
			problem(w, 422, "extension_refused", "invalid_manifest: "+err.Error())
			return
		}
		if c := s.current(r); m.Runtime == extensions.RuntimeJavaScript && (!c.Features["extension_javascript"] || !c.Features["extension_guardrails"]) {
			problem(w, 404, "feature_disabled", "JavaScript plugins need extension_javascript and extension_guardrails")
			return
		}
		module, err := s.store.ExtensionModule(ctx, id, version)
		if err != nil {
			s.extensionProblem(w, r, err)
			return
		}
		if extensions.ModuleDigest(module) != meta.ModuleSHA256 {
			problem(w, 422, "extension_refused", "module_digest: the stored module does not match its digest")
			return
		}
		if _, err = s.extensionEngine().Load(ctx, s.extensionKeys(), m, module, in.Signature); err != nil {
			s.extensionProblem(w, r, err)
			return
		}
		s.extensionEngine().Release(ctx, id, version)
		keyID, value = in.Signature.KeyID, in.Signature.Value
	}
	v, err := s.store.ReviewExtensionVersion(ctx, id, version, approve, keyID, value, corekit.ConsoleActor(session), in.Notes, requestIDOf(r))
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, v)
}

func (s *Server) activateExtension(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Version string `json:"version"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	if in.Version != "" && !extensions.ValidVersion(in.Version) {
		problem(w, 400, "invalid_request", "version must be MAJOR.MINOR.PATCH, or empty to deactivate")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	e, err := s.store.ActivateExtensionVersion(ctx, r.PathValue("id"), in.Version, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	s.extensionEngine().Unload(ctx, e.ID, e.ActiveVersion)
	corekit.WriteManagedJSON(w, 200, e)
}

func (s *Server) rollbackExtension(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.ListExtensions(ctx, nil, r.PathValue("id"))
	if err == nil && len(items) == 0 {
		err = store.ErrExtensionNotFound
	}
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	if items[0].PreviousVersion == "" {
		problem(w, 409, "extension_no_previous", "There is no previous version to roll back to")
		return
	}
	e, err := s.store.ActivateExtensionVersion(ctx, items[0].ID, items[0].PreviousVersion, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	s.extensionEngine().Unload(ctx, e.ID, e.ActiveVersion)
	corekit.WriteManagedJSON(w, 200, e)
}

// bindingScope checks that the session may bind team to the plugin: global
// administrators any team; team administrators their administered teams.
// A team-owned plugin binds only to its owner.
func (s *Server) bindingScope(w http.ResponseWriter, r *http.Request, session adminSession) (store.Extension, bool) {
	team := r.PathValue("team")
	if teams := s.extensionTeams(r, session, true); teams != nil && !slices.Contains(teams, team) {
		problem(w, 403, "team_forbidden", "Manage bindings only for a team you administer")
		return store.Extension{}, false
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListExtensions(ctx, []string{team}, r.PathValue("id"))
	if err == nil && len(items) == 0 {
		err = store.ErrExtensionNotFound
	}
	if err != nil {
		s.extensionProblem(w, r, err)
		return store.Extension{}, false
	}
	return items[0], true
}

// activeManifest is the manifest of the plugin's active version.
func activeManifest(e store.Extension) (extensions.Manifest, bool) {
	for _, v := range e.Versions {
		if v.Version == e.ActiveVersion && v.Status == "approved" {
			m, err := extensions.DecodeManifest(v.Manifest)
			return m, err == nil
		}
	}
	return extensions.Manifest{}, false
}

func (s *Server) bindExtension(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Enabled *bool    `json:"enabled"`
		Egress  []string `json:"egress"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	e, ok := s.bindingScope(w, r, session)
	if !ok {
		return
	}
	m, active := activeManifest(e)
	if !active {
		problem(w, 409, "extension_inactive", "Bind a plugin with an active approved version")
		return
	}
	if in.Egress == nil {
		in.Egress = []string{}
	}
	slices.Sort(in.Egress)
	in.Egress = slices.Compact(in.Egress)
	// A binding can only narrow the signed manifest's egress.
	for _, origin := range in.Egress {
		if !extensions.ValidOrigin(origin) || !slices.Contains(m.Egress, origin) {
			problem(w, 400, "egress_forbidden", "Egress must be origins listed in the plugin's signed manifest")
			return
		}
	}
	enabled := in.Enabled == nil || *in.Enabled
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.UpsertExtensionBinding(ctx, e.ID, r.PathValue("team"), enabled, in.Egress, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"extension_id": e.ID, "team_id": r.PathValue("team"), "enabled": enabled, "egress": in.Egress})
}

func (s *Server) unbindExtension(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	e, ok := s.bindingScope(w, r, session)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.DeleteExtensionBinding(ctx, e.ID, r.PathValue("team"), corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func extensionSecretLabel(id, team, name string) string {
	return "extension-secret:" + id + ":" + team + ":" + name
}

func (s *Server) setExtensionSecret(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Value string `json:"value"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	e, ok := s.bindingScope(w, r, session)
	if !ok {
		return
	}
	name := r.PathValue("name")
	m, active := activeManifest(e)
	if !active || !slices.Contains(m.Secrets, name) {
		problem(w, 400, "secret_forbidden", "Set only secrets the active version's signed manifest names")
		return
	}
	if len(in.Value) < 1 || len(in.Value) > 4096 || strings.ContainsAny(in.Value, "\r\n\x00") {
		problem(w, 400, "invalid_secret", "The secret must be 1-4096 bytes on one line")
		return
	}
	ct, err := encryptProviderSecret(s.base, extensionSecretLabel(e.ID, r.PathValue("team"), name), in.Value)
	if err != nil {
		s.fail(w, r, 503, "secret_encryption_unavailable", "Secrets cannot be encrypted", err)
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.SetExtensionSecret(ctx, e.ID, r.PathValue("team"), name, ct, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteExtensionSecret(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, true)
	if !ok {
		return
	}
	e, ok := s.bindingScope(w, r, session)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.DeleteExtensionSecret(ctx, e.ID, r.PathValue("team"), r.PathValue("name"), corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listExtensionExecutions(w http.ResponseWriter, r *http.Request) {
	session, ok := s.extensionsReady(w, r, false)
	if !ok {
		return
	}
	hook := r.URL.Query().Get("hook")
	if hook != "" && hook != "guardrail_input" && hook != "guardrail_output" && hook != "code_mode" {
		problem(w, 400, "invalid_filter", "hook must be guardrail_input, guardrail_output or code_mode")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	items, err := s.store.ListExtensionExecutions(ctx, s.extensionTeams(r, session, false), hook, 200)
	if err != nil {
		s.extensionProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": items})
}

// errExtensionUnavailable covers every reason a plugin cannot answer: flag
// off, no active version, a refused load, a failed or refused call.
type errExtensionUnavailable struct{ reason string }

func (e errExtensionUnavailable) Error() string { return "extension unavailable: " + e.reason }

// extensionCall is one hook execution for the calling team.
type extensionCall struct {
	id, team, keyID, hook, requestID string
	input                            []byte
	// verdict names the plugin's decision for the audit row (allow, deny,
	// redact); never content.
	verdict func(output []byte) string
}

// runExtension executes the active version of a plugin for one team and
// records the execution. notApplicable is true when a team-owned plugin is
// asked to run for another team: it never does.
func (s *Server) runExtension(ctx context.Context, c *config.Config, call extensionCall) (out extensions.Outcome, notApplicable bool, err error) {
	if !c.Features["extensions"] || s.store == nil {
		return out, false, errExtensionUnavailable{"disabled"}
	}
	target, err := s.store.ExtensionTargetFor(ctx, call.id, call.team)
	if err != nil {
		return out, false, errExtensionUnavailable{"not_found"}
	}
	if target.OwnerTeam != "" && target.OwnerTeam != call.team {
		return out, true, nil
	}
	if target.ActiveVersion == "" || target.ModuleSHA256 == "" {
		return out, false, errExtensionUnavailable{"inactive"}
	}
	record := store.ExtensionExecution{ID: newExecutionID(), Runtime: "wasm", Hook: call.hook, ExtensionID: target.ID, Version: target.ActiveVersion, ModuleSHA256: target.ModuleSHA256,
		TeamID: call.team, KeyID: call.keyID, RequestID: call.requestID}
	defer func() {
		if record.Outcome == "" {
			return
		}
		record.DurationMS = int(out.Duration / time.Millisecond)
		record.HTTPCalls, record.HTTPDenied, record.OutputBytes = out.HTTPCalls, out.HTTPDenied, len(out.Output)
		s.recordExecution(ctx, telemetry.DeferredExtensionAudit, record)
		s.pruneExecutions()
	}()
	m, err := extensions.DecodeManifest(target.Manifest)
	if err != nil {
		record.Outcome = "load_refused"
		return out, false, errExtensionUnavailable{"invalid_manifest"}
	}
	record.Runtime = m.RuntimeName()
	// A JavaScript version stays inert while its runtime flag is off, even
	// when it was activated before the flag was turned off.
	if m.Runtime == extensions.RuntimeJavaScript && !c.Features["extension_javascript"] {
		record.Outcome = "runtime_disabled"
		return out, false, errExtensionUnavailable{"disabled"}
	}
	plugin, err := s.loadedExtension(ctx, target, m)
	// A loaded version was verified with its manifest when it loaded; the
	// row read now must still be that manifest, or a database edit could
	// widen egress or secrets without a signature.
	if err == nil && !bytes.Equal(plugin.Manifest.Canonical(), m.Canonical()) {
		err = errors.New("stored manifest differs from the verified one")
	}
	if err != nil {
		record.Outcome = "load_refused"
		s.log.WarnContext(ctx, "extension_load_refused", "extension_id", target.ID, "version", target.ActiveVersion, "error", err)
		return out, false, errExtensionUnavailable{"load_refused"}
	}
	inv := extensions.Invocation{Team: call.team, Input: call.input}
	if target.Bound && target.Enabled {
		inv.HTTP = s.extensionHTTP(target, plugin.Manifest, call.team)
	}
	out = plugin.Invoke(ctx, inv)
	record.Outcome = out.Status
	if out.Status == extensions.StatusOK && call.verdict != nil {
		record.Verdict = call.verdict(out.Output)
	}
	if out.Status != extensions.StatusOK {
		return out, false, errExtensionUnavailable{out.Status}
	}
	return out, false, nil
}

// loadedExtension returns the compiled active version, loading it from the
// store (and verifying its signature again) on first use on this replica.
// Other versions of the plugin are released.
func (s *Server) loadedExtension(ctx context.Context, target store.ExtensionTarget, m extensions.Manifest) (*extensions.Plugin, error) {
	engine := s.extensionEngine()
	for _, p := range engine.Loaded() {
		if p.Manifest.ID == target.ID && p.Manifest.Version == target.ActiveVersion && p.Digest == target.ModuleSHA256 {
			return p, nil
		}
	}
	module, err := s.store.ExtensionModule(ctx, target.ID, target.ActiveVersion)
	if err != nil {
		return nil, err
	}
	p, err := engine.Load(ctx, s.extensionKeys(), m, module, &extensions.Signature{KeyID: target.SignatureKeyID, Value: target.Signature})
	if err != nil {
		return nil, err
	}
	engine.Unload(ctx, target.ID, target.ActiveVersion)
	return p, nil
}

// extensionHTTP is the http_call implementation for one team: the
// destination must be in the signed manifest and the team's binding, a
// secret reference must be named by both and set for this team, and the
// request goes through the pinned, redirect-free egress client.
func (s *Server) extensionHTTP(target store.ExtensionTarget, m extensions.Manifest, team string) func(context.Context, extensions.HTTPRequest) (extensions.HTTPResponse, error) {
	x := s.base.Extensions.Effective()
	allowed := map[string]bool{}
	for _, origin := range target.Egress {
		if slices.Contains(m.Egress, origin) {
			allowed[origin] = true
		}
	}
	return func(ctx context.Context, req extensions.HTTPRequest) (extensions.HTTPResponse, error) {
		u, err := url.Parse(req.URL)
		if err != nil {
			return extensions.HTTPResponse{}, extensions.ErrHTTPDenied
		}
		origin := strings.ToLower(u.Scheme + "://" + u.Host)
		if !allowed[origin] {
			return extensions.HTTPResponse{}, extensions.ErrHTTPDenied
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(x.HTTP.TimeoutMS)*time.Millisecond)
		defer cancel()
		httpReq, err := http.NewRequestWithContext(ctx, req.Method, req.URL, strings.NewReader(req.Body))
		if err != nil {
			return extensions.HTTPResponse{}, err
		}
		var secrets []string
		defer func() {
			for i := range secrets {
				secrets[i] = ""
			}
		}()
		for _, h := range req.Headers {
			value := h.Value
			if h.Secret != "" {
				if !slices.Contains(m.Secrets, h.Secret) || !slices.Contains(target.Secrets, h.Secret) {
					return extensions.HTTPResponse{}, extensions.ErrHTTPDenied
				}
				ct, err := s.store.ExtensionSecretCiphertext(ctx, target.ID, team, h.Secret)
				if err != nil || ct == nil {
					return extensions.HTTPResponse{}, extensions.ErrHTTPDenied
				}
				secret, err := decryptProviderSecret(s.base, extensionSecretLabel(target.ID, team, h.Secret), ct)
				if err != nil {
					return extensions.HTTPResponse{}, extensions.ErrHTTPDenied
				}
				secrets = append(secrets, secret)
				value += secret
			}
			httpReq.Header.Add(h.Name, value)
		}
		client, err := mcpclient.NewHTTPClient(origin, mcpclient.NetworkPolicy{AllowedOrigins: []string{origin}, AllowedPrivateCIDRs: x.HTTP.AllowedPrivate, AllowLoopbackHTTP: x.HTTP.AllowLoopback})
		if err != nil {
			return extensions.HTTPResponse{}, extensions.ErrHTTPDenied
		}
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := client.Do(httpReq)
		if err != nil {
			return extensions.HTTPResponse{}, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(x.HTTP.MaxResponseBytes)+1))
		if err != nil {
			return extensions.HTTPResponse{}, err
		}
		if len(body) > x.HTTP.MaxResponseBytes {
			return extensions.HTTPResponse{}, extensions.ErrHTTPTooLarge
		}
		// A service that echoes the credential back must not hand it to
		// the plugin.
		for _, secret := range secrets {
			if secret != "" && bytes.Contains(body, []byte(secret)) {
				s.log.WarnContext(ctx, "extension_secret_echo_refused", slog.String("extension_id", target.ID), slog.String("team_id", team))
				return extensions.HTTPResponse{}, extensions.ErrHTTPDenied
			}
		}
		return extensions.HTTPResponse{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: string(body)}, nil
	}
}

// extensionsHTTPView leaves out allow_loopback_http and allowed_private_cidrs:
// they widen the plugin egress boundary, which is boot trust
// (https://m7gtw.com/docs/reference/configuration-parity/), so the API says what a plugin may spend, not
// where it may reach.
type extensionsHTTPView struct {
	MaxCalls         int `json:"max_calls"`
	TimeoutMS        int `json:"timeout_ms"`
	MaxResponseBytes int `json:"max_response_bytes"`
}

// extensionsConfigView is the extensions block under its YAML names, without
// trusted_keys (served as fingerprints beside it) and the egress trust above.
type extensionsConfigView struct {
	MaxModuleBytes     int                   `json:"max_module_bytes"`
	MaxMemoryPages     int                   `json:"max_memory_pages"`
	MaxTimeoutMS       int                   `json:"max_timeout_ms"`
	MaxInputBytes      int                   `json:"max_input_bytes"`
	MaxOutputBytes     int                   `json:"max_output_bytes"`
	MaxConcurrency     int                   `json:"max_concurrency"`
	TeamMaxConcurrency int                   `json:"team_max_concurrency"`
	AuditRetentionDays int                   `json:"audit_retention_days"`
	HTTP               extensionsHTTPView    `json:"http"`
	CodeMode           config.CodeModeConfig `json:"code_mode"`
}

func extensionsView(x config.ExtensionsConfig) extensionsConfigView {
	e := x.Effective()
	return extensionsConfigView{MaxModuleBytes: e.MaxModuleBytes, MaxMemoryPages: e.MaxMemoryPages, MaxTimeoutMS: e.MaxTimeoutMS, MaxInputBytes: e.MaxInputBytes, MaxOutputBytes: e.MaxOutputBytes, MaxConcurrency: e.MaxConcurrency, TeamMaxConcurrency: e.TeamMaxConcurrency, AuditRetentionDays: e.AuditRetentionDays,
		HTTP: extensionsHTTPView{MaxCalls: e.HTTP.MaxCalls, TimeoutMS: e.HTTP.TimeoutMS, MaxResponseBytes: e.HTTP.MaxResponseBytes}, CodeMode: e.CodeMode}
}
