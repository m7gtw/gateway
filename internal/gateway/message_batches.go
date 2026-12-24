package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

// Message Batches (message_batches): the Anthropic Message Batches API
// shape on the gateway's own batch engine. Each request runs
// later through /v1/messages as the key that created the batch, so any
// provider behind the alias works and budgets, quotas, guardrails, the
// customer and the usage ledger apply per request, exactly as for
// /v1/batches. Provider-native batch discounts are not used.

const messageBatchMaxBody = 50 << 20

var messageBatchCustomID = lazyregexp.New(`^[a-zA-Z0-9_-]{1,64}$`)

func (s *Server) messageBatchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/messages/batches", s.createMessageBatch)
	mux.HandleFunc("GET /v1/messages/batches", s.listMessageBatches)
	mux.HandleFunc("GET /v1/messages/batches/{id}", s.getMessageBatch)
	mux.HandleFunc("POST /v1/messages/batches/{id}/cancel", s.cancelMessageBatch)
	mux.HandleFunc("GET /v1/messages/batches/{id}/results", s.messageBatchResults)
	mux.HandleFunc("DELETE /v1/messages/batches/{id}", s.deleteMessageBatch)
}

// messageBatchKey admits a caller: the batches key checks, the flag, and
// the Messages route on the key, since every request will run on it.
func (s *Server) messageBatchKey(w http.ResponseWriter, r *http.Request) *config.Key {
	if !s.current(r).Features["message_batches"] {
		problem(w, 404, "feature_disabled", "Message batches are disabled")
		return nil
	}
	k := s.batchKey(w, r)
	if k == nil {
		return nil
	}
	if !hasScope(k, "route:messages") && !hasScope(k, "route:*") {
		problem(w, 403, "scope_forbidden", "Message batches need a key that allows route:messages")
		return nil
	}
	if !s.requireFeatureRight(w, r, k, "anthropic_messages") {
		return nil
	}
	return k
}

// messageBatchOf reads a message batch of the caller's team; any other batch,
// another team's included, is not found.
func (s *Server) messageBatchOf(w http.ResponseWriter, r *http.Request, k *config.Key) (store.Batch, bool) {
	b, err := s.store.GetBatch(r.Context(), r.PathValue("id"), k.Team)
	if err == nil && b.Endpoint != store.MessageBatchEndpoint {
		err = store.ErrIdentityNotFound
	}
	if err != nil {
		s.evalProblem(w, r, err)
		return b, false
	}
	return s.withLineEnds(r, b), true
}

// withLineEnds counts the lines of a provider batch the provider
// never ran, for request_counts.
func (s *Server) withLineEnds(r *http.Request, b store.Batch) store.Batch {
	if b.Mode != "provider" {
		return b
	}
	cancelled, expired, err := s.store.ProviderBatchLineEnds(r.Context(), b.ID)
	if err != nil {
		s.log.WarnContext(r.Context(), "message_batch_counts_failed", "request_id", requestIDOf(r), "batch", b.ID, "error", err)
		return b
	}
	b.LinesCancelled, b.LinesExpired = cancelled, expired
	return b
}

func messageBatchEnded(status string) bool {
	switch status {
	case "completed", "failed", "cancelled", "expired":
		return true
	}
	return false
}

func messageBatchObject(b store.Batch) map[string]any {
	status := "in_progress"
	switch {
	case b.Status == "cancelling":
		status = "canceling"
	case messageBatchEnded(b.Status):
		status = "ended"
	}
	rest := max(b.Total-b.Completed-b.Failed, 0)
	counts := map[string]int{"processing": 0, "succeeded": b.Completed, "errored": b.Failed - b.LinesCancelled - b.LinesExpired, "canceled": b.LinesCancelled, "expired": b.LinesExpired}
	switch b.Status {
	case "cancelled", "cancelling":
		counts["canceled"] += rest
	case "expired":
		counts["expired"] += rest
	case "failed":
		counts["errored"] += rest
	default:
		counts["processing"] = rest
	}
	stamp := func(t *time.Time) any {
		if t == nil {
			return nil
		}
		return t.UTC().Format(time.RFC3339)
	}
	out := map[string]any{"id": b.ID, "type": "message_batch", "processing_status": status, "request_counts": counts, "created_at": b.CreatedAt.UTC().Format(time.RFC3339), "expires_at": b.ExpiresAt.UTC().Format(time.RFC3339), "ended_at": nil, "cancel_initiated_at": nil, "archived_at": nil, "results_url": nil}
	if status == "ended" {
		out["ended_at"] = stamp(b.FinishedAt)
		// A path on this gateway: the client joins it to the base URL it
		// already uses, so no Host header is trusted to build it.
		out["results_url"] = "/v1/messages/batches/" + b.ID + "/results"
	}
	if b.Status == "cancelled" || b.Status == "cancelling" {
		out["cancel_initiated_at"] = stamp(b.FinishedAt)
	}
	return out
}

