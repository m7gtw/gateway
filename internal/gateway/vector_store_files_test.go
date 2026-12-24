package gateway

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

func TestVectorStoreFilesPostgres(t *testing.T) {
	var calls, dims atomic.Int32
	dims.Store(64)
	embed := fakeEmbeddings(t, &calls, &dims)
	s, _, admin := ownershipFixture(t, embed.URL)
	csrf := strings.Split(admin, ".")[1]
	write := func(method, path, body string) *httptest.ResponseRecorder {
		return adminProviderRequest(s, method, path, admin, csrf, body)
	}
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Models = append(c.Models, config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "bow-64"}}})
	addTestTextPrices(c, "a", "bow-64")
	c.Features["vector_stores"] = true
	c.Features["batches"] = true
	keyWith := func(teamID, scopes string) string {
		w := write("POST", "/api/admin/keys", `{"alias":"k`+corekit.RandomHex(4)+`","kind":"service_account","principal":"svc","team":"`+teamID+`","allowed_models":["embed"],"scopes":`+scopes+`}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		if k.Secret == "" {
			t.Fatal("key", w.Code, w.Body.String())
		}
		return k.Secret
	}
	key := func(teamID string) string {
		return keyWith(teamID, `["vector_store:read","vector_store:write","route:embeddings","batches:write"]`)
	}
	var docs, other store.Team
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Docs"}`).Body.Bytes(), &docs)
	json.Unmarshal(write("POST", "/api/admin/teams", `{"name":"Other"}`).Body.Bytes(), &other)
	docsKey, otherKey := key(docs.ID), key(other.ID)
	readOnly := keyWith(docs.ID, `["vector_store:read","route:embeddings","batches:write"]`)
	do := func(secret, method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	jsonReq := func(secret, method, path, body string) *httptest.ResponseRecorder {
		return do(secret, method, path, []byte(body), "application/json")
	}
	upload := func(secret, purpose, name string, content []byte) string {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("purpose", purpose)
		fw, _ := mw.CreateFormFile("file", name)
		fw.Write(content)
		mw.Close()
		got := do(secret, "POST", "/v1/files", buf.Bytes(), mw.FormDataContentType())
		var f struct{ ID string }
		json.Unmarshal(got.Body.Bytes(), &f)
		if got.Code != 200 || f.ID == "" {
			t.Fatal("upload", name, got.Code, got.Body.String())
		}
		return f.ID
	}
	var vs struct{ ID string }
	json.Unmarshal(jsonReq(docsKey, "POST", "/v1/vector_stores", `{"name":"Handbook","embedding_model":"embed"}`).Body.Bytes(), &vs)
	base := "/v1/vector_stores/" + vs.ID
	page := upload(docsKey, "assistants", "oncall.html", []byte(`<html><head><style>.x{}</style><script>steal()</script></head><body><h1>On-call</h1><p>Page the database team when replication lag exceeds &lt;30s&gt;.</p></body></html>`))
	notes := upload(docsKey, "user_data", "notes.md", []byte("# Deploys\nDeploys freeze on Fridays after noon."))
	attach := func(secret, fileID, extra string) *httptest.ResponseRecorder {
		return jsonReq(secret, "POST", base+"/files", `{"file_id":"`+fileID+`"`+extra+`}`)
	}
	got := attach(docsKey, page, `,"attributes":{"area":"sre"},"chunking_strategy":{"type":"static","static":{"max_chunk_size_tokens":200,"chunk_overlap_tokens":50}}`)
	var vf struct {
		ID       string `json:"id"`
		Object   string `json:"object"`
		Status   string `json:"status"`
		Chunking struct {
			Static struct {
				Max int `json:"max_chunk_size_tokens"`
			} `json:"static"`
		} `json:"chunking_strategy"`
	}
	json.Unmarshal(got.Body.Bytes(), &vf)
	if got.Code != 200 || vf.ID != page || vf.Object != "vector_store.file" || vf.Status != "completed" || vf.Chunking.Static.Max != 200 {
		t.Fatal("attach", got.Code, got.Body.String())
	}
	before := calls.Load()
	if again := attach(docsKey, page, ""); again.Code != 200 || calls.Load() != before {
		t.Fatal("re-attach embedded again", again.Code, calls.Load()-before)
	}
	if got := attach(docsKey, notes, ""); got.Code != 200 {
		t.Fatal("markdown", got.Code, got.Body.String())
	}
	// Search returns the file ID and the cleaned HTML text, never the script.
	search := jsonReq(docsKey, "POST", base+"/search", `{"query":"replication lag database team"}`)
	var hits struct {
		Data []struct {
			FileID  string `json:"file_id"`
			Content []struct{ Text string }
		}
	}
	json.Unmarshal(search.Body.Bytes(), &hits)
	if search.Code != 200 || len(hits.Data) == 0 || hits.Data[0].FileID != page || !strings.Contains(hits.Data[0].Content[0].Text, "replication lag exceeds <30s>") || strings.Contains(search.Body.String(), "steal") {
		t.Fatal("search", search.Code, search.Body.String())
	}
	list := jsonReq(docsKey, "GET", base+"/files", "")
	if list.Code != 200 || strings.Count(list.Body.String(), `"object":"vector_store.file"`) != 2 {
		t.Fatal("list", list.Body.String())
	}
	// Another team's file, a batch file and a PDF are refused; non-UTF-8
	// text never gets past the upload.
	foreign := upload(otherKey, "assistants", "x.txt", []byte("other team secret"))
	batchFile := upload(docsKey, "batch", "in.jsonl", []byte(`{"custom_id":"a","method":"POST","url":"/v1/embeddings","body":{"model":"embed","input":"x"}}`))
	pdf := upload(docsKey, "assistants", "doc.pdf", []byte("%PDF-1.7 binary"))
	for name, tc := range map[string]struct {
		id   string
		code int
	}{"foreign": {foreign, 404}, "batch purpose": {batchFile, 404}, "pdf": {pdf, 415}, "missing": {"file-nope", 404}} {
		if got := attach(docsKey, tc.id, ""); got.Code != tc.code {
			t.Errorf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	for _, bad := range []string{`,"chunking_strategy":{"type":"static","static":{"max_chunk_size_tokens":50,"chunk_overlap_tokens":0}}`, `,"chunking_strategy":{"type":"static","static":{"max_chunk_size_tokens":200,"chunk_overlap_tokens":150}}`, `,"chunking_strategy":{"type":"other"}`} {
		if got := attach(docsKey, notes, bad); got.Code != 400 {
			t.Errorf("chunking %s accepted: %d", bad, got.Code)
		}
	}
	// The other team cannot see or delete the file through the store.
	if got := jsonReq(otherKey, "GET", base+"/files/"+page, ""); got.Code != 404 {
		t.Fatal("cross-team read", got.Code)
	}
	if got := jsonReq(otherKey, "DELETE", base+"/files/"+page, ""); got.Code != 404 {
		t.Fatal("cross-team delete", got.Code)
	}
	// Retrieval reports the chunking the file was split with, which the SDK's
	// create_and_poll reads back.
	if got := jsonReq(docsKey, "GET", base+"/files/"+page, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"area":"sre"`) || !strings.Contains(got.Body.String(), `"max_chunk_size_tokens":200`) {
		t.Fatal("get", got.Code, got.Body.String())
	}
	if got := jsonReq(readOnly, "DELETE", base+"/files/"+page, ""); got.Code != 403 {
		t.Fatal("read scope deleted a file", got.Code)
	}
	if got := attach(readOnly, notes, ""); got.Code != 403 {
		t.Fatal("read scope attached a file", got.Code)
	}
	if got := jsonReq(docsKey, "DELETE", base+"/files/"+page, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"deleted":true`) {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if got := jsonReq(docsKey, "GET", base+"/files/"+page, ""); got.Code != 404 {
		t.Fatal("deleted file still listed", got.Code)
	}
	if search := jsonReq(docsKey, "POST", base+"/search", `{"query":"replication lag database team"}`); strings.Contains(search.Body.String(), page) {
		t.Fatal("deleted file still searchable")
	}
	// A batch indexes what it can and records why the rest failed.
	fresh := upload(docsKey, "assistants", "faq.txt", []byte("Expense reports are due on the fifth business day."))
	batch := jsonReq(docsKey, "POST", base+"/file_batches", `{"file_ids":["`+notes+`","`+fresh+`","`+pdf+`","`+foreign+`"]}`)
	var fb struct {
		ID     string                                 `json:"id"`
		Object string                                 `json:"object"`
		Status string                                 `json:"status"`
		Counts struct{ Completed, Failed, Total int } `json:"file_counts"`
	}
	json.Unmarshal(batch.Body.Bytes(), &fb)
	if batch.Code != 200 || fb.Object != "vector_store.files_batch" || fb.Status != "completed" || fb.Counts.Completed != 2 || fb.Counts.Failed != 2 || fb.Counts.Total != 4 {
		t.Fatal("batch", batch.Code, batch.Body.String())
	}
	if got := jsonReq(docsKey, "GET", base+"/file_batches/"+fb.ID, ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"failed":2`) {
		t.Fatal("batch retrieve", got.Code, got.Body.String())
	}
	failedFiles := jsonReq(docsKey, "GET", base+"/file_batches/"+fb.ID+"/files?filter=failed", "").Body.String()
	if !strings.Contains(failedFiles, "unsupported_file") || !strings.Contains(failedFiles, "file_not_found") || strings.Contains(failedFiles, fresh) {
		t.Fatal("batch failures", failedFiles)
	}
	if done := jsonReq(docsKey, "GET", base+"/file_batches/"+fb.ID+"/files?filter=completed", "").Body.String(); strings.Count(done, `"status":"completed"`) != 2 {
		t.Fatal("batch completed files", done)
	}
	if got := jsonReq(otherKey, "GET", base+"/file_batches/"+fb.ID, ""); got.Code != 404 {
		t.Fatal("other team read a batch", got.Code)
	}
	if got := jsonReq(otherKey, "POST", base+"/file_batches", `{"file_ids":["`+foreign+`"]}`); got.Code != 404 {
		t.Fatal("other team wrote into the store", got.Code)
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = `"f` + string(rune('a'+i)) + `"`
	}
	for _, bad := range []string{`{"file_ids":[]}`, `{"file_ids":["a","a"]}`, `{"file_ids":[` + strings.Join(many, ",") + `]}`} {
		if got := jsonReq(docsKey, "POST", base+"/file_batches", bad); got.Code != 400 {
			t.Errorf("batch %s accepted: %d", bad, got.Code)
		}
	}
	// file_ids on creation index into the new store.
	seed := upload(docsKey, "assistants", "seed.md", []byte("Seeded at creation."))
	created := jsonReq(docsKey, "POST", "/v1/vector_stores", `{"name":"Seeded","embedding_model":"embed","file_ids":["`+seed+`","`+pdf+`"]}`)
	if created.Code != 200 || !strings.Contains(created.Body.String(), `"completed":1`) || !strings.Contains(created.Body.String(), `"failed":1`) {
		t.Fatal("create with file_ids", created.Code, created.Body.String())
	}
	editLiveConfig(s, func(c *config.Config) { c.Features["batches"] = false })
	if got := jsonReq(docsKey, "POST", "/v1/vector_stores", `{"name":"x","embedding_model":"embed","file_ids":["`+seed+`"]}`); got.Code != 400 {
		t.Fatal("file_ids without files", got.Code)
	}
	if got := attach(docsKey, notes, ""); got.Code != 404 {
		t.Fatal("files flag off", got.Code)
	}
}

func TestExtractVectorFileText(t *testing.T) {
	for name, tc := range map[string]struct {
		file, content, want string
		ok                  bool
	}{
		"markdown":   {"a.md", "# T\nbody", "# T\nbody", true},
		"no ext":     {"README", "plain", "plain", true},
		"html":       {"a.HTML", "<p>a &amp; b</p><SCRIPT>x()</SCRIPT>", " a & b  ", true},
		"pdf":        {"a.pdf", "%PDF", "", false},
		"nul":        {"a.txt", "a\x00b", "", false},
		"empty html": {"a.html", "<br><br>", "", false},
	} {
		got, err := extractVectorFileText(tc.file, []byte(tc.content))
		if (err == nil) != tc.ok || tc.ok && got != tc.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func TestVectorStorePDFGoesThroughOCRPostgres(t *testing.T) {
	var calls, dims atomic.Int32
	dims.Store(64)
	embed := fakeEmbeddings(t, &calls, &dims)
	var ocrDocs []string
	ocr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model    string            `json:"model"`
			Document map[string]string `json:"document"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		ocrDocs = append(ocrDocs, in.Model+" "+in.Document["type"]+" "+in.Document[in.Document["type"]][:28])
		w.Write([]byte(`{"pages":[{"index":0,"markdown":"Refunds are processed within ten business days."},{"index":1,"markdown":"  "}]}`))
	}))
	defer ocr.Close()
	s, db, admin := ownershipFixture(t, embed.URL)
	csrf := strings.Split(admin, ".")[1]
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Providers = append(c.Providers, config.Provider{ID: "ocrp", Protocol: "openai", BaseURL: ocr.URL + "/v1", APIKeyEnv: "TEST_PROVIDER_KEY"})
	c.Models = append(c.Models,
		config.Model{ID: "embed", Capabilities: []string{"embeddings"}, Targets: []config.Target{{Provider: "a", Model: "bow-64"}}},
		config.Model{ID: "reader", Capabilities: []string{"ocr"}, Targets: []config.Target{{Provider: "ocrp", Model: "mistral-ocr-latest"}}},
	)
	addTestTextPrices(c, "a", "bow-64")
	addTestTextPrices(c, "ocrp", "mistral-ocr-latest")
	for _, f := range []string{"vector_stores", "batches", "ocr"} {
		c.Features[f] = true
	}
	c.VectorStores.OCRModel = "reader"
	var team store.Team
	json.Unmarshal(adminProviderRequest(s, "POST", "/api/admin/teams", admin, csrf, `{"name":"Docs"}`).Body.Bytes(), &team)
	newKey := func(models string) string {
		w := adminProviderRequest(s, "POST", "/api/admin/keys", admin, csrf, `{"alias":"k`+corekit.RandomHex(4)+`","kind":"service_account","principal":"svc","team":"`+team.ID+`","allowed_models":`+models+`,"scopes":["vector_store:read","vector_store:write","route:embeddings","route:ocr","batches:write"]}`)
		var k struct{ Secret string }
		json.Unmarshal(w.Body.Bytes(), &k)
		return k.Secret
	}
	key, noOCR := newKey(`["embed","reader"]`), newKey(`["embed"]`)
	do := func(secret, method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("purpose", "assistants")
	fw, _ := mw.CreateFormFile("file", "policy.pdf")
	fw.Write([]byte("%PDF-1.7\n\xff\xfe binary"))
	mw.Close()
	up := do(key, "POST", "/v1/files", buf.Bytes(), mw.FormDataContentType())
	var f struct{ ID string }
	json.Unmarshal(up.Body.Bytes(), &f)
	if up.Code != 200 {
		t.Fatal("binary PDF upload", up.Code, up.Body.String())
	}
	var vs struct{ ID string }
	json.Unmarshal(do(key, "POST", "/v1/vector_stores", []byte(`{"name":"Policies","embedding_model":"embed"}`), "application/json").Body.Bytes(), &vs)
	// A key that may not call the OCR alias gets the OCR refusal.
	if got := do(noOCR, "POST", "/v1/vector_stores/"+vs.ID+"/files", []byte(`{"file_id":"`+f.ID+`"}`), "application/json"); got.Code != 404 && got.Code != 403 {
		t.Fatal("OCR without access", got.Code, got.Body.String())
	}
	// The team is at a cap of one from here on: the OCR and embeddings
	// calls made inside the request are part of it, and it is
	// one request in RPM.
	counted := &countingRateRepository{Repository: db}
	editLiveConfig(s, func(c *config.Config) {
		c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
		c.RatePolicies = []config.RatePolicy{{ID: "docs", Subject: "team", SubjectID: team.ID, RPM: 100, MaxConcurrent: 1}}
	})
	s.SetQuotaRepository(counted)
	got := do(key, "POST", "/v1/vector_stores/"+vs.ID+"/files", []byte(`{"file_id":"`+f.ID+`"}`), "application/json")
	if n := counted.rpm.Load(); got.Code == 200 && n != 1 {
		t.Fatalf("one file attach with OCR and embeddings counted %d requests", n)
	}
	if got.Code != 200 || len(ocrDocs) != 1 || ocrDocs[0] != "mistral-ocr-latest document_url data:application/pdf;base64," {
		t.Fatal("attach via OCR", got.Code, got.Body.String(), ocrDocs)
	}
	search := do(key, "POST", "/v1/vector_stores/"+vs.ID+"/search", []byte(`{"query":"refunds processed business days"}`), "application/json")
	if !strings.Contains(search.Body.String(), "Refunds are processed") {
		t.Fatal("OCR text not indexed", search.Body.String())
	}
	// Batch and eval files stay UTF-8.
	var bad bytes.Buffer
	bw := multipart.NewWriter(&bad)
	bw.WriteField("purpose", "batch")
	bf, _ := bw.CreateFormFile("file", "in.pdf")
	bf.Write([]byte("\xff\xfe"))
	bw.Close()
	if got := do(key, "POST", "/v1/files", bad.Bytes(), bw.FormDataContentType()); got.Code != 400 {
		t.Fatal("binary batch file accepted", got.Code)
	}
}
