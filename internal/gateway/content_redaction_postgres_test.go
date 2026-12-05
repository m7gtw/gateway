package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// The stored record is redacted, the provider gets the request as sent.
func TestStoredContentRedactionPostgres(t *testing.T) {
	var mu sync.Mutex
	var received []string
	// What is stored while the provider is being called: the early write of
	// the request side, which the strict level skips.
	var duringCall []int
	var conn *pgx.Conn
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, string(raw))
		if conn != nil {
			var n int
			_ = conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_content_captures WHERE request_id=ANY('{red-a,red-b}')`).Scan(&n)
			duringCall = append(duringCall, n)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"Anotado, José Antônio: CPF 529.982.247-25 e maria@example.com."},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`))
	}))
	defer upstream.Close()
	detector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		var out []map[string]any
		for at := 0; ; {
			i := strings.Index(in.Text[at:], "José Antônio")
			if i < 0 {
				break
			}
			start := len([]rune(in.Text[:at+i]))
			out = append(out, map[string]any{"entity_type": "PERSON", "start": start, "end": start + len([]rune("José Antônio")), "score": 0.9})
			at += i + len("José Antônio")
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer detector.Close()

	s, _, admin := ownershipFixture(t, upstream.URL)
	lab := &contentLab{s: s, admin: admin, csrf: strings.Split(admin, ".")[1], logs: &lockedBuffer{}}
	s.log = slog.New(slog.NewJSONHandler(lab.logs, nil))
	t.Setenv("CAPTURE_CONTENT_KEY", strings.Repeat("5a", 32))
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Storage.ContentEncryptionKeyEnv = "CAPTURE_CONTENT_KEY"
	c.Features["content_capture"] = true
	c.Features["stored_content_redaction"] = true
	c.ContentCapture.Redaction = config.ContentRedactionService{URL: detector.URL}
	json.Unmarshal(lab.write("POST", "/api/admin/teams", `{"name":"Alpha"}`).Body.Bytes(), &lab.teamA)
	json.Unmarshal(lab.write("POST", "/api/admin/teams", `{"name":"Beta"}`).Body.Bytes(), &lab.teamB)
	lab.keyA = lab.key(t, lab.teamA.ID)
	lab.keyB = lab.key(t, lab.teamB.ID)
	var err error
	if conn, err = pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL")); err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())

	// The policy is validated with its redaction block.
	for _, bad := range []string{`{"redaction":{"level":"max"}}`, `{"redaction":{"entities":["NOPE"]}}`, `{"redaction":{"allow":["("]}}`} {
		if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, bad); w.Code != 400 {
			t.Fatal("accepted", bad, w.Code, w.Body.String())
		}
	}
	if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both","redaction":{"level":"strict","allow":["ORD-\\d+"]}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamB.ID, `{"capture":"both","redaction":{"level":"off"}}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	prompt := `{"model":"public","messages":[{"role":"user","content":"Sou José Antônio, CPF 529.982.247-25, e-mail maria@example.com, pedido ORD-20931."}]}`
	for _, team := range []struct{ key, id string }{{lab.keyA, "red-a"}, {lab.keyB, "red-b"}} {
		if w := lab.chat(t, team.key, team.id, prompt); w.Code != 200 || !strings.Contains(w.Body.String(), "529.982.247-25") {
			t.Fatal("the client gets the provider's answer as it is", w.Code, w.Body.String())
		}
	}
	mu.Lock()
	if len(received) != 2 || !strings.Contains(received[0], "529.982.247-25") || !strings.Contains(received[0], "José Antônio") {
		t.Fatal("the provider must receive the request as sent", received)
	}
	// red-a (strict) had nothing stored during its call; red-b (off) had its
	// early request side, and red-a's full record, by then.
	if len(duringCall) != 2 || duringCall[0] != 0 || duringCall[1] != 2 {
		t.Fatal("the strict level must not write the request side before the provider call", duringCall)
	}
	mu.Unlock()

	open := func(id string) string {
		t.Helper()
		list, err := s.store.ListContentCaptures(context.Background(), store.ContentCaptureFilter{RequestID: id, All: true, Limit: 5})
		if err != nil || len(list) != 1 {
			t.Fatal(id, list, err)
		}
		rec, err := s.store.RevealContentCapture(context.Background(), store.ContentCaptureFilter{ID: list[0].ID, All: true}, "test-"+id, func(string) string { return "both" })
		if err != nil {
			t.Fatal(err)
		}
		keys, _ := config.ContentEncryptionKeys(c.Storage)
		plain, err := openContent(keys, rec)
		if err != nil {
			t.Fatal(err)
		}
		return string(plain)
	}
	redacted := open("red-a")
	for _, leak := range []string{"529.982.247-25", "maria@example.com", "José Antônio", `José Antônio`} {
		if strings.Contains(redacted, leak) {
			t.Fatalf("stored in clear: %q in %s", leak, redacted)
		}
	}
	for _, want := range []string{"[PERSON_1]", "[BR_CPF_1]", "[EMAIL_ADDRESS_1]", "ORD-20931", `"redaction":{"level":"strict"`} {
		if !strings.Contains(redacted, want) {
			t.Fatalf("missing %q in %s", want, redacted)
		}
	}
	// The answer is redacted with the same markers.
	var doc map[string]json.RawMessage
	_ = json.Unmarshal([]byte(redacted), &doc)
	if !strings.Contains(string(doc["response"]), `Anotado, [PERSON_1]: CPF [BR_CPF_1] e [EMAIL_ADDRESS_1].`) {
		t.Fatalf("response: %s", doc["response"])
	}
	if plain := open("red-b"); !strings.Contains(plain, "529.982.247-25") || strings.Contains(plain, `"redaction"`) {
		t.Fatal("level off keeps the record as captured", plain)
	}
	if strings.Contains(lab.logs.text(), "529.982.247-25") {
		t.Fatal("content logged")
	}

	// A failing service keeps the essential level and says so.
	detector.Close()
	if w := lab.chat(t, lab.keyA, "red-a2", prompt); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	degraded := open("red-a2")
	if strings.Contains(degraded, "529.982.247-25") || !strings.Contains(degraded, `"incomplete":true`) || !strings.Contains(lab.logs.text(), "content_redaction_incomplete") {
		t.Fatal("degraded record", degraded)
	}
	var metrics strings.Builder
	s.contentRedaction.write(&metrics)
	if !strings.Contains(metrics.String(), `gateway_content_redaction_markers_total{entity="BR_CPF"}`) || !strings.Contains(metrics.String(), "gateway_content_redaction_incomplete_total 1") {
		t.Fatal(metrics.String())
	}

	// With the flag off the policy's block is kept and not applied.
	editLiveConfig(s, func(c *config.Config) { c.Features["stored_content_redaction"] = false })
	if w := lab.chat(t, lab.keyA, "red-a3", prompt); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if plain := open("red-a3"); !strings.Contains(plain, "529.982.247-25") {
		t.Fatal("flag off must not redact", plain)
	}
}
