package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Vector stores: stores belong to one team, other teams read them
// only through an explicit share, and every embedding goes through this
// gateway's own /v1/embeddings with the caller's key, so model allowlists,
// quotas, budgets and the usage ledger apply without a parallel path.

const (
	vectorQueryMaxChars = 2000
	vectorDocMaxBytes   = 1 << 20
	vectorEmbedBatch    = 64
	vectorMaxResults    = 20
)

func (s *Server) vectorStoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/vector_stores", s.createVectorStoreKey)
	mux.HandleFunc("GET /v1/vector_stores", s.listVectorStoresKey)
	mux.HandleFunc("GET /v1/vector_stores/{id}", s.getVectorStoreKey)
	mux.HandleFunc("DELETE /v1/vector_stores/{id}", s.deleteVectorStoreKey)
	mux.HandleFunc("POST /v1/vector_stores/{id}/documents", s.addVectorDocumentKey)
	mux.HandleFunc("GET /v1/vector_stores/{id}/documents", s.listVectorDocumentsKey)
	mux.HandleFunc("DELETE /v1/vector_stores/{id}/documents/{doc_id}", s.deleteVectorDocumentKey)
	mux.HandleFunc("POST /v1/vector_stores/{id}/search", s.searchVectorStoreKey)
	s.registerVectorStoreFiles(mux)

	mux.HandleFunc("GET /api/admin/vector-stores", s.listVectorStoresAdmin)
	mux.HandleFunc("POST /api/admin/vector-stores", s.createVectorStoreAdmin)
	mux.HandleFunc("PUT /api/admin/vector-stores/{id}/sharing", s.shareVectorStoreAdmin)
	mux.HandleFunc("DELETE /api/admin/vector-stores/{id}", s.deleteVectorStoreAdmin)
	mux.HandleFunc("GET /api/admin/vector-stores/{id}/documents", s.listVectorDocumentsAdmin)
	mux.HandleFunc("DELETE /api/admin/vector-stores/{id}/documents/{doc_id}", s.deleteVectorDocumentAdmin)
}

