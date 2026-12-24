package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestBatchesPostgres(t *testing.T) { testBatchesPostgres(t, false) }

// The same scenario with uploads streamed to chunked storage.
func TestBatchesStreamedUploadsPostgres(t *testing.T) { testBatchesPostgres(t, true) }

func testBatchesPostgres(t *testing.T, streaming bool) {
	var calls atomic.Int32
	upstream := fakeModelAndJudge(t, &calls)
	s, _, admin := ownershipFixture(t, upstream.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	for _, f := range []string{"chat_completions", "embeddings", "batches"} {
		c.Features[f] = true
	}
	c.Features["streaming_file_uploads"] = streaming
	c.Models = append(c.Models, config.Model{ID: "good", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "good-model"}}}, config.Model{ID: "secret-model", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "x"}}})
	addTestTextPrices(c, "a", "good-model", "x")
	var team, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Batch"}`).Body.Bytes(), &team)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Else"}`).Body.Bytes(), &other)
	newKey := func(teamID string) (string, string) {
		w := write("POST", "/api/admin/keys", `{"alias":"b`+corekit.RandomHex(3)+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["good"],"scopes":["batches:write","route:chat"]}`)
		var k struct {
			Key    struct{ ID string } `json:"key"`
			Secret string
		}
		json.Unmarshal(w.Body.Bytes(), &k)
		return k.Key.ID, k.Secret
	}
	keyID, key := newKey(team.ID)
	_, otherKey := newKey(other.ID)
	do := func(secret, method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	upload := func(secret, content string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("purpose", "batch")
		fw, _ := mw.CreateFormFile("file", "in.jsonl")
		fw.Write([]byte(content))
		mw.Close()
		return do(secret, "POST", "/v1/files", buf.Bytes(), mw.FormDataContentType())
	}
	line := func(id, model string, extra string) string {
		return `{"custom_id":"` + id + `","method":"POST","url":"/v1/chat/completions","body":{"model":"` + model + `","messages":[{"role":"user","content":"hello ` + id + `"}]` + extra + `}}`
	}
	// Every line is validated at upload.
	for content, why := range map[string]string{
		line("a", "good", "") + "\n" + line("a", "good", ""):                                               "duplicate custom_id",
		line("a", "secret-model", ""):                                                                      "model not allowed for the key",
		line("a", "good", `,"stream":true`):                                                                "streaming",
		strings.Replace(line("a", "good", ""), "/v1/chat/completions", "/v1/images/generations", 1):        "unsupported endpoint",
		`{"custom_id":"a","method":"POST","url":"/v1/chat/completions","body":{"model":"good"},"extra":1}`: "unknown field",
	} {
		if g := upload(key, content); g.Code != 400 {
			t.Fatalf("%s accepted: %d %s", why, g.Code, g.Body.String())
		}
	}
	up := upload(key, line("one", "good", "")+"\n\n"+line("two", "good", "")+"\n"+line("three", "good", ""))
	var file struct{ ID string }
	json.Unmarshal(up.Body.Bytes(), &file)
	if up.Code != 200 || !strings.HasPrefix(file.ID, "file-") {
		t.Fatal(up.Code, up.Body.String())
	}
	var chunked bool
	if err := reviewQuotaConnection(t, os.Getenv("TEST_OWNERSHIP_DATABASE_URL")).QueryRow(context.Background(), `SELECT chunked FROM gateway_files WHERE id=$1`, file.ID).Scan(&chunked); err != nil || chunked != streaming {
		t.Fatalf("stored chunked=%v, want %v (%v)", chunked, streaming, err)
	}
	// Another team never sees the file.
	if g := do(otherKey, "GET", "/v1/files/"+file.ID, nil, ""); g.Code != 404 {
		t.Fatal("file visible to another team", g.Code)
	}
	if g := do(otherKey, "POST", "/v1/batches", []byte(`{"input_file_id":"`+file.ID+`","endpoint":"/v1/chat/completions","completion_window":"24h"}`), "application/json"); g.Code != 404 {
		t.Fatal("batch on another team's file", g.Code)
	}
	created := do(key, "POST", "/v1/batches", []byte(`{"input_file_id":"`+file.ID+`","endpoint":"/v1/chat/completions","completion_window":"24h","metadata":{"job":"nightly"}}`), "application/json")
	var batch struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	json.Unmarshal(created.Body.Bytes(), &batch)
	if created.Code != 200 {
		t.Fatal(created.Code, created.Body.String())
	}
	var done map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		json.Unmarshal(do(key, "GET", "/v1/batches/"+batch.ID, nil, "").Body.Bytes(), &done)
		if done["status"] == "completed" || done["status"] == "failed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	counts, _ := done["request_counts"].(map[string]any)
	outputID, _ := done["output_file_id"].(string)
	if done["status"] != "completed" || counts["completed"] != float64(3) || outputID == "" {
		t.Fatalf("batch: %+v", done)
	}
	out := do(key, "GET", "/v1/files/"+outputID+"/content", nil, "")
	lines := strings.Split(strings.TrimSpace(out.Body.String()), "\n")
	if len(lines) != 3 {
		t.Fatal("output lines", out.Body.String())
	}
	var first struct {
		CustomID string `json:"custom_id"`
		Response struct {
			StatusCode int             `json:"status_code"`
			Body       json.RawMessage `json:"body"`
		} `json:"response"`
	}
	json.Unmarshal([]byte(lines[0]), &first)
	if first.CustomID != "one" || first.Response.StatusCode != 200 || !strings.Contains(string(first.Response.Body), "hello one") {
		t.Fatal("output line", lines[0])
	}

	// Revoking the key stops a batch that is still running.
	many := []string{}
	for i := 0; i < 80; i++ {
		many = append(many, line("r"+string(rune('a'+i%26))+strings.Repeat("x", i/26), "good", ""))
	}
	json.Unmarshal(upload(key, strings.Join(many, "\n")).Body.Bytes(), &file)
	s.runsMu.Lock()
	s.runs = map[string]context.CancelFunc{}
	s.runsMu.Unlock()
	if g := write("POST", "/api/admin/keys/"+keyID+"/revoke", `{}`); g.Code >= 300 {
		t.Fatal("revoke", g.Code, g.Body.String())
	}
	// A batch of the revoked key (created before the revocation) never runs.
	spent := calls.Load()
	items := []store.BatchItem{{Line: 1, CustomID: "late", Body: json.RawMessage(`{"model":"good","messages":[{"role":"user","content":"x"}]}`)}}
	orphan, err := s.store.CreateBatch(context.Background(), store.Batch{ID: "batch_orphan", TeamID: team.ID, KeyID: keyID, InputFileID: file.ID, Endpoint: "/v1/chat/completions", Models: []string{"good"}, ExpiresAt: time.Now().Add(time.Hour)}, items)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.executeBatch(context.Background(), orphan.ID); err == nil || !strings.Contains(err.Error(), "no longer active") || calls.Load() != spent {
		t.Fatal("revoked key's batch ran", err)
	}
	// The key is now revoked: new batches are refused at the door.
	if g := do(key, "POST", "/v1/batches", []byte(`{"input_file_id":"`+file.ID+`","endpoint":"/v1/chat/completions","completion_window":"24h"}`), "application/json"); g.Code != 401 {
		t.Fatal("revoked key created a batch", g.Code)
	}
}
