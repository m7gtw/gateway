package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/store"
)

// The extension, with two organizations, on both span engines:
// the content ladder on every surface that shows captured content, the
// media store, reasoning as its own part and the structural items of a
// span.

const (
	ladderSecret    = "ana.secret@example.com"
	ladderAnswer    = "It is a small red square"
	ladderReasoning = "PRIVATE-CHAIN-OF-THOUGHT"
	ladderGlobex    = "Globex private picture question"
)

var (
	ladderImage  = bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}, 40)
	ladderImage2 = bytes.Repeat([]byte{0xff, 0xd8, 0xff, 0xe0, 9, 8, 7}, 50)
	ladderAudio  = bytes.Repeat([]byte("RIFFwave"), 30)
)

// ladderUpstream answers a chat with reasoning beside its text (buffered
// or streamed) and, when the request asks for speech, an audio answer. It
// records what judges were sent.
type ladderUpstream struct {
	mu     sync.Mutex
	judged []string
	// failing makes every call answer 500, for a test of a failed call.
	failing atomic.Bool
}

func (u *ladderUpstream) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if u.failing.Load() {
			http.Error(w, `{"error":{"message":"upstream down"}}`, 500)
			return
		}
		var in struct {
			Stream         bool            `json:"stream"`
			ResponseFormat json.RawMessage `json:"response_format"`
		}
		_ = json.Unmarshal(raw, &in)
		if len(in.ResponseFormat) > 0 {
			u.mu.Lock()
			u.judged = append(u.judged, string(raw))
			u.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "j1", "object": "chat.completion", "model": "judge-model", "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": `{"explanation":"looks right","score":1}`}, "finish_reason": "stop"}}, "usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
			return
		}
		if in.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, part := range []string{`{"reasoning_content":"` + ladderReasoning + `"}`, `{"reasoning_content":"-STREAMED"}`, `{"content":"It is a small "}`, `{"content":"red square"}`} {
				_, _ = w.Write([]byte(`data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[{"index":0,"delta":` + part + `}]}` + "\n\n"))
			}
			_, _ = w.Write([]byte(`data: {"id":"c1","object":"chat.completion.chunk","model":"upstream-model","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}` + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		message := map[string]any{"role": "assistant", "content": ladderAnswer, "reasoning_content": ladderReasoning}
		if strings.Contains(string(raw), "call the order tool") {
			// An answer of tool calls only, with no text.
			message = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]string{"name": "lookup_order", "arguments": `{"id":"42"}`}}}}
		}
		if strings.Contains(string(raw), "speak") {
			message["audio"] = map[string]any{"id": "audio_1", "data": base64.StdEncoding.EncodeToString(ladderAudio), "transcript": "spoken"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": "upstream-model", "choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8, "completion_tokens_details": map[string]int{"reasoning_tokens": 2}}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (u *ladderUpstream) judgedText() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return strings.Join(u.judged, "\n")
}

// ceilingRepository gives chosen users a custom role ceiling, as the
// identity store does for a bound user.
type ceilingRepository struct {
	identityrepo.Repository
	ceilings map[string][]string
}

func (c *ceilingRepository) GetActiveConsoleUser(ctx context.Context, id string) (*identityrepo.ConsoleUser, error) {
	u, err := c.Repository.GetActiveConsoleUser(ctx, id)
	if perms, ok := c.ceilings[id]; ok && err == nil {
		u.CustomRoleID, u.CustomRoleChecked, u.CustomRoleValid, u.CustomPermissions = "ceiling", true, true, perms
	}
	return u, err
}

type ladderLab struct {
	*tenantLab
	up *ladderUpstream
}

func newLadderLab(t *testing.T, analyticsStore bool) *ladderLab {
	t.Helper()
	up := &ladderUpstream{}
	l := &ladderLab{tenantLab: newTenantLab(t, up.serve(t)), up: up}
	t.Setenv("TEST_VIEWS_PROVIDER_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_VIEWS_CONTENT_KEY", strings.Repeat("5c", 32))
	if analyticsStore {
		withClickHouse(t, l.s, clickhouseTestConfig(t))
		l.s.base.Spans.Engine = config.SpanEngineAnalyticsStore
	}
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ProviderEncryptionKeyEnv = "TEST_VIEWS_PROVIDER_KEY"
		c.Storage.ContentEncryptionKeyEnv = "TEST_VIEWS_CONTENT_KEY"
		c.Storage.DatabaseURLEnv = "TEST_OWNERSHIP_DATABASE_URL"
		for _, f := range []string{"evals", "eval_capture", "durable_usage", evaltypes.EvaluationResultsFlag, "span_store", "request_journey", "content_capture", "content_capture_evaluation", "guardrails", "session_tracking", "custom_roles", "team_scoped_console", "team_admin_console"} {
			c.Features[f] = true
		}
		c.Guardrails = []config.Guardrail{{ID: "pii-in", Name: "PII in", Mode: "mask", Detectors: []string{"email"}, Stages: []string{"input"}}}
		c.Models = append(c.Models, config.Model{ID: "judge", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "judge-model"}}})
		addTestTextPrices(c, "a", "judge-model")
	})
	l.s.spans = newSpanWriter(l.s, l.s.newSpanSink(l.db), config.SpanStoreWriter{QueueSize: 1024, BatchSize: 100, Flush: 20 * time.Millisecond, MaxConnections: 2})
	l.s.spans.start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.s.spans.shutdown(ctx)
	})
	return l
}

func (l *ladderLab) flags(on bool) {
	editLiveConfig(l.s, func(c *config.Config) {
		for _, f := range []string{"content_capture_media", "content_capture_reasoning", "span_structural_items"} {
			c.Features[f] = on
		}
	})
}