// vectorKey authenticates a key for the store API. A key without a team has
// no owner to scope by, so it never reaches a store.
func (s *Server) vectorKey(w http.ResponseWriter, r *http.Request, scope string) (*config.Key, store.VectorScope, bool) {
	if !s.current(r).Features["vector_stores"] {
		problem(w, 404, "feature_disabled", "Vector stores are disabled")
		return nil, store.VectorScope{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Vector store storage unavailable", errNoStorage)
		return nil, store.VectorScope{}, false
	}
	k := s.callerFor(w, r, scope)
	if k == nil {
		return nil, store.VectorScope{}, false
	}
	if k.Team == "" {
		problem(w, 403, "team_required", "Vector stores belong to a team; use a key of a team")
		return nil, store.VectorScope{}, false
	}
	if u := usageFor(r); u != nil {
		u.operation = "vector_stores"
	}
	return k, store.VectorScope{Teams: []string{k.Team}}, true
}

func (s *Server) vectorProblem(w http.ResponseWriter, r *http.Request, err error) {
	var limit store.VectorLimitError
	switch {
	case errors.As(err, &limit):
		problem(w, 409, "vector_store_limit", "Vector store limit reached: "+limit.Limit)
	case errors.Is(err, store.ErrIdentityNotFound):
		// Missing and not visible are the same answer.
		problem(w, 404, "not_found", "Vector store or document not found")
	case errors.Is(err, store.ErrVectorStoreDeclared):
		problem(w, 409, "vector_store_declared", "This vector store is declared in configuration; change it in YAML")
	case errors.Is(err, store.ErrVectorDimension):
		problem(w, 409, "embedding_dimension_mismatch", "The embedding model now returns a different dimension than the store holds")
	case errors.Is(err, store.ErrVectorUnknownTeam):
		problem(w, 400, "team_not_found", "Use active teams; a store is never shared with its owner")
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Reload and retry with the current version")
	case errors.Is(err, store.ErrIdentityExists):
		problem(w, 409, "duplicate", "Vector store already exists")
	default:
		s.failAs(w, r, "vector_store_storage_failed", 503, "storage_unavailable", "Vector store storage unavailable", err)
	}
}

func decodeVector(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil || d.Decode(new(any)) != io.EOF {
		msg := "Invalid JSON body"
		if err != nil && strings.HasPrefix(err.Error(), "json: unknown field") {
			msg = "Unsupported field: " + strings.TrimPrefix(err.Error(), "json: unknown field ")
		}
		problem(w, 400, "invalid_request", msg)
		return false
	}
	return true
}

func validVectorName(name string) bool {
	return strings.TrimSpace(name) == name && utf8.RuneCountInString(name) >= 1 && utf8.RuneCountInString(name) <= 80 && strings.IndexFunc(name, unicode.IsControl) < 0
}

// vectorStoreObject follows the OpenAI vector store object so official SDKs
// parse it; sharing is shown only to the owner.
func vectorStoreObject(v store.VectorStore, scope store.VectorScope) map[string]any {
	owner := scope.All
	for _, t := range scope.Teams {
		owner = owner || t == v.TeamID
	}
	out := map[string]any{
		"id": v.ID, "object": "vector_store", "name": v.Name, "created_at": v.CreatedAt.Unix(),
		"status": "completed", "usage_bytes": v.Bytes, "metadata": map[string]string{},
		"file_counts":     map[string]int{"in_progress": 0, "completed": v.Documents, "failed": 0, "cancelled": 0, "total": v.Documents},
		"embedding_model": v.EmbeddingModel, "chunk_count": v.Chunks, "source": v.Source,
		"access": "shared",
	}
	if owner {
		out["access"] = "owner"
		out["team"] = v.TeamID
		out["shared_with"] = v.SharedTeamIDs
	}
	return out
}

func (s *Server) createVectorStoreKey(w http.ResponseWriter, r *http.Request) {
	k, scope, ok := s.vectorKey(w, r, "vector_store:write")
	if !ok {
		return
	}
	var in struct {
		Name             string          `json:"name"`
		EmbeddingModel   string          `json:"embedding_model"`
		FileIDs          []string        `json:"file_ids"`
		ChunkingStrategy *vectorChunking `json:"chunking_strategy"`
	}
	if !decodeVector(w, r, 16<<10, &in) || !validFileIDs(w, in.FileIDs) {
		return
	}
	if (len(in.FileIDs) > 0 || in.ChunkingStrategy != nil) && !s.current(r).Features["batches"] {
		problem(w, 400, "invalid_request", "file_ids and chunking_strategy need files (the batches flag)")
		return
	}
	chars, overlap, ok := s.chunkingFor(w, r, in.ChunkingStrategy)
	if !ok {
		return
	}
	if !validVectorName(in.Name) {
		problem(w, 400, "invalid_request", "name must be 1-80 characters")
		return
	}
	if !s.current(r).EmbeddingModel(in.EmbeddingModel) {
		problem(w, 400, "invalid_model", "embedding_model must be an enabled alias that supports embeddings")
		return
	}
	if !allowed(k, in.EmbeddingModel) {
		modelForbidden(w, r, k, in.EmbeddingModel)
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 3*time.Second)
	defer cancel()
	v, err := s.store.CreateVectorStore(ctx, store.VectorStore{ID: "vs_" + corekit.RandomHex(16), TeamID: k.Team, Name: in.Name, EmbeddingModel: in.EmbeddingModel, Source: "api", CreatedBy: "key:" + k.ID}, s.current(r).VectorStoreLimits().MaxStoresPerTeam, requestIDOf(r))
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	if len(in.FileIDs) == 0 {
		corekit.WriteManagedJSON(w, 200, vectorStoreObject(v, scope))
		return
	}
	// file_ids index into the new store as one batch; a file that fails is
	// counted, never half-indexed.
	r.SetPathValue("id", v.ID)
	failed := s.attachFiles(r, k, scope, in.FileIDs, map[string]any{}, chars, overlap)
	if fresh, err := s.store.GetVectorStore(r.Context(), v.ID, scope); err == nil {
		v = fresh
	}
	out := vectorStoreObject(v, scope)
	out["file_counts"] = map[string]int{"in_progress": 0, "completed": v.Documents, "failed": len(failed), "cancelled": 0, "total": v.Documents + len(failed)}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *Server) listVectorStoresKey(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.vectorKey(w, r, "vector_store:read")
	if !ok {
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 3*time.Second)
	defer cancel()
	items, err := s.store.ListVectorStores(ctx, scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	data := make([]map[string]any, 0, len(items))
	for _, v := range items {
		data = append(data, vectorStoreObject(v, scope))
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data, "has_more": false})
}

func (s *Server) getVectorStoreKey(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.vectorKey(w, r, "vector_store:read")
	if !ok {
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 3*time.Second)
	defer cancel()
	v, err := s.store.GetVectorStore(ctx, r.PathValue("id"), scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, vectorStoreObject(v, scope))
}

func (s *Server) deleteVectorStoreKey(w http.ResponseWriter, r *http.Request) {
	k, scope, ok := s.vectorKey(w, r, "vector_store:write")
	if !ok {
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 5*time.Second)
	defer cancel()
	if err := s.store.DeleteVectorStore(ctx, r.PathValue("id"), scope, nil, "key:"+k.ID, requestIDOf(r)); err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"id": r.PathValue("id"), "object": "vector_store.deleted", "deleted": true})
}

