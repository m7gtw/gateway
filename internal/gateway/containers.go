package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Containers API. A container is the sandbox where the
// Responses code interpreter (and the hosted shell) runs code. It lives at
// the provider, and one provider account holds the containers of every
// team: its list returns all of them, and its routes answer for any ID.
//
// Signed IDs would protect the routes but not the list,
// which must show only the caller's containers, and the IDs the provider
// writes into Responses output (code_interpreter_call.container_id,
// container_file_citation) would have to be rewritten everywhere. So the
// gateway keeps an ownership row per container instead, like fine-tuning
// jobs, and IDs stay the provider's own. Every route and every
// container a Responses call names is looked up with the caller's owner
// before the provider is called; the list pages that table.
//
// The owner is the key's team, or the key when it has no team: the same
// rule as conversations, the other Responses state a team shares.

const (
	containerBodyLimit    = 8 << 20
	containerRefreshLimit = 4
	containerMaxFileIDs   = 20
	containerMaxRefs      = 32
)

var (
	// Provider container and container file IDs (cntr_…, cfile_…); the
	// pattern keeps separators and dot segments out of upstream paths.
	containerIDPattern = lazyregexp.New(`^[A-Za-z0-9_-]{1,128}$`)
	// States after which the provider will not run anything in a container.
	containerTerminal = map[string]bool{"expired": true, "deleted": true}
)

func (s *Server) containersEnabled(r *http.Request) bool {
	f := s.current(r).Features
	return f["openai_responses"] && f["containers"]
}

func (s *Server) containerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/containers", s.createContainer)
	mux.HandleFunc("GET /v1/containers", s.listContainers)
	mux.HandleFunc("GET /v1/containers/{id}", s.retrieveContainer)
	mux.HandleFunc("DELETE /v1/containers/{id}", s.deleteContainer)
	mux.HandleFunc("POST /v1/containers/{id}/files", s.uploadContainerFile)
	mux.HandleFunc("GET /v1/containers/{id}/files", s.containerFileRoute(http.MethodGet, false, false))
	mux.HandleFunc("GET /v1/containers/{id}/files/{file_id}", s.containerFileRoute(http.MethodGet, true, false))
	mux.HandleFunc("DELETE /v1/containers/{id}/files/{file_id}", s.containerFileRoute(http.MethodDelete, true, false))
	mux.HandleFunc("GET /v1/containers/{id}/files/{file_id}/content", s.containerFileRoute(http.MethodGet, true, true))

	mux.HandleFunc("GET /api/admin/containers", s.listContainersAdmin)
	mux.HandleFunc("DELETE /api/admin/containers/{id}", s.deleteContainerAdmin)
}

// containerCaller gates every container route on the flag, storage and the
// Responses scope: containers only exist to serve Responses tools, and the
// owner check, not a new scope, is what isolates them.
func (s *Server) containerCaller(w http.ResponseWriter, r *http.Request) *config.Key {
	return s.containerCallerFor(w, r, s.callerFor)
}

// containerCallerFor is containerCaller with the admission to use: the
// container list is answered from the gateway's records (callerForStored).
func (s *Server) containerCallerFor(w http.ResponseWriter, r *http.Request, admit func(http.ResponseWriter, *http.Request, string) *config.Key) *config.Key {
	if !s.containersEnabled(r) {
		problem(w, 404, "feature_disabled", "Containers are disabled")
		return nil
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Container storage unavailable", errNoStorage)
		return nil
	}
	k := admit(w, r, "route:responses")
	if k != nil {
		if u := usageFor(r); u != nil {
			u.operation = "containers"
		}
	}
	return k
}

func (s *Server) containerProblem(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrIdentityNotFound) {
		problem(w, 404, "container_not_found", "Unknown container ID")
		return
	}
	s.failAs(w, r, "container_storage_failed", 503, "storage_unavailable", "Container storage unavailable", err)
}

// containerCall sends one call to the provider with its own span and
// attempt log, so a container operation is traceable end to end.
func (s *Server) containerCall(ctx context.Context, p *config.Provider, method, path, contentType string, payload []byte) (*http.Response, error) {
	if err := s.providerNetworkCheck(ctx, p); err != nil {
		return nil, err
	}
	parent := telemetry.FromContext(ctx)
	attempt := parent.Child()
	started := time.Now()
	resp, err := s.forwardMethod(telemetry.ContextWithSpan(ctx, attempt), method, p, path, contentType, payload)
	if providerNotSent(err) {
		return nil, err
	}
	status := upstreamErrorStatus(ctx, err)
	if resp != nil {
		status = resp.StatusCode
	}
	s.tracer.Record(telemetry.Span{Context: attempt, Name: method + " provider.containers", Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: parent.RequestID, Provider: p.ID})
	spanAttempt(ctx, attempt, started, status, err, p.ID, "", "", "", "containers", method, false, false)
	s.log.LogAttrs(ctx, slog.LevelInfo, "upstream_attempt", slog.String("request_id", parent.RequestID), slog.String("correlation_id", parent.RequestID), slog.String("trace_id", parent.TraceID), slog.String("span_id", attempt.SpanID), slog.String("parent_span_id", parent.SpanID), slog.String("provider", p.ID), slog.String("capability", "containers"), slog.Int("status", status), slog.Int64("duration_ms", time.Since(started).Milliseconds()))
	return resp, err
}

