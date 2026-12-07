package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// OpenAI vector store files: a file uploaded through /v1/files
// becomes a document of the store, chunked and embedded as the caller, the
// same path a text document takes. Text formats only in this phase; PDF and
// images wait for an OCR step and are refused, never stored empty.

var (
	vectorFileText = map[string]bool{"": true, ".txt": true, ".md": true, ".markdown": true, ".csv": true, ".tsv": true, ".json": true, ".jsonl": true, ".yaml": true, ".yml": true, ".xml": true, ".html": true, ".htm": true, ".log": true, ".tex": true, ".rst": true, ".sql": true, ".py": true, ".go": true, ".js": true, ".ts": true, ".java": true, ".c": true, ".h": true, ".cpp": true, ".cs": true, ".rb": true, ".php": true, ".rs": true, ".sh": true, ".css": true, ".kt": true, ".swift": true}
	htmlDrop       = lazyregexp.New(`(?is)<(script|style|noscript)\b.*?</(script|style|noscript)\s*>`)
	htmlTag        = lazyregexp.New(`(?s)<[^>]*>`)
	blankRuns      = lazyregexp.New(`\n[ \t]*\n(\s*\n)+`)
)

func (s *Server) registerVectorStoreFiles(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/vector_stores/{id}/files", s.attachVectorFile)
	mux.HandleFunc("GET /v1/vector_stores/{id}/files", s.listVectorFiles)
	mux.HandleFunc("GET /v1/vector_stores/{id}/files/{file_id}", s.getVectorFile)
	mux.HandleFunc("DELETE /v1/vector_stores/{id}/files/{file_id}", s.deleteVectorFile)
	mux.HandleFunc("POST /v1/vector_stores/{id}/file_batches", s.createVectorFileBatch)
	mux.HandleFunc("GET /v1/vector_stores/{id}/file_batches/{batch_id}", s.getVectorFileBatch)
	mux.HandleFunc("POST /v1/vector_stores/{id}/file_batches/{batch_id}/cancel", s.cancelVectorFileBatch)
	mux.HandleFunc("GET /v1/vector_stores/{id}/file_batches/{batch_id}/files", s.listVectorFileBatchFiles)
}

// vectorFileText extracts indexable text, or says why it cannot.
func extractVectorFileText(filename string, content []byte) (string, error) {
	ext := strings.ToLower(path.Ext(filename))
	if !vectorFileText[ext] {
		return "", errors.New("only text files can be indexed (txt, md, csv, json, html, source code); PDF and images need vector_stores.ocr_model")
	}
	if bytes.IndexByte(content, 0) >= 0 || !utf8.Valid(content) {
		return "", errors.New("file is not UTF-8 text")
	}
	text := string(content)
	if ext == ".html" || ext == ".htm" {
		text = htmlDrop.ReplaceAllString(text, " ")
		text = htmlTag.ReplaceAllString(text, " ")
		text = html.UnescapeString(text)
		text = blankRuns.ReplaceAllString(text, "\n\n")
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("file has no text")
	}
	return text, nil
}

// vectorFileObject reports the chunking the document was split with; rows
// from before v60 have none and report the current defaults.
func vectorFileObject(d store.VectorDocument, chars, overlap int) map[string]any {
	if d.ChunkChars > 0 {
		chars, overlap = d.ChunkChars, d.ChunkOverlap
	}
	return map[string]any{
		"id": d.FileID, "object": "vector_store.file", "vector_store_id": d.StoreID, "usage_bytes": d.Bytes,
		"created_at": d.CreatedAt.Unix(), "status": "completed", "last_error": nil, "attributes": d.Attributes,
		"chunking_strategy": map[string]any{"type": "static", "static": map[string]int{"max_chunk_size_tokens": chars / 4, "chunk_overlap_tokens": overlap / 4}},
	}
}

func (s *Server) filesEnabled(w http.ResponseWriter, r *http.Request) bool {
	if !s.current(r).Features["batches"] {
		problem(w, 404, "feature_disabled", "Files are disabled")
		return false
	}
	return true
}