func validVectorAttributes(attrs map[string]any) bool {
	if len(attrs) > 16 {
		return false
	}
	for key, value := range attrs {
		if key == "" || len(key) > 64 || strings.IndexFunc(key, unicode.IsControl) >= 0 {
			return false
		}
		switch v := value.(type) {
		case string:
			if len(v) > 512 {
				return false
			}
		case float64, bool:
		default:
			return false
		}
	}
	return true
}

func (s *Server) addVectorDocumentKey(w http.ResponseWriter, r *http.Request) {
	k, scope, ok := s.vectorKey(w, r, "vector_store:write")
	if !ok {
		return
	}
	var in struct {
		Title      string         `json:"title"`
		Text       string         `json:"text"`
		Attributes map[string]any `json:"attributes"`
	}
	if !decodeVector(w, r, vectorDocMaxBytes+64<<10, &in) {
		return
	}
	if strings.TrimSpace(in.Title) == "" || utf8.RuneCountInString(in.Title) > 200 || strings.IndexFunc(in.Title, unicode.IsControl) >= 0 {
		problem(w, 400, "invalid_request", "title must be 1-200 characters")
		return
	}
	if strings.TrimSpace(in.Text) == "" || len(in.Text) > vectorDocMaxBytes || !utf8.ValidString(in.Text) {
		problem(w, 400, "invalid_request", "text must be non-empty UTF-8 of at most 1 MiB")
		return
	}
	if in.Attributes == nil {
		in.Attributes = map[string]any{}
	}
	if !validVectorAttributes(in.Attributes) {
		problem(w, 400, "invalid_request", "attributes: at most 16 keys of 1-64 characters with string (≤512), number or boolean values")
		return
	}
	limits := s.current(r).VectorStoreLimits()
	doc, ok := s.ingestVectorDocument(w, r, k, scope, store.VectorDocument{ID: "doc_" + corekit.RandomHex(16), Title: in.Title, Attributes: in.Attributes}, in.Text, limits.ChunkChars, limits.ChunkOverlap)
	if ok {
		corekit.WriteManagedJSON(w, 200, vectorDocumentObject(doc))
	}
}

