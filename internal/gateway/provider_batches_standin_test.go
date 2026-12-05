package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// batchStandIn stands in for one provider protocol: its synchronous
// generation endpoint and its batch API answer every request with the same
// deterministic answer, so a file run line by line and the same file run as
// a provider batch must give the same result file.
type batchStandIn struct {
	t        *testing.T
	protocol string
	srv      *httptest.Server
	// maritaca serves the OpenAI Batch API as Maritaca AI does,
	// reached at https://chat.maritaca.ai/api.
	maritaca bool

	mu       sync.Mutex
	sync     int // synchronous generation calls
	uploads  int // batch inputs received
	creates  int // provider batches created
	cancels  int
	objects  map[string][]byte // files and storage objects
	jobs     map[string]*standInJob
	hold     bool // keep jobs running until released
	failJobs bool // the provider fails every job as a whole
	// partialOnCancel answers a job's first line before a cancel ends it.
	partialOnCancel bool
	// pad makes every OpenAI result line carry this many bytes of an
	// unknown field, written as the file streams, never held.
	pad int
	// cutAfter ends the next OpenAI result download after this many lines,
	// as a dropped connection would.
	cutAfter int
	next     int
}

type standInJob struct {
	id     string
	lines  []standInLine
	state  string // running, done, cancelled
	output string // where the results went (Vertex, Bedrock)
}

type standInLine struct {
	key  string
	body []byte
}

// standInText is the text of the last user turn of a native request.
func standInText(protocol string, body []byte) string {
	var doc map[string]any
	_ = json.Unmarshal(body, &doc)
	last := func(list any) map[string]any {
		items, _ := list.([]any)
		if len(items) == 0 {
			return nil
		}
		m, _ := items[len(items)-1].(map[string]any)
		return m
	}
	textOf := func(content any) string {
		switch v := content.(type) {
		case string:
			return v
		case []any:
			var b strings.Builder
			for _, part := range v {
				if m, ok := part.(map[string]any); ok {
					if s, ok := m["text"].(string); ok {
						b.WriteString(s)
					}
				}
			}
			return b.String()
		}
		return ""
	}
	switch protocol {
	case "gemini", "vertex":
		turn := last(doc["contents"])
		if turn == nil {
			return ""
		}
		return textOf(turn["parts"])
	}
	turn := last(doc["messages"])
	if turn == nil {
		return ""
	}
	return textOf(turn["content"])
}

// standInAnswer is the provider's native answer to a native request; batch
// says it came through the batch API, which only Anthropic reports.
func standInAnswer(protocol string, body []byte, batch bool) []byte {
	text := standInText(protocol, body)
	n := len(text)
	var out any
	switch protocol {
	case "openai", "vertex_openai":
		model := "upstream-model"
		if protocol == "vertex_openai" {
			// Vertex AI names the partner model it served, as asked.
			model = "openai/gpt-oss-120b-maas"
		}
		out = map[string]any{"id": fmt.Sprintf("chatcmpl-%d", n), "object": "chat.completion", "created": 1700000000, "model": model, "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "echo:" + text}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": n, "completion_tokens": 3, "total_tokens": n + 3}}
		if protocol == "vertex_openai" {
			// The members Vertex AI adds, as measured on 2026-11-29.
			m := out.(map[string]any)
			m["metadata"] = map[string]any{"weight_version": "default"}
			m["usage"] = map[string]any{"prompt_tokens": n, "completion_tokens": 3, "total_tokens": n + 3, "prompt_tokens_details": nil, "extra_properties": map[string]any{"google": map[string]any{"traffic_type": "ON_DEMAND"}}}
		}
	case "anthropic":
		usage := map[string]any{"input_tokens": n, "output_tokens": 3}
		if batch {
			usage["service_tier"] = "batch"
		}
		out = map[string]any{"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "upstream-model", "content": []any{map[string]any{"type": "text", "text": "echo:" + text}}, "stop_reason": "end_turn", "stop_sequence": nil, "usage": usage}
	case "gemini", "vertex":
		out = map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "echo:" + text}}}, "finishReason": "STOP", "index": 0}}, "usageMetadata": map[string]any{"promptTokenCount": n, "candidatesTokenCount": 3, "totalTokenCount": n + 3}, "modelVersion": "upstream-model"}
	case "bedrock":
		out = map[string]any{"output": map[string]any{"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"text": "echo:" + text}}}}, "stopReason": "end_turn", "usage": map[string]any{"inputTokens": n, "outputTokens": 3, "totalTokens": n + 3}, "metrics": map[string]any{"latencyMs": 1}}
	}
	raw, _ := json.Marshal(out)
	return raw
}