// relayContainerResponse copies a provider answer as it came.
func (s *Server) relayContainerResponse(w http.ResponseWriter, r *http.Request, resp *http.Response, provider string) {
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	if v := resp.Header.Get("Content-Disposition"); v != "" {
		w.Header().Set("Content-Disposition", v)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Gateway-Provider", provider)
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	w.WriteHeader(resp.StatusCode)
	s.relayStream(w, r, resp.Body, provider)
}

// containerFileUpload is the multipart body of POST /containers/{id}/files
// with one file part, the only form the gateway sends: a file_id field
// would name a provider file, which belongs to the whole account.
func containerFileUpload(filename string, content []byte) ([]byte, string) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("file", filename)
	_, _ = part.Write(content)
	_ = mw.Close()
	return body.Bytes(), mw.FormDataContentType()
}

// containerFiles resolves gateway file IDs of the caller's team. Another
// team's file, an unknown ID and a provider file ID answer the same, so
// file IDs cannot be probed. A key without a team owns no files: gateway
// files always have a team, so the empty team matches none.
func (s *Server) containerFiles(w http.ResponseWriter, r *http.Request, k *config.Key, ids []string) ([]store.File, bool) {
	files := []store.File{}
	for _, id := range ids {
		f, err := s.store.GetFile(r.Context(), id, k.Team, true)
		if errors.Is(err, store.ErrIdentityNotFound) {
			problem(w, 404, "file_not_found", "File "+id+" not found; upload it to /v1/files with a key of your team")
			return nil, false
		}
		if err != nil {
			s.containerProblem(w, r, err)
			return nil, false
		}
		files = append(files, f)
	}
	return files, true
}