func (s *Server) createMessageBatch(w http.ResponseWriter, r *http.Request) {
	k := s.messageBatchKey(w, r)
	if k == nil || !s.admitBatchAttribution(w, r, k) {
		return
	}
	customer, ok := s.admitBatchCustomer(w, r, k)
	if !ok || !s.requireConfiguredModels(w, r) {
		return
	}
	var in struct {
		Requests []struct {
			CustomID string          `json:"custom_id"`
			Params   json.RawMessage `json:"params"`
		} `json:"requests"`
	}
	if !decodeVector(w, r, messageBatchMaxBody, &in) {
		return
	}
	if len(in.Requests) == 0 || len(in.Requests) > batchMaxLines {
		problem(w, 400, "invalid_request", "requests must hold 1 to "+strconv.Itoa(batchMaxLines)+" requests")
		return
	}
	// The requests become a batch input file of /v1/messages lines and go
	// through the same per-line validation as a /v1/batches file.
	var file bytes.Buffer
	for i, req := range in.Requests {
		if !messageBatchCustomID.MatchString(req.CustomID) {
			problem(w, 400, "invalid_request", "requests["+strconv.Itoa(i)+"].custom_id must be 1-64 letters, digits, _ or -")
			return
		}
		var params map[string]json.RawMessage
		if json.Unmarshal(req.Params, &params) != nil || params == nil {
			problem(w, 400, "invalid_request", "requests["+strconv.Itoa(i)+"].params must be a Messages request object")
			return
		}
		for _, field := range []string{"model", "max_tokens", "messages"} {
			if _, ok := params[field]; !ok {
				problem(w, 400, "invalid_request", "requests["+strconv.Itoa(i)+"].params needs "+field)
				return
			}
		}
		line, _ := json.Marshal(batchLine{CustomID: req.CustomID, Method: "POST", URL: store.MessageBatchEndpoint, Body: req.Params})
		file.Write(append(line, '\n'))
	}
	parser := newBatchFileParser(s.current(r), k, store.MessageBatchEndpoint, true)
	parser.messages = true
	for _, line := range bytes.Split(bytes.TrimSuffix(file.Bytes(), []byte("\n")), []byte("\n")) {
		if err := parser.line(line); err != nil {
			problem(w, 400, "invalid_request", err.Error())
			return
		}
	}
	items, models, err := parser.finish()
	if err != nil {
		problem(w, 400, "invalid_request", err.Error())
		return
	}
	// The mode is decided before anything is stored.
	if _, err := providerBatchTarget(s.current(r), models); err != nil {
		problem(w, 400, "invalid_request", err.Error())
		return
	}
	id := "msgbatch_" + corekit.RandomHex(12)
	f, err := s.store.CreateFile(r.Context(), store.File{ID: "file-" + corekit.RandomHex(12), TeamID: k.Team, KeyID: k.ID, Filename: id + "_requests.jsonl", Purpose: "batch", Content: file.Bytes(), ExpiresAt: time.Now().Add(fileRetention)})
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	batch := store.Batch{ID: id, TeamID: k.Team, KeyID: k.ID, InputFileID: f.ID, Endpoint: store.MessageBatchEndpoint, Models: models, ExpiresAt: time.Now().Add(batchWindow), CustomerOrg: customer.Org, CustomerTeam: customer.Team, CustomerMember: customer.Member}
	if !s.chooseBatchMode(w, s.current(r), &batch) {
		return
	}
	b, err := s.store.CreateBatch(r.Context(), batch, items)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	s.startBatch(b.ID)
	corekit.WriteManagedJSON(w, 200, messageBatchObject(b))
}

func (s *Server) listMessageBatches(w http.ResponseWriter, r *http.Request) {
	k := s.messageBatchKey(w, r)
	if k == nil {
		return
	}
	q := r.URL.Query()
	limit := 20
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			problem(w, 400, "invalid_request", "limit must be 1-1000")
			return
		}
		limit = n
	}
	before, after := q.Get("before_id"), q.Get("after_id")
	if before != "" && after != "" {
		problem(w, 400, "invalid_request", "Use before_id or after_id, not both")
		return
	}
	items, err := s.store.ListTeamBatches(r.Context(), k.Team, true, before, after, limit)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	more := len(items) > limit
	if more {
		items = items[:limit]
	}
	data := make([]map[string]any, 0, len(items))
	for _, b := range items {
		data = append(data, messageBatchObject(s.withLineEnds(r, b)))
	}
	out := map[string]any{"data": data, "has_more": more, "first_id": nil, "last_id": nil}
	if len(items) > 0 {
		out["first_id"], out["last_id"] = items[0].ID, items[len(items)-1].ID
	}
	corekit.WriteManagedJSON(w, 200, out)
}

func (s *Server) getMessageBatch(w http.ResponseWriter, r *http.Request) {
	k := s.messageBatchKey(w, r)
	if k == nil {
		return
	}
	if b, ok := s.messageBatchOf(w, r, k); ok {
		corekit.WriteManagedJSON(w, 200, messageBatchObject(b))
	}
}