// ingestVectorDocument chunks, embeds as the caller and stores one document
// in the store named by the path. It writes the problem on failure.
func (s *Server) ingestVectorDocument(w http.ResponseWriter, r *http.Request, k *config.Key, scope store.VectorScope, doc store.VectorDocument, text string, chunkChars, overlap int) (store.VectorDocument, bool) {
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 3*time.Second)
	v, err := s.store.GetVectorStore(ctx, r.PathValue("id"), store.VectorScope{Teams: scope.Teams})
	cancel()
	if err == nil && v.TeamID != k.Team {
		// Shared readers see the store but never write to it.
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.vectorProblem(w, r, err)
		return doc, false
	}
	limits := s.current(r).VectorStoreLimits()
	chunks := chunkText(text, chunkChars, overlap)
	// Refuse before spending embeddings on a document that cannot fit.
	if v.Chunks+len(chunks) > limits.MaxChunks || v.Documents+1 > limits.MaxDocuments || v.Bytes+int64(len(text)) > limits.MaxBytes {
		s.vectorProblem(w, r, store.VectorLimitError{Limit: "document does not fit the remaining capacity of the store"})
		return doc, false
	}
	vectors, ok := s.embedTexts(w, r, v.EmbeddingModel, chunks, v.Dimensions)
	if !ok {
		return doc, false
	}
	stored := make([]store.VectorChunk, len(chunks))
	for i := range chunks {
		stored[i] = store.VectorChunk{Content: chunks[i], Embedding: vectors[i]}
	}
	ctx, cancel = s.admissionStepContext(r.Context(), "vector_store_ingest", 10*time.Second)
	defer cancel()
	doc.Bytes, doc.CreatedBy, doc.ChunkChars, doc.ChunkOverlap = len(text), "key:"+k.ID, chunkChars, overlap
	doc, err = s.store.AddVectorDocument(ctx, v.ID, scope, doc, stored, limits, requestIDOf(r))
	if err != nil {
		s.vectorProblem(w, r, err)
		return doc, false
	}
	doc.CreatedAt = time.Now()
	return doc, true
}

func vectorDocumentObject(d store.VectorDocument) map[string]any {
	out := map[string]any{"id": d.ID, "object": "vector_store.document", "vector_store_id": d.StoreID, "title": d.Title, "usage_bytes": d.Bytes, "chunk_count": d.Chunks, "attributes": d.Attributes, "created_at": d.CreatedAt.Unix(), "status": "completed"}
	if d.FileID != "" {
		out["file_id"] = d.FileID
	}
	return out
}

func (s *Server) listVectorDocumentsKey(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.vectorKey(w, r, "vector_store:read")
	if !ok {
		return
	}
	s.writeVectorDocuments(w, r, scope)
}

func (s *Server) writeVectorDocuments(w http.ResponseWriter, r *http.Request, scope store.VectorScope) {
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 3*time.Second)
	defer cancel()
	docs, err := s.store.ListVectorDocuments(ctx, r.PathValue("id"), scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	data := make([]map[string]any, 0, len(docs))
	for _, d := range docs {
		data = append(data, vectorDocumentObject(d))
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data, "has_more": false})
}

func (s *Server) deleteVectorDocumentKey(w http.ResponseWriter, r *http.Request) {
	k, scope, ok := s.vectorKey(w, r, "vector_store:write")
	if !ok {
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 5*time.Second)
	defer cancel()
	if err := s.store.DeleteVectorDocument(ctx, r.PathValue("id"), r.PathValue("doc_id"), scope, "key:"+k.ID, requestIDOf(r)); err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"id": r.PathValue("doc_id"), "object": "vector_store.document.deleted", "deleted": true})
}