func (s *Server) createContainer(w http.ResponseWriter, r *http.Request) {
	k := s.containerCaller(w, r)
	if k == nil {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Creating a container takes no query parameters")
		return
	}
	body, ok := readConversationBody(w, r)
	if !ok {
		return
	}
	var name, alias string
	if json.Unmarshal(body["name"], &name) != nil || strings.TrimSpace(name) == "" {
		problem(w, 400, "invalid_request", "name is required")
		return
	}
	if responseFieldPresent(body["model"]) && (json.Unmarshal(body["model"], &alias) != nil || alias == "") {
		problem(w, 400, "invalid_model", "model must be a model alias")
		return
	}
	delete(body, "model")
	var fileIDs []string
	if responseFieldPresent(body["file_ids"]) {
		if json.Unmarshal(body["file_ids"], &fileIDs) != nil || len(fileIDs) > containerMaxFileIDs || slices.Contains(fileIDs, "") {
			problem(w, 400, "invalid_request", "file_ids must be an array of at most 20 file IDs")
			return
		}
	}
	// The gateway copies the files into the container itself, after it
	// exists: the provider would read file_ids as provider files.
	delete(body, "file_ids")
	if !inlineSkillsOnly(body["skills"]) {
		problem(w, 400, "invalid_request", "skills must be inline; a skill_reference names a provider skill of the whole account")
		return
	}
	c := s.current(r)
	provider := s.conditionalStatefulHome(w, r, k, alias, "Containers", "containers", "the container")
	if provider == nil {
		return
	}
	if u := usageFor(r); u != nil {
		u.provider = provider.ID
		if alias != "" {
			model, _ := c.ResolveModel(alias)
			u.model = servedName(r, alias, model)
		}
	}
	files, ok := s.containerFiles(w, r, k, slices.Compact(slices.Sorted(slices.Values(fileIDs))))
	if !ok {
		return
	}
	charge, ok := s.reserveCall(w, r, func() quotaCall { return containerQuotaCall(provider, body["memory_limit"]) })
	if !ok {
		return
	}
	defer s.settleCall(r, charge)
	payload, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(r.Context(), c.Network.TotalTimeout())
	defer cancel()
	charge.send()
	resp, err := s.containerCall(ctx, provider, http.MethodPost, "/containers", "application/json", payload)
	if providerNotSent(err) {
		charge.unsent()
	}
	if err != nil {
		s.upstreamFailed(w, r, ctx, provider.ID, err)
		return
	}
	defer resp.Body.Close()
	charge.answer(resp.StatusCode, false)
	if resp.StatusCode >= 300 {
		passProviderError(w, resp)
		return
	}
	doc, raw, err := readProviderJSON(resp)
	var id string
	if err == nil && (json.Unmarshal(doc["id"], &id) != nil || !containerIDPattern.MatchString(id)) {
		err = errors.New("provider returned no container id")
	}
	// A container with its ID is the provider's proof that it exists, and
	// it is billed from then on, even if the gateway deletes it below.
	charge.answer(resp.StatusCode, err == nil)
	if err != nil {
		s.log.ErrorContext(r.Context(), "container_create_unreadable", "provider", provider.ID, "error", err)
		// gateway:problem-logged container_create_unreadable records provider response decoding cause
		problem(w, 502, "upstream_error", "Provider returned an unreadable container")
		return
	}
	// Cleanup outlives the client: a container no team can see must not
	// stay behind because the caller hung up.
	cleanup := context.WithoutCancel(r.Context())
	row := store.Container{ID: id, Owner: conversationOwner(k), TeamID: k.Team, KeyID: k.ID, ProviderID: provider.ID, RequestID: telemetry.FromContext(r.Context()).RequestID}
	applyContainerSnapshot(&row, doc, raw)
	if row.Name == "" {
		row.Name = name
	}
	if _, err := s.store.CreateContainer(cleanup, row); err != nil {
		s.log.ErrorContext(r.Context(), "container_ownership_failed", "provider", provider.ID, "container", id, "error", err)
		s.dropContainer(cleanup, provider, id)
		// gateway:problem-logged container_ownership_failed records database cause before cleanup
		problem(w, 503, "storage_unavailable", "Container storage unavailable; the provider container was deleted")
		return
	}
	for _, f := range files {
		upload, contentType := containerFileUpload(f.Filename, f.Content)
		copied, err := s.containerCall(ctx, provider, http.MethodPost, "/containers/"+url.PathEscape(id)+"/files", contentType, upload)
		if err == nil && copied.StatusCode < 300 {
			_, _ = io.Copy(io.Discard, io.LimitReader(copied.Body, 1<<20))
			copied.Body.Close()
			continue
		}
		// A container without the files the caller asked for is not the
		// container it asked for: remove it and report why.
		s.dropContainer(cleanup, provider, id)
		if err == nil {
			defer copied.Body.Close()
			passProviderError(w, copied)
			return
		}
		s.upstreamFailed(w, r, ctx, provider.ID, err)
		return
	}
	w.Header().Set("X-Gateway-Provider", provider.ID)
	// gateway:problem-logged forwardMethod provider_response_failed owns upstream HTTP failure metadata
	corekit.WriteManagedJSON(w, resp.StatusCode, json.RawMessage(raw))
}

// containerQuotaCall is the rate a container reserves against: the
// provider connection and the container's memory limit (1g when the
// request names none, as the provider documents). A limit the provider
// does not document cannot be priced.
func containerQuotaCall(p *config.Provider, memory json.RawMessage) quotaCall {
	call := quotaCall{unit: config.QuotaUnitContainer, providerID: p.ID, model: "container", variant: "1g", connection: config.QuotaConnection(*p)}
	if responseFieldPresent(memory) {
		var limit string
		if json.Unmarshal(memory, &limit) != nil || limit != "1g" && limit != "4g" && limit != "16g" && limit != "64g" {
			call.reason = "container_memory_limit_not_priced"
			return call
		}
		call.variant = limit
	}
	return call
}

// dropContainer deletes a container the caller will not get, and records
// it gone. Best effort: a failure is logged, never shown to the caller.
func (s *Server) dropContainer(ctx context.Context, p *config.Provider, id string) {
	// timeout-policy:outbound best-effort delete at the provider, kept short so a dead provider does not hold the caller
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := s.containerCall(call, p, http.MethodDelete, "/containers/"+url.PathEscape(id), "", nil)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
			err = errors.New("status " + strconv.Itoa(resp.StatusCode))
		}
	}
	if err != nil {
		s.log.WarnContext(ctx, "container_cleanup_failed", "provider", p.ID, "container", id, "error", err)
	}
	if err := s.store.MarkContainerDeleted(ctx, id); err != nil {
		s.log.WarnContext(ctx, "container_mark_deleted_failed", "container", id, "error", err)
	}
}

// inlineSkillsOnly accepts an absent skills list or one whose skills are
// all inline. A skill_reference names a skill stored at the provider for
// the whole account, which no team owns through the gateway.
func inlineSkillsOnly(raw json.RawMessage) bool {
	if !responseFieldPresent(raw) {
		return true
	}
	var skills []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &skills) != nil {
		return false
	}
	for _, skill := range skills {
		if skill.Type != "inline" {
			return false
		}
	}
	return true
}

