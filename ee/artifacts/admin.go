package artifacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// The console's routes: the library (the pages the session may open), a
// page's detail, its sharing and its deletion, which run the same checks
// as the tools; and the settings, the runtime policy with YAML, API and
// console parity.

// ready admits a console request: the session and the route's permission
// (write needs the CSRF token), the flag, the storage. It returns the
// session as an actor.
func (m *module) ready(w http.ResponseWriter, r *http.Request, write bool) (eehooks.ArtifactActor, bool) {
	if !m.h.RequireSession(w, r, write) {
		return eehooks.ArtifactActor{}, false
	}
	if !m.h.Config(r).Features[flag] {
		m.h.Problem(w, http.StatusNotFound, "feature_disabled", "Artifacts are disabled")
		return eehooks.ArtifactActor{}, false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", errors.New("no database configured"))
		return eehooks.ArtifactActor{}, false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok, err := m.h.ArtifactSession(r)
	if err != nil || !ok {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Console session storage unavailable", errors.Join(err, errors.New("session not readable after admission")))
		return eehooks.ArtifactActor{}, false
	}
	return actor, true
}

// answer writes a tool-shaped result: the body, or a problem with its code
// and message.
func (m *module) answer(w http.ResponseWriter, r *http.Request, status int, body any) {
	if status < 400 {
		m.h.JSON(w, status, body)
		return
	}
	b, _ := body.(map[string]any)
	code, _ := b["error"].(string)
	msg, _ := b["message"].(string)
	if status >= 500 {
		m.h.Fail(w, r, status, code, msg, errors.New(code))
		return
	}
	m.h.Problem(w, status, code, msg)
}

func (m *module) library(w http.ResponseWriter, r *http.Request) {
	actor, ok := m.ready(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("limit"))
	if q.Get("limit") == "" {
		limit, err = 50, nil
	}
	if err != nil || limit < 1 || limit > 200 {
		m.h.Problem(w, http.StatusBadRequest, "invalid_limit", "limit is 1 to 200")
		return
	}
	view := q.Get("view")
	if search := strings.TrimSpace(q.Get("q")); search != "" && view == "" {
		view = "all"
	}
	if len(q.Get("q")) > 200 {
		m.h.Problem(w, http.StatusBadRequest, "invalid_query", "q is at most 200 characters")
		return
	}
	status, body := m.list(r.Context(), r, actor, view, q.Get("q"), limit)
	m.answer(w, r, status, body)
}

func (m *module) detail(w http.ResponseWriter, r *http.Request) {
	actor, ok := m.ready(w, r, false)
	if !ok {
		return
	}
	c := m.h.Config(r)
	id := r.PathValue("id")
	if !artifactID.MatchString(id) {
		m.answer(w, r, 404, map[string]any{"error": "not_found", "message": "Artifact not found"})
		return
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	a, err := m.h.Store().Artifact(step, reader(actor, c, actor.Manage), id)
	if errors.Is(err, store.ErrArtifactNotFound) {
		m.answer(w, r, 404, map[string]any{"error": "not_found", "message": "Artifact not found"})
		return
	}
	if err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", err)
		return
	}
	m.h.JSON(w, http.StatusOK, m.view(c, actor, a))
}

func (m *module) sharing(w http.ResponseWriter, r *http.Request) {
	actor, ok := m.ready(w, r, true)
	if !ok {
		return
	}
	var in shareInput
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	status, body := m.share(r.Context(), r, actor, r.PathValue("id"), in)
	m.answer(w, r, status, body)
}

func (m *module) remove(w http.ResponseWriter, r *http.Request) {
	actor, ok := m.ready(w, r, true)
	if !ok {
		return
	}
	status, body := m.delete(r.Context(), r, actor, r.PathValue("id"))
	m.answer(w, r, status, body)
}

// settingsReady admits a settings request; it needs no named user.
func (m *module) settingsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !m.h.RequireSession(w, r, write) {
		return false
	}
	if !m.h.Config(r).Features[flag] {
		m.h.Problem(w, http.StatusNotFound, "feature_disabled", "Artifacts are disabled")
		return false
	}
	if m.h.Store() == nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Configuration storage unavailable", errors.New("no database configured"))
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return true
}