func (s *Server) searchVectorStoreKey(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.vectorKey(w, r, "vector_store:read")
	if !ok {
		return
	}
	var in struct {
		Query          string          `json:"query"`
		MaxNumResults  *int            `json:"max_num_results"`
		RewriteQuery   bool            `json:"rewrite_query"`
		Filters        json.RawMessage `json:"filters"`
		RankingOptions *struct {
			Ranker         string   `json:"ranker"`
			ScoreThreshold *float64 `json:"score_threshold"`
		} `json:"ranking_options"`
	}
	if !decodeVector(w, r, 16<<10, &in) {
		return
	}
	n := utf8.RuneCountInString(in.Query)
	if strings.TrimSpace(in.Query) == "" || n > vectorQueryMaxChars {
		problem(w, 400, "invalid_request", "query must be a non-empty string of at most 2000 characters")
		return
	}
	// Refused rather than ignored: a caller relying on them would get
	// unfiltered or unrewritten results without knowing.
	if in.RewriteQuery || (len(in.Filters) > 0 && string(in.Filters) != "null") {
		problem(w, 422, "unsupported_search_option", "filters and rewrite_query are not supported")
		return
	}
	limit := 10
	if in.MaxNumResults != nil {
		limit = *in.MaxNumResults
	}
	if limit < 1 || limit > vectorMaxResults {
		problem(w, 400, "invalid_request", "max_num_results must be 1-20")
		return
	}
	threshold := -1.0
	if in.RankingOptions != nil {
		if in.RankingOptions.Ranker != "" && in.RankingOptions.Ranker != "auto" && in.RankingOptions.Ranker != "none" {
			problem(w, 422, "unsupported_search_option", "ranker must be auto or none")
			return
		}
		if t := in.RankingOptions.ScoreThreshold; t != nil {
			if *t < 0 || *t > 1 {
				problem(w, 400, "invalid_request", "score_threshold must be 0-1")
				return
			}
			threshold = *t
		}
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store", 3*time.Second)
	v, err := s.store.GetVectorStore(ctx, r.PathValue("id"), scope)
	cancel()
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	data := []map[string]any{}
	if v.Chunks > 0 {
		vectors, ok := s.embedTexts(w, r, v.EmbeddingModel, []string{in.Query}, v.Dimensions)
		if !ok {
			return
		}
		ctx, cancel := s.admissionStepContext(r.Context(), "vector_store_search", 10*time.Second)
		defer cancel()
		hits, err := s.store.SearchVectorStore(ctx, v.ID, scope, vectors[0], limit, threshold)
		if err != nil {
			s.vectorProblem(w, r, err)
			return
		}
		for _, h := range hits {
			fileID := h.FileID
			if fileID == "" {
				fileID = h.DocumentID
			}
			data = append(data, map[string]any{"file_id": fileID, "filename": h.Title, "score": math.Round(h.Score*1e6) / 1e6, "attributes": h.Attributes, "content": []map[string]string{{"type": "text", "text": h.Content}}})
		}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "vector_store.search_results.page", "search_query": []string{in.Query}, "data": data, "has_more": false, "next_page": nil})
}

// chunkText splits on rune windows, preferring a paragraph, sentence or word
// boundary in the last fifth of the window so chunks do not cut words.
func chunkText(text string, size, overlap int) []string {
	runes := []rune(strings.TrimSpace(text))
	var out []string
	for start := 0; start < len(runes); {
		end := start + size
		if end >= len(runes) {
			end = len(runes)
		} else {
			cut := -1
			for _, sep := range []string{"\n\n", ". ", "\n", " "} {
				window := string(runes[start+size*4/5 : end])
				if i := strings.LastIndex(window, sep); i >= 0 {
					cut = start + size*4/5 + utf8.RuneCountInString(window[:i]) + utf8.RuneCountInString(sep)
					break
				}
			}
			if cut > start {
				end = cut
			}
		}
		if chunk := strings.TrimSpace(string(runes[start:end])); chunk != "" {
			out = append(out, chunk)
		}
		if end == len(runes) {
			break
		}
		next := end - overlap
		if next <= start {
			next = end
		}
		start = next
	}
	return out
}