// applyContainerSnapshot copies the fields the gateway indexes from a
// provider container object.
func applyContainerSnapshot(row *store.Container, doc map[string]json.RawMessage, raw []byte) {
	var name, status string
	_ = json.Unmarshal(doc["name"], &name)
	_ = json.Unmarshal(doc["status"], &status)
	if status == "" {
		status = "unknown"
	}
	row.Name, row.Status, row.Snapshot = name, status, raw
}

// containerFor resolves a container of the caller's owner and the provider
// holding it. Another owner's container, an unknown ID and a malformed one
// are the same 404, and none reaches the provider.
func (s *Server) containerFor(w http.ResponseWriter, r *http.Request) (store.Container, *config.Provider, *config.Key, bool) {
	k := s.containerCaller(w, r)
	if k == nil {
		return store.Container{}, nil, nil, false
	}
	// The lookup is the check: only IDs the gateway recorded, which are
	// provider IDs matching containerIDPattern, ever reach a provider path.
	row, err := s.store.GetContainer(r.Context(), r.PathValue("id"), conversationOwner(k))
	if err != nil {
		s.containerProblem(w, r, err)
		return row, nil, nil, false
	}
	p := openAIProvider(s.current(r), row.ProviderID)
	if p == nil {
		problem(w, 404, "container_not_found", "The provider of this container is no longer configured")
		return row, nil, nil, false
	}
	if u := usageFor(r); u != nil {
		u.provider = p.ID
	}
	return row, p, k, true
}

// recordContainer stores what the provider said about a container. An
// object about another container never overwrites this one.
func (s *Server) recordContainer(ctx context.Context, row store.Container, doc map[string]json.RawMessage, raw []byte) store.Container {
	var id string
	if json.Unmarshal(doc["id"], &id) != nil || id != row.ID {
		return row
	}
	applyContainerSnapshot(&row, doc, raw)
	if err := s.store.RecordContainerSnapshot(ctx, row); err != nil {
		s.log.WarnContext(ctx, "container_snapshot_failed", "container", row.ID, "error", err)
	}
	return row
}

