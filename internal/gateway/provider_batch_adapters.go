package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The provider batch APIs. Each adapter uploads the staged lines in
// the provider's own input format, keyed by the gateway's line
// (providerLineKey), reads the provider's state, cancels, and reads the
// results back as one providerLineResult per line. Control calls use the
// provider's connection: its credentials, its network profile and its
// fixed origin; Cloud Storage and S3 are the only other origins, and only
// the operator's providers[].batch names them.

// batchResultLimit bounds a provider answer the gateway reads whole: a
// Gemini API batch with its inline results. Result files are streamed a
// line at a time (batchStream), whatever their size.
const batchResultLimit = 512 << 20

// geminiInlineLimit is the Gemini API's bound on inline batch requests.
const geminiInlineLimit = 20 << 20

// batchCall sends a control call under the provider's base URL.
func (s *Server) batchCall(ctx context.Context, p *config.Provider, method, path, contentType string, body []byte, limit int64) (int, []byte, error) {
	resp, err := s.forwardMethod(ctx, method, p, path, contentType, body)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	return readBatchAnswer(resp, limit)
}

func readBatchAnswer(resp *http.Response, limit int64) (int, []byte, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if int64(len(raw)) > limit {
		return resp.StatusCode, nil, errors.New("provider batch answer larger than the gateway reads")
	}
	return resp.StatusCode, raw, nil
}

// batchAbsolute sends a call to an absolute URL of the provider's batch
// service (Vertex AI jobs, Cloud Storage, the Bedrock control plane, S3),
// through the provider's network profile, signed by sign.
func (s *Server) batchAbsolute(ctx context.Context, p *config.Provider, method, rawURL, contentType string, body []byte, sign func(*http.Request) error, limit int64) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader) // #nosec G704 -- operator-configured provider batch origin
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if err := sign(req); err != nil {
		return 0, nil, err
	}
	client, release, err := s.providerNetworkClient(ctx, p)
	if err != nil {
		return 0, nil, err
	}
	defer release()
	copied := *client
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := copied.Do(req) // #nosec G704 -- operator-configured provider batch origin
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	return readBatchAnswer(resp, limit)
}

func (s *Server) signAsProvider(ctx context.Context, p *config.Provider, body []byte) func(*http.Request) error {
	return func(req *http.Request) error { return s.authorizeUpstream(ctx, req, p, body) }
}

func (s *Server) signS3(ctx context.Context, p *config.Provider, body []byte) func(*http.Request) error {
	return func(req *http.Request) error {
		src, ok := s.cloudAuth.source(p).(cloudauth.AWSSource)
		if !ok {
			return errProviderAuth
		}
		creds, err := src.Credentials(ctx)
		if err != nil {
			return errProviderAuth
		}
		cloudauth.SignS3(req, body, creds, p.Auth.Region, time.Now())
		return nil
	}
}

// refusedOrUncertain classifies the answer to a create: a provider 4xx is a
// definite refusal (nothing was created); anything else is uncertain.
func refusedOrUncertain(what string, status int, raw []byte, err error) error {
	if err != nil {
		return err
	}
	if status >= 400 && status < 500 {
		return &batchSubmitRefused{reason: fmt.Sprintf("%s answered %d: %s", what, status, providerErrorText(raw))}
	}
	return fmt.Errorf("%s answered %d", what, status)
}

// providerErrorText is the short message of a provider error body, never
// the body itself.
func providerErrorText(raw []byte) string {
	var doc struct {
		Message string `json:"message"`
		Error   any    `json:"error"`
	}
	_ = json.Unmarshal(raw, &doc)
	msg := doc.Message
	if inner, ok := doc.Error.(map[string]any); ok {
		if m, ok := inner["message"].(string); ok {
			msg = m
		}
	}
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg == "" {
		msg = "no message"
	}
	return msg
}

func trimQuery(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		return path[:i]
	}
	return path
}

// --- OpenAI Batch API ---

type openAIBatches struct{}

func (openAIBatches) failedRanNothing() bool { return true }

func (openAIBatches) idempotentSubmit() bool { return false }