// embedTexts calls this gateway's /v1/embeddings as the caller, in batches.
// A refusal there (model, quota, budget, rate) is returned to the caller as
// is; the vectors come back normalized to unit length.
func (s *Server) embedTexts(w http.ResponseWriter, r *http.Request, model string, inputs []string, dims *int) ([][]float32, bool) {
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		s.fail(w, r, 503, "embeddings_unavailable", "Embedding route unavailable", errors.New("internal embeddings handler is not installed"))
		return nil, false
	}
	out := make([][]float32, 0, len(inputs))
	want := 0
	if dims != nil {
		want = *dims
	}
	for part := 0; part*vectorEmbedBatch < len(inputs); part++ {
		batch := inputs[part*vectorEmbedBatch : min((part+1)*vectorEmbedBatch, len(inputs))]
		body, _ := json.Marshal(map[string]any{"model": model, "input": batch, "encoding_format": "float"})
		// A fresh context: values set for the outer request must not leak
		// into the inner one, but cancellation must.
		ctx, cancel := context.WithCancel(context.Background())
		stop := context.AfterFunc(r.Context(), cancel)
		ctx = withCountedParent(withHelperRequest(withInternalOrigin(inheritRequestSourceIP(ctx, r)), helperVectorStore, requestIDOf(r)), r)
		req := httptest.NewRequest("POST", "/v1/embeddings", bytes.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		// The customer headers too: the inner request is resolved
		// like the client's own, so a trusted key's embeddings are charged
		// to the same customer and an untrusted key is refused the same way.
		for _, h := range []string{"Authorization", "X-Gateway-End-User", "X-Gateway-Session-Id", "X-Gateway-Tags", config.CustomerOrgHeader, config.CustomerTeamHeader, config.CustomerMemberHeader} {
			if v := r.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
		req.Header.Set("X-Request-Id", requestIDOf(r)+".e"+strconv.Itoa(part))
		parent := telemetry.FromContext(r.Context())
		if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); ok {
			req.Header.Set("traceparent", parent.Traceparent())
		}
		req.RemoteAddr = r.RemoteAddr
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		stop()
		cancel()
		if rec.Code != 200 {
			// The inner problem is already shaped for clients (model_forbidden,
			// quota_exceeded, ...); pass it through untouched.
			for _, h := range []string{"Content-Type", "Retry-After"} {
				if v := rec.Header().Get(h); v != "" {
					w.Header().Set(h, v)
				}
			}
			// gateway:problem-logged the internal embeddings gateway handler owns its replayed failure cause
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return nil, false
		}
		var resp struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float64 `json:"embedding"`
			} `json:"data"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &resp) != nil || len(resp.Data) != len(batch) {
			s.fail(w, r, 502, "embedding_invalid", "The embedding model returned an unexpected response", errors.New("embedding response does not match the batch schema"))
			return nil, false
		}
		vectors := make([][]float32, len(batch))
		for _, d := range resp.Data {
			if d.Index < 0 || d.Index >= len(batch) || vectors[d.Index] != nil {
				s.fail(w, r, 502, "embedding_invalid", "The embedding model returned an unexpected response", errors.New("embedding response does not match the batch schema"))
				return nil, false
			}
			if want == 0 {
				want = len(d.Embedding)
			}
			if len(d.Embedding) != want || want > 8192 {
				problem(w, 409, "embedding_dimension_mismatch", "The embedding model now returns a different dimension than the store holds")
				return nil, false
			}
			unit, ok := normalize(d.Embedding)
			if !ok {
				s.fail(w, r, 502, "embedding_invalid", "The embedding model returned a zero or non-finite vector", errors.New("embedding response has an invalid vector norm"))
				return nil, false
			}
			vectors[d.Index] = unit
		}
		out = append(out, vectors...)
	}
	return out, true
}

func normalize(v []float64) ([]float32, bool) {
	var sum float64
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false
		}
		sum += x * x
	}
	if sum == 0 || len(v) == 0 {
		return nil, false
	}
	norm := math.Sqrt(sum)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(x / norm)
	}
	return out, true
}

// Console API. Global administrators and viewers see every store; team roles
// see their teams' stores; writes need admin or the team_admin of the owner.

func (s *Server) vectorAdminReady(w http.ResponseWriter, r *http.Request, write bool) (adminSession, store.VectorScope, bool) {
	if !s.current(r).Features["vector_stores"] {
		problem(w, 404, "feature_disabled", "Vector stores are disabled")
		return adminSession{}, store.VectorScope{}, false
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Vector store storage unavailable", errNoStorage)
		return adminSession{}, store.VectorScope{}, false
	}
	if !s.requireSession(w, r, write) {
		return adminSession{}, store.VectorScope{}, false
	}
	session, _ := s.readSession(r)
	switch {
	case session.Role == "admin":
		return session, store.VectorScope{All: true}, true
	case !write && session.Role == "viewer":
		return session, store.VectorScope{All: true}, true
	case write:
		return session, store.VectorScope{Teams: corekit.KeyAdminTeams(s.current(r), session), SameOrganization: corekit.OrganizationAdminsEnabled(s.current(r))}, true
	default:
		return session, store.VectorScope{Teams: append([]string{}, session.TeamIDs...)}, true
	}
}

func (s *Server) listVectorStoresAdmin(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.vectorAdminReady(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	items, err := s.store.ListVectorStores(ctx, scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	limits := s.current(r).VectorStoreLimits()
	// The effective vector_stores block of the YAML under its own names (the
	// OCR alias is configuration, not a secret) and the stores under the
	// YAML's `stores` key, so the three surfaces use one name.
	corekit.WriteManagedJSON(w, 200, map[string]any{"stores": items, "vector_stores": map[string]any{"max_stores_per_team": limits.MaxStoresPerTeam, "max_documents": limits.MaxDocuments, "max_bytes": limits.MaxBytes, "max_chunks": limits.MaxChunks, "chunk_chars": limits.ChunkChars, "chunk_overlap": limits.ChunkOverlap, "ocr_model": limits.OCRModel}})
}

func (s *Server) createVectorStoreAdmin(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.vectorAdminReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		TeamID         string `json:"team"`
		Name           string `json:"name"`
		EmbeddingModel string `json:"embedding_model"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	if !validVectorName(in.Name) || !s.current(r).EmbeddingModel(in.EmbeddingModel) || !corekit.SafeIdentityID.MatchString(in.TeamID) {
		problem(w, 400, "invalid_request", "team, a 1-80 character name and an embedding alias are required")
		return
	}
	if !scope.All && !corekit.ContainsString(scope.Teams, in.TeamID) {
		problem(w, 403, "team_forbidden", "This team is outside the session administration")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	v, err := s.store.CreateVectorStore(ctx, store.VectorStore{ID: "vs_" + corekit.RandomHex(16), TeamID: in.TeamID, Name: in.Name, EmbeddingModel: in.EmbeddingModel, Source: "console", CreatedBy: corekit.ConsoleActor(session)}, s.current(r).VectorStoreLimits().MaxStoresPerTeam, requestIDOf(r))
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 201, v)
}