type vectorChunking struct {
	Type   string `json:"type"`
	Static *struct {
		MaxChunkSizeTokens int `json:"max_chunk_size_tokens"`
		ChunkOverlapTokens int `json:"chunk_overlap_tokens"`
	} `json:"static"`
}

// chunkingFor turns a chunking_strategy into character sizes for the chunker.
func (s *Server) chunkingFor(w http.ResponseWriter, r *http.Request, c *vectorChunking) (int, int, bool) {
	limits := s.current(r).VectorStoreLimits()
	switch {
	case c == nil, c.Type == "auto" && c.Static == nil:
		return limits.ChunkChars, limits.ChunkOverlap, true
	case c.Type == "static" && c.Static != nil && c.Static.MaxChunkSizeTokens >= 100 && c.Static.MaxChunkSizeTokens <= 4096 && c.Static.ChunkOverlapTokens >= 0 && c.Static.ChunkOverlapTokens <= c.Static.MaxChunkSizeTokens/2:
		// The chunker counts characters; four per token is the usual
		// estimate for the models these stores embed with.
		return c.Static.MaxChunkSizeTokens * 4, c.Static.ChunkOverlapTokens * 4, true
	}
	problem(w, 400, "invalid_request", "chunking_strategy: auto, or static with max_chunk_size_tokens 100-4096 and chunk_overlap_tokens up to half of it")
	return 0, 0, false
}

func validAttributes(w http.ResponseWriter, attributes *map[string]any) bool {
	if *attributes == nil {
		*attributes = map[string]any{}
	}
	if !validVectorAttributes(*attributes) {
		problem(w, 400, "invalid_request", "attributes: at most 16 keys of 1-64 characters with string (≤512), number or boolean values")
		return false
	}
	return true
}

func (s *Server) attachVectorFile(w http.ResponseWriter, r *http.Request) {
	k, scope, ok := s.vectorKey(w, r, "vector_store:write")
	if !ok || !s.filesEnabled(w, r) {
		return
	}
	var in struct {
		FileID           string          `json:"file_id"`
		Attributes       map[string]any  `json:"attributes"`
		ChunkingStrategy *vectorChunking `json:"chunking_strategy"`
	}
	if !decodeVector(w, r, 64<<10, &in) || !validAttributes(w, &in.Attributes) {
		return
	}
	chars, overlap, ok := s.chunkingFor(w, r, in.ChunkingStrategy)
	if !ok {
		return
	}
	if doc, ok := s.attachOneFile(w, r, k, scope, in.FileID, in.Attributes, chars, overlap); ok {
		corekit.WriteManagedJSON(w, 200, vectorFileObject(doc, chars, overlap))
	}
}

// attachOneFile indexes one file into the store of the path. w may be a
// recorder: a batch keeps the problem as that file's error.
func (s *Server) attachOneFile(w http.ResponseWriter, r *http.Request, k *config.Key, scope store.VectorScope, fileID string, attributes map[string]any, chars, overlap int) (store.VectorDocument, bool) {
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store_file", 5*time.Second)
	f, err := s.store.GetFile(ctx, fileID, k.Team, true)
	cancel()
	if err != nil || (f.Purpose != "assistants" && f.Purpose != "user_data") || time.Now().After(f.ExpiresAt) {
		// Another team's file and a missing one get the same answer.
		problem(w, 404, "file_not_found", "File not found; upload it with purpose assistants or user_data")
		return store.VectorDocument{}, false
	}
	var text string
	if mime := ocrMediaType(f.Filename); mime != "" && s.current(r).VectorStores.OCRModel != "" {
		if len(f.Content) > vectorOCRMaxBytes {
			problem(w, 413, "file_too_large", "A PDF or image indexed into a vector store is limited to 20 MiB")
			return store.VectorDocument{}, false
		}
		var ok bool
		if text, ok = s.ocrText(w, r, mime, f.Content); !ok {
			return store.VectorDocument{}, false
		}
	} else {
		if len(f.Content) > vectorDocMaxBytes {
			problem(w, 413, "file_too_large", "A file indexed into a vector store is limited to 1 MiB of text")
			return store.VectorDocument{}, false
		}
		var err error
		if text, err = extractVectorFileText(f.Filename, f.Content); err != nil {
			problem(w, 415, "unsupported_file", err.Error())
			return store.VectorDocument{}, false
		}
	}
	// Attaching the same file again answers with what is already there.
	if existing, err := s.store.VectorDocumentByFile(r.Context(), r.PathValue("id"), f.ID, scope); err == nil {
		return existing, true
	}
	title := f.Filename
	if utf8.RuneCountInString(title) > 200 {
		title = string([]rune(title)[:200])
	}
	return s.ingestVectorDocument(w, r, k, scope, store.VectorDocument{ID: "doc_" + corekit.RandomHex(16), Title: title, Attributes: attributes, FileID: f.ID}, text, chars, overlap)
}