func newBatchStandIn(t *testing.T, protocol string) *batchStandIn {
	t.Helper()
	b := &batchStandIn{t: t, protocol: protocol, objects: map[string][]byte{}, jobs: map[string]*standInJob{}}
	b.srv = httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *batchStandIn) counts() (syncCalls, uploads, creates, cancels int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sync, b.uploads, b.creates, b.cancels
}

func (b *batchStandIn) setHold(hold bool) {
	b.mu.Lock()
	b.hold = hold
	for _, j := range b.jobs {
		if !hold && j.state == "running" {
			b.finish(j)
		}
	}
	b.mu.Unlock()
}

func (b *batchStandIn) newID(prefix string) string {
	b.next++
	return fmt.Sprintf("%s%d", prefix, b.next)
}

// finish runs a job's lines and writes its results where the protocol
// keeps them. Called with mu held.
func (b *batchStandIn) finish(j *standInJob) {
	j.state = "done"
	var out bytes.Buffer
	for _, l := range j.lines {
		answer := json.RawMessage(standInAnswer(b.protocol, l.body, true))
		var entry any
		switch b.protocol {
		case "openai":
			entry = map[string]any{"id": "batch_req_" + l.key, "custom_id": l.key, "response": map[string]any{"status_code": 200, "request_id": "req_" + l.key, "body": answer}, "error": nil}
		case "anthropic":
			entry = map[string]any{"custom_id": l.key, "result": map[string]any{"type": "succeeded", "message": answer}}
		case "vertex":
			entry = map[string]any{"key": l.key, "request": json.RawMessage(l.body), "response": answer, "status": ""}
		case "vertex_openai":
			// The shape Vertex AI wrote for openai/gpt-oss-120b-maas on
			// 2026-11-29: no echoed request, the line's own id.
			entry = map[string]any{"custom_id": l.key, "error": "", "response": answer, "id": "pred-" + l.key}
		case "bedrock":
			entry = map[string]any{"recordId": l.key, "modelInput": json.RawMessage(l.body), "modelOutput": answer}
		default:
			continue
		}
		line, _ := json.Marshal(entry)
		out.Write(append(line, '\n'))
	}
	if j.output != "" {
		b.objects[j.output] = out.Bytes()
	}
}

func (b *batchStandIn) cancelJob(j *standInJob) {
	b.cancels++
	if j.state == "running" {
		if b.partialOnCancel && len(j.lines) > 0 {
			all := j.lines
			j.lines = all[:1]
			b.finish(j)
			j.lines = all
		} else if j.output != "" {
			b.objects[j.output] = nil
		}
		j.state = "cancelled"
	}
}

func standInJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (b *batchStandIn) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	b.mu.Lock()
	defer b.mu.Unlock()
	path := r.URL.Path
	switch {
	// Synchronous generation, every protocol.
	case strings.HasSuffix(path, "/chat/completions"), strings.HasSuffix(path, "/messages") && r.Method == http.MethodPost, strings.HasSuffix(path, ":generateContent"), strings.HasSuffix(path, "/converse"):
		b.sync++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(standInAnswer(b.protocol, raw, false))
		return
	}
	switch b.protocol {
	case "openai":
		b.serveOpenAI(w, r, raw)
	case "anthropic":
		b.serveAnthropic(w, r, raw)
	case "gemini":
		b.serveGemini(w, r, raw)
	case "vertex", "vertex_openai":
		b.serveVertex(w, r, raw)
	case "bedrock":
		b.serveBedrock(w, r, raw)
	}
}

func (b *batchStandIn) start(j *standInJob) {
	b.creates++
	b.jobs[j.id] = j
	if b.failJobs {
		j.state = "failed"
		return
	}
	j.state = "running"
	if !b.hold {
		b.finish(j)
	}
}