func (s *Server) shareVectorStoreAdmin(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.vectorAdminReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		SharedTeamIDs []string `json:"shared_with"`
		Version       *int64   `json:"version"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	if in.Version == nil || in.SharedTeamIDs == nil || len(in.SharedTeamIDs) > 64 {
		problem(w, 400, "invalid_request", "shared_with (at most 64) and version are required")
		return
	}
	seen := map[string]bool{}
	for _, t := range in.SharedTeamIDs {
		if !corekit.SafeIdentityID.MatchString(t) || seen[t] {
			problem(w, 400, "invalid_request", "Shared teams must be unique team IDs")
			return
		}
		seen[t] = true
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 3*time.Second)
	defer cancel()
	v, err := s.store.SetVectorStoreSharing(ctx, r.PathValue("id"), scope, in.SharedTeamIDs, *in.Version, corekit.ConsoleActor(session), requestIDOf(r))
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, v)
}

func (s *Server) deleteVectorStoreAdmin(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.vectorAdminReady(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Version *int64 `json:"version"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	if in.Version == nil {
		problem(w, 400, "invalid_request", "version is required")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.DeleteVectorStore(ctx, r.PathValue("id"), scope, in.Version, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) listVectorDocumentsAdmin(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.vectorAdminReady(w, r, false)
	if !ok {
		return
	}
	s.writeVectorDocuments(w, r, scope)
}

func (s *Server) deleteVectorDocumentAdmin(w http.ResponseWriter, r *http.Request) {
	session, scope, ok := s.vectorAdminReady(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.store.DeleteVectorDocument(ctx, r.PathValue("id"), r.PathValue("doc_id"), scope, corekit.ConsoleActor(session), requestIDOf(r)); err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	w.WriteHeader(204)
}