func (openAIBatches) submit(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem) (string, json.RawMessage, error) {
	var file bytes.Buffer
	endpoint := ""
	for _, it := range lines {
		path := trimQuery(it.WirePath)
		switch path {
		case "/chat/completions", "/embeddings", "/responses":
		default:
			return "", nil, &batchSubmitRefused{reason: "the OpenAI Batch API takes /v1/chat/completions, /v1/embeddings or /v1/responses, not " + path}
		}
		if endpoint == "" {
			endpoint = "/v1" + path
		}
		line, _ := json.Marshal(map[string]any{"custom_id": providerLineKey(it.Line), "method": "POST", "url": "/v1" + path, "body": json.RawMessage(it.Wire)})
		file.Write(append(line, '\n'))
	}
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("purpose", "batch")
	part, _ := mw.CreateFormFile("file", b.ID+".jsonl")
	_, _ = part.Write(file.Bytes())
	_ = mw.Close()
	status, raw, err := s.batchCall(ctx, p, http.MethodPost, "/files", mw.FormDataContentType(), form.Bytes(), 1<<20)
	if err != nil || status >= 300 {
		// No batch exists yet: an upload that failed is a refusal whatever
		// the cause, and a file left behind costs nothing.
		if err != nil {
			return "", nil, &batchSubmitRefused{reason: "the file upload failed: " + upstreamCause(err)}
		}
		return "", nil, refusedOrUncertain("the file upload", min(status, 499), raw, nil)
	}
	var uploaded struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &uploaded) != nil || uploaded.ID == "" {
		return "", nil, &batchSubmitRefused{reason: "the file upload answered no file id"}
	}
	create, _ := json.Marshal(map[string]any{"input_file_id": uploaded.ID, "endpoint": endpoint, "completion_window": "24h", "metadata": map[string]string{"gateway_batch_id": b.ID}})
	status, raw, err = s.batchCall(ctx, p, http.MethodPost, "/batches", "application/json", create, 1<<20)
	if err != nil || status >= 300 {
		return "", nil, refusedOrUncertain("the batch create", status, raw, err)
	}
	var created struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &created) != nil || created.ID == "" {
		return "", nil, errors.New("the batch create answered no batch id")
	}
	meta, _ := json.Marshal(map[string]string{"input_file_id": uploaded.ID})
	return created.ID, meta, nil
}

func (openAIBatches) poll(ctx context.Context, s *Server, p *config.Provider, b store.Batch) (providerBatchStatus, error) {
	status, raw, err := s.batchCall(ctx, p, http.MethodGet, "/batches/"+url.PathEscape(b.ProviderBatchID), "", nil, 1<<20)
	if err != nil {
		return providerBatchStatus{}, err
	}
	if status != 200 {
		return providerBatchStatus{}, fmt.Errorf("batch status answered %d", status)
	}
	var doc struct {
		Status       string `json:"status"`
		OutputFileID string `json:"output_file_id"`
		ErrorFileID  string `json:"error_file_id"`
		// OpenAI writes errors as a list object ({"data": [...]}), or null;
		// Maritaca AI as a bare array, [] when there are none (measured
		// 2026-11-29).
		Errors json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Status == "" {
		return providerBatchStatus{}, errors.New("batch status unreadable")
	}
	type batchError struct {
		Message string `json:"message"`
	}
	var listed struct {
		Data []batchError `json:"data"`
	}
	var bare []batchError
	if json.Unmarshal(doc.Errors, &listed) != nil && json.Unmarshal(doc.Errors, &bare) == nil {
		listed.Data = bare
	}
	meta, _ := json.Marshal(map[string]string{"output_file_id": doc.OutputFileID, "error_file_id": doc.ErrorFileID})
	st := providerBatchStatus{state: doc.Status, meta: meta}
	switch doc.Status {
	case "completed":
		st.ended = true
	case "expired":
		st.ended, st.closing = true, "expired"
	case "cancelled":
		st.ended, st.closing = true, "cancelled"
	case "failed":
		st.ended, st.failed = true, true
		if len(listed.Data) > 0 {
			st.detail = listed.Data[0].Message
		}
	}
	return st, nil
}

func (openAIBatches) cancel(ctx context.Context, s *Server, p *config.Provider, b store.Batch) error {
	status, _, err := s.batchCall(ctx, p, http.MethodPost, "/batches/"+url.PathEscape(b.ProviderBatchID)+"/cancel", "application/json", []byte(`{}`), 1<<20)
	if err == nil && status >= 300 {
		err = fmt.Errorf("batch cancel answered %d", status)
	}
	return err
}

// --- Anthropic Message Batches API ---

type anthropicBatches struct{}

func (anthropicBatches) failedRanNothing() bool { return true }

func (anthropicBatches) idempotentSubmit() bool { return false }

func (anthropicBatches) submit(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem) (string, json.RawMessage, error) {
	requests := make([]map[string]any, 0, len(lines))
	for _, it := range lines {
		if path := trimQuery(it.WirePath); path != "/messages" && path != "/v1/messages" {
			return "", nil, &batchSubmitRefused{reason: "the Message Batches API takes Messages requests, not " + path}
		}
		requests = append(requests, map[string]any{"custom_id": providerLineKey(it.Line), "params": json.RawMessage(it.Wire)})
	}
	body, _ := json.Marshal(map[string]any{"requests": requests})
	status, raw, err := s.batchCall(ctx, p, http.MethodPost, "/messages/batches", "application/json", body, 1<<20)
	if err != nil || status >= 300 {
		return "", nil, refusedOrUncertain("the message batch create", status, raw, err)
	}
	var created struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &created) != nil || created.ID == "" {
		return "", nil, errors.New("the message batch create answered no id")
	}
	return created.ID, json.RawMessage(`{}`), nil
}