func (b *batchStandIn) serveOpenAI(w http.ResponseWriter, r *http.Request, raw []byte) {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/files":
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			if part.FormName() == "file" {
				content, _ := io.ReadAll(part)
				id := b.newID("file-up-")
				b.objects[id] = content
				b.uploads++
				standInJSON(w, 200, map[string]any{"id": id, "object": "file", "purpose": "batch"})
				return
			}
		}
		standInJSON(w, 400, map[string]any{"error": map[string]any{"message": "no file"}})
	case r.Method == http.MethodPost && path == "/batches":
		var in struct {
			InputFileID string `json:"input_file_id"`
			Endpoint    string `json:"endpoint"`
		}
		_ = json.Unmarshal(raw, &in)
		j := &standInJob{id: b.newID("batch-up-")}
		j.output = "file-out-" + j.id
		_ = standInLines(b.objects[in.InputFileID], func(line []byte) {
			var l struct {
				CustomID string          `json:"custom_id"`
				URL      string          `json:"url"`
				Body     json.RawMessage `json:"body"`
			}
			_ = json.Unmarshal(line, &l)
			if l.URL != in.Endpoint {
				b.t.Errorf("line url %s, endpoint %s", l.URL, in.Endpoint)
			}
			j.lines = append(j.lines, standInLine{l.CustomID, l.Body})
		})
		b.start(j)
		standInJSON(w, 200, map[string]any{"id": j.id, "object": "batch", "status": "validating"})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/batches/"):
		j := b.jobs[strings.TrimPrefix(path, "/batches/")]
		if j == nil {
			standInJSON(w, 404, map[string]any{"error": map[string]any{"message": "no batch"}})
			return
		}
		status := map[string]string{"running": "in_progress", "done": "completed", "cancelled": "cancelled", "failed": "failed"}[j.state]
		doc := map[string]any{"id": j.id, "status": status}
		if j.state == "done" || j.state == "cancelled" && b.objects[j.output] != nil {
			doc["output_file_id"] = j.output
		}
		if j.state == "failed" {
			doc["errors"] = map[string]any{"data": []any{map[string]any{"message": "invalid file"}}}
		}
		if b.maritaca {
			// Maritaca AI writes errors as a bare array, [] when there are
			// none (measured 2026-11-29).
			doc["errors"] = []any{}
			if j.state == "failed" {
				doc["errors"] = []any{map[string]any{"message": "invalid file"}}
			}
		}
		standInJSON(w, 200, doc)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel"):
		if j := b.jobs[strings.TrimSuffix(strings.TrimPrefix(path, "/batches/"), "/cancel")]; j != nil {
			b.cancelJob(j)
		}
		standInJSON(w, 200, map[string]any{"status": "cancelling"})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/files/") && strings.HasSuffix(path, "/content"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/files/"), "/content")
		if b.pad > 0 {
			for _, j := range b.jobs {
				if j.output != id || j.state != "done" {
					continue
				}
				padding := strings.Repeat("x", b.pad)
				for _, l := range j.lines {
					head, _ := json.Marshal(map[string]any{"id": "batch_req_" + l.key, "custom_id": l.key, "response": map[string]any{"status_code": 200, "request_id": "req_" + l.key, "body": json.RawMessage(standInAnswer(b.protocol, l.body, true))}, "error": nil})
					_, _ = w.Write(head[:len(head)-1])
					_, _ = io.WriteString(w, `,"x_padding":"`+padding+`"}`+"\n")
				}
				return
			}
		}
		if b.cutAfter > 0 {
			lines := bytes.SplitAfter(b.objects[id], []byte("\n"))
			w.Header().Set("Content-Length", strconv.Itoa(len(b.objects[id])))
			for _, l := range lines[:min(b.cutAfter, len(lines))] {
				_, _ = w.Write(l)
			}
			b.cutAfter = 0
			return
		}
		_, _ = w.Write(b.objects[id])
	default:
		standInJSON(w, 404, map[string]any{"error": map[string]any{"message": "unknown " + path}})
	}
}

