package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Opt-in encrypted content capture.

func testContentKey(t *testing.T, hexKey string) config.ContentKey {
	t.Helper()
	t.Setenv("CAPTURE_KEY_A", hexKey)
	keys, err := config.ContentEncryptionKeys(config.Storage{ContentEncryptionKeyEnv: "CAPTURE_KEY_A"})
	if err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
	return keys[0]
}

func TestContentEnvelopeBindsRecordAndKey(t *testing.T) {
	current := testContentKey(t, strings.Repeat("ab", 32))
	t.Setenv("CAPTURE_KEY_B", strings.Repeat("cd", 32))
	both, err := config.ContentEncryptionKeys(config.Storage{ContentEncryptionKeyEnv: "CAPTURE_KEY_B", ContentEncryptionPreviousKeyEnv: "CAPTURE_KEY_A"})
	if err != nil || len(both) != 2 || both[1].Ref != current.Ref || both[0].Ref == current.Ref {
		t.Fatal("keyring", both, err)
	}
	rec := store.ContentCapture{ID: "cc_" + strings.Repeat("0", 32), RequestID: "req-1", TeamID: "team-a", KeyID: "k", Model: "m", Operation: "chat", Status: 200, Captured: "both", KeyRef: current.Ref,
		OccurredAt: time.Unix(1700000000, 123456000).UTC(), ExpiresAt: time.Unix(1800000000, 0).UTC()}
	plain := []byte(`{"v":1,"request":{"body":"the secret prompt"}}`)
	var err2 error
	rec.WrappedKey, rec.Ciphertext, err2 = sealContent(current, rec, plain)
	if err2 != nil {
		t.Fatal(err2)
	}
	if bytes.Contains(rec.Ciphertext, []byte("secret")) || bytes.Contains(rec.WrappedKey, current.Key) {
		t.Fatal("plaintext or key in the envelope")
	}
	// The previous key still opens records it wrapped (rotation).
	if got, err := openContent(both, rec); err != nil || string(got) != string(plain) {
		t.Fatal("previous key read", err)
	}
	// Two records never share a data key or a ciphertext.
	other := rec
	_, otherCipher, _ := sealContent(current, other, plain)
	if bytes.Equal(otherCipher, rec.Ciphertext) {
		t.Fatal("same ciphertext twice")
	}
	for name, mutate := range map[string]func(*store.ContentCapture){
		"request id": func(c *store.ContentCapture) { c.RequestID = "req-2" },
		"team":       func(c *store.ContentCapture) { c.TeamID = "team-b" },
		"time":       func(c *store.ContentCapture) { c.OccurredAt = c.OccurredAt.Add(time.Microsecond) },
		"record id":  func(c *store.ContentCapture) { c.ID = "cc_" + strings.Repeat("1", 32) },
		"key id":     func(c *store.ContentCapture) { c.KeyID = "other" },
		"status":     func(c *store.ContentCapture) { c.Status = 500 },
		"blocked":    func(c *store.ContentCapture) { c.OutputBlocked = true },
		"expiry":     func(c *store.ContentCapture) { c.ExpiresAt = c.ExpiresAt.Add(24 * time.Hour) },
		"sides":      func(c *store.ContentCapture) { c.Captured = "request" },
		"key ref":    func(c *store.ContentCapture) { c.KeyRef = both[0].Ref },
		"ciphertext": func(c *store.ContentCapture) {
			c.Ciphertext = append([]byte{}, c.Ciphertext...)
			c.Ciphertext[len(c.Ciphertext)-1] ^= 1
		},
		"wrapped": func(c *store.ContentCapture) { c.WrappedKey = append([]byte{}, c.WrappedKey...); c.WrappedKey[20] ^= 1 },
	} {
		moved := rec
		mutate(&moved)
		if _, err := openContent(both, moved); !errors.Is(err, errContentUndecryptable) {
			t.Fatal(name, "accepted", err)
		}
	}
	// A record wrapped by a key no longer configured is refused, not guessed.
	onlyNew := both[:1]
	if _, err := openContent(onlyNew, rec); !errors.Is(err, errContentKeyMissing) {
		t.Fatal("missing key", err)
	}
	// Malformed and duplicated keys are refused at configuration time.
	t.Setenv("CAPTURE_BAD", "zz")
	for _, s := range []config.Storage{{ContentEncryptionKeyEnv: "CAPTURE_BAD"}, {ContentEncryptionKeyEnv: "CAPTURE_KEY_A", ContentEncryptionPreviousKeyEnv: "CAPTURE_KEY_A"}, {ContentEncryptionPreviousKeyEnv: "CAPTURE_KEY_A"}, {ContentEncryptionKeyEnv: "CAPTURE_KEY_A", ContentEncryptionPreviousKeyEnv: "CAPTURE_UNSET"}} {
		if _, err := config.ContentEncryptionKeys(s); err == nil {
			t.Fatal("accepted", s)
		}
	}
}