func (s *Server) retrieveContainer(w http.ResponseWriter, r *http.Request) {
	row, p, _, ok := s.containerFor(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Retrieving a container takes no query parameters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
	defer cancel()
	resp, err := s.containerCall(ctx, p, http.MethodGet, "/containers/"+url.PathEscape(row.ID), "", nil)
	if err != nil {
		s.upstreamFailed(w, r, ctx, p.ID, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// Gone at the provider (deleted elsewhere or cleaned up after
		// expiry): it leaves the list too.
		if err := s.store.MarkContainerDeleted(context.WithoutCancel(r.Context()), row.ID); err != nil {
			s.log.WarnContext(r.Context(), "container_mark_deleted_failed", "container", row.ID, "error", err)
		}
	}
	if resp.StatusCode >= 300 {
		passProviderError(w, resp)
		return
	}
	doc, raw, err := readProviderJSON(resp)
	if err != nil {
		s.fail(w, r, 502, "upstream_error", "Provider returned an unreadable container", err)
		return
	}
	s.recordContainer(context.WithoutCancel(r.Context()), row, doc, raw)
	w.Header().Set("X-Gateway-Provider", p.ID)
	corekit.WriteManagedJSON(w, 200, json.RawMessage(raw))
}

func (s *Server) deleteContainer(w http.ResponseWriter, r *http.Request) {
	row, p, _, ok := s.containerFor(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Deleting a container takes no query parameters")
		return
	}
	s.deleteContainerAt(w, r, row, p)
}

// deleteContainerAt deletes at the provider and, when the provider no
// longer has it (deleted now or already gone), takes the row out of every
// list and route.
func (s *Server) deleteContainerAt(w http.ResponseWriter, r *http.Request, row store.Container, p *config.Provider) {
	ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
	defer cancel()
	resp, err := s.containerCall(ctx, p, http.MethodDelete, "/containers/"+url.PathEscape(row.ID), "", nil)
	if err != nil {
		s.upstreamFailed(w, r, ctx, p.ID, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 300 || resp.StatusCode == http.StatusNotFound {
		if err := s.store.MarkContainerDeleted(context.WithoutCancel(r.Context()), row.ID); err != nil {
			s.log.WarnContext(r.Context(), "container_mark_deleted_failed", "container", row.ID, "error", err)
		}
	}
	s.relayContainerResponse(w, r, resp, p.ID)
}

// uploadContainerFile accepts the two forms OpenAI does: a multipart file,
// re-encoded with that part alone, or {"file_id": ...} naming a gateway
// file of the caller's team, whose content the gateway uploads. A provider
// file ID is not accepted: provider files belong to the whole account.
func (s *Server) uploadContainerFile(w http.ResponseWriter, r *http.Request) {
	row, p, k, ok := s.containerFor(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		problem(w, 400, "invalid_request", "Uploading a container file takes no query parameters")
		return
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var filename string
	var content []byte
	switch {
	case err == nil && media == "multipart/form-data" && params["boundary"] != "":
		r.Body = http.MaxBytesReader(w, r.Body, fileMaxBytes+64<<10)
		reader := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				problem(w, 413, "request_too_large", "Container files are limited to 50 MiB through the gateway")
				return
			}
			if part.FormName() != "file" || content != nil {
				problem(w, 400, "invalid_request", "multipart upload takes exactly one file part")
				return
			}
			filename = part.FileName()
			content, err = io.ReadAll(io.LimitReader(part, fileMaxBytes+1))
			if err != nil || len(content) > fileMaxBytes {
				problem(w, 413, "request_too_large", "Container files are limited to 50 MiB through the gateway")
				return
			}
		}
		// FileName keeps only the base name, so a path never reaches the
		// container's /mnt/data.
		if len(content) == 0 || filename == "" || len(filename) > 255 {
			problem(w, 400, "invalid_request", "a non-empty file with a name is required")
			return
		}
	case err == nil && media == "application/json":
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		var body map[string]json.RawMessage
		var id string
		d := json.NewDecoder(r.Body)
		if d.Decode(&body) != nil || d.Decode(new(any)) != io.EOF || len(body) != 1 || json.Unmarshal(body["file_id"], &id) != nil || id == "" {
			problem(w, 400, "invalid_request", `JSON upload is {"file_id": "<gateway file ID>"}`)
			return
		}
		files, ok := s.containerFiles(w, r, k, []string{id})
		if !ok {
			return
		}
		filename, content = files[0].Filename, files[0].Content
	default:
		problem(w, 415, "unsupported_media_type", "multipart/form-data with a file, or application/json with file_id")
		return
	}
	upload, contentType := containerFileUpload(filename, content)
	ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
	defer cancel()
	resp, err := s.containerCall(ctx, p, http.MethodPost, "/containers/"+url.PathEscape(row.ID)+"/files", contentType, upload)
	if err != nil {
		s.upstreamFailed(w, r, ctx, p.ID, err)
		return
	}
	defer resp.Body.Close()
	s.relayContainerResponse(w, r, resp, p.ID)
}

// containerFileRoute serves list, retrieve, delete and content of the
// files of an owned container. The container check covers its files: the
// provider answers a file only under the container that holds it.
func (s *Server) containerFileRoute(method string, item, content bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		row, p, _, ok := s.containerFor(w, r)
		if !ok {
			return
		}
		path := "/containers/" + url.PathEscape(row.ID) + "/files"
		var query string
		if item {
			file := r.PathValue("file_id")
			if !containerIDPattern.MatchString(file) {
				problem(w, 404, "container_file_not_found", "Unknown container file ID")
				return
			}
			path += "/" + file
			if content {
				path += "/content"
			}
			if query, ok = conversationQuery(w, r.URL.Query()); !ok {
				return
			}
		} else if query, ok = conversationQuery(w, r.URL.Query(), "after", "limit", "order"); !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), s.current(r).Network.TotalTimeout())
		defer cancel()
		resp, err := s.containerCall(ctx, p, method, path+query, "", nil)
		if err != nil {
			s.upstreamFailed(w, r, ctx, p.ID, err)
			return
		}
		defer resp.Body.Close()
		s.relayContainerResponse(w, r, resp, p.ID)
	}
}

// containerListQuery validates the OpenAI list parameters; anything else
// is refused rather than ignored.
func containerListQuery(w http.ResponseWriter, values url.Values) (store.ContainerQuery, bool) {
	var q store.ContainerQuery
	for name, list := range values {
		if len(list) != 1 {
			problem(w, 400, "invalid_request", name+" must appear once")
			return q, false
		}
		v := list[0]
		switch name {
		case "limit":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 100 {
				problem(w, 400, "invalid_request", "limit must be an integer from 1 to 100")
				return q, false
			}
			q.Limit = n
		case "order":
			if v != "asc" && v != "desc" {
				problem(w, 400, "invalid_request", "order must be asc or desc")
				return q, false
			}
			q.Asc = v == "asc"
		case "after":
			if !containerIDPattern.MatchString(v) {
				problem(w, 400, "invalid_request", "after must be a container ID")
				return q, false
			}
			q.After = v
		case "name":
			if v == "" || len(v) > 256 {
				problem(w, 400, "invalid_request", "name must have 1-256 characters")
				return q, false
			}
			q.Name = v
		default:
			problem(w, 400, "invalid_request", "Unsupported query parameter "+name)
			return q, false
		}
	}
	return q, true
}