func (b *batchStandIn) serveAnthropic(w http.ResponseWriter, r *http.Request, raw []byte) {
	path := strings.TrimPrefix(r.URL.Path, "/v1")
	switch {
	case r.Method == http.MethodPost && path == "/messages/batches":
		var in struct {
			Requests []struct {
				CustomID string          `json:"custom_id"`
				Params   json.RawMessage `json:"params"`
			} `json:"requests"`
		}
		_ = json.Unmarshal(raw, &in)
		j := &standInJob{id: b.newID("msgbatch_up")}
		for _, req := range in.Requests {
			j.lines = append(j.lines, standInLine{req.CustomID, req.Params})
		}
		b.uploads++
		j.output = j.id
		b.start(j)
		standInJSON(w, 200, map[string]any{"id": j.id, "type": "message_batch", "processing_status": "in_progress"})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/results"):
		_, _ = w.Write(b.objects[strings.TrimSuffix(strings.TrimPrefix(path, "/messages/batches/"), "/results")])
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel"):
		if j := b.jobs[strings.TrimSuffix(strings.TrimPrefix(path, "/messages/batches/"), "/cancel")]; j != nil {
			b.cancelJob(j)
			var out bytes.Buffer
			for _, l := range j.lines {
				line, _ := json.Marshal(map[string]any{"custom_id": l.key, "result": map[string]any{"type": "canceled"}})
				out.Write(append(line, '\n'))
			}
			b.objects[j.id] = out.Bytes()
		}
		standInJSON(w, 200, map[string]any{"processing_status": "canceling"})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/messages/batches/"):
		j := b.jobs[strings.TrimPrefix(path, "/messages/batches/")]
		if j == nil {
			standInJSON(w, 404, map[string]any{"type": "error"})
			return
		}
		status := "in_progress"
		if j.state != "running" {
			status = "ended"
		}
		standInJSON(w, 200, map[string]any{"id": j.id, "processing_status": status, "request_counts": map[string]int{}})
	default:
		standInJSON(w, 404, map[string]any{"type": "error"})
	}
}

func (b *batchStandIn) geminiJob(j *standInJob) map[string]any {
	state := map[string]string{"running": "JOB_STATE_RUNNING", "done": "JOB_STATE_SUCCEEDED", "cancelled": "JOB_STATE_CANCELLED", "failed": "JOB_STATE_FAILED"}[j.state]
	doc := map[string]any{"name": j.id, "metadata": map[string]any{"state": state}, "done": j.state != "running"}
	if j.state == "done" {
		list := []any{}
		for _, l := range j.lines {
			list = append(list, map[string]any{"response": json.RawMessage(standInAnswer("gemini", l.body, true)), "metadata": map[string]any{"key": l.key}})
		}
		doc["response"] = map[string]any{"inlinedResponses": map[string]any{"inlinedResponses": list}}
	}
	return doc
}

func (b *batchStandIn) serveGemini(w http.ResponseWriter, r *http.Request, raw []byte) {
	path := strings.TrimPrefix(r.URL.Path, "/v1beta")
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(path, ":batchGenerateContent"):
		var in struct {
			Batch struct {
				InputConfig struct {
					Requests struct {
						Requests []struct {
							Request  json.RawMessage `json:"request"`
							Metadata struct {
								Key string `json:"key"`
							} `json:"metadata"`
						} `json:"requests"`
					} `json:"requests"`
				} `json:"input_config"`
			} `json:"batch"`
		}
		_ = json.Unmarshal(raw, &in)
		j := &standInJob{id: b.newID("batches/")}
		for _, req := range in.Batch.InputConfig.Requests.Requests {
			j.lines = append(j.lines, standInLine{req.Metadata.Key, req.Request})
		}
		b.uploads++
		b.start(j)
		standInJSON(w, 200, b.geminiJob(j))
	case r.Method == http.MethodPost && strings.HasSuffix(path, ":cancel"):
		if j := b.jobs[strings.TrimSuffix(strings.TrimPrefix(path, "/"), ":cancel")]; j != nil {
			b.cancelJob(j)
		}
		standInJSON(w, 200, map[string]any{})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/batches/"):
		j := b.jobs[strings.TrimPrefix(path, "/")]
		if j == nil {
			standInJSON(w, 404, map[string]any{"error": map[string]any{"code": 404}})
			return
		}
		standInJSON(w, 200, b.geminiJob(j))
	default:
		standInJSON(w, 404, map[string]any{"error": map[string]any{"code": 404, "message": path}})
	}
}