func TestContentTapStreamText(t *testing.T) {
	cases := map[string]string{
		"chat":     "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\ndata: [DONE]\n\n",
		"messages": "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hel\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n",
		"response": "event: response.output_text.delta\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hel\"}\r\n\r\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"lo\"}\r\n\r\n",
		"gemini":   "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Hel\"}]}}]}\n\ndata: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"lo\"}]}}]}\n\n",
	}
	h := http.Header{"Content-Type": []string{"text/event-stream"}}
	for name, stream := range cases {
		tap := &contentTap{decide: func() (config.ContentCapturePolicy, bool) {
			return config.ContentCapturePolicy{Team: "t", MaxBytes: 1024}, true
		}}
		// Split mid-line, as a network would.
		for i := 0; i < len(stream); i += 7 {
			end := min(i+7, len(stream))
			tap.response(h, []byte(stream[i:end]))
		}
		if string(tap.resp) != "Hello" || !tap.stream || !tap.streamText || tap.cut {
			t.Fatalf("%s: %q stream=%v", name, tap.resp, tap.stream)
		}
	}
	// The text, not the raw events, is bounded; an endless line is dropped.
	tap := &contentTap{decide: func() (config.ContentCapturePolicy, bool) {
		return config.ContentCapturePolicy{Team: "t", MaxBytes: 3}, true
	}}
	tap.response(h, []byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n"))
	tap.response(h, []byte("data: "+strings.Repeat("x", contentStreamLineLimit+1)))
	tap.response(h, []byte("\ndata: {\"choices\":[{\"delta\":{\"content\":\"!\"}}]}\n"))
	if string(tap.resp) != "Hel" || tap.respTotal != 6 || !tap.cut {
		t.Fatalf("bounded stream: %q %d %v", tap.resp, tap.respTotal, tap.cut)
	}
	// A request decided "no" keeps nothing.
	none := &contentTap{decide: func() (config.ContentCapturePolicy, bool) {
		return config.ContentCapturePolicy{Team: "t"}, false
	}}
	none.request([]byte("secret"))
	none.response(http.Header{}, []byte("answer"))
	if len(none.req) != 0 || len(none.resp) != 0 || none.reqTotal != 0 {
		t.Fatal("undecided tap kept content")
	}
}

type contentLab struct {
	s          *Server
	admin      string
	csrf       string
	teamA      store.Team
	teamB      store.Team
	keyA, keyB string
	conn       *pgx.Conn
	logs       *lockedBuffer
}

const contentAnswer = "The capital is Lisbon"

func newContentLab(t *testing.T) *contentLab {
	t.Helper()
	return newContentLabWith(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		answer := contentAnswer
		if strings.Contains(string(raw), "leak please") {
			answer = "write to leak@example.com"
		}
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, part := range []string{"The capital ", "is Lisbon"} {
				_, _ = w.Write([]byte(`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"` + part + `"}}]}` + "\n\n"))
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"` + answer + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`))
	})
}

// newContentLabWith is the lab with the upstream the test gives.
func newContentLabWith(t *testing.T, answer http.HandlerFunc) *contentLab {
	t.Helper()
	upstream := httptest.NewServer(answer)
	t.Cleanup(upstream.Close)
	s, _, admin := ownershipFixture(t, upstream.URL)
	lab := &contentLab{s: s, admin: admin, csrf: strings.Split(admin, ".")[1], logs: &lockedBuffer{}}
	s.log = slog.New(slog.NewJSONHandler(lab.logs, nil))
	t.Setenv("CAPTURE_CONTENT_KEY", strings.Repeat("5a", 32))
	c := s.config.Load()
	c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
	c.Storage.ContentEncryptionKeyEnv = "CAPTURE_CONTENT_KEY"
	c.Features["content_capture"] = true
	json.Unmarshal(lab.write("POST", "/api/admin/teams", `{"name":"Alpha"}`).Body.Bytes(), &lab.teamA)
	json.Unmarshal(lab.write("POST", "/api/admin/teams", `{"name":"Beta"}`).Body.Bytes(), &lab.teamB)
	lab.keyA = lab.key(t, lab.teamA.ID)
	lab.keyB = lab.key(t, lab.teamB.ID)
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	lab.conn = conn
	return lab
}

func (lab *contentLab) write(method, path, body string) *httptest.ResponseRecorder {
	return adminProviderRequest(lab.s, method, path, lab.admin, lab.csrf, body)
}

func (lab *contentLab) key(t *testing.T, team string) string {
	t.Helper()
	k := lab.write("POST", "/api/admin/keys", `{"alias":"k`+team+`","kind":"service_account","principal":"svc","team":"`+team+`","allowed_models":["public"],"scopes":["route:chat"]}`)
	var key struct{ Secret string }
	json.Unmarshal(k.Body.Bytes(), &key)
	if key.Secret == "" {
		t.Fatal(k.Code, k.Body.String())
	}
	return key.Secret
}

func (lab *contentLab) chat(t *testing.T, key, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Request-Id", id)
	w := httptest.NewRecorder()
	lab.s.Handler().ServeHTTP(w, r)
	return w
}

func (lab *contentLab) count(t *testing.T, where string, args ...any) int {
	t.Helper()
	var n int
	if err := lab.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_content_captures WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const contentPrompt = `{"model":"public","messages":[{"role":"user","content":"Capital of Portugal, secret-marker-113?"}]}`

func TestContentCapturePostgres(t *testing.T) {
	lab := newContentLab(t)
	s := lab.s

	// The flag alone captures nothing: no team has a policy.
	if w := lab.chat(t, lab.keyA, "cc-nopolicy", contentPrompt); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if n := lab.count(t, "true"); n != 0 {
		t.Fatal("captured without a policy", n)
	}
	// Policies are validated, then stored per team with an audit row.
	for _, bad := range []string{`{"capture":"all"}`, `{"sample_rate":1.5}`, `{"sample_rate":0}`, `{"retention_days":4000}`, `{"max_bytes":10}`, `{"team":"other"}`} {
		if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, bad); w.Code != 400 {
			t.Fatal("accepted", bad, w.Code)
		}
	}
	if w := lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"capture":"both","retention_days":7}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := lab.chat(t, lab.keyA, "cc-a1", contentPrompt); w.Code != 200 || !strings.Contains(w.Body.String(), contentAnswer) {
		t.Fatal(w.Code, w.Body.String())
	}
	if n := lab.count(t, "request_id='cc-a1' AND team_id=$1 AND captured='both' AND key_ref ~ '^[0-9a-f]{16}$'", lab.teamA.ID); n != 1 {
		t.Fatal("not captured", n)
	}
	// Neither the prompt nor the answer exists in clear anywhere in the row.
	var row string
	lab.conn.QueryRow(context.Background(), `SELECT row_to_json(c)::text || encode(wrapped_key,'escape') || encode(ciphertext,'escape') FROM gateway_content_captures c WHERE request_id='cc-a1'`).Scan(&row)
	if row == "" || strings.Contains(row, "secret-marker-113") || strings.Contains(row, "Lisbon") || strings.Contains(row, "Portugal") {
		t.Fatal("content stored in clear")
	}
	// Nor in the logs, nor in the request log projection.
	if strings.Contains(lab.logs.text(), "secret-marker-113") || strings.Contains(lab.logs.text(), "Lisbon") {
		t.Fatal("content logged")
	}
	if w := adminGet(s, "/api/v1/admin/logs?request_id=cc-a1", lab.admin); strings.Contains(w.Body.String(), "secret-marker") || strings.Contains(w.Body.String(), "Lisbon") {
		t.Fatal("content in the request log")
	}
	// Another team without a policy is not captured.
	lab.chat(t, lab.keyB, "cc-b0", contentPrompt)
	if n := lab.count(t, "request_id='cc-b0'"); n != 0 {
		t.Fatal("team without policy captured")
	}

	// Reading follows the content ladder. The reader here is a
	// named viewer, the lowest rung: it lists metadata (structure) and
	// reveals nothing until a grant raises it for a team. The bootstrap
	// token names nobody: it lists too, and never reads the received view.
	if w := adminGet(s, "/api/v1/admin/content-captures?request_id=cc-a1", lab.admin); w.Code != 200 || strings.Contains(w.Body.String(), "secret-marker") {
		t.Fatal("bootstrap token lists metadata only", w.Code, w.Body.String())
	}
	readerID, reader := namedConsoleUser(t, s, lab.admin, lab.csrf, "viewer")
	readerCSRF := strings.Split(reader, ".")[2]
	var first struct {
		Data []store.ContentCapture `json:"data"`
	}
	if w := adminGet(s, "/api/v1/admin/content-captures?request_id=cc-a1", reader); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &first) != nil || len(first.Data) != 1 || strings.Contains(w.Body.String(), "secret-marker") {
		t.Fatal("a viewer lists metadata", w.Code, w.Body.String())
	}
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+first.Data[0].ID+"/reveal", reader, readerCSRF, ""); w.Code != 403 || strings.Contains(w.Body.String(), "secret-marker") {
		t.Fatal("a viewer without a grant revealed", w.Code, w.Body.String())
	}
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+first.Data[0].ID+"/reveal", lab.admin, lab.csrf, ""); w.Code != 200 || strings.Contains(w.Body.String(), "secret-marker-113") || !strings.Contains(w.Body.String(), `"withheld":["received"]`) || !strings.Contains(w.Body.String(), contentAnswer) {
		t.Fatal("the bootstrap token reads the answer and never the received view", w.Code, w.Body.String())
	}
	var session struct {
		Permissions []string `json:"permissions"`
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/session", reader).Body.Bytes(), &session)
	if corekit.ContainsString(session.Permissions, contentReadPermission) || corekit.ContainsString(session.Permissions, permContentReceived) || !corekit.ContainsString(session.Permissions, permContentStructure) {
		t.Fatal("permissions before the grant", session.Permissions)
	}
	viewerID, viewer := namedConsoleUser(t, s, lab.admin, lab.csrf, "viewer")
	if w := adminGet(s, "/api/v1/admin/content-capture", viewer); w.Code != 403 {
		t.Fatal("viewer read the capture settings", w.Code)
	}
	// A grant to team A only.
	// Grants need a named administrator other than the reader: the shared
	// token and a self-grant are refused.
	if w := lab.write("PUT", "/api/v1/admin/content-capture/readers/"+readerID, `{"teams":["`+lab.teamA.ID+`"]}`); w.Code != 403 {
		t.Fatal("shared token granted", w.Code)
	}
	if w := adminProviderRequest(s, "PUT", "/api/v1/admin/content-capture/readers/"+readerID, reader, readerCSRF, `{"all_teams":true}`); w.Code != 403 {
		t.Fatal("self grant", w.Code)
	}
	granterID, granter := namedConsoleUser(t, s, lab.admin, lab.csrf, "admin")
	grant := func(body string) {
		t.Helper()
		if w := adminProviderRequest(s, "PUT", "/api/v1/admin/content-capture/readers/"+readerID, granter, strings.Split(granter, ".")[2], body); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	grant(`{"teams":["` + lab.teamA.ID + `"]}`)
	var grantAudit int
	lab.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.reader.grant' AND target_id=$1 AND actor=$2`, readerID, granterID).Scan(&grantAudit)
	if grantAudit != 1 {
		t.Fatal("grant not audited", grantAudit)
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/session", reader).Body.Bytes(), &session)
	if !corekit.ContainsString(session.Permissions, contentReadPermission) {
		t.Fatal("grant not in session permissions", session.Permissions)
	}
	var list struct {
		Data []store.ContentCapture `json:"data"`
	}
	w := adminGet(s, "/api/v1/admin/content-captures?request_id=cc-a1", reader)
	json.Unmarshal(w.Body.Bytes(), &list)
	if w.Code != 200 || len(list.Data) != 1 || strings.Contains(w.Body.String(), "secret-marker") {
		t.Fatal("list", w.Code, w.Body.String())
	}
	id := list.Data[0].ID
	// The reveal is a POST with the CSRF token.
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", reader, "", ""); w.Code != 403 {
		t.Fatal("reveal without CSRF", w.Code)
	}
	reveal := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", reader, readerCSRF, "")
	var content struct {
		Request, Response contentSide
	}
	json.Unmarshal(reveal.Body.Bytes(), &content)
	if reveal.Code != 200 || !strings.Contains(content.Request.Body, "secret-marker-113") || !strings.Contains(content.Response.Body, contentAnswer) || content.Response.Format != "body" || reveal.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("reveal", reveal.Code, reveal.Body.String())
	}
	var audits int
	lab.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id=$2 AND actor=$1`, readerID, "capture:"+id+" request:cc-a1 team:"+lab.teamA.ID+" view:received+sent+reasoning+media").Scan(&audits)
	if audits != 1 {
		t.Fatal("read not audited", audits)
	}
	// The audit explorer shows the read to auditors, without content.
	if w := adminGet(s, "/api/v1/admin/audit?action=content_capture.read", lab.admin); w.Code == 200 && strings.Contains(w.Body.String(), "secret-marker") {
		t.Fatal("content in audit")
	}
	// The viewer still cannot reveal, even knowing the ID.
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", viewer, strings.Split(viewer, ".")[2], ""); w.Code != 403 {
		t.Fatal("viewer revealed", w.Code)
	}
	_ = viewerID
	// A named administrator is the top of the ladder: the whole record,
	// without a grant.
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", granter, strings.Split(granter, ".")[2], ""); w.Code != 200 || !strings.Contains(w.Body.String(), "secret-marker-113") || !strings.Contains(w.Body.String(), `"level":"received"`) {
		t.Fatal("a named administrator reads the received view", w.Code, w.Body.String())
	}

	// Team isolation: a record of team B is invisible to a team A reader.
	lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamB.ID, `{"capture":"request"}`)
	lab.chat(t, lab.keyB, "cc-b1", contentPrompt)
	var bID string
	lab.conn.QueryRow(context.Background(), `SELECT id FROM gateway_content_captures WHERE request_id='cc-b1' AND captured='request'`).Scan(&bID)
	if bID == "" {
		t.Fatal("team B request not captured")
	}
	// Team isolation: the grant is for team A. Of team B the viewer keeps
	// its own rung, metadata, and no content.
	if w := adminGet(s, "/api/v1/admin/content-captures?request_id=cc-b1", reader); w.Code != 200 || !strings.Contains(w.Body.String(), `"`+bID+`":"structure"`) || strings.Contains(w.Body.String(), "secret-marker") {
		t.Fatal("other team is metadata only", w.Body.String())
	}
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+bID+"/reveal", reader, readerCSRF, ""); w.Code != 403 || strings.Contains(w.Body.String(), "secret-marker") {
		t.Fatal("other team revealed", w.Code)
	}
	// A request-only policy stores no response.
	grant(`{"all_teams":true}`)
	reveal = adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+bID+"/reveal", reader, readerCSRF, "")
	if reveal.Code != 200 || strings.Contains(reveal.Body.String(), contentAnswer) || !strings.Contains(reveal.Body.String(), "secret-marker-113") {
		t.Fatal("request-only capture", reveal.Code, reveal.Body.String())
	}

	// Streaming: the stored response is the text the stream carried.
	w = lab.chat(t, lab.keyA, "cc-stream", `{"model":"public","stream":true,"messages":[{"role":"user","content":"stream it"}]}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	lab.conn.QueryRow(context.Background(), `SELECT id FROM gateway_content_captures WHERE request_id='cc-stream' AND stream`).Scan(&id)
	reveal = adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", reader, readerCSRF, "")
	json.Unmarshal(reveal.Body.Bytes(), &content)
	if content.Response.Format != "stream_text" || content.Response.Body != contentAnswer || content.Response.Truncated {
		t.Fatalf("stream capture: %+v", content.Response)
	}

	// Truncation is flagged, and the stored side never exceeds max_bytes.
	lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"max_bytes":1024}`)
	long := `{"model":"public","messages":[{"role":"user","content":"` + strings.Repeat("z", 3000) + `"}]}`
	lab.chat(t, lab.keyA, "cc-long", long)
	lab.conn.QueryRow(context.Background(), `SELECT id FROM gateway_content_captures WHERE request_id='cc-long' AND request_truncated AND request_bytes=$1`, len(long)).Scan(&id)
	reveal = adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", reader, readerCSRF, "")
	json.Unmarshal(reveal.Body.Bytes(), &content)
	if !content.Request.Truncated || len(content.Request.Body) != 1024 {
		t.Fatalf("truncation: %d %v", len(content.Request.Body), content.Request.Truncated)
	}

	// Model and key filters narrow the policy.
	lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"models":["other-alias"]}`)
	lab.chat(t, lab.keyA, "cc-model", contentPrompt)
	lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"keys":["not-this-key"]}`)
	lab.chat(t, lab.keyA, "cc-key", contentPrompt)
	if n := lab.count(t, "request_id IN ('cc-model','cc-key')"); n != 0 {
		t.Fatal("filters ignored", n)
	}
	// A disabled console policy stops capture; the flag off stops it too.
	lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{"disabled":true}`)
	lab.chat(t, lab.keyA, "cc-disabled", contentPrompt)
	lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{}`)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["content_capture"] = false })
	lab.chat(t, lab.keyA, "cc-flagoff", contentPrompt)
	if n := lab.count(t, "request_id IN ('cc-disabled','cc-flagoff')"); n != 0 {
		t.Fatal("captured while off", n)
	}
	// Reads need the flag; deletion does not.
	if w := adminProviderRequest(s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", reader, readerCSRF, ""); w.Code != 404 {
		t.Fatal("reveal with the flag off", w.Code)
	}
	if w := lab.write("DELETE", "/api/v1/admin/content-captures/"+id, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"deleted":1`) {
		t.Fatal("delete one", w.Code, w.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["content_capture"] = true })

	// Deletion by team and request is audited with its count.
	if w := lab.write("POST", "/api/v1/admin/content-captures/delete", `{"team":"`+lab.teamB.ID+`","request_id":"cc-b1"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"deleted":1`) {
		t.Fatal("delete by request", w.Code, w.Body.String())
	}
	var deletions int
	lab.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.delete' AND version>=1`).Scan(&deletions)
	if deletions != 2 {
		t.Fatal("deletions not audited", deletions)
	}
	// A team member's own key cannot reach the admin API at all.
	if w := call(s, "GET", "/api/v1/admin/content-captures", lab.keyA, ""); w.Code == 200 {
		t.Fatal("inference key read captures")
	}

	// Retention: an expired record is hidden at once and purged.
	lab.conn.Exec(context.Background(), `UPDATE gateway_content_captures SET expires_at=now()-interval '1 second' WHERE request_id='cc-a1'`)
	if w := adminGet(s, "/api/v1/admin/content-captures?request_id=cc-a1", reader); strings.Contains(w.Body.String(), "cc-a1") {
		t.Fatal("expired record listed")
	}
	if n, more, err := s.store.PurgeContentCaptures(context.Background()); err != nil || n != 1 || more {
		t.Fatal("purge", n, more, err)
	}
	if n := lab.count(t, "request_id='cc-a1'"); n != 0 {
		t.Fatal("expired record kept", n)
	}
	var purges int
	lab.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.purge' AND actor='retention' AND version=1`).Scan(&purges)
	if purges != 1 {
		t.Fatal("purge not audited", purges)
	}
	// Revoking the grant ends reading at once.
	if w := lab.write("DELETE", "/api/v1/admin/content-capture/readers/"+readerID, ""); w.Code != 204 {
		t.Fatal(w.Code)
	}
	json.Unmarshal(adminGet(s, "/api/v1/admin/session", reader).Body.Bytes(), &session)
	if corekit.ContainsString(session.Permissions, contentReadPermission) || corekit.ContainsString(session.Permissions, permContentSent) {
		t.Fatal("revoked reader keeps content permissions", session.Permissions)
	}
	if strings.Contains(lab.logs.text(), "secret-marker-113") || strings.Contains(lab.logs.text(), "Lisbon") {
		t.Fatal("content logged")
	}
}