// containerView is the provider object as last seen, completed from the
// row when the provider was never asked (a container a Responses call
// created) or no longer has it.
func containerView(row store.Container) json.RawMessage {
	var doc map[string]json.RawMessage
	if json.Unmarshal(row.Snapshot, &doc) != nil || doc == nil {
		doc = map[string]json.RawMessage{}
	}
	for field, value := range map[string]string{"id": row.ID, "object": "container", "name": row.Name} {
		if _, ok := doc[field]; !ok {
			doc[field], _ = json.Marshal(value)
		}
	}
	if _, ok := doc["created_at"]; !ok {
		doc["created_at"], _ = json.Marshal(row.CreatedAt.Unix())
	}
	doc["status"], _ = json.Marshal(row.Status)
	out, _ := json.Marshal(doc)
	return out
}

// refreshContainer asks the provider for a container that may still change.
// A 404 means it is gone: the row is marked deleted and shown as such this
// once. On any other failure the stored snapshot stands.
func (s *Server) refreshContainer(ctx context.Context, c *config.Config, row store.Container) store.Container {
	p := openAIProvider(c, row.ProviderID)
	// While charged usage records wait for the database, no provider is
	// called for a refresh: the stored state is shown (callerForStored).
	if p == nil || containerTerminal[row.Status] || s.usageBacklogFull() {
		return row
	}
	call, cancel := context.WithTimeout(ctx, c.Network.TotalTimeout())
	defer cancel()
	resp, err := s.containerCall(call, p, http.MethodGet, "/containers/"+url.PathEscape(row.ID), "", nil)
	if err != nil {
		return row
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		if err := s.store.MarkContainerDeleted(context.WithoutCancel(ctx), row.ID); err == nil {
			row.Status, row.Deleted = "deleted", true
		}
		return row
	}
	if resp.StatusCode >= 300 {
		return row
	}
	doc, raw, err := readProviderJSON(resp)
	if err != nil {
		return row
	}
	return s.recordContainer(context.WithoutCancel(ctx), row, doc, raw)
}

// listContainers pages the caller owner's containers from the ownership
// table, never from the provider list, which holds every team's. Rows
// that may still change are refreshed from the provider, a few at a time.
func (s *Server) listContainers(w http.ResponseWriter, r *http.Request) {
	k := s.containerCallerFor(w, r, s.callerForStored)
	if k == nil {
		return
	}
	q, ok := containerListQuery(w, r.URL.Query())
	if !ok {
		return
	}
	q.Owner = conversationOwner(k)
	rows, more, err := s.store.ListContainers(r.Context(), q)
	if err != nil {
		s.containerProblem(w, r, err)
		return
	}
	c := s.current(r)
	data := make([]json.RawMessage, len(rows))
	var wg sync.WaitGroup
	slots := make(chan struct{}, containerRefreshLimit)
	for i := range rows {
		wg.Add(1)
		go func(i int) {
			defer corekit.RecoverWorker(s.log, "listContainers")
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			data[i] = containerView(s.refreshContainer(r.Context(), c, rows[i]))
		}(i)
	}
	wg.Wait()
	page := map[string]any{"object": "list", "data": data, "has_more": more, "first_id": nil, "last_id": nil}
	if len(rows) > 0 {
		page["first_id"], page["last_id"] = rows[0].ID, rows[len(rows)-1].ID
	}
	corekit.WriteManagedJSON(w, 200, page)
}