func (b *batchStandIn) serveVertex(w http.ResponseWriter, r *http.Request, raw []byte) {
	path := r.URL.Path
	q := r.URL.Query()
	switch {
	case r.Header.Get("Authorization") != "Bearer vertex-token":
		standInJSON(w, 401, map[string]any{})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/upload/storage/v1/b/"):
		bucket := strings.TrimSuffix(strings.TrimPrefix(path, "/upload/storage/v1/b/"), "/o")
		b.objects["gs://"+bucket+"/"+q.Get("name")] = raw
		b.uploads++
		standInJSON(w, 200, map[string]any{"name": q.Get("name")})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/batchPredictionJobs"):
		var in struct {
			InputConfig struct {
				GCS struct {
					URIs []string `json:"uris"`
				} `json:"gcsSource"`
			} `json:"inputConfig"`
			OutputConfig struct {
				GCS struct {
					Prefix string `json:"outputUriPrefix"`
				} `json:"gcsDestination"`
			} `json:"outputConfig"`
		}
		_ = json.Unmarshal(raw, &in)
		var named struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &named)
		want := "publishers/google/models/upstream-model"
		if b.protocol == "vertex_openai" {
			want = "publishers/openai/models/gpt-oss-120b-maas"
		}
		if named.Model != want {
			b.t.Errorf("job model %q, want %q", named.Model, want)
		}
		j := &standInJob{id: strings.TrimPrefix(path, "/v1/") + "/" + b.newID("")}
		j.output = in.OutputConfig.GCS.Prefix + "/prediction-model-1/predictions.jsonl"
		for _, uri := range in.InputConfig.GCS.URIs {
			_ = standInLines(b.objects[uri], func(line []byte) {
				var l struct {
					Key      string          `json:"key"`
					Request  json.RawMessage `json:"request"`
					CustomID string          `json:"custom_id"`
					Method   string          `json:"method"`
					URL      string          `json:"url"`
					Body     json.RawMessage `json:"body"`
				}
				_ = json.Unmarshal(line, &l)
				if b.protocol == "vertex_openai" {
					// A partner model line is an OpenAI batch request.
					if l.Method != "POST" || l.URL != "/v1/chat/completions" || l.Key != "" {
						b.t.Errorf("partner model line %s", line)
					}
					l.Key, l.Request = l.CustomID, l.Body
				}
				j.lines = append(j.lines, standInLine{l.Key, l.Request})
			})
		}
		b.start(j)
		standInJSON(w, 200, map[string]any{"name": j.id, "state": "JOB_STATE_PENDING"})
	case strings.HasPrefix(path, "/v1/") && strings.Contains(path, "/batchPredictionJobs/"):
		name := strings.TrimPrefix(path, "/v1/")
		if strings.HasSuffix(name, ":cancel") {
			if j := b.jobs[strings.TrimSuffix(name, ":cancel")]; j != nil {
				b.cancelJob(j)
			}
			standInJSON(w, 200, map[string]any{})
			return
		}
		j := b.jobs[name]
		if j == nil {
			standInJSON(w, 404, map[string]any{})
			return
		}
		state := map[string]string{"running": "JOB_STATE_RUNNING", "done": "JOB_STATE_SUCCEEDED", "cancelled": "JOB_STATE_CANCELLED", "failed": "JOB_STATE_FAILED"}[j.state]
		standInJSON(w, 200, map[string]any{"name": j.id, "state": state, "outputInfo": map[string]any{"gcsOutputDirectory": strings.TrimSuffix(j.output, "/predictions.jsonl")}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/") && strings.HasSuffix(path, "/o"):
		bucket := strings.TrimSuffix(strings.TrimPrefix(path, "/storage/v1/b/"), "/o")
		items := []any{}
		for key := range b.objects {
			if name, ok := strings.CutPrefix(key, "gs://"+bucket+"/"); ok && strings.HasPrefix(name, q.Get("prefix")) {
				items = append(items, map[string]any{"name": name})
			}
		}
		standInJSON(w, 200, map[string]any{"items": items})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/"):
		rest := strings.TrimPrefix(r.URL.EscapedPath(), "/storage/v1/b/")
		bucket, object, _ := strings.Cut(rest, "/o/")
		name, _ := url.PathUnescape(object)
		_, _ = w.Write(b.objects["gs://"+bucket+"/"+name])
	default:
		standInJSON(w, 404, map[string]any{"error": map[string]any{"message": path}})
	}
}

func (b *batchStandIn) serveBedrock(w http.ResponseWriter, r *http.Request, raw []byte) {
	path := r.URL.Path
	q := r.URL.Query()
	if r.Header.Get("Authorization") == "" || r.Header.Get("X-Amz-Date") == "" {
		standInJSON(w, 403, map[string]any{"message": "unsigned"})
		return
	}
	switch {
	case r.Method == http.MethodPut && strings.HasPrefix(path, "/in-bucket/"):
		if r.Header.Get("X-Amz-Content-Sha256") == "" {
			standInJSON(w, 403, map[string]any{"message": "not an S3 signature"})
			return
		}
		b.objects["s3://in-bucket/"+strings.TrimPrefix(path, "/in-bucket/")] = raw
		b.uploads++
		w.WriteHeader(200)
	case r.Method == http.MethodPost && path == "/model-invocation-job":
		var in struct {
			Token string `json:"clientRequestToken"`
			Type  string `json:"modelInvocationType"`
			Input struct {
				S3 struct {
					URI string `json:"s3Uri"`
				} `json:"s3InputDataConfig"`
			} `json:"inputDataConfig"`
			Output struct {
				S3 struct {
					URI string `json:"s3Uri"`
				} `json:"s3OutputDataConfig"`
			} `json:"outputDataConfig"`
		}
		_ = json.Unmarshal(raw, &in)
		if in.Type != "Converse" {
			standInJSON(w, 400, map[string]any{"message": "invocation type"})
			return
		}
		for _, j := range b.jobs {
			if strings.HasSuffix(j.id, "/"+in.Token) {
				// The client request token deduplicates the create.
				standInJSON(w, 200, map[string]any{"jobArn": j.id})
				return
			}
		}
		j := &standInJob{id: "arn:aws:bedrock:us-east-1:111122223333:model-invocation-job/" + in.Token}
		parts := strings.Split(in.Input.S3.URI, "/")
		j.output = in.Output.S3.URI + "job1/" + parts[len(parts)-1] + ".out"
		_ = standInLines(b.objects[in.Input.S3.URI], func(line []byte) {
			var l struct {
				RecordID   string          `json:"recordId"`
				ModelInput json.RawMessage `json:"modelInput"`
			}
			_ = json.Unmarshal(line, &l)
			j.lines = append(j.lines, standInLine{l.RecordID, l.ModelInput})
		})
		b.start(j)
		standInJSON(w, 200, map[string]any{"jobArn": j.id})
	case strings.HasPrefix(path, "/model-invocation-job/"):
		arn, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/model-invocation-job/"))
		if stop, ok := strings.CutSuffix(arn, "/stop"); ok {
			if j := b.jobs[stop]; j != nil {
				b.cancelJob(j)
			}
			standInJSON(w, 200, map[string]any{})
			return
		}
		j := b.jobs[arn]
		if j == nil {
			standInJSON(w, 404, map[string]any{"message": "no job"})
			return
		}
		status := map[string]string{"running": "InProgress", "done": "Completed", "cancelled": "Stopped", "failed": "Failed"}[j.state]
		standInJSON(w, 200, map[string]any{"jobArn": j.id, "status": status})
	case r.Method == http.MethodGet && path == "/out-bucket" && q.Get("list-type") == "2":
		var keys strings.Builder
		for key := range b.objects {
			if name, ok := strings.CutPrefix(key, "s3://out-bucket/"); ok && strings.HasPrefix(name, q.Get("prefix")) {
				keys.WriteString("<Contents><Key>" + name + "</Key></Contents>")
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult>`+keys.String()+`</ListBucketResult>`)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/out-bucket/"):
		_, _ = w.Write(b.objects["s3://out-bucket/"+strings.TrimPrefix(path, "/out-bucket/")])
	default:
		standInJSON(w, 404, map[string]any{"message": path})
	}
}

func standInLines(raw []byte, each func([]byte)) error {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for scanner.Scan() {
		if line := bytes.TrimSpace(scanner.Bytes()); len(line) > 0 {
			each(line)
		}
	}
	return scanner.Err()
}