// An answer an output guardrail blocks is stored as the refusal the
// client received, flagged, never as the blocked text.
func TestContentCaptureOutputBlockedPostgres(t *testing.T) {
	lab := newContentLab(t)
	c := lab.s.config.Load()
	c.Features["guardrails"] = true
	c.Guardrails = []config.Guardrail{{ID: "no-email", Name: "No email", Mode: "block", Detectors: []string{"email"}, Stages: []string{"output"}, Refusal: "Withheld by policy."}}
	lab.write("PUT", "/api/v1/admin/content-capture/policies/"+lab.teamA.ID, `{}`)
	w := lab.chat(t, lab.keyA, "cc-blocked", `{"model":"public","messages":[{"role":"user","content":"leak please"}]}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), "leak@example.com") || !strings.Contains(w.Body.String(), "Withheld by policy.") {
		t.Fatal("guardrail", w.Code, w.Body.String())
	}
	var id string
	lab.conn.QueryRow(context.Background(), `SELECT id FROM gateway_content_captures WHERE request_id='cc-blocked'`).Scan(&id)
	rec, err := lab.s.store.RevealContentCapture(context.Background(), store.ContentCaptureFilter{All: true, ID: id}, "capture-test", func(string) string { return "test" })
	if err != nil || !rec.OutputBlocked {
		t.Fatal("blocked capture", err, rec.OutputBlocked)
	}
	keys, _ := config.ContentEncryptionKeys(c.Storage)
	plain, err := openContent(keys, rec)
	if err != nil || strings.Contains(string(plain), "leak@example.com") || !strings.Contains(string(plain), "Withheld by policy.") {
		t.Fatal("blocked text stored", err, string(plain))
	}
}