// containerRefs collects the containers a Responses request names: the
// container of a code_interpreter tool, the container_reference of a shell
// tool, and the containers of code_interpreter_call and shell_call items in
// the input, which auto mode reuses. A tool that would create a container
// from file_ids is refused: those IDs name provider files, which belong to
// the whole account.
func containerRefs(body map[string]json.RawMessage) ([]string, string) {
	var refs []string
	add := func(raw json.RawMessage) string {
		var id string
		if json.Unmarshal(raw, &id) != nil || id == "" {
			return "container IDs must be strings"
		}
		if !slices.Contains(refs, id) {
			refs = append(refs, id)
		}
		return ""
	}
	autoFiles := func(raw json.RawMessage) bool {
		var auto struct {
			FileIDs []json.RawMessage `json:"file_ids"`
		}
		return json.Unmarshal(raw, &auto) == nil && len(auto.FileIDs) > 0
	}
	type environment struct {
		Type        string          `json:"type"`
		ContainerID json.RawMessage `json:"container_id"`
	}
	var tools []struct {
		Type        string          `json:"type"`
		Container   json.RawMessage `json:"container"`
		Environment json.RawMessage `json:"environment"`
	}
	_ = json.Unmarshal(body["tools"], &tools)
	for _, tool := range tools {
		switch tool.Type {
		case "code_interpreter":
			if len(tool.Container) > 0 && tool.Container[0] == '"' {
				if why := add(tool.Container); why != "" {
					return nil, why
				}
			} else if autoFiles(tool.Container) {
				return nil, "file_ids of an auto container name provider files; create the container with /v1/containers and gateway files, then pass its ID"
			}
		case "shell":
			var env environment
			_ = json.Unmarshal(tool.Environment, &env)
			if env.Type == "container_reference" {
				if why := add(env.ContainerID); why != "" {
					return nil, why
				}
			} else if env.Type == "container_auto" && autoFiles(tool.Environment) {
				return nil, "file_ids of an auto container name provider files; create the container with /v1/containers and gateway files, then pass its ID"
			}
		}
	}
	var input []struct {
		Type        string          `json:"type"`
		ContainerID json.RawMessage `json:"container_id"`
		Environment json.RawMessage `json:"environment"`
	}
	_ = json.Unmarshal(body["input"], &input)
	for _, item := range input {
		switch item.Type {
		case "code_interpreter_call":
			if responseFieldPresent(item.ContainerID) {
				if why := add(item.ContainerID); why != "" {
					return nil, why
				}
			}
		case "shell_call":
			var env environment
			_ = json.Unmarshal(item.Environment, &env)
			if env.Type == "container_reference" {
				if why := add(env.ContainerID); why != "" {
					return nil, why
				}
			}
		}
	}
	return refs, ""
}

// containerTarget checks every container a Responses request names
// belongs to the caller's owner and returns the provider holding them,
// which the call must go to. It writes the refusal and returns false.
func (s *Server) containerTarget(w http.ResponseWriter, r *http.Request, body map[string]json.RawMessage, k *config.Key, model *config.Model) (string, bool) {
	refs, why := containerRefs(body)
	if why != "" {
		problem(w, 400, "invalid_container", why)
		return "", false
	}
	if len(refs) == 0 {
		return "", true
	}
	if len(refs) > containerMaxRefs {
		problem(w, 400, "invalid_container", "A request may name at most 32 containers")
		return "", false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Container storage unavailable", errNoStorage)
		return "", false
	}
	provider := ""
	for _, id := range refs {
		row, err := s.store.GetContainer(r.Context(), id, conversationOwner(k))
		if errors.Is(err, store.ErrIdentityNotFound) {
			problem(w, 404, "container_not_found", "container "+id+" is unknown for this key")
			return "", false
		}
		if err != nil {
			s.containerProblem(w, r, err)
			return "", false
		}
		if provider != "" && row.ProviderID != provider {
			problem(w, 422, "conflicting_state", "The containers of this request live at different providers")
			return "", false
		}
		provider = row.ProviderID
	}
	for _, t := range model.Targets {
		if t.Provider == provider {
			return provider, true
		}
	}
	problem(w, 404, "container_not_found", "No target of this model reaches the provider of the container")
	return "", false
}

// containerClaim records, for the caller's owner, the containers a
// Responses answer shows the provider used: the ones auto mode created
// are new and become the caller's, so its follow-up container and file
// calls work. A container already recorded keeps its owner.
type containerClaim struct {
	s         *Server
	owner     string
	team      string
	key       string
	provider  string
	requestID string
	mu        sync.Mutex
	seen      map[string]bool
}

func (s *Server) newContainerClaim(r *http.Request, provider string, k *config.Key) *containerClaim {
	if !s.containersEnabled(r) || s.store == nil {
		return nil
	}
	return &containerClaim{s: s, owner: conversationOwner(k), team: k.Team, key: k.ID, provider: provider, requestID: telemetry.FromContext(r.Context()).RequestID, seen: map[string]bool{}}
}

func (c *containerClaim) observe(doc map[string]json.RawMessage) {
	for _, id := range containerIDsUsed(doc) {
		c.claim(id)
	}
}