const vectorBatchMaxFiles = 20

// attachFiles runs a batch of files one by one, as the caller, and keeps
// each failure's error code. A file never half-indexes: it is a document
// or it is in failed.
func (s *Server) attachFiles(r *http.Request, k *config.Key, scope store.VectorScope, fileIDs []string, attributes map[string]any, chars, overlap int) map[string]string {
	failed := map[string]string{}
	for i, id := range fileIDs {
		rec := httptest.NewRecorder()
		rec.Header().Set("X-Request-Id", requestIDOf(r)+".f"+strconv.Itoa(i))
		if _, ok := s.attachOneFile(rec, r, k, scope, id, attributes, chars, overlap); !ok {
			var p struct {
				Error struct{ Code string } `json:"error"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &p)
			if p.Error.Code == "" {
				p.Error.Code = "server_error"
			}
			failed[id] = p.Error.Code
		}
	}
	return failed
}

func validFileIDs(w http.ResponseWriter, ids []string) bool {
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || len(id) > 64 || seen[id] {
			problem(w, 400, "invalid_request", "file_ids must be distinct, non-empty IDs")
			return false
		}
		seen[id] = true
	}
	if len(ids) > vectorBatchMaxFiles {
		problem(w, 400, "invalid_request", "at most 20 files per batch")
		return false
	}
	return true
}

func vectorBatchObject(b store.VectorFileBatch) map[string]any {
	return map[string]any{
		"id": b.ID, "object": "vector_store.files_batch", "vector_store_id": b.StoreID, "status": "completed", "created_at": b.CreatedAt.Unix(),
		"file_counts": map[string]int{"in_progress": 0, "completed": len(b.FileIDs) - len(b.Failed), "failed": len(b.Failed), "cancelled": 0, "total": len(b.FileIDs)},
	}
}

func (s *Server) createVectorFileBatch(w http.ResponseWriter, r *http.Request) {
	k, scope, ok := s.vectorKey(w, r, "vector_store:write")
	if !ok || !s.filesEnabled(w, r) {
		return
	}
	var in struct {
		FileIDs          []string        `json:"file_ids"`
		Attributes       map[string]any  `json:"attributes"`
		ChunkingStrategy *vectorChunking `json:"chunking_strategy"`
	}
	if !decodeVector(w, r, 64<<10, &in) || !validAttributes(w, &in.Attributes) || !validFileIDs(w, in.FileIDs) {
		return
	}
	if len(in.FileIDs) == 0 {
		problem(w, 400, "invalid_request", "file_ids is required")
		return
	}
	chars, overlap, ok := s.chunkingFor(w, r, in.ChunkingStrategy)
	if !ok {
		return
	}
	// Only the owner team writes; checked once before any embedding.
	v, err := s.store.GetVectorStore(r.Context(), r.PathValue("id"), scope)
	if err == nil && v.TeamID != k.Team {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	failed := s.attachFiles(r, k, scope, in.FileIDs, in.Attributes, chars, overlap)
	b, err := s.store.CreateVectorFileBatch(r.Context(), store.VectorFileBatch{ID: "vsfb_" + corekit.RandomHex(16), StoreID: v.ID, TeamID: k.Team, FileIDs: in.FileIDs, Failed: failed})
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, vectorBatchObject(b))
}

func (s *Server) vectorFileBatch(w http.ResponseWriter, r *http.Request) (store.VectorFileBatch, store.VectorScope, bool) {
	_, scope, ok := s.vectorKey(w, r, "vector_store:read")
	if !ok || !s.filesEnabled(w, r) {
		return store.VectorFileBatch{}, scope, false
	}
	b, err := s.store.GetVectorFileBatch(r.Context(), r.PathValue("id"), r.PathValue("batch_id"), scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return b, scope, false
	}
	return b, scope, true
}

func (s *Server) getVectorFileBatch(w http.ResponseWriter, r *http.Request) {
	if b, _, ok := s.vectorFileBatch(w, r); ok {
		corekit.WriteManagedJSON(w, 200, vectorBatchObject(b))
	}
}

// cancelVectorFileBatch: batches finish within their request, so there is
// never anything left to cancel; the SDK gets the final object.
func (s *Server) cancelVectorFileBatch(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.vectorKey(w, r, "vector_store:write"); !ok {
		return
	}
	s.getVectorFileBatch(w, r)
}

func (s *Server) listVectorFileBatchFiles(w http.ResponseWriter, r *http.Request) {
	b, scope, ok := s.vectorFileBatch(w, r)
	if !ok {
		return
	}
	docs, err := s.store.ListVectorDocuments(r.Context(), b.StoreID, scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	inBatch := map[string]bool{}
	for _, id := range b.FileIDs {
		inBatch[id] = true
	}
	filter := r.URL.Query().Get("filter")
	limits := s.current(r).VectorStoreLimits()
	data := []map[string]any{}
	if filter == "" || filter == "completed" {
		for _, d := range docs {
			if inBatch[d.FileID] {
				data = append(data, vectorFileObject(d, limits.ChunkChars, limits.ChunkOverlap))
			}
		}
	}
	if filter == "" || filter == "failed" {
		for _, id := range b.FileIDs {
			if code, failed := b.Failed[id]; failed {
				data = append(data, map[string]any{"id": id, "object": "vector_store.file", "vector_store_id": b.StoreID, "status": "failed", "usage_bytes": 0, "created_at": b.CreatedAt.Unix(), "last_error": map[string]string{"code": code, "message": code}})
			}
		}
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data, "has_more": false})
}

func (s *Server) listVectorFiles(w http.ResponseWriter, r *http.Request) {
	_, scope, ok := s.vectorKey(w, r, "vector_store:read")
	if !ok || !s.filesEnabled(w, r) {
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store_file", 3*time.Second)
	defer cancel()
	docs, err := s.store.ListVectorDocuments(ctx, r.PathValue("id"), scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	limits := s.current(r).VectorStoreLimits()
	data := []map[string]any{}
	for _, d := range docs {
		if d.FileID != "" {
			data = append(data, vectorFileObject(d, limits.ChunkChars, limits.ChunkOverlap))
		}
	}
	var first, last any
	if len(data) > 0 {
		first, last = data[0]["id"], data[len(data)-1]["id"]
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"object": "list", "data": data, "first_id": first, "last_id": last, "has_more": false})
}

func (s *Server) vectorFileDocument(w http.ResponseWriter, r *http.Request, write bool) (*config.Key, store.VectorScope, store.VectorDocument, bool) {
	scopeName := "vector_store:read"
	if write {
		scopeName = "vector_store:write"
	}
	k, scope, ok := s.vectorKey(w, r, scopeName)
	if !ok || !s.filesEnabled(w, r) {
		return nil, scope, store.VectorDocument{}, false
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store_file", 3*time.Second)
	defer cancel()
	d, err := s.store.VectorDocumentByFile(ctx, r.PathValue("id"), r.PathValue("file_id"), scope)
	if err != nil {
		s.vectorProblem(w, r, err)
		return nil, scope, d, false
	}
	return k, scope, d, true
}

func (s *Server) getVectorFile(w http.ResponseWriter, r *http.Request) {
	if _, _, d, ok := s.vectorFileDocument(w, r, false); ok {
		limits := s.current(r).VectorStoreLimits()
		corekit.WriteManagedJSON(w, 200, vectorFileObject(d, limits.ChunkChars, limits.ChunkOverlap))
	}
}

func (s *Server) deleteVectorFile(w http.ResponseWriter, r *http.Request) {
	k, scope, d, ok := s.vectorFileDocument(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := s.admissionStepContext(r.Context(), "vector_store_file", 5*time.Second)
	defer cancel()
	// The write predicate is in the delete itself: a shared reader finds the
	// file but cannot remove it.
	if err := s.store.DeleteVectorDocument(ctx, d.StoreID, d.ID, scope, "key:"+k.ID, requestIDOf(r)); err != nil {
		s.vectorProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"id": d.FileID, "object": "vector_store.file.deleted", "deleted": true})
}

const vectorOCRMaxBytes = 20 << 20

var ocrMediaTypes = map[string]string{".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp"}

func ocrMediaType(filename string) string {
	return ocrMediaTypes[strings.ToLower(path.Ext(filename))]
}

// ocrText sends the file through this gateway's /v1/ocr with the caller's
// key, so the OCR model allowlist, quotas and ledger apply, and joins the
// pages' markdown.
func (s *Server) ocrText(w http.ResponseWriter, r *http.Request, mime string, content []byte) (string, bool) {
	handler, _ := s.self.Load().(http.Handler)
	if handler == nil {
		s.fail(w, r, 503, "ocr_unavailable", "OCR route unavailable", errors.New("internal OCR handler is not installed"))
		return "", false
	}
	documentType, field := "document_url", "document_url"
	if strings.HasPrefix(mime, "image/") {
		documentType, field = "image_url", "image_url"
	}
	body, _ := json.Marshal(map[string]any{"model": s.current(r).VectorStores.OCRModel, "document": map[string]string{"type": documentType, field: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(content)}})
	// timeout-policy:outbound OCR of an uploaded file through the gateway's OCR route and its provider
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	stop := context.AfterFunc(r.Context(), cancel)
	defer stop()
	req := httptest.NewRequest("POST", "/v1/ocr", bytes.NewReader(body)).WithContext(withCountedParent(withHelperRequest(withInternalOrigin(inheritRequestSourceIP(ctx, r)), helperVectorStore, requestIDOf(r)), r))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	req.Header.Set("X-Request-Id", requestIDOf(r)+".ocr")
	parent := telemetry.FromContext(r.Context())
	if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); ok {
		req.Header.Set("traceparent", parent.Traceparent())
	}
	req.RemoteAddr = r.RemoteAddr
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		// The inner refusal (model_forbidden, quota_exceeded...) is already
		// shaped for the client, with its Retry-After (an RPM or a
		// concurrency cap refusal).
		w.Header().Set("Content-Type", "application/json")
		if v := rec.Header().Get("Retry-After"); v != "" {
			w.Header().Set("Retry-After", v)
		}
		// gateway:problem-logged the internal OCR gateway handler owns its replayed failure cause
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		return "", false
	}
	var out struct {
		Pages []struct {
			Markdown string `json:"markdown"`
		} `json:"pages"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		s.fail(w, r, 502, "ocr_invalid", "The OCR model returned an unexpected response", errors.New("OCR response does not match the page schema"))
		return "", false
	}
	pages := make([]string, 0, len(out.Pages))
	for _, p := range out.Pages {
		if strings.TrimSpace(p.Markdown) != "" {
			pages = append(pages, p.Markdown)
		}
	}
	text := strings.Join(pages, "\n\n")
	if strings.TrimSpace(text) == "" || len(text) > vectorDocMaxBytes || !utf8.ValidString(text) {
		problem(w, 415, "unsupported_file", "OCR found no text, or more than 1 MiB of it")
		return "", false
	}
	return text, true
}