func (s *Server) cancelMessageBatch(w http.ResponseWriter, r *http.Request) {
	k := s.messageBatchKey(w, r)
	if k == nil {
		return
	}
	b, ok := s.messageBatchOf(w, r, k)
	if !ok {
		return
	}
	if handled, err := s.cancelProviderBatch(r, b); handled {
		if err != nil {
			s.evalProblem(w, r, err)
			return
		}
	} else if !messageBatchEnded(b.Status) {
		if err := s.store.SetBatchStatus(r.Context(), b.ID, "cancelled", ""); err != nil {
			s.evalProblem(w, r, err)
			return
		}
		s.cancelLocalWork(b.ID)
	}
	if b, ok = s.messageBatchOf(w, r, k); ok {
		corekit.WriteManagedJSON(w, 200, messageBatchObject(b))
	}
}

func (s *Server) deleteMessageBatch(w http.ResponseWriter, r *http.Request) {
	k := s.messageBatchKey(w, r)
	if k == nil {
		return
	}
	err := s.store.DeleteMessageBatch(r.Context(), r.PathValue("id"), k.Team)
	if errors.Is(err, store.ErrBatchNotEnded) {
		problem(w, 409, "batch_not_ended", "Cancel the batch or wait until it ends before deleting it")
		return
	}
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"id": r.PathValue("id"), "type": "message_batch_deleted"})
}

// messageBatchResults streams the results as JSONL in request order, a page
// of rows at a time, in the Anthropic result shapes.
func (s *Server) messageBatchResults(w http.ResponseWriter, r *http.Request) {
	k := s.messageBatchKey(w, r)
	if k == nil {
		return
	}
	b, ok := s.messageBatchOf(w, r, k)
	if !ok {
		return
	}
	if !messageBatchEnded(b.Status) {
		problem(w, 409, "batch_not_ended", "Results are available once the batch has ended")
		return
	}
	if time.Since(b.CreatedAt) > store.MessageBatchResultRetention {
		problem(w, 404, "results_expired", "Batch results are kept for 29 days after creation")
		return
	}
	first, err := s.store.MessageBatchResultsPage(r.Context(), b.ID, 0, 200)
	if err != nil {
		s.evalProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-jsonl")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	flusher, _ := w.(http.Flusher)
	page := first
	for len(page) > 0 {
		for _, it := range page {
			line, _ := json.Marshal(map[string]any{"custom_id": it.CustomID, "result": messageBatchResult(b, it)})
			if _, err := w.Write(append(line, '\n')); err != nil {
				return
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		if len(page) < 200 {
			return
		}
		next, err := s.store.MessageBatchResultsPage(r.Context(), b.ID, page[len(page)-1].Line, 200)
		if err != nil {
			// The status is already sent: end the stream short and say why
			// in the log; the client sees fewer lines than request_counts.
			s.log.ErrorContext(r.Context(), "message_batch_results_failed", "request_id", requestIDOf(r), "batch", b.ID, "error", err)
			return
		}
		page = next
	}
}

// messageBatchResult maps one stored request to its Anthropic result.
func messageBatchResult(b store.Batch, it store.BatchItem) map[string]any {
	// A provider batch line the provider never ran.
	if it.Status == "failed" && len(it.Response) == 0 {
		switch it.Error {
		case "batch_cancelled":
			return map[string]any{"type": "canceled"}
		case "batch_expired":
			return map[string]any{"type": "expired"}
		}
	}
	switch it.Status {
	case "completed":
		if len(it.Response) > 0 {
			return map[string]any{"type": "succeeded", "message": json.RawMessage(it.Response)}
		}
	case "pending":
		switch b.Status {
		case "cancelled", "cancelling":
			return map[string]any{"type": "canceled"}
		case "expired":
			return map[string]any{"type": "expired"}
		}
		message := "the batch stopped before this request ran"
		if b.Error != "" {
			message = b.Error
		}
		return map[string]any{"type": "errored", "error": messageBatchError(500, "", message)}
	}
	// A failed request: keep an Anthropic error body as it came, otherwise
	// translate the gateway's problem to that shape.
	var native struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(it.Response, &native) == nil && native.Type == "error" && native.Error.Type != "" {
		return map[string]any{"type": "errored", "error": json.RawMessage(it.Response)}
	}
	var gateway struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(it.Response, &gateway)
	message := gateway.Error.Message
	if message == "" {
		message = "request failed with status " + strconv.Itoa(it.Code)
	}
	return map[string]any{"type": "errored", "error": messageBatchError(it.Code, gateway.Error.Code, message)}
}

func messageBatchError(status int, code, message string) map[string]any {
	inner := map[string]any{"type": messagesErrorType(status), "message": message}
	if code != "" {
		inner["code"] = code
	}
	return map[string]any{"type": "error", "error": inner}
}