func (l *ladderLab) chatBody(text string, image []byte, mime string, stream bool) string {
	parts := []any{map[string]string{"type": "text", "text": text}}
	if image != nil {
		parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(image)}})
	}
	body, _ := json.Marshal(map[string]any{"model": "public", "stream": stream, "messages": []any{map[string]string{"role": "system", "content": "Describe pictures"}, map[string]any{"role": "user", "content": parts}},
		"tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "zoom_in", "parameters": map[string]any{"type": "object"}}}}})
	return string(body)
}

func (l *ladderLab) captureID(team, requestID string) string {
	l.t.Helper()
	var id string
	l.waitFor("the record of "+requestID, func() bool {
		return l.sql.QueryRow(context.Background(), `SELECT id FROM gateway_content_captures WHERE team_id=$1 AND request_id=$2 ORDER BY occurred_at DESC LIMIT 1`, team, requestID).Scan(&id) == nil
	})
	return id
}

type ladderReveal struct {
	Level       string                      `json:"level"`
	Withheld    []string                    `json:"withheld"`
	Request     *contentSide                `json:"request"`
	RequestSent *contentSide                `json:"request_sent"`
	Response    *contentSide                `json:"response"`
	Reasoning   *contentSide                `json:"reasoning"`
	Media       []evaltypes.ContentMediaRef `json:"media"`
	Input       json.RawMessage             `json:"input"`
	Output      string                      `json:"output"`
}

func (l *ladderLab) reveal(cookie, id string) (int, ladderReveal, string) {
	l.t.Helper()
	got := adminProviderRequest(l.s, "POST", "/api/v1/admin/content-captures/"+id+"/reveal", cookie, strings.Split(cookie, ".")[2], "")
	var v ladderReveal
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	return got.Code, v, got.Body.String()
}

func (l *ladderLab) media(cookie, id, mediaID string) *httptest.ResponseRecorder {
	return adminProviderRequest(l.s, "POST", "/api/v1/admin/content-captures/"+id+"/media/"+mediaID, cookie, strings.Split(cookie, ".")[2], "")
}

func (l *ladderLab) spanStructure(cookie, team, requestID string) (int, string) {
	l.t.Helper()
	var traceID, spanID string
	l.waitFor("the spans of "+requestID, func() bool {
		var err error
		traceID, spanID, _, err = evalsHost(l.s).TraceOfRequest(l.t.Context(), requestID, []string{team})
		return err == nil
	})
	got := adminGet(l.s, "/api/v1/admin/traces/"+traceID+"/spans/"+spanID, cookie)
	var v struct {
		Span struct {
			Attributes map[string]json.RawMessage `json:"attributes"`
		} `json:"span"`
	}
	_ = json.Unmarshal(got.Body.Bytes(), &v)
	return got.Code, string(v.Span.Attributes["structure"])
}

func TestContentLadderPostgres(t *testing.T)           { runContentLadder(t, false) }
func TestContentLadderPostgresClickHouse(t *testing.T) { runContentLadder(t, true) }

func runContentLadder(t *testing.T, analyticsStore bool) {
	l := newLadderLab(t, analyticsStore)
	ctx := context.Background()
	policy := `{"purposes":["audit","evaluation"],"max_bytes":4096,"media":{"max_items":2}}`
	for _, team := range []string{l.acmeTeam, l.globTeam} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+team, policy); got.Code != 200 {
			t.Fatal("policy", got.Code, got.Body.String())
		}
	}
	// Refused media bounds.
	for _, bad := range []string{`{"media":{"max_items":17}}`, `{"media":{"max_item_bytes":10}}`, `{"media":{"max_team_bytes":5}}`, `{"media":{"max_items":-1}}`} {
		if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, bad); got.Code != 400 {
			t.Fatal("policy accepted", bad, got.Code)
		}
	}

	// --- 0. With the three flags off nothing new is kept. ---
	l.flags(false)
	if w := l.send(testToken, "POST", "/v1/chat/completions", "ladder-off", l.chatBody("picture of "+ladderSecret, ladderImage, "image/png", false)); w.Code != 200 {
		t.Fatal("chat with the flags off", w.Code, w.Body.String())
	}
	offID := l.captureID(l.acmeTeam, "ladder-off")
	if n := l.count(`SELECT count(*) FROM gateway_content_media`); n != 0 {
		t.Fatal("media stored with the flag off", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE id=$1 AND media_count=0 AND reasoning_bytes=0`, offID); n != 1 {
		t.Fatal("a record of before keeps no media and no reasoning part")
	}

	// --- People. ---
	adminID, admin := namedConsoleUser(t, l.s, l.admin, l.csrf, "admin")
	_, viewer := namedConsoleUser(t, l.s, l.admin, l.csrf, "viewer")
	_, operator := namedConsoleUser(t, l.s, l.admin, l.csrf, "operator")
	_, member := namedConsoleUser(t, l.s, l.admin, l.csrf, "user", l.acmeTeam)
	structureOnlyID, structureOnly := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	textOnlyID, textOnly := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	noneID, none := namedConsoleUser(t, l.s, l.admin, l.csrf, "team_admin", l.acmeTeam)
	l.s.SetIdentityRepository(&ceilingRepository{Repository: l.s.identityRepository(), ceilings: map[string][]string{
		structureOnlyID: {"session:read", "config:read", "logs:read", "evals:read", permContentStructure},
		textOnlyID:      {"session:read", "config:read", "logs:read", permContentStructure, permContentSent},
		noneID:          {"session:read", "config:read", "logs:read"},
	}}, 4)

	// Evaluators: Acme's judge reads images and asked for the reasoning;
	// Globex's is the default.
	editLiveConfig(l.s, evaluatorsLive)
	for team, extra := range map[string]string{l.acmeTeam: `,"multimodal":true,"include_reasoning":true`, l.globTeam: ``} {
		var ev store.EvalEvaluator
		if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+team+`","name":"helpful","judge_model":"judge","prompt":"Judge {{input}} and {{output}}","output":{"data_type":"boolean","pass":{"op":"eq","value":1}}`+extra+`}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &ev) != nil {
			t.Fatal("evaluator", got.Code, got.Body.String())
		}
		if (team == l.acmeTeam) != ev.IncludeReasoning {
			t.Fatal("include_reasoning is off unless asked", ev.IncludeReasoning)
		}
		goLive(t, l.s, l.db, ev.ID, "span.kind:request", 1)
	}
	startEvaluatorQueue(t, l.s)
	if got := l.asAdmin("POST", "/api/v1/admin/evals/evaluators", `{"team_id":"`+l.acmeTeam+`","name":"code","rule":{"type":"contains","value":"x"},"output":{"data_type":"boolean"},"include_reasoning":true}`); got.Code != 400 {
		t.Fatal("a code evaluator took include_reasoning", got.Code, got.Body.String())
	}

	// --- 1. The flags on: the same request ID in both organizations. ---
	l.flags(true)
	if w := l.send(testToken, "POST", "/v1/chat/completions", "ladder-1", l.chatBody("please speak about this picture of "+ladderSecret, ladderImage, "image/png", false)); w.Code != 200 || !strings.Contains(w.Body.String(), ladderAnswer) {
		t.Fatal("acme chat", w.Code, w.Body.String())
	}
	if w := l.send(globexToken, "POST", "/v1/chat/completions", "ladder-1", l.chatBody(ladderGlobex, ladderImage2, "image/jpeg", false)); w.Code != 200 {
		t.Fatal("globex chat", w.Code, w.Body.String())
	}
	if w := l.send(testToken, "POST", "/v1/chat/completions", "ladder-s", l.chatBody("streamed picture", nil, "", true)); w.Code != 200 || !strings.Contains(w.Body.String(), "red square") {
		t.Fatal("acme stream", w.Code, w.Body.String())
	}
	acmeID, globexID, streamID := l.captureID(l.acmeTeam, "ladder-1"), l.captureID(l.globTeam, "ladder-1"), l.captureID(l.acmeTeam, "ladder-s")

	// The row holds no media, no reasoning and no secret in clear, and the
	// media table holds only ciphertext with the identity of its request.
	var row string
	_ = l.sql.QueryRow(ctx, `SELECT row_to_json(c)::text || encode(ciphertext,'escape') FROM gateway_content_captures c WHERE id=$1`, acmeID).Scan(&row)
	if row == "" || strings.Contains(row, ladderReasoning) || strings.Contains(row, ladderSecret) {
		t.Fatal("content in clear in the record")
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_media WHERE capture_id=$1 AND team_id=$2 AND request_id='ladder-1' AND key_id='test' AND principal='app' AND position($3::bytea in ciphertext)=0`, acmeID, l.acmeTeam, ladderImage[:12]); n != 2 {
		t.Fatal("acme media rows (the image and the audio, encrypted, with the request's identity)", n)
	}
	// The organization is the one every signal of the request carries.
	l.waitFor("the usage event of ladder-1", func() bool {
		return l.count(`SELECT count(*) FROM gateway_usage_events WHERE request_id='ladder-1' AND team=$1`, l.acmeTeam) == 1
	})
	if n := l.count(`SELECT count(*) FROM gateway_content_media m JOIN gateway_usage_events e ON e.request_id=m.request_id AND e.team=m.team_id WHERE m.capture_id=$1 AND m.organization_id=coalesce(e.organization_id,'')`, acmeID); n != 2 {
		t.Fatal("media rows carry the request's organization", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_captures WHERE id=$1 AND media_count=2 AND media_bytes=$2 AND reasoning_bytes=$3 AND NOT reasoning_truncated`, acmeID, len(ladderImage)+len(ladderAudio), len(ladderReasoning)); n != 1 {
		t.Fatal("the record's counters")
	}

	// --- 2. The ladder on the reveal. ---
	// The named administrator: everything.
	code, top, raw := l.reveal(admin, acmeID)
	if code != 200 || top.Level != "received" || top.Request == nil || !strings.Contains(top.Request.Body, ladderSecret) || top.RequestSent == nil || strings.Contains(top.RequestSent.Body, ladderSecret) ||
		!strings.Contains(top.RequestSent.Body, contentMediaScheme) || strings.Contains(top.RequestSent.Body, base64.StdEncoding.EncodeToString(ladderImage)) ||
		top.Reasoning == nil || top.Reasoning.Body != ladderReasoning || len(top.Media) != 2 || len(top.Withheld) != 0 {
		t.Fatal("the administrator reads the whole record", code, raw)
	}
	// The answer keeps a reference where the audio was.
	if strings.Contains(top.Response.Body, base64.StdEncoding.EncodeToString(ladderAudio)) || !strings.Contains(top.Response.Body, contentMediaScheme) || !strings.Contains(top.Response.Body, "spoken") {
		t.Fatal("the answer's audio left the body", top.Response.Body)
	}
	var image, audio evaltypes.ContentMediaRef
	for _, m := range top.Media {
		switch m.Kind {
		case "image":
			image = m
		case "audio":
			audio = m
		}
	}
	if image.Source != "request" || image.ContentType != "image/png" || image.Bytes != len(ladderImage) || !image.Stored || len(image.SHA256) != 64 || audio.Source != "response" || audio.Bytes != len(ladderAudio) || !audio.Stored {
		t.Fatal("media references", top.Media)
	}
	// The media read API: the bytes, as a download, audited.
	got := l.media(admin, acmeID, image.ID)
	if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), ladderImage) || got.Header().Get("Content-Type") != "image/png" || got.Header().Get("Cache-Control") != "no-store" || got.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(got.Header().Get("Content-Disposition"), "attachment") || got.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Fatal("media read", got.Code, got.Header())
	}
	if got := l.media(admin, acmeID, audio.ID); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), ladderAudio) || got.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal("an audio of unknown type is served as bytes", got.Code, got.Header())
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.media.read' AND actor=$1 AND target_id LIKE $2`, adminID, "capture:"+acmeID+" media:"+image.ID+"%"); n != 1 {
		t.Fatal("a media read is audited", n)
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND actor=$1 AND target_id=$2`, adminID, "capture:"+acmeID+" request:ladder-1 team:"+l.acmeTeam+" view:received+sent+reasoning+media"); n != 1 {
		t.Fatal("a reveal is audited with what it showed", n)
	}
	// A media read without the CSRF token, of another record, of garbage.
	if got := adminProviderRequest(l.s, "POST", "/api/v1/admin/content-captures/"+acmeID+"/media/"+image.ID, admin, "", ""); got.Code != 403 {
		t.Fatal("media read without CSRF", got.Code)
	}
	if got := l.media(admin, globexID, image.ID); got.Code != 404 {
		t.Fatal("an attachment answered under another record", got.Code)
	}
	if got := l.media(admin, acmeID, "cm_nothex"); got.Code != 400 {
		t.Fatal("malformed media ID", got.Code)
	}

	// The organization admin of Acme: everything inside Acme, nothing of
	// Globex, even under the same request ID.
	if code, v, raw := l.reveal(l.orgAdmin, acmeID); code != 200 || v.Level != "received" || !strings.Contains(v.Request.Body, ladderSecret) || len(v.Media) != 2 {
		t.Fatal("organization admin, own organization", code, raw)
	}
	if code, _, raw := l.reveal(l.orgAdmin, globexID); code != 404 || strings.Contains(raw, ladderGlobex) {
		t.Fatal("organization admin crossed organizations", code, raw)
	}
	var globexImage string
	_ = l.sql.QueryRow(ctx, `SELECT id FROM gateway_content_media WHERE capture_id=$1 AND source='request'`, globexID).Scan(&globexImage)
	if got := l.media(l.orgAdmin, globexID, globexImage); globexImage == "" || got.Code != 404 || bytes.Contains(got.Body.Bytes(), ladderImage2[:20]) {
		t.Fatal("organization admin read another organization's media", got.Code)
	}
	if got := l.media(l.orgAdmin, acmeID, globexImage); got.Code != 404 {
		t.Fatal("another organization's attachment under an own record", got.Code)
	}
	// The team administrator: the sent view, reasoning and media; never
	// the received view.
	code, mid, raw := l.reveal(l.acmeUser, acmeID)
	if code != 200 || mid.Level != "sent" || mid.Request != nil || strings.Contains(raw, ladderSecret) || mid.RequestSent == nil || !strings.Contains(mid.RequestSent.Body, "[REDACTED") || mid.Reasoning == nil || len(mid.Media) != 2 || len(mid.Withheld) != 1 || mid.Withheld[0] != "received" {
		t.Fatal("team administrator", code, raw)
	}
	if got := l.media(l.acmeUser, acmeID, image.ID); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), ladderImage) {
		t.Fatal("team administrator reads its team's media", got.Code)
	}
	if code, _, raw := l.reveal(l.acmeUser, globexID); code != 404 || strings.Contains(raw, ladderGlobex) {
		t.Fatal("team administrator crossed organizations", code, raw)
	}
	if code, _, raw := l.reveal(l.globexUser, acmeID); code != 404 || strings.Contains(raw, ladderAnswer) {
		t.Fatal("globex read acme", code, raw)
	}
	if got := l.media(l.globexUser, acmeID, image.ID); got.Code != 404 {
		t.Fatal("globex read acme's media", got.Code)
	}
	if code, v, _ := l.reveal(l.globexUser, globexID); code != 200 || v.Level != "sent" || !strings.Contains(v.RequestSent.Body, ladderGlobex) {
		t.Fatal("globex reads its own record", code)
	}
	// The operator holds the lowest rung alone: it
	// lists metadata of every team and reads no content of any.
	if list := adminGet(l.s, "/api/v1/admin/content-captures?request_id=ladder-1", operator); list.Code != 200 || !strings.Contains(list.Body.String(), `"`+acmeID+`":"structure"`) || !strings.Contains(list.Body.String(), `"`+globexID+`":"structure"`) || strings.Contains(list.Body.String(), ladderSecret) {
		t.Fatal("operator lists metadata", list.Code, list.Body.String())
	}
	for _, id := range []string{acmeID, globexID} {
		if code, _, raw := l.reveal(operator, id); code != 403 || strings.Contains(raw, ladderAnswer) || strings.Contains(raw, "REDACTED") {
			t.Fatal("operator revealed content", code, raw)
		}
	}
	if got := l.media(operator, acmeID, image.ID); got.Code != 403 {
		t.Fatal("operator read media", got.Code)
	}
	// The evaluator's rung, a ceiling that keeps the sent view alone: text,
	// with media and reasoning withheld.
	code, text, raw := l.reveal(textOnly, acmeID)
	if code != 200 || text.Level != "text" || text.Request != nil || text.RequestSent != nil || text.Response != nil || text.Reasoning != nil || len(text.Media) != 0 ||
		strings.Contains(raw, ladderSecret) || strings.Contains(raw, ladderReasoning) || strings.Contains(raw, contentMediaScheme) || strings.Contains(raw, "cm_") ||
		!strings.Contains(string(text.Input), "[REDACTED") || !strings.Contains(string(text.Input), `"kind":"media"`) || text.Output != ladderAnswer {
		t.Fatal("the sent view as text", code, raw)
	}
	if got := l.media(textOnly, acmeID, image.ID); got.Code != 403 {
		t.Fatal("a reader of text read media", got.Code)
	}
	// Structure alone: the list, never a reveal or a media read. The
	// viewer for every team, the member and the structure-only ceiling for
	// their team, a ceiling without the permission for none.
	for name, cookie := range map[string]string{"viewer": viewer, "member": member, "structure-only ceiling": structureOnly} {
		list := adminGet(l.s, "/api/v1/admin/content-captures?request_id=ladder-1", cookie)
		if list.Code != 200 || !strings.Contains(list.Body.String(), acmeID) || strings.Contains(list.Body.String(), ladderSecret) || !strings.Contains(list.Body.String(), `"`+acmeID+`":"structure"`) {
			t.Fatal(name, "lists metadata", list.Code, list.Body.String())
		}
		if (name == "viewer") != strings.Contains(list.Body.String(), globexID) {
			t.Fatal(name, "the other organization's record in the list", list.Body.String())
		}
		if code, _, raw := l.reveal(cookie, acmeID); code != 403 || strings.Contains(raw, ladderAnswer) || strings.Contains(raw, "REDACTED") {
			t.Fatal(name, "revealed", code, raw)
		}
		if got := l.media(cookie, acmeID, image.ID); got.Code != 403 || bytes.Contains(got.Body.Bytes(), ladderImage[:12]) {
			t.Fatal(name, "read media", got.Code)
		}
	}
	if got := adminGet(l.s, "/api/v1/admin/content-captures?request_id=ladder-1", none); got.Code != 403 {
		t.Fatal("a ceiling without content_structure:read listed records", got.Code)
	}
	if code, _, _ := l.reveal(none, acmeID); code != 403 {
		t.Fatal("a ceiling without content permissions revealed", code)
	}
	// A grant raises the viewer for Acme's team alone, to the top.
	if got := adminProviderRequest(l.s, "PUT", "/api/v1/admin/content-capture/readers/"+l.userID(viewer), admin, strings.Split(admin, ".")[2], `{"teams":["`+l.acmeTeam+`"]}`); got.Code != 200 {
		t.Fatal("grant", got.Code, got.Body.String())
	}
	if code, v, raw := l.reveal(viewer, acmeID); code != 200 || v.Level != "received" || !strings.Contains(v.Request.Body, ladderSecret) {
		t.Fatal("a viewer with a grant", code, raw)
	}
	if code, _, _ := l.reveal(viewer, globexID); code != 403 {
		t.Fatal("the grant reached a team it does not name", code)
	}
	if got := l.media(viewer, acmeID, image.ID); got.Code != 200 {
		t.Fatal("a viewer with a grant reads media", got.Code)
	}
	// What the session is told of its own access.
	var access struct {
		Teams map[string]struct {
			Level string `json:"level"`
		} `json:"teams"`
		AllTeams *struct {
			Level string `json:"level"`
		} `json:"all_teams"`
		Ladder []map[string]any `json:"ladder"`
	}
	if got := adminGet(l.s, "/api/v1/admin/content-access", l.orgAdmin); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &access) != nil || access.Teams[l.acmeTeam].Level != "received" || access.AllTeams != nil || len(access.Ladder) != 7 {
		t.Fatal("content access of the organization admin", got.Code, got.Body.String())
	}
	if _, crossed := access.Teams[l.globTeam]; crossed {
		t.Fatal("the organization admin is told of another organization's team")
	}
	access.Teams, access.AllTeams = nil, nil
	if got := adminGet(l.s, "/api/v1/admin/content-access", viewer); json.Unmarshal(got.Body.Bytes(), &access) != nil || access.AllTeams == nil || access.AllTeams.Level != "structure" || access.Teams[l.acmeTeam].Level != "received" {
		t.Fatal("content access of a viewer with a grant", got.Body.String())
	}

	// --- 3. Reasoning of a stream, apart from its text. ---
	code, stream, raw := l.reveal(admin, streamID)
	if code != 200 || stream.Response.Format != "stream_text" || stream.Response.Body != ladderAnswer || stream.Reasoning == nil || stream.Reasoning.Body != ladderReasoning+"-STREAMED" {
		t.Fatal("a stream's reasoning is its own part, never in the answer", code, raw)
	}
	if _, v, raw := l.reveal(textOnly, streamID); v.Output != ladderAnswer || strings.Contains(raw, ladderReasoning) {
		t.Fatal("a reader of text read a stream's reasoning", raw)
	}
	// The record written with the flags off keeps its image inline, within
	// max_bytes, and no reasoning part: its raw answer still holds the
	// reasoning, so a reader without the permission gets text.
	if _, v, raw := l.reveal(textOnly, offID); v.Level != "text" || strings.Contains(raw, ladderReasoning) || strings.Contains(raw, "base64") {
		t.Fatal("a record of before leaks reasoning or media to a reader of text", raw)
	}

	// --- 4. The evaluation screens ask the same rule. ---
	eval := adminGet(l.s, "/api/v1/admin/evals/captures/ladder-1", l.acmeUser)
	var shown struct {
		Content evaltypes.CaptureContent `json:"content"`
	}
	if eval.Code != 200 || json.Unmarshal(eval.Body.Bytes(), &shown) != nil || shown.Content.Level != "sent" || shown.Content.Reasoning != ladderReasoning || len(shown.Content.Media) != 2 || strings.Contains(eval.Body.String(), ladderSecret) || strings.Contains(eval.Body.String(), ladderGlobex) {
		t.Fatal("the team administrator reads the sent view through evaluation", eval.Code, eval.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='content_capture.read' AND target_id=$1`, "capture:"+acmeID+" request:ladder-1 team:"+l.acmeTeam+" view:sent+reasoning+media"); n < 2 {
		t.Fatal("an evaluation read is audited with what it showed", n)
	}
	// The top of the ladder gets the sent view there too, never the
	// received one: evaluation shows what judges read.
	if eval := adminGet(l.s, "/api/v1/admin/evals/captures/ladder-1?team="+l.acmeTeam, admin); eval.Code != 200 || strings.Contains(eval.Body.String(), ladderSecret) || !strings.Contains(eval.Body.String(), ladderReasoning) {
		t.Fatal("the administrator through evaluation", eval.Code, eval.Body.String())
	}
	if eval := adminGet(l.s, "/api/v1/admin/evals/captures/ladder-1?team="+l.acmeTeam, l.globexUser); eval.Code == 200 {
		t.Fatal("globex read acme's capture through evaluation")
	}
	// A ceiling cannot hold evals:manage, so the structure-only ceiling
	// does not reach the capture at all.
	if eval := adminGet(l.s, "/api/v1/admin/evals/captures/ladder-1", structureOnly); eval.Code != 403 || strings.Contains(eval.Body.String(), ladderAnswer) {
		t.Fatal("a structure-only ceiling read a capture through evaluation", eval.Code, eval.Body.String())
	}
	// The review queue and a dataset built from captures.
	if got := l.asAdmin("POST", "/api/v1/admin/evals/score-configs", `{"team_id":"`+l.acmeTeam+`","name":"ladder-quality","data_type":"numeric"}`); got.Code != 201 {
		t.Fatal("score config", got.Code, got.Body.String())
	}
	var queue store.AnnotationQueue
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/queues", `{"team_id":"`+l.acmeTeam+`","name":"ladder review","score_names":["ladder-quality"]}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &queue) != nil {
		t.Fatal("queue", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/queues/"+queue.ID+"/items", `{"targets":[{"type":"request","id":"ladder-1"}]}`); got.Code != 200 {
		t.Fatal("queue item", got.Code, got.Body.String())
	}
	next := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/queues/"+queue.ID+"/next", `{}`)
	if next.Code != 200 || !strings.Contains(next.Body.String(), ladderReasoning) || !strings.Contains(next.Body.String(), `"level":"sent"`) || strings.Contains(next.Body.String(), ladderSecret) || !strings.Contains(next.Body.String(), acmeID) {
		t.Fatal("the review queue shows the reviewer's rung", next.Code, next.Body.String())
	}
	var dataset store.EvalDataset
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets", `{"team_id":"`+l.acmeTeam+`","name":"ladder set"}`); got.Code != 201 || json.Unmarshal(got.Body.Bytes(), &dataset) != nil {
		t.Fatal("dataset", got.Code, got.Body.String())
	}
	if got := l.do(l.acmeUser, l.acmeUserCSRF, "POST", "/api/v1/admin/evals/datasets/"+dataset.ID+"/items/from-captures", `{"request_ids":["ladder-1"]}`); got.Code != 200 {
		t.Fatal("dataset from captures", got.Code, got.Body.String())
	}
	if got := adminGet(l.s, "/api/v1/admin/evals/datasets/"+dataset.ID, l.acmeUser); got.Code != 200 || strings.Contains(got.Body.String(), ladderSecret) || strings.Contains(got.Body.String(), ladderReasoning) || !strings.Contains(got.Body.String(), "REDACTED") ||
		strings.Contains(got.Body.String(), contentMediaScheme) || strings.Contains(got.Body.String(), "withheld") || !strings.Contains(got.Body.String(), "[media not imported]") {
		t.Fatal("a dataset item is the sent view as text: no reasoning, no media, no reference to an attachment", got.Code, got.Body.String())
	}

	// --- 5. Judges: reasoning and images only for the evaluator that asked. ---
	l.judgeAll(l.acmeTeam, "ladder-1")
	l.judgeAll(l.globTeam, "ladder-1")
	// Reasoning of an earlier turn travels inside the conversation: only
	// the evaluator that asked reads it there too.
	history := `{"model":"public","messages":[{"role":"user","content":"first question"},{"role":"assistant","content":"first answer","reasoning_content":"HISTORY-THOUGHT"},{"role":"user","content":"and then?"}]}`
	for _, token := range []string{testToken, globexToken} {
		if w := l.send(token, "POST", "/v1/chat/completions", "ladder-h", history); w.Code != 200 {
			t.Fatal("chat with reasoning in its history", w.Code, w.Body.String())
		}
	}
	// Both teams' jobs exist before either is run: they are queued off the
	// request path.
	l.waitFor("the jobs of ladder-h", func() bool {
		return l.count(`SELECT count(*) FROM gateway_eval_jobs WHERE request_id='ladder-h'`) == 2
	})
	l.judgeAll(l.acmeTeam, "ladder-h")
	l.judgeAll(l.globTeam, "ladder-h")
	if n := strings.Count(l.up.judgedText(), "HISTORY-THOUGHT"); n != 1 {
		t.Fatal("reasoning in the conversation reached a judge that did not ask, or not the one that did", n)
	}
	// A judge's explanation is shown to readers of the sent view, audited
	// before it is decrypted; a viewer gets none.
	audited := l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='evaluation.reasoning.read' AND target_id=$1`, "team:"+l.acmeTeam+" view:sent")
	if got := adminGet(l.s, "/api/v1/admin/evaluations?request_id=ladder-1&team_id="+l.acmeTeam, l.acmeUser); got.Code != 200 || !strings.Contains(got.Body.String(), "looks right") || !strings.Contains(got.Body.String(), `"reasoning_state":"shown"`) {
		t.Fatal("a team administrator reads the judge's explanation", got.Code, got.Body.String())
	}
	if l.count(`SELECT count(*) FROM gateway_control_audit WHERE action='evaluation.reasoning.read' AND target_id=$1`, "team:"+l.acmeTeam+" view:sent") != audited+1 {
		t.Fatal("reading judges' explanations is audited")
	}
	if got := adminGet(l.s, "/api/v1/admin/evaluations?request_id=ladder-1&team_id="+l.acmeTeam, member); got.Code != 200 || strings.Contains(got.Body.String(), `"reasoning":"`) || !strings.Contains(got.Body.String(), `"reasoning_state":"reader_grant_required"`) {
		t.Fatal("a member read a judge's explanation", got.Code, got.Body.String())
	}
	judged := l.up.judgedText()
	// Acme's evaluator judged two requests and read the reasoning of each
	// answer; Globex's judged two and read none.
	if strings.Count(judged, ladderReasoning) != 2 || strings.Contains(judged, ladderSecret) {
		t.Fatal("only the evaluator with include_reasoning reads the reasoning, and no judge the secret", strings.Count(judged, ladderReasoning))
	}
	if !strings.Contains(judged, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(ladderImage)) || strings.Contains(judged, base64.StdEncoding.EncodeToString(ladderImage2)) {
		t.Fatal("only the multimodal judge gets the stored image back")
	}
	if !strings.Contains(judged, ladderGlobex) {
		t.Fatal("globex's judge read its own request")
	}

	// --- 6. Structural items on the span of the engine in use. ---
	code, structure := l.spanStructure(viewer, l.acmeTeam, "ladder-1")
	var st spanStructure
	if code != 200 || json.Unmarshal([]byte(structure), &st) != nil || st.Messages != 2 || st.Roles != "su" || st.ToolsDeclared != 1 || len(st.ToolNames) != 1 || st.ToolNames[0] != "zoom_in" || st.Attachments["image"] != 1 || st.Tokens["input"] != 5 || st.Tokens["output"] != 3 {
		t.Fatal("structure on the span", code, structure)
	}
	if strings.Contains(structure, "picture") || strings.Contains(structure, "Describe") || strings.Contains(structure, "REDACTED") {
		t.Fatal("the structure holds text", structure)
	}
	if code, structure := l.spanStructure(member, l.acmeTeam, "ladder-1"); code != 200 || structure == "" {
		t.Fatal("a member reads the structure of its team", code)
	}
	if code, structure := l.spanStructure(none, l.acmeTeam, "ladder-1"); code == 200 && structure != "" {
		t.Fatal("a ceiling without content_structure:read read the structure", structure)
	}
	if code, structure := l.spanStructure(l.globexUser, l.acmeTeam, "ladder-1"); code == 200 && structure != "" {
		t.Fatal("globex read the structure of acme's span")
	}
	if _, structure := l.spanStructure(viewer, l.acmeTeam, "ladder-off"); structure != "" {
		t.Fatal("structure recorded with the flag off", structure)
	}
	// The exported server span carries the same, as scalars.
	u := &usageState{structure: &st}
	attrs := structureSpanAttributes(u)
	if attrs["gateway.structure.messages"] != 2 || attrs["gateway.structure.roles"] != "su" || attrs["gateway.structure.tool_names"] != "zoom_in" || attrs["gateway.structure.attachments.image"] != 1 || attrs["gateway.structure.role.user"] != 1 {
		t.Fatal("OTLP structural attributes", attrs)
	}

	// --- 7. Bounds: per record and per team. ---
	// max_items is 2: a third attachment is named, not stored.
	body, _ := json.Marshal(map[string]any{"model": "public", "messages": []any{map[string]any{"role": "user", "content": []any{
		map[string]string{"type": "text", "text": "three pictures"},
		map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(ladderImage)}},
		map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(ladderImage2)}},
		map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/gif;base64," + base64.StdEncoding.EncodeToString(ladderAudio)}},
	}}}})
	if w := l.send(testToken, "POST", "/v1/chat/completions", "ladder-3", string(body)); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	_, three, raw := l.reveal(admin, l.captureID(l.acmeTeam, "ladder-3"))
	storedRefs, dropped := 0, 0
	for _, m := range three.Media {
		if m.Stored {
			storedRefs++
		} else if m.Reason == "record_limit" && len(m.SHA256) == 64 {
			dropped++
		}
	}
	if storedRefs != 2 || dropped != 1 || strings.Contains(three.RequestSent.Body, "base64,") {
		t.Fatal("max_items", raw)
	}
	// The team bound: once it is reached a record keeps no media and says so.
	if got := l.asAdmin("PUT", "/api/v1/admin/content-capture/policies/"+l.acmeTeam, `{"purposes":["audit","evaluation"],"max_bytes":4096,"media":{"max_team_bytes":1048576}}`); got.Code != 200 {
		t.Fatal(got.Code, got.Body.String())
	}
	l.s.contentCache.invalidate()
	big := bytes.Repeat([]byte{7}, 600<<10)
	for i, id := range []string{"ladder-big-1", "ladder-big-2"} {
		if w := l.send(testToken, "POST", "/v1/chat/completions", id, l.chatBody("big picture", big, "image/png", false)); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		_, v, raw := l.reveal(admin, l.captureID(l.acmeTeam, id))
		if len(v.Media) != 1 || v.Media[0].Stored != (i == 0) || i == 1 && v.Media[0].Reason != "team_limit" {
			t.Fatal("team bound", id, raw[:min(len(raw), 600)])
		}
	}
	var settings struct {
		Media      bool                      `json:"media"`
		Reasoning  bool                      `json:"reasoning"`
		MediaUsage []store.ContentMediaUsage `json:"media_usage"`
	}
	if got := l.asAdmin("GET", "/api/v1/admin/content-capture", ""); got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &settings) != nil || !settings.Media || !settings.Reasoning || len(settings.MediaUsage) != 2 {
		t.Fatal("capture settings", got.Code, got.Body.String())
	}

	// --- 7b. A content key rotation: one wrapped key per record, and the
	// attachments follow it without being rewritten. ---
	t.Setenv("TEST_VIEWS_CONTENT_KEY_NEW", strings.Repeat("6d", 32))
	editLiveConfig(l.s, func(c *config.Config) {
		c.Storage.ContentEncryptionKeyEnv, c.Storage.ContentEncryptionPreviousKeyEnv = "TEST_VIEWS_CONTENT_KEY_NEW", "TEST_VIEWS_CONTENT_KEY"
	})
	rotating, err := config.ContentEncryptionKeys(l.s.config.Load().Storage)
	if err != nil || len(rotating) != 2 {
		t.Fatal("rotating keys", err)
	}
	var mediaBefore string
	_ = l.sql.QueryRow(ctx, `SELECT md5(string_agg(encode(ciphertext,'hex'),',' ORDER BY id)) FROM gateway_content_media`).Scan(&mediaBefore)
	rewrapped, err := l.db.RewrapContentCaptures(ctx, rotating[0].Ref, rewrapOptions(true, 50), ContentRewrapTransform(rotating))
	if err != nil || rewrapped.Rewrapped == 0 || rewrapped.Unreadable != 0 {
		t.Fatal("rewrap of records with attachments", rewrapped, err)
	}
	var mediaAfter string
	_ = l.sql.QueryRow(ctx, `SELECT md5(string_agg(encode(ciphertext,'hex'),',' ORDER BY id)) FROM gateway_content_media`).Scan(&mediaAfter)
	if mediaBefore == "" || mediaBefore != mediaAfter {
		t.Fatal("a rewrap rewrote the attachments")
	}
	editLiveConfig(l.s, func(c *config.Config) { c.Storage.ContentEncryptionPreviousKeyEnv = "" })
	if got := l.media(admin, acmeID, image.ID); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), ladderImage) {
		t.Fatal("an attachment after its record's key was rewrapped and the old key retired", got.Code)
	}
	if code, v, raw := l.reveal(admin, acmeID); code != 200 || v.Reasoning == nil || v.Reasoning.Body != ladderReasoning {
		t.Fatal("a record after the rewrap", code, raw)
	}

	// --- 8. Retention and isolation of the store. ---
	// Evaluation's own expiry ends the evaluation screens' reads; the
	// record and its media stay for the audit readers.
	l.exec(`UPDATE gateway_content_captures SET evaluation_expires_at=now()-interval '1 second' WHERE id=$1`, globexID)
	if eval := adminGet(l.s, "/api/v1/admin/evals/captures/ladder-1", l.globexUser); eval.Code == 200 {
		t.Fatal("evaluation read a record past its evaluation expiry")
	}
	// Deleting a record removes its media; so does the retention purge.
	if got := l.asAdmin("DELETE", "/api/v1/admin/content-captures/"+acmeID, ""); got.Code != 200 {
		t.Fatal("delete", got.Code, got.Body.String())
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_media WHERE capture_id=$1`, acmeID); n != 0 {
		t.Fatal("media outlived its record", n)
	}
	if got := l.media(admin, acmeID, image.ID); got.Code != 404 {
		t.Fatal("media of a deleted record", got.Code)
	}
	l.exec(`UPDATE gateway_content_captures SET expires_at=now()-interval '1 second' WHERE id=$1`, globexID)
	if got := l.media(l.globexUser, globexID, globexImage); got.Code != 404 {
		t.Fatal("media of an expired record", got.Code)
	}
	if _, _, err := l.db.PurgeContentCaptures(ctx); err != nil {
		t.Fatal(err)
	}
	if n := l.count(`SELECT count(*) FROM gateway_content_media WHERE capture_id=$1`, globexID); n != 0 {
		t.Fatal("the purge left media", n)
	}
	// The media flag off ends the media reads; the reveal goes on.
	editLiveConfig(l.s, func(c *config.Config) { c.Features["content_capture_media"] = false })
	if got := l.media(admin, streamID, image.ID); got.Code != 404 {
		t.Fatal("media read with the flag off", got.Code)
	}
}

// userID reads the session's user.
func (l *ladderLab) userID(cookie string) string {
	var v struct {
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(adminGet(l.s, "/api/v1/admin/session", cookie).Body.Bytes(), &v)
	return v.UserID
}

// judgeAll runs the team's pending jobs of a request.
func (l *ladderLab) judgeAll(team, requestID string) {
	l.t.Helper()
	ctx := context.Background()
	l.waitFor("a job of "+requestID, func() bool { return requestJobs(l.t, l.sql, team, requestID) > 0 })
	l.waitFor("the capture of "+requestID, func() bool {
		_, err := l.db.GetCapture(ctx, team, requestID, false, []string{team})
		return err == nil
	})
	if jobs := runRequestJobs(l.t, l.s, l.db, l.sql, team, requestID); jobs != 1 {
		l.t.Fatal("claim", requestID, jobs)
	}
}