func (anthropicBatches) poll(ctx context.Context, s *Server, p *config.Provider, b store.Batch) (providerBatchStatus, error) {
	status, raw, err := s.batchCall(ctx, p, http.MethodGet, "/messages/batches/"+url.PathEscape(b.ProviderBatchID), "", nil, 1<<20)
	if err != nil {
		return providerBatchStatus{}, err
	}
	if status != 200 {
		return providerBatchStatus{}, fmt.Errorf("message batch status answered %d", status)
	}
	var doc struct {
		ProcessingStatus string `json:"processing_status"`
		Counts           struct {
			Expired int `json:"expired"`
		} `json:"request_counts"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.ProcessingStatus == "" {
		return providerBatchStatus{}, errors.New("message batch status unreadable")
	}
	st := providerBatchStatus{state: doc.ProcessingStatus}
	if doc.ProcessingStatus == "ended" {
		st.ended = true
		if doc.Counts.Expired > 0 {
			st.closing = "expired"
		}
	}
	return st, nil
}

func (anthropicBatches) cancel(ctx context.Context, s *Server, p *config.Provider, b store.Batch) error {
	status, _, err := s.batchCall(ctx, p, http.MethodPost, "/messages/batches/"+url.PathEscape(b.ProviderBatchID)+"/cancel", "application/json", []byte(`{}`), 1<<20)
	if err == nil && status >= 300 {
		err = fmt.Errorf("message batch cancel answered %d", status)
	}
	return err
}

// anthropicErrorStatus is the HTTP status the Messages API gives an error
// type, so a replayed error reads as the synchronous call's would.
var anthropicErrorStatus = map[string]int{"invalid_request_error": 400, "authentication_error": 401, "billing_error": 402, "permission_error": 403, "not_found_error": 404, "request_too_large": 413, "rate_limit_error": 429, "api_error": 500, "timeout_error": 504, "overloaded_error": 529}

// --- Gemini API batch mode ---

type geminiBatches struct{}

func (geminiBatches) failedRanNothing() bool { return false }

func (geminiBatches) idempotentSubmit() bool { return false }

// geminiModelOf reads the model of a generateContent path.
func geminiModelOf(path string) (string, bool) {
	path = trimQuery(path)
	i := strings.LastIndex(path, "/models/")
	if i < 0 || !strings.HasSuffix(path, ":generateContent") {
		return "", false
	}
	model, err := url.PathUnescape(strings.TrimSuffix(path[i+len("/models/"):], ":generateContent"))
	return model, err == nil && model != "" && !strings.Contains(model, "/")
}

func oneModel(lines []store.StagedBatchItem, read func(string) (string, bool), api string) (string, error) {
	model := ""
	for _, it := range lines {
		m, ok := read(it.WirePath)
		if !ok {
			return "", &batchSubmitRefused{reason: api + " takes generation requests only"}
		}
		if model != "" && m != model {
			return "", &batchSubmitRefused{reason: api + " runs one model per batch: split the file by model"}
		}
		model = m
	}
	return model, nil
}

func (geminiBatches) submit(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem) (string, json.RawMessage, error) {
	model, err := oneModel(lines, geminiModelOf, "the Gemini Batch API")
	if err != nil {
		return "", nil, err
	}
	requests := make([]map[string]any, 0, len(lines))
	for _, it := range lines {
		requests = append(requests, map[string]any{"request": json.RawMessage(it.Wire), "metadata": map[string]string{"key": providerLineKey(it.Line)}})
	}
	body, _ := json.Marshal(map[string]any{"batch": map[string]any{"display_name": b.ID, "input_config": map[string]any{"requests": map[string]any{"requests": requests}}}})
	if len(body) > geminiInlineLimit {
		return "", nil, &batchSubmitRefused{reason: "the Gemini Batch API takes at most 20 MB of inline requests"}
	}
	status, raw, err := s.batchCall(ctx, p, http.MethodPost, "/models/"+url.PathEscape(model)+":batchGenerateContent", "application/json", body, 1<<20)
	if err != nil || status >= 300 {
		return "", nil, refusedOrUncertain("the batch create", status, raw, err)
	}
	var created struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &created) != nil || !strings.HasPrefix(created.Name, "batches/") {
		return "", nil, errors.New("the batch create answered no batch name")
	}
	return created.Name, json.RawMessage(`{}`), nil
}

// geminiBatchState maps the job states of the Gemini API (JOB_STATE_*,
// earlier BATCH_STATE_*) and Vertex AI.
func geminiBatchState(state string) (ended, failed bool, closing string) {
	state = strings.TrimPrefix(strings.TrimPrefix(state, "JOB_STATE_"), "BATCH_STATE_")
	switch state {
	case "SUCCEEDED", "PARTIALLY_SUCCEEDED":
		return true, false, ""
	case "FAILED":
		return true, true, ""
	case "CANCELLED":
		return true, false, "cancelled"
	case "EXPIRED":
		return true, false, "expired"
	}
	return false, false, ""
}

func geminiBatchPath(name string) string {
	if strings.Contains(name, "..") || strings.ContainsAny(name, "?#") {
		// A provider-given name never leaves the batches collection.
		name = "batches/invalid"
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return "/" + strings.Join(parts, "/")
}

func (geminiBatches) get(ctx context.Context, s *Server, p *config.Provider, b store.Batch) (map[string]any, error) {
	status, raw, err := s.batchCall(ctx, p, http.MethodGet, geminiBatchPath(b.ProviderBatchID), "", nil, batchResultLimit)
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, fmt.Errorf("batch status answered %d", status)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return nil, errors.New("batch status unreadable")
	}
	return doc, nil
}

func (g geminiBatches) poll(ctx context.Context, s *Server, p *config.Provider, b store.Batch) (providerBatchStatus, error) {
	doc, err := g.get(ctx, s, p, b)
	if err != nil {
		return providerBatchStatus{}, err
	}
	state, _ := doc["state"].(string)
	if meta, ok := doc["metadata"].(map[string]any); ok && state == "" {
		state, _ = meta["state"].(string)
	}
	if state == "" {
		return providerBatchStatus{}, errors.New("batch state unreadable")
	}
	st := providerBatchStatus{state: state}
	st.ended, st.failed, st.closing = geminiBatchState(state)
	if st.failed {
		if e, ok := doc["error"].(map[string]any); ok {
			st.detail, _ = e["message"].(string)
		}
	}
	return st, nil
}

func (geminiBatches) cancel(ctx context.Context, s *Server, p *config.Provider, b store.Batch) error {
	status, _, err := s.batchCall(ctx, p, http.MethodPost, geminiBatchPath(b.ProviderBatchID)+":cancel", "application/json", []byte(`{}`), 1<<20)
	if err == nil && status >= 300 {
		err = fmt.Errorf("batch cancel answered %d", status)
	}
	return err
}

// inlinedResponses finds the inline results wherever the API puts them:
// response.inlinedResponses.inlinedResponses, response.inlinedResponses,
// or dest.inlinedResponses, as the documentation shows them in turn.
func inlinedResponses(doc map[string]any) []any {
	for _, outer := range []string{"response", "dest", "output"} {
		holder, _ := doc[outer].(map[string]any)
		if holder == nil {
			continue
		}
		switch v := holder["inlinedResponses"].(type) {
		case []any:
			return v
		case map[string]any:
			if list, ok := v["inlinedResponses"].([]any); ok {
				return list
			}
		}
	}
	return nil
}

func geminiLineResult(response, failure any) *providerLineResult {
	if response != nil {
		body, _ := json.Marshal(response)
		return &providerLineResult{kind: "result", status: 200, body: body}
	}
	code := 500
	if e, ok := failure.(map[string]any); ok {
		if n, ok := e["code"].(float64); ok && n >= 400 && n < 600 {
			code = int(n)
		}
	}
	body, _ := json.Marshal(map[string]any{"error": failure})
	return &providerLineResult{kind: "result", status: code, body: body}
}

// --- Vertex AI batch prediction ---

type vertexBatches struct{}

func (vertexBatches) failedRanNothing() bool { return false }

func (vertexBatches) idempotentSubmit() bool { return false }

// vertexOrigin is the scheme and host of a Vertex AI provider, and its
// location path (/v1/projects/<p>/locations/<l>), from the Gemini publisher
// path or the OpenAI-compatible endpoint.
func vertexOrigin(p *config.Provider) (origin, location string, err error) {
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return "", "", err
	}
	location = strings.TrimRight(u.Path, "/")
	location = strings.TrimSuffix(strings.TrimSuffix(location, "/publishers/google"), "/endpoints/openapi")
	return u.Scheme + "://" + u.Host, location, nil
}

func storageEndpoint(p *config.Provider, fallback string) string {
	if p.Batch != nil && p.Batch.StorageURL != "" {
		return strings.TrimRight(p.Batch.StorageURL, "/")
	}
	return fallback
}

// splitStorageURI splits gs://bucket/prefix or s3://bucket/prefix.
func splitStorageURI(raw string) (bucket, prefix string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	return u.Host, strings.Trim(u.Path, "/")
}

func joinKey(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "/" + name
}

// vertexModelOf reads the Gemini model of a generateContent path. A partner
// or open model (<publisher>/<id>) is not a Gemini publisher model: it
// batches on the OpenAI-compatible endpoint (vertexPartnerBatches), and the
// configuration refuses it on a Gemini on Vertex AI connection.
func vertexModelOf(path string) (string, bool) { return geminiModelOf(path) }

func (v vertexBatches) submit(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem) (string, json.RawMessage, error) {
	model, err := oneModel(lines, vertexModelOf, "Vertex AI batch prediction")
	if err != nil {
		return "", nil, err
	}
	var file bytes.Buffer
	for _, it := range lines {
		line, _ := json.Marshal(map[string]any{"key": providerLineKey(it.Line), "request": json.RawMessage(it.Wire)})
		file.Write(append(line, '\n'))
	}
	return v.createJob(ctx, s, p, b, file.Bytes(), "publishers/google/models/"+model)
}

// createJob uploads the input file to Cloud Storage and creates the batch
// prediction job of model (publishers/<publisher>/models/<id>) at the
// provider's location.
func (vertexBatches) createJob(ctx context.Context, s *Server, p *config.Provider, b store.Batch, input []byte, model string) (string, json.RawMessage, error) {
	bucket, prefix := splitStorageURI(p.Batch.InputURI)
	object := joinKey(prefix, b.ID+".jsonl")
	storage := storageEndpoint(p, "https://storage.googleapis.com")
	upload := storage + "/upload/storage/v1/b/" + url.PathEscape(bucket) + "/o?uploadType=media&name=" + url.QueryEscape(object)
	status, raw, err := s.batchAbsolute(ctx, p, http.MethodPost, upload, "application/jsonl", input, s.signAsProvider(ctx, p, input), 1<<20)
	if err != nil {
		return "", nil, &batchSubmitRefused{reason: "the input upload failed: " + upstreamCause(err)}
	}
	if status >= 300 {
		return "", nil, &batchSubmitRefused{reason: fmt.Sprintf("the input upload answered %d: %s", status, providerErrorText(raw))}
	}
	origin, location, err := vertexOrigin(p)
	if err != nil {
		return "", nil, &batchSubmitRefused{reason: "the Vertex AI base URL is unreadable"}
	}
	outBucket, outPrefix := splitStorageURI(p.Batch.OutputURI)
	job, _ := json.Marshal(map[string]any{
		"displayName":  b.ID,
		"model":        model,
		"inputConfig":  map[string]any{"instancesFormat": "jsonl", "gcsSource": map[string]any{"uris": []string{"gs://" + bucket + "/" + object}}},
		"outputConfig": map[string]any{"predictionsFormat": "jsonl", "gcsDestination": map[string]any{"outputUriPrefix": "gs://" + outBucket + "/" + joinKey(outPrefix, b.ID)}},
	})
	status, raw, err = s.batchAbsolute(ctx, p, http.MethodPost, origin+location+"/batchPredictionJobs", "application/json", job, s.signAsProvider(ctx, p, job), 1<<20)
	if err != nil || status >= 300 {
		return "", nil, refusedOrUncertain("the batch prediction create", status, raw, err)
	}
	var created struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &created) != nil || !strings.Contains(created.Name, "/batchPredictionJobs/") {
		return "", nil, errors.New("the batch prediction create answered no job name")
	}
	meta, _ := json.Marshal(map[string]string{"input": "gs://" + bucket + "/" + object})
	return created.Name, meta, nil
}

func (vertexBatches) jobURL(p *config.Provider, name string) (string, error) {
	origin, _, err := vertexOrigin(p)
	if err != nil || strings.Contains(name, "..") || strings.ContainsAny(name, "?#") {
		return "", errors.New("unusable job name")
	}
	return origin + "/v1/" + strings.TrimPrefix(name, "/"), nil
}

func (v vertexBatches) poll(ctx context.Context, s *Server, p *config.Provider, b store.Batch) (providerBatchStatus, error) {
	jobURL, err := v.jobURL(p, b.ProviderBatchID)
	if err != nil {
		return providerBatchStatus{}, err
	}
	status, raw, err := s.batchAbsolute(ctx, p, http.MethodGet, jobURL, "", nil, s.signAsProvider(ctx, p, nil), 1<<20)
	if err != nil {
		return providerBatchStatus{}, err
	}
	if status != 200 {
		return providerBatchStatus{}, fmt.Errorf("batch prediction status answered %d", status)
	}
	var doc struct {
		State      string `json:"state"`
		OutputInfo struct {
			Directory string `json:"gcsOutputDirectory"`
		} `json:"outputInfo"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.State == "" {
		return providerBatchStatus{}, errors.New("batch prediction status unreadable")
	}
	meta, _ := json.Marshal(map[string]string{"output_directory": doc.OutputInfo.Directory})
	st := providerBatchStatus{state: doc.State, meta: meta, detail: doc.Error.Message}
	st.ended, st.failed, st.closing = geminiBatchState(doc.State)
	return st, nil
}

func (v vertexBatches) cancel(ctx context.Context, s *Server, p *config.Provider, b store.Batch) error {
	jobURL, err := v.jobURL(p, b.ProviderBatchID)
	if err != nil {
		return err
	}
	status, _, err := s.batchAbsolute(ctx, p, http.MethodPost, jobURL+":cancel", "application/json", []byte(`{}`), s.signAsProvider(ctx, p, []byte(`{}`)), 1<<20)
	if err == nil && status >= 300 {
		err = fmt.Errorf("batch prediction cancel answered %d", status)
	}
	return err
}

// --- Vertex AI batch prediction for partner and open models ---

// vertexPartnerBatches runs a batch of a partner or open Model Garden model
// (openai/gpt-oss-120b-maas, meta/llama-3.3-70b-instruct-maas) served by
// Vertex AI's OpenAI-compatible endpoint. Google documents the job
// (docs.cloud.google.com/vertex-ai/generative-ai/docs/maas/capabilities/batch-prediction,
// read 2026-11-29): the model is publishers/<publisher>/models/<id>, the job
// runs in a region that serves the model (never global), and each input
// line is an OpenAI request, {custom_id, method, url, body}, with the
// Chat Completions body. Polling, cancel and the output listing are the
// Gemini batch's.
type vertexPartnerBatches struct{ vertexBatches }

// vertexPartnerModelOf reads the partner model of a staged Chat Completions
// line: the model is in the body, the path is the endpoint's.
func vertexPartnerModelOf(it store.StagedBatchItem) (string, bool) {
	if path := trimQuery(it.WirePath); path != "/chat/completions" && path != "/v1/chat/completions" {
		return "", false
	}
	var body struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(it.Wire, &body) != nil {
		return "", false
	}
	return body.Model, body.Model != ""
}

func (v vertexPartnerBatches) submit(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem) (string, json.RawMessage, error) {
	const api = "Vertex AI batch prediction of partner models"
	model := ""
	var file bytes.Buffer
	for _, it := range lines {
		m, ok := vertexPartnerModelOf(it)
		if !ok {
			return "", nil, &batchSubmitRefused{reason: api + " takes chat completion requests only"}
		}
		if model != "" && m != model {
			return "", nil, &batchSubmitRefused{reason: api + " runs one model per batch: split the file by model"}
		}
		model = m
		line, _ := json.Marshal(map[string]any{"custom_id": providerLineKey(it.Line), "method": "POST", "url": "/v1/chat/completions", "body": json.RawMessage(it.Wire)})
		file.Write(append(line, '\n'))
	}
	publisher, id, ok := config.VertexPartnerModel(model)
	if !ok {
		// The configuration refuses such a target; a line staged before a
		// change still never reaches a job with a model it cannot name.
		return "", nil, &batchSubmitRefused{reason: api + " needs a model named <publisher>/<id>, not " + strconv.Quote(model)}
	}
	return v.createJob(ctx, s, p, b, file.Bytes(), "publishers/"+publisher+"/models/"+id)
}

// canonicalJSON is a value re-encoded with sorted keys, to match a result
// that echoes its request but carries no key.
func batchCanonicalJSON(raw []byte) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// --- Bedrock batch inference ---

type bedrockBatches struct{}

// idempotentSubmit: CreateModelInvocationJob deduplicates on the client
// request token, so a create resumed after a crash returns the first job.
func (bedrockBatches) failedRanNothing() bool { return false }

func (bedrockBatches) idempotentSubmit() bool { return true }

func bedrockModelOf(path string) (string, bool) {
	path = trimQuery(path)
	if !strings.HasPrefix(path, "/model/") || !strings.HasSuffix(path, "/converse") {
		return "", false
	}
	model, err := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/model/"), "/converse"))
	return model, err == nil && model != ""
}

func bedrockControl(p *config.Provider) string {
	if p.Batch.ControlURL != "" {
		return strings.TrimRight(p.Batch.ControlURL, "/")
	}
	return "https://bedrock." + p.Auth.Region + ".amazonaws.com"
}

func s3Endpoint(p *config.Provider) string {
	return storageEndpoint(p, "https://s3."+p.Auth.Region+".amazonaws.com")
}

// s3ObjectURL is a path-style object URL; each key segment is escaped once.
func s3ObjectURL(p *config.Provider, bucket, key string) string {
	parts := strings.Split(key, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return s3Endpoint(p) + "/" + url.PathEscape(bucket) + "/" + strings.Join(parts, "/")
}

// bedrockToken is the client request token of a batch: its ID in the
// characters the API admits.
func bedrockToken(id string) string { return strings.ReplaceAll(id, "_", "-") }

// bedrockMinRecords is Bedrock's default service quota "Minimum number of
// records per batch inference job". A smaller file is refused before the
// upload, naming it; provider_batches.on_failure then decides.
var bedrockMinRecords = 100

func (bedrockBatches) submit(ctx context.Context, s *Server, p *config.Provider, b store.Batch, lines []store.StagedBatchItem) (string, json.RawMessage, error) {
	if len(lines) < bedrockMinRecords {
		return "", nil, &batchSubmitRefused{reason: fmt.Sprintf("Bedrock batch inference takes at least %d records per job (its default service quota, Minimum number of records per batch inference job); this batch has %d", bedrockMinRecords, len(lines))}
	}
	model, err := oneModel(lines, bedrockModelOf, "Bedrock batch inference")
	if err != nil {
		return "", nil, err
	}
	var file bytes.Buffer
	for _, it := range lines {
		line, _ := json.Marshal(map[string]any{"recordId": providerLineKey(it.Line), "modelInput": json.RawMessage(it.Wire)})
		file.Write(append(line, '\n'))
	}
	bucket, prefix := splitStorageURI(p.Batch.InputURI)
	key := joinKey(prefix, b.ID+".jsonl")
	// The same object is written again by a resumed submit: idempotent.
	status, raw, err := s.batchAbsolute(ctx, p, http.MethodPut, s3ObjectURL(p, bucket, key), "application/jsonl", file.Bytes(), s.signS3(ctx, p, file.Bytes()), 1<<20)
	if err != nil {
		return "", nil, err
	}
	if status >= 300 {
		return "", nil, &batchSubmitRefused{reason: fmt.Sprintf("the input upload answered %d", status)}
	}
	outBucket, outPrefix := splitStorageURI(p.Batch.OutputURI)
	job, _ := json.Marshal(map[string]any{
		"jobName":             bedrockToken(b.ID),
		"clientRequestToken":  bedrockToken(b.ID),
		"roleArn":             p.Batch.RoleARN,
		"modelId":             model,
		"modelInvocationType": "Converse",
		"inputDataConfig":     map[string]any{"s3InputDataConfig": map[string]any{"s3Uri": "s3://" + bucket + "/" + key}},
		"outputDataConfig":    map[string]any{"s3OutputDataConfig": map[string]any{"s3Uri": "s3://" + outBucket + "/" + joinKey(outPrefix, b.ID) + "/"}},
	})
	status, raw, err = s.batchAbsolute(ctx, p, http.MethodPost, bedrockControl(p)+"/model-invocation-job", "application/json", job, s.signAsProvider(ctx, p, job), 1<<20)
	if err != nil || status >= 300 {
		return "", nil, refusedOrUncertain("the batch inference create", status, raw, err)
	}
	var created struct {
		JobArn string `json:"jobArn"`
	}
	if json.Unmarshal(raw, &created) != nil || created.JobArn == "" {
		return "", nil, errors.New("the batch inference create answered no job ARN")
	}
	return created.JobArn, json.RawMessage(`{}`), nil
}

func (bedrockBatches) poll(ctx context.Context, s *Server, p *config.Provider, b store.Batch) (providerBatchStatus, error) {
	status, raw, err := s.batchAbsolute(ctx, p, http.MethodGet, bedrockControl(p)+"/model-invocation-job/"+url.PathEscape(b.ProviderBatchID), "", nil, s.signAsProvider(ctx, p, nil), 1<<20)
	if err != nil {
		return providerBatchStatus{}, err
	}
	if status != 200 {
		return providerBatchStatus{}, fmt.Errorf("batch inference status answered %d", status)
	}
	var doc struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Status == "" {
		return providerBatchStatus{}, errors.New("batch inference status unreadable")
	}
	st := providerBatchStatus{state: doc.Status, detail: doc.Message}
	switch doc.Status {
	case "Completed", "PartiallyCompleted":
		st.ended = true
	case "Failed":
		st.ended, st.failed = true, true
	case "Stopped":
		st.ended, st.closing = true, "cancelled"
	case "Expired":
		st.ended, st.closing = true, "expired"
	}
	return st, nil
}

func (bedrockBatches) cancel(ctx context.Context, s *Server, p *config.Provider, b store.Batch) error {
	status, _, err := s.batchAbsolute(ctx, p, http.MethodPost, bedrockControl(p)+"/model-invocation-job/"+url.PathEscape(b.ProviderBatchID)+"/stop", "application/json", []byte(`{}`), s.signAsProvider(ctx, p, []byte(`{}`)), 1<<20)
	if err == nil && status >= 300 {
		err = fmt.Errorf("batch inference stop answered %d", status)
	}
	return err
}

type s3Listing struct {
	Contents []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}