// containerIDsUsed finds the containers a provider ran code in, in a
// response object, in the response of a stream event, or in the item of an
// output_item event. Citations are not uses: they only point at files.
func containerIDsUsed(doc map[string]json.RawMessage) []string {
	var ids []string
	var items []json.RawMessage
	_ = json.Unmarshal(doc["output"], &items)
	if raw, ok := doc["item"]; ok {
		items = append(items, raw)
	}
	var nested struct {
		Output []json.RawMessage `json:"output"`
	}
	if json.Unmarshal(doc["response"], &nested) == nil {
		items = append(items, nested.Output...)
	}
	for _, raw := range items {
		var item struct {
			Type        string `json:"type"`
			ContainerID string `json:"container_id"`
			Environment struct {
				Type        string `json:"type"`
				ContainerID string `json:"container_id"`
			} `json:"environment"`
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		id := ""
		switch {
		case item.Type == "code_interpreter_call":
			id = item.ContainerID
		case item.Type == "shell_call" && item.Environment.Type == "container_reference":
			id = item.Environment.ContainerID
		}
		// Only a well-formed provider ID is recorded: a row's ID later goes
		// into provider paths.
		if containerIDPattern.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *containerClaim) claim(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[id] {
		return
	}
	c.seen[id] = true
	// The claim runs before the event that names the container reaches the
	// client, so a follow-up call never races it; it outlives the client.
	ctx, cancel := c.s.admissionStepContext(context.Background(), "container_claim", 5*time.Second)
	defer cancel()
	mine, err := c.s.store.ClaimContainer(ctx, store.Container{ID: id, Owner: c.owner, TeamID: c.team, KeyID: c.key, ProviderID: c.provider, RequestID: c.requestID})
	if err != nil {
		c.s.log.Warn("container_claim_failed", "request_id", c.requestID, "container", id, "error", err)
		return
	}
	if !mine {
		c.s.log.Warn("container_claim_conflict", "request_id", c.requestID, "container", id, "provider", c.provider)
	}
}

// --- console ---

func (s *Server) containerAdminReady(w http.ResponseWriter, r *http.Request, write bool) (evaltypes.Scope, bool) {
	if !s.containersEnabled(r) {
		problem(w, 404, "feature_disabled", "Containers are disabled")
		return evaltypes.Scope{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Container storage unavailable", errNoStorage)
		return evaltypes.Scope{}, false
	}
	if !s.requireSession(w, r, write) {
		return evaltypes.Scope{}, false
	}
	session, _ := s.readSession(r)
	switch {
	case session.Role == "admin" || (!write && session.Role == "viewer"):
		return evaltypes.Scope{All: true}, true
	case write:
		return evaltypes.Scope{Teams: corekit.KeyAdminTeams(s.current(r), session)}, true
	default:
		return evaltypes.Scope{Teams: append([]string{}, session.TeamIDs...)}, true
	}
}

// containerAdminRow is the ownership row with the provider fields an
// operator watches: activity, expiry and memory, which drive the bill.
type containerAdminRow struct {
	store.Container
	LastActiveAt   *int64 `json:"last_active_at,omitempty"`
	ExpiresMinutes *int64 `json:"expires_after_minutes,omitempty"`
	MemoryLimit    string `json:"memory_limit,omitempty"`
}

// listContainersAdmin reads the ownership table only: the console shows
// the last state the provider reported, without calling it per row.
func (s *Server) listContainersAdmin(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.containerAdminReady(w, r, false)
	if !ok {
		return
	}
	q, ok := containerListQuery(w, r.URL.Query())
	if !ok {
		return
	}
	if q.Limit == 0 {
		q.Limit = 100
	}
	q.All, q.Teams = scope.All, scope.Teams
	rows, more, err := s.store.ListContainers(r.Context(), q)
	if err != nil {
		s.containerProblem(w, r, err)
		return
	}
	data := make([]containerAdminRow, len(rows))
	for i, row := range rows {
		var snap struct {
			LastActiveAt *int64 `json:"last_active_at"`
			ExpiresAfter *struct {
				Minutes *int64 `json:"minutes"`
			} `json:"expires_after"`
			MemoryLimit string `json:"memory_limit"`
		}
		_ = json.Unmarshal(row.Snapshot, &snap)
		data[i] = containerAdminRow{Container: row, LastActiveAt: snap.LastActiveAt, MemoryLimit: snap.MemoryLimit}
		if snap.ExpiresAfter != nil {
			data[i].ExpiresMinutes = snap.ExpiresAfter.Minutes
		}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"data": data, "has_more": more})
}

func (s *Server) deleteContainerAdmin(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.containerAdminReady(w, r, true)
	if !ok {
		return
	}
	row, err := s.store.GetContainer(r.Context(), r.PathValue("id"), "")
	// A key-owned container has no team, which no team scope contains: only
	// global roles see it.
	if err == nil && !scope.All && !corekit.ContainsString(scope.Teams, row.TeamID) {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.containerProblem(w, r, err)
		return
	}
	p := openAIProvider(s.current(r), row.ProviderID)
	if p == nil {
		problem(w, 404, "container_not_found", "The provider of this container is no longer configured")
		return
	}
	s.deleteContainerAt(w, r, row, p)
}