// getSettings serves the policy in force, the stored override or null, the
// YAML block with its defaults, each setting's source, the storage (read
// at start) and the version. Every console role reads it, to connect a
// client; what spans every organization, the object store's pending
// objects and the ID of the store, is served only to the operator who
// edits the settings (features:manage), as the objects list is.
func (m *module) getSettings(w http.ResponseWriter, r *http.Request) {
	if !m.settingsReady(w, r, false) {
		return
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := m.h.RefreshControl(step); err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	c, version := m.h.Published()
	a := c.Artifacts
	storage := m.h.Base().Artifacts.Storage
	place := map[string]any{"location": storage.EffectiveLocation(), "engine": storage.ObjectStore.Engine, "restart_required": true}
	names := []string{}
	for _, t := range tools(c) {
		names = append(names, t.Name)
	}
	body := map[string]any{"version": version, "artifacts": a.Effective(), "override": a.Override(), "yaml": m.h.Base().Artifacts.Base(), "sources": a.Sources(), "storage": place,
		"tools": names, "scope": "mcp:artifacts", "endpoint": m.link("/v1/mcp/servers/" + config.GatewayMCPServerID + "/mcp"), "restart_required": false, "applies_to": "next_request"}
	if session, ok, _ := m.h.ArtifactSession(r); ok && session.Operate {
		// Orphans are reported with any storage: those of an object store
		// the gateway no longer configures, the database included.
		objects, err := m.h.Store().ArtifactObjectsPending(step, m.objects().id())
		if err != nil {
			m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", err)
			return
		}
		place["store"], body["objects"] = m.objects().id(), objects
	}
	m.h.JSON(w, http.StatusOK, body)
}

// writeSettings replaces (PUT) or reverts (DELETE) the runtime policy,
// versioned, audited and idempotent.
func (m *module) writeSettings(w http.ResponseWriter, r *http.Request, revert bool) {
	if !m.settingsReady(w, r, true) {
		return
	}
	raw, ok := m.h.ReadAdminJSON(w, r, 64<<10)
	if !ok {
		return
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for name := range fields {
		if name != "version" && (revert || name != "artifacts") {
			m.h.Problem(w, http.StatusBadRequest, "invalid_artifacts_settings", "Artifacts settings take version and, for PUT, the whole artifacts policy")
			return
		}
	}
	var input struct {
		Version *int64                  `json:"version"`
		Policy  *config.ArtifactsPolicy `json:"artifacts"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if err := d.Decode(&input); err != nil {
		msg := err.Error()
		if !strings.HasPrefix(msg, "artifacts") && !strings.HasPrefix(msg, "unknown artifacts") {
			msg = "artifacts must be one object with every setting"
		}
		m.h.Problem(w, http.StatusBadRequest, "invalid_artifacts_settings", "Invalid artifacts settings: "+msg)
		return
	}
	if input.Version == nil || *input.Version < 0 || !revert && input.Policy == nil {
		m.h.Problem(w, http.StatusBadRequest, "invalid_artifacts_settings", "Version required; PUT requires the whole artifacts policy; DELETE accepts version only")
		return
	}
	if input.Policy != nil {
		if err := input.Policy.Validate(); err != nil {
			m.h.Problem(w, http.StatusBadRequest, "invalid_artifacts_settings", "Invalid artifacts settings: "+err.Error())
			return
		}
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := m.h.RefreshControl(step); err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	base := m.h.Base().Artifacts
	if err := m.h.ValidCandidate(func(c *config.Config) (err error) {
		c.Artifacts, err = base.WithPolicy(input.Policy)
		return err
	}); err != nil {
		m.h.Problem(w, http.StatusBadRequest, "invalid_artifacts_settings", "Artifacts settings are not valid within the configuration")
		return
	}
	actor := "console"
	if session, ok, _ := m.h.ArtifactSession(r); ok {
		actor = session.AuditActor
	}
	// A stored policy revokes the public links it no longer allows with
	// it, so turning it back revives none; a revert leaves each replica's
	// YAML policy to its background job (store.SetArtifactsPolicy).
	_, changed, err := m.h.Store().SetArtifactsPolicy(store.WithAuditActor(step, actor), input.Policy, *input.Version, m.h.RequestID(r))
	if errors.Is(err, store.ErrConflict) {
		m.h.Problem(w, http.StatusConflict, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	if err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Configuration update unavailable", err)
		return
	}
	if changed {
		if err = m.h.RefreshControl(step); err != nil {
			m.h.Fail(w, r, http.StatusServiceUnavailable, "configuration_sync_pending", "Update committed; refresh configuration before retrying", err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// The object store's pending objects, for the operator: the list (every
// store's, with its state), the deletion of one in the store configured
// now, and the adoption of another store's objects once copied here.

// objectsPage bounds one page of the list.
const objectsPage = 200

// objectState is a pending object's state: pending or failed (a deletion
// failed) in the store configured now, or orphaned in another.
func objectState(objects *objectStore, p store.PendingArtifactObject) string {
	switch {
	case !inStore(objects, p.Store):
		return "orphaned"
	case p.Attempts > 0:
		return "failed"
	}
	return "pending"
}

// listObjects lists the pending objects oldest first, objectsPage at a
// time (cursor is the previous page's next), with the other stores pages
// and objects are recorded in, which an operator may adopt.
func (m *module) listObjects(w http.ResponseWriter, r *http.Request) {
	if !m.settingsReady(w, r, false) {
		return
	}
	var after time.Time
	name := ""
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		nanos, rest, ok := strings.Cut(cursor, ":")
		n, err := strconv.ParseInt(nanos, 10, 64)
		if !ok || err != nil || len(rest) > 512 {
			m.h.Problem(w, http.StatusBadRequest, "invalid_cursor", "cursor is the next value of the previous page")
			return
		}
		after, name = time.Unix(0, n).UTC(), rest
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	list, err := m.h.Store().ArtifactObjectList(step, after, name, objectsPage)
	if err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", err)
		return
	}
	objects := m.objects()
	others, err := m.h.Store().ArtifactOtherStores(step, objects.id())
	if err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, p := range list {
		out = append(out, map[string]any{"name": p.StorageKey, "store": p.Store, "size_bytes": p.SizeBytes, "reason": p.Reason, "attempts": p.Attempts, "last_error": p.LastError,
			"since": p.CreatedAt.UTC().Format(time.RFC3339Nano), "state": objectState(objects, p)})
	}
	var next any
	if len(list) == objectsPage {
		last := list[len(list)-1]
		next = strconv.FormatInt(last.CreatedAt.UnixNano(), 10) + ":" + last.StorageKey
	}
	m.h.JSON(w, http.StatusOK, map[string]any{"objects": out, "store": objects.id(), "other_stores": others, "next": next})
}

// removeObject deletes one pending object of the store configured now, at
// once instead of at the sweep, audited as artifacts.object_deleted; one a
// page still holds stays in the store and is only forgotten, audited as
// artifacts.object_forgotten. The audit row is written with the pending
// record's removal, in one statement, so a call that fails leaves the
// record for a retry, and the retry leaves exactly one audit row. An object
// already gone answers deleted and forgotten false; one of another store
// 409, to delete there or adopt; a write still in flight (pending as a
// write for less than five minutes) 409 too; a store failure 503, recorded
// on the object for the sweep to retry.
func (m *module) removeObject(w http.ResponseWriter, r *http.Request) {
	if !m.settingsReady(w, r, true) {
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" || len(name) > 512 {
		m.h.Problem(w, http.StatusBadRequest, "invalid_object", "Name a pending object, as the list gives it")
		return
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	db := m.h.Store()
	p, ok, err := db.PendingArtifactObjectByName(step, name)
	if err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable", err)
		return
	}
	if !ok {
		m.h.JSON(w, http.StatusOK, map[string]any{"name": name, "deleted": false, "forgotten": false})
		return
	}
	objects := m.objects()
	switch {
	case !inStore(objects, p.Store):
		m.h.Problem(w, http.StatusConflict, "object_in_other_store", "The object is in a store this gateway no longer configures: delete it there, or adopt it once copied here")
		return
	case !p.Settled:
		m.h.Problem(w, http.StatusConflict, "object_write_in_flight", "The object is a publish's write that may still commit; it can be deleted five minutes after it was written")
		return
	}
	by := objectAudit{actor: "console", requestID: m.h.RequestID(r)}
	if session, ok, _ := m.h.ArtifactSession(r); ok {
		by.actor = session.AuditActor
	}
	outcome, cause, err := m.dropObject(r.Context(), objects, store.ArtifactObject{Key: p.StorageKey, Store: p.Store}, &by)
	if err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable; the object is still listed, and the same call deletes it", err)
		return
	}
	if cause != "" {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "object_store_unavailable", "The object store did not delete the object; the sweep retries it", errors.New(cause))
		return
	}
	m.h.JSON(w, http.StatusOK, map[string]any{"name": name, "deleted": outcome == objectDeleted, "forgotten": outcome == objectForgotten})
}

// storeID is a store's fingerprint (storeFingerprint): 32 hex digits.
var storeID = lazyregexp.New(`^[0-9a-f]{32}$`)

// adoptObjects binds the pages and pending objects recorded in another
// store to the store configured now, after the operator copied that
// store's objects here: the pages read from here as before, and the pending
// objects are deleted from here by the sweep (one not copied is already
// gone). Idempotent: a second call adopts nothing.
func (m *module) adoptObjects(w http.ResponseWriter, r *http.Request) {
	if !m.settingsReady(w, r, true) {
		return
	}
	var in struct {
		Store string `json:"store"`
	}
	if !m.h.DecodeJSON(w, r, &in) {
		return
	}
	objects := m.objects()
	switch {
	case objects == nil:
		m.h.Problem(w, http.StatusConflict, "no_object_store", "artifacts.storage keeps content in the database: there is no store to adopt objects into")
		return
	case !storeID.MatchString(in.Store) || in.Store == objects.id():
		m.h.Problem(w, http.StatusBadRequest, "invalid_store", "store is another store's ID, as the objects list gives it")
		return
	}
	actor := "console"
	if session, ok, _ := m.h.ArtifactSession(r); ok {
		actor = session.AuditActor
	}
	step, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	pages, adopted, err := m.h.Store().AdoptArtifactObjects(store.WithAuditActor(step, actor), objects.id(), in.Store, m.h.RequestID(r))
	if err != nil {
		m.h.Fail(w, r, http.StatusServiceUnavailable, "storage_unavailable", "Artifact storage unavailable; what was adopted stays, and the same call adopts the rest", err)
		return
	}
	m.h.JSON(w, http.StatusOK, map[string]any{"store": in.Store, "pages": pages, "objects": adopted})
}
