package gateway

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Decoding and mapping of OTLP application spans, without a
// database.

// pbEnc writes protobuf for the tests.
type pbEnc []byte

func (e pbEnc) tag(field, wire int) pbEnc { return binary.AppendUvarint(e, uint64(field<<3|wire)) }
func (e pbEnc) bytes(field int, b []byte) pbEnc {
	e = e.tag(field, 2)
	e = binary.AppendUvarint(e, uint64(len(b)))
	return append(e, b...)
}
func (e pbEnc) str(field int, s string) pbEnc { return e.bytes(field, []byte(s)) }
func (e pbEnc) varint(field int, v uint64) pbEnc {
	return binary.AppendUvarint(e.tag(field, 0), v)
}
func (e pbEnc) fixed64(field int, v uint64) pbEnc {
	return binary.LittleEndian.AppendUint64(e.tag(field, 1), v)
}

func pbStrAttr(k, v string) []byte {
	return pbEnc{}.str(1, k).bytes(2, pbEnc{}.str(1, v))
}

func pbIntAttr(k string, v int64) []byte {
	return pbEnc{}.str(1, k).bytes(2, pbEnc{}.varint(3, uint64(v)))
}

type testSpan struct {
	trace, span, parent, name string
	start, end                uint64
	attrs                     [][]byte
	status                    int
}

// otlpProtobuf encodes one resource with service.name and one scope.
func otlpProtobuf(service string, spans []testSpan) []byte {
	scope := pbEnc{}.bytes(1, pbEnc{}.str(1, "demo-tracer").str(2, "1.0"))
	for _, sp := range spans {
		t, _ := hex.DecodeString(sp.trace)
		s, _ := hex.DecodeString(sp.span)
		e := pbEnc{}.bytes(1, t).bytes(2, s)
		if sp.parent != "" {
			p, _ := hex.DecodeString(sp.parent)
			e = e.bytes(4, p)
		}
		e = e.str(5, sp.name).varint(6, 1).fixed64(7, sp.start).fixed64(8, sp.end)
		for _, a := range sp.attrs {
			e = e.bytes(9, a)
		}
		if sp.status != 0 {
			e = e.bytes(15, pbEnc{}.varint(3, uint64(sp.status)))
		}
		scope = scope.bytes(2, e)
	}
	resource := pbEnc{}.bytes(1, pbStrAttr("service.name", service))
	return pbEnc{}.bytes(1, pbEnc{}.bytes(1, resource).bytes(2, scope))
}

const (
	testTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	testRoot  = "00f067aa0ba902b7"
	testTool  = "00f067aa0ba902b8"
	testChat  = "00f067aa0ba902b9"
)

func agentSpans(start uint64) []testSpan {
	return []testSpan{
		{trace: testTrace, span: testRoot, name: "agent.run", start: start, end: start + 3e9, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "invoke_agent"), pbStrAttr("gen_ai.agent.name", "support"), pbStrAttr("gen_ai.conversation.id", "c1")}},
		{trace: testTrace, span: testTool, parent: testRoot, name: "execute_tool lookup", start: start + 1e8, end: start + 5e8, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "execute_tool"), pbStrAttr("gen_ai.tool.name", "lookup_order"), pbStrAttr("gen_ai.tool.call.id", "call_1")}},
		{trace: testTrace, span: testChat, parent: testRoot, name: "chat gpt-4o-mini", start: start + 6e8, end: start + 2e9, status: 2, attrs: [][]byte{pbStrAttr("gen_ai.operation.name", "chat"), pbStrAttr("gen_ai.request.model", "gpt-4o-mini"),
			pbStrAttr("gen_ai.response.model", "gpt-4o-mini-2024-07-18"), pbStrAttr("gen_ai.provider.name", "openai"), pbIntAttr("gen_ai.usage.input_tokens", 120), pbIntAttr("gen_ai.usage.output_tokens", 30)}},
	}
}

func testIngest() appIngest {
	now := time.Now().UTC()
	return appIngest{team: "acme", organization: "org-a", keyID: "k1", principal: "app", keep: config.OTLPIngestKeepGenAIAndAncestors, maxAttrBytes: 2048, oldest: now.AddDate(0, 0, -14), newest: now.Add(5 * time.Minute)}
}

func mapUpload(t *testing.T, in appIngest, res []otlpIngestResource) ([]store.SpanRow, map[[2]string]appContent, otlpRejections, int) {
	t.Helper()
	cands, rejected := in.candidates(res)
	rows, contents, dropped := in.rows(cands, nil, nil)
	return rows, contents, rejected, dropped
}

func rowBySpan(rows []store.SpanRow, span string) store.SpanRow {
	for _, r := range rows {
		if r.SpanID == span {
			return r
		}
	}
	return store.SpanRow{}
}

func attrsOf(t *testing.T, r store.SpanRow) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Attributes, &m); err != nil {
		t.Fatal(err, string(r.Attributes))
	}
	return m
}

func issueCodes(t *testing.T, r store.SpanRow) []string {
	t.Helper()
	var out []string
	is, _ := attrsOf(t, r)["issues"].([]any)
	for _, x := range is {
		out = append(out, x.(map[string]any)["code"].(string))
	}
	sort.Strings(out)
	return out
}

func TestOTLPProtobufAndJSONDecodeToTheSameSpans(t *testing.T) {
	start := uint64(time.Now().Add(-time.Minute).UnixNano())
	pb, err := decodeOTLPProtobuf(otlpProtobuf("shop", agentSpans(start)), newOTLPDecoder(1000))
	if err != nil {
		t.Fatal(err)
	}
	// The same chat span in JSON, once with hex IDs (the OTLP rule) and
	// once with base64 IDs (a generic protobuf-to-JSON encoder).
	tb, _ := hex.DecodeString(testTrace)
	sb, _ := hex.DecodeString(testChat)
	for _, ids := range [][2]string{{testTrace, testChat}, {base64.StdEncoding.EncodeToString(tb), base64.StdEncoding.EncodeToString(sb)}} {
		raw := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},"scopeSpans":[{"scope":{"name":"demo-tracer"},"spans":[{"traceId":"` + ids[0] + `","spanId":"` + ids[1] +
			`","name":"chat","kind":"SPAN_KIND_CLIENT","startTimeUnixNano":"1","endTimeUnixNano":2,"status":{"code":"STATUS_CODE_ERROR"},"attributes":[{"key":"gen_ai.usage.input_tokens","value":{"intValue":"120"}}]}]}]}]}`
		js, err := decodeOTLPJSON([]byte(raw), newOTLPDecoder(1000))
		if err != nil {
			t.Fatal(err)
		}
		sp := js[0].scopes[0].spans[0]
		if sp.traceID != testTrace || sp.spanID != testChat || sp.badID || sp.statusCode != 2 || sp.kind != 3 || !sp.timed || sp.attrs[0].value.kind != 'i' || sp.attrs[0].value.num != 120 {
			t.Fatalf("json %+v", sp)
		}
	}
	chat := pb[0].scopes[0].spans[2]
	if chat.traceID != testTrace || chat.spanID != testChat || chat.parentID != testRoot || chat.statusCode != 2 || chat.start != start+6e8 || pb[0].scopes[0].name != "demo-tracer" {
		t.Fatalf("protobuf %+v", chat)
	}
	// A truncated message is refused, never half read.
	if _, err := decodeOTLPProtobuf(otlpProtobuf("shop", agentSpans(start))[:40], newOTLPDecoder(1000)); err == nil {
		t.Fatal("a truncated protobuf body decoded")
	}
}

func TestOTLPMappingOfAnAgentTrace(t *testing.T) {
	start := uint64(time.Now().Add(-time.Minute).UnixNano())
	res, _ := decodeOTLPProtobuf(otlpProtobuf("shop", agentSpans(start)), newOTLPDecoder(1000))
	rows, _, rejected, dropped := mapUpload(t, testIngest(), res)
	if len(rows) != 3 || rejected.total() != 0 || dropped != 0 {
		t.Fatalf("rows %d rejected %v dropped %d", len(rows), rejected, dropped)
	}
	root, tool, chat := rowBySpan(rows, testRoot), rowBySpan(rows, testTool), rowBySpan(rows, testChat)
	if root.Subkind != corekit.AppSubkindAgent || tool.Subkind != appSubkindTool || chat.Subkind != corekit.AppSubkindLLM {
		t.Fatal("subkinds", root.Subkind, tool.Subkind, chat.Subkind)
	}
	for _, r := range rows {
		// Identity is the key's; IDs are the application's own; the session
		// on the root reaches the children.
		if r.TeamID != "acme" || r.OrganizationID != "org-a" || r.KeyID != "k1" || r.Kind != store.SpanKindApp || r.Origin != "app" || r.TraceID != testTrace || r.SessionID != "c1" {
			t.Fatalf("identity %+v", r)
		}
	}
	if chat.ParentSpanID != testRoot || chat.Model != "gpt-4o-mini-2024-07-18" || chat.Provider != "openai" || *chat.InputTokens != 120 || *chat.OutputTokens != 30 || chat.Status != "error" || chat.DurationUS != 1400000 {
		t.Fatalf("chat %+v", chat)
	}
	if a := attrsOf(t, tool); a["tool"] != "lookup_order" || a["call_id"] != "call_1" || tool.Name != "execute_tool" {
		t.Fatal("tool", a)
	}
	if a := attrsOf(t, root); a["agent"] != "support" || a["service"] != "shop" || a["scope"] != "demo-tracer" || a["session_declared"] != true || root.AgentID != "support" {
		t.Fatal("root", a)
	}
}

func jsonUpload(t *testing.T, spans ...string) []otlpIngestResource {
	t.Helper()
	raw := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"svc"}}]},"scopeSpans":[{"spans":[` + strings.Join(spans, ",") + `]}]}]}`
	res, err := decodeOTLPJSON([]byte(raw), newOTLPDecoder(1000))
	if err != nil {
		t.Fatal(err, raw)
	}
	return res
}

func tjSpan(span, parent, attrs string) string {
	now := time.Now().Add(-time.Minute).UnixNano()
	p := ""
	if parent != "" {
		p = `"parentSpanId":"` + parent + `",`
	}
	return `{"traceId":"` + testTrace + `","spanId":"` + span + `",` + p + `"name":"s ` + span[12:] + `","startTimeUnixNano":"` + tItoa(now) + `","endTimeUnixNano":"` + tItoa(now+1000) + `","attributes":[` + attrs + `]}`
}

func tItoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func strKV(k, v string) string { return `{"key":"` + k + `","value":{"stringValue":` + tJSON(v) + `}}` }
func intKV(k string, v int) string {
	return `{"key":"` + k + `","value":{"intValue":"` + tItoa(int64(v)) + `"}}`
}
func tJSON(v string) string { b, _ := json.Marshal(v); return string(b) }

func TestOTLPSubkindsDialectsAndConnectors(t *testing.T) {
	ops := map[string]string{"chat": corekit.AppSubkindLLM, "embeddings": appSubkindEmbedding, "execute_tool": appSubkindTool, "invoke_agent": corekit.AppSubkindAgent, "rerank": appSubkindWorkflow, "something_new": appSubkindTask}
	var spans []string
	i := 0
	ids := map[string]string{}
	for op := range ops {
		id := "00000000000001" + string(rune('a'+i)) + "0"
		ids[op] = id
		spans = append(spans, tjSpan(id, "", strKV("gen_ai.operation.name", op)+","+strKV("gen_ai.request.model", "m1")))
		i++
	}
	// OpenInference, a guardrail and a span typed only by another dialect.
	spans = append(spans, tjSpan("00000000000000f1", "", strKV("openinference.span.kind", "RETRIEVER")+`,{"key":"retrieval.documents.0.document.id","value":{"stringValue":"doc-7"}},{"key":"retrieval.documents.0.document.score","value":{"doubleValue":0.82}},`+strKV("retrieval.documents.0.document.content", "secret text")))
	spans = append(spans, tjSpan("00000000000000f2", "", strKV("openinference.span.kind", "GUARDRAIL")))
	spans = append(spans, tjSpan("00000000000000f3", "", strKV("acme.observation.type", "generation")))
	// http.request -> chat: the HTTP span connects; a lone HTTP span goes.
	spans = append(spans, tjSpan("00000000000000e1", "", strKV("http.request.method", "GET")))
	spans = append(spans, tjSpan("00000000000000e2", "00000000000000e1", strKV("gen_ai.operation.name", "chat")+","+strKV("gen_ai.request.model", "m1")))
	spans = append(spans, tjSpan("00000000000000e3", "", strKV("http.request.method", "POST")))
	rows, contents, rejected, dropped := mapUpload(t, testIngest(), jsonUpload(t, spans...))
	for op, want := range ops {
		if got := rowBySpan(rows, ids[op]).Subkind; got != want {
			t.Fatal(op, got, want)
		}
	}
	if codes := issueCodes(t, rowBySpan(rows, ids["something_new"])); len(codes) != 1 || codes[0] != "unknown_operation" {
		t.Fatal("unknown operation", codes)
	}
	ret := rowBySpan(rows, "00000000000000f1")
	if ret.Subkind != appSubkindRetrieval || !strings.Contains(string(ret.Attributes), `"documents":[{"id":"doc-7","index":0,"score":0.82}]`) || strings.Contains(string(ret.Attributes), "secret text") {
		t.Fatal("retrieval", string(ret.Attributes))
	}
	if _, ok := contents[[2]string{testTrace, "00000000000000f1"}]; ok {
		t.Fatal("document text was kept as content")
	}
	if rowBySpan(rows, "00000000000000f2").Subkind != appSubkindGuardrail {
		t.Fatal("guardrail")
	}
	vendor := rowBySpan(rows, "00000000000000f3")
	if vendor.Subkind != corekit.AppSubkindLLM || corekit.ContainsString(issueCodes(t, vendor), "unsupported_dialect") || attrsOf(t, vendor)["dialect_type"] != "acme.observation.type=generation" {
		t.Fatal("vendor", string(vendor.Attributes))
	}
	conn := rowBySpan(rows, "00000000000000e1")
	if conn.Subkind != appSubkindConnector || string(conn.Attributes) != `{"source":"otlp"}` || rowBySpan(rows, "00000000000000e2").ParentSpanID != "00000000000000e1" {
		t.Fatal("connector", conn.Subkind, string(conn.Attributes))
	}
	if rowBySpan(rows, "00000000000000e3").SpanID != "" || dropped != 1 || rejected.total() != 0 {
		t.Fatal("lone http span", dropped, rejected)
	}
	// With keep: genai the connector goes too.
	in := testIngest()
	in.keep = config.OTLPIngestKeepGenAI
	rows, _, _, dropped = mapUpload(t, in, jsonUpload(t, spans...))
	if rowBySpan(rows, "00000000000000e1").SpanID != "" || dropped != 2 {
		t.Fatal("keep genai", dropped)
	}
}

func TestOTLPIssuesTokensTagsContentAndBounds(t *testing.T) {
	many := []string{strKV("gen_ai.operation.name", "chat"), strKV("gen_ai.request.model", "m1"), strKV("gen_ai.x", strings.Repeat("y", 300)), strKV("gen_ai.evaluation.explanation", "The answer leaks the card 4111"), strKV("gen_ai.openai.request.service_tier", "default text with spaces")}
	for i := 0; i < 50; i++ {
		many = append(many, strKV("custom."+tItoa(int64(i)), "v"))
	}
	rows, contents, _, _ := mapUpload(t, testIngest(), jsonUpload(t,
		// String token counts and malformed input.
		tjSpan("0000000000000001", "", strKV("gen_ai.operation.name", "chat")+","+strKV("gen_ai.request.model", "m1")+","+strKV("gen_ai.usage.input_tokens", "120")+","+strKV("gen_ai.input.messages", "{not json")),
		// Tags as a JSON string, no model, parts-format content.
		tjSpan("0000000000000002", "", strKV("gen_ai.operation.name", "chat")+","+strKV("gateway.tags", `{not json`)+","+strKV("gen_ai.input.messages", `[{"role":"user","parts":[{"type":"text","content":"hi"}]}]`)+","+strKV("gen_ai.output.messages", `[{"role":"assistant","parts":[{"type":"text","content":"hello"},{"type":"tool_call","name":"x"}]}]`)),
		tjSpan("0000000000000003", "", strings.Join(many, ",")),
		// An embeddings span with input tokens only, tags as a map, a prompt.
		tjSpan("0000000000000004", "", strKV("gen_ai.operation.name", "embeddings")+","+strKV("gen_ai.request.model", "e1")+","+intKV("gen_ai.usage.input_tokens", 8)+`,{"key":"gateway.tags","value":{"kvlistValue":{"values":[`+strKV("env", "prod")+`]}}},`+strKV("gateway.prompt.id", "support-answer")+","+intKV("gateway.prompt.version", 3)),
	))
	bad := rowBySpan(rows, "0000000000000001")
	if bad.InputTokens != nil || !corekit.ContainsString(issueCodes(t, bad), "invalid_tokens") || !corekit.ContainsString(issueCodes(t, bad), "input_malformed") {
		t.Fatal("bad", bad.InputTokens, issueCodes(t, bad))
	}
	tagged := rowBySpan(rows, "0000000000000002")
	if tagged.Tags != nil || !corekit.ContainsString(issueCodes(t, tagged), "tags_malformed") || !corekit.ContainsString(issueCodes(t, tagged), "missing_model") {
		t.Fatal("tags", issueCodes(t, tagged))
	}
	c := contents[[2]string{testTrace, "0000000000000002"}]
	if string(c.input) != `{"messages":[{"role":"user","content":"hi"}]}` || string(c.output) != `{"messages":[{"role":"assistant","content":[{"text":"hello","type":"text"},{"name":"x","type":"tool_call"}]}]}` {
		t.Fatal("content", string(c.input), string(c.output))
	}
	if strings.Contains(string(tagged.Attributes), "hello") || attrsOf(t, tagged)["content"] != "not_captured" {
		t.Fatal("content leaked into attributes", string(tagged.Attributes))
	}
	wide := rowBySpan(rows, "0000000000000003")
	a := attrsOf(t, wide)
	extra, _ := a["extra"].(map[string]any)
	if _, leaked := extra["gen_ai.evaluation.explanation"]; leaked || extra["gen_ai.openai.request.service_tier"] != nil || strings.Contains(string(wide.Attributes), "4111") {
		t.Fatal("free text kept as an extra attribute", string(wide.Attributes))
	}
	if a["dropped_attributes"] != float64(52) || !corekit.ContainsString(issueCodes(t, wide), "attributes_dropped") || !strings.HasSuffix(extra["gen_ai.x"].(string), "…[truncated]") {
		t.Fatal("bounds", string(wide.Attributes))
	}
	emb := rowBySpan(rows, "0000000000000004")
	if emb.Subkind != appSubkindEmbedding || *emb.InputTokens != 8 || emb.OutputTokens != nil || emb.Tags["env"] != "prod" || attrsOf(t, emb)["prompt_id"] != "support-answer" || attrsOf(t, emb)["prompt_revision"] != float64(3) {
		t.Fatal("embedding", emb, string(emb.Attributes))
	}
	totals := computeAppTotals([]store.SpanRow{emb}, true)
	if *totals.InputTokens != 8 || totals.OutputTokens != nil || *totals.TotalTokens != 8 || totals.CostState != "unknown" {
		t.Fatalf("totals %+v", totals)
	}
}

func TestOTLPRejectsBadIDsTimesAndWindow(t *testing.T) {
	old := time.Now().AddDate(0, 0, -30).UnixNano()
	raw := `{"resourceSpans":[{"scopeSpans":[{"spans":[` +
		`{"traceId":"00000000000000000000000000000000","spanId":"0000000000000001","startTimeUnixNano":"1","endTimeUnixNano":"2","attributes":[` + strKV("gen_ai.operation.name", "chat") + `]},` +
		`{"traceId":"` + testTrace + `","spanId":"zz","startTimeUnixNano":"1","endTimeUnixNano":"2"},` +
		`{"traceId":"` + testTrace + `","spanId":"0000000000000002","startTimeUnixNano":"5","endTimeUnixNano":"2"},` +
		`{"traceId":"` + testTrace + `","spanId":"0000000000000003","startTimeUnixNano":"` + tItoa(old) + `","endTimeUnixNano":"` + tItoa(old+1) + `"}` +
		`]}]}]}`
	res, err := decodeOTLPJSON([]byte(raw), newOTLPDecoder(1000))
	if err != nil {
		t.Fatal(err)
	}
	_, rejected := testIngest().candidates(res)
	if rejected["invalid_id"] != 2 || rejected["invalid_time"] != 1 || rejected["out_of_window"] != 1 {
		t.Fatal(rejected)
	}
	if !strings.Contains(rejected.message(), "2 invalid_id") {
		t.Fatal(rejected.message())
	}
}

func TestOTLPExceptionEventKeepsTypeOnly(t *testing.T) {
	sp := &otlpIngestSpan{start: 10, events: []otlpEvent{{name: "exception", time: 11, attrs: []otlpKV{{key: "exception.type", value: otlpAny{kind: 's', str: "ValueError"}}, {key: "exception.message", value: otlpAny{kind: 's', str: "card 4111 rejected"}}}}}}
	b := string(otlpEvents(sp))
	if !strings.Contains(b, `"type":"ValueError"`) || strings.Contains(b, "4111") {
		t.Fatal(b)
	}
	if math.MaxInt64 < 0 {
		t.Fatal()
	}
}

// TestOTLPDecodeBoundsAWideBody: a small body cannot expand into a large
// heap. Spans past the bound and values past the budget stop the decode
// before they are built.
func TestOTLPDecodeBoundsAWideBody(t *testing.T) {
	// 200,000 empty spans in 400 KB of protobuf.
	scope := bytes.Repeat([]byte{0x12, 0x00}, 200000)
	body := pbEnc{}.bytes(1, pbEnc{}.bytes(2, scope))
	if _, err := decodeOTLPProtobuf(body, newOTLPDecoder(1000)); !errors.Is(err, errOTLPTooManySpans) {
		t.Fatal("protobuf spans past the bound:", err)
	}
	// One span whose attribute is an array of 100,000 empty values.
	arr := bytes.Repeat([]byte{0x0a, 0x00}, 100000)
	attr := pbEnc{}.str(1, "k").bytes(2, pbEnc{}.bytes(5, arr))
	sp := pbEnc{}.bytes(9, attr)
	body = pbEnc{}.bytes(1, pbEnc{}.bytes(2, pbEnc{}.bytes(2, sp)))
	res, err := decodeOTLPProtobuf(body, newOTLPDecoder(1000))
	if err != nil || len(res[0].scopes[0].spans[0].attrs[0].value.list) != otlpMaxListItems {
		t.Fatal("an array is capped while decoding:", err)
	}
	// JSON: empty spans past the bound, and nested values past the budget.
	if _, err := decodeOTLPJSON([]byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[`+strings.Repeat(`{},`, 5000)+`{}]}]}]}`), newOTLPDecoder(1000)); !errors.Is(err, errOTLPTooManySpans) {
		t.Fatal("json spans past the bound:", err)
	}
	values := strings.Repeat(`{"stringValue":"x"},`, 300000)
	doc := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"attributes":[{"key":"k","value":{"arrayValue":{"values":[` + values + `{}]}}}]}]}]}]}`
	if _, err := decodeOTLPJSON([]byte(doc), newOTLPDecoder(1)); !errors.Is(err, errOTLPTooComplex) {
		t.Fatal("json values past the budget:", err)
	}
	if _, err := decodeOTLPJSON([]byte(`{"resourceSpans":[]} {}`), newOTLPDecoder(1)); err == nil {
		t.Fatal("trailing data accepted")
	}
}

// TestOTLPConnectorArrivingAfterItsChildren: an exporter sends a span after
// its children, alone: a stored child keeps it as a connector.
func TestOTLPConnectorArrivingAfterItsChildren(t *testing.T) {
	in := testIngest()
	cands, _ := in.candidates(jsonUpload(t, tjSpan("00000000000000d1", "", strKV("http.request.method", "POST"))))
	rows, _, dropped := in.rows(cands, map[string]map[string]bool{}, map[string]map[string]bool{testTrace: {"00000000000000d1": true}})
	if len(rows) != 1 || rows[0].Subkind != appSubkindConnector || dropped != 0 {
		t.Fatal("a parent of a stored span was not kept", len(rows), dropped)
	}
}

// TestOTLPCostEstimateStaysOutOfTheColumns: a priced model span carries the
// estimate as its cost with its source; a missing output count is never
// priced as zero.
func TestOTLPCostEstimateStaysOutOfTheColumns(t *testing.T) {
	c := &config.Config{}
	prices := map[string]resolvedPrice{priceKey("openai-main", "gpt-4o-mini"): {ProviderID: "openai-main", ModelID: "gpt-4o-mini", Status: "available", InputPerMillion: "0.15", OutputPerMillion: "0.6"}}
	in, out := int64(120), int64(30)
	s := &Server{}
	row := store.SpanRow{Kind: store.SpanKindApp, Subkind: corekit.AppSubkindLLM, Model: "gpt-4o-mini", InputTokens: &in, OutputTokens: &out, Attributes: json.RawMessage(`{"source":"otlp"}`), CostState: "none"}
	s.estimateAppSpanCost(c, prices, &row)
	a := attrsOf(t, row)
	if row.CostState != "known" || row.CostUSD == nil || *row.CostUSD != "0.000036" || a["estimated_cost_usd"] != "0.000036" || a["cost_source"] != "price_book_estimate" || a["cost_counted"] != "span" {
		t.Fatal("estimate", row.CostState, string(row.Attributes))
	}
	partial := store.SpanRow{Kind: store.SpanKindApp, Subkind: corekit.AppSubkindLLM, Model: "gpt-4o-mini", InputTokens: &in, Attributes: json.RawMessage(`{"source":"otlp"}`)}
	s.estimateAppSpanCost(c, prices, &partial)
	if a := attrsOf(t, partial); a["estimated_cost_usd"] != nil || a["cost_source"] != "unknown" {
		t.Fatal("a missing output count was priced", string(partial.Attributes))
	}
	totals := computeAppTotals([]store.SpanRow{row}, true)
	if totals.CostUSD == nil || *totals.CostUSD != "0.000036" || totals.CostState != "known" {
		t.Fatalf("totals %+v", totals)
	}
}

func TestOTLPTextCostUsesLongContext(t *testing.T) {
	for _, tc := range []struct {
		name, raw, total string
		input            int64
	}{
		{"at", `{"input_cost_per_token_above_100k_tokens":5e-7,"output_cost_per_token_above_100k_tokens":2.5e-6}`, "0.01005", 100_000},
		{"above", `{"input_cost_per_token_above_100k_tokens":5e-7,"output_cost_per_token_above_100k_tokens":2.5e-6}`, "0.0502505", 100_001},
		{"incomplete", `{"input_cost_per_token_above_100k_tokens":5e-7}`, "", 100_001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prices := map[string]resolvedPrice{
				priceKey("a", "model"): {ModelID: "model", Status: "available", Source: "cost_map", InputPerMillion: "0.1", OutputPerMillion: "0.5", PublishedPricing: json.RawMessage(tc.raw)},
				priceKey("b", "model"): {ModelID: "model", Status: "available", InputPerMillion: "0.1", OutputPerMillion: "0.5"},
			}
			output := int64(100)
			row := store.SpanRow{Model: "model", InputTokens: &tc.input, OutputTokens: &output, Attributes: json.RawMessage(`{}`)}
			(&Server{}).estimateAppSpanCost(&config.Config{}, prices, &row)
			if tc.total == "" {
				if row.CostState != "unknown" || row.CostUSD != nil {
					t.Fatal("unpriced tier was estimated", string(row.Attributes))
				}
			} else if row.CostState != "known" || row.CostUSD == nil || *row.CostUSD != tc.total {
				t.Fatal("incorrect estimate", string(row.Attributes))
			}
		})
	}
}

// TestOTLPAppCostCountsOnlyWhenTheGatewayDidNotServe: an application
// model span's cost enters the trace totals only when no gateway request
// span served its call; when one did, the ledger's cost is counted and a
// declared cost that disagrees loses.
func TestOTLPAppCostCountsOnlyWhenTheGatewayDidNotServe(t *testing.T) {
	c := &config.Config{}
	s := &Server{}
	in, out := int64(10), int64(5)
	appSpan := func(id, declared string) store.SpanRow {
		attrs := `{"source":"otlp"}`
		if declared != "" {
			attrs = `{"source":"otlp","declared_cost_usd":"` + declared + `"}`
		}
		r := store.SpanRow{TeamID: "t", TraceID: testTrace, SpanID: id, Kind: store.SpanKindApp, Subkind: corekit.AppSubkindLLM, Origin: "app", Status: "ok", InputTokens: &in, OutputTokens: &out, Attributes: json.RawMessage(attrs), StartedAt: time.Now()}
		s.estimateAppSpanCost(c, nil, &r)
		return r
	}
	// Not served: the declared cost is the span's and the trace's.
	alone := appSpan("00000000000000c1", "0.5")
	if alone.CostState != "known" || *alone.CostUSD != "0.5" || attrsOf(t, alone)["cost_source"] != "declared" {
		t.Fatal("declared", string(alone.Attributes))
	}
	sum := store.SummarizeTraceDeltas([]store.SpanRow{alone})
	if len(sum) != 1 || sum[0].CostUSD == nil || *sum[0].CostUSD != "0.5" || sum[0].LLMCalls != 1 {
		t.Fatalf("unserved app span not in the total: %+v", sum)
	}
	// Served, in the same batch: the ledger's 0.001 is counted, not 0.5.
	ledger := "0.001"
	served := appSpan("00000000000000c2", "0.5")
	req := store.SpanRow{TeamID: "t", TraceID: testTrace, SpanID: "a0000000000000c2", ParentSpanID: "00000000000000c2", Kind: store.SpanKindRequest, Origin: "app", Status: "ok", CostState: "known", CostUSD: &ledger, StartedAt: time.Now()}
	sum = store.SummarizeTraceDeltas([]store.SpanRow{served, req})
	if *sum[0].CostUSD != "0.001" {
		t.Fatalf("served call counted twice or the declared cost won: %s", *sum[0].CostUSD)
	}
	// Served, the request stored earlier: marked at ingest, shows both.
	markServedByGateway(&served, req)
	a := attrsOf(t, served)
	if a["cost_counted"] != "ledger" || a["ledger_cost_usd"] != "0.001" || a["declared_cost_usd"] != "0.5" || served.CostUSD != nil || served.CostState != "none" {
		t.Fatal("served span", string(served.Attributes), served.CostState)
	}
	if sum = store.SummarizeTraceDeltas([]store.SpanRow{served}); sum[0].CostUSD != nil {
		t.Fatalf("a served span added to the total: %s", *sum[0].CostUSD)
	}
	// Served through the agent's HTTP call (a connector between the model
	// span and the gateway's request): counted once.
	via := appSpan("00000000000000c3", "0.5")
	conn := store.SpanRow{TeamID: "t", TraceID: testTrace, SpanID: "00000000000000d3", ParentSpanID: "00000000000000c3", Kind: store.SpanKindApp, Subkind: appSubkindConnector, Origin: "app", Status: "ok", CostState: "none", StartedAt: time.Now()}
	req3 := store.SpanRow{TeamID: "t", TraceID: testTrace, SpanID: "a0000000000000c3", ParentSpanID: "00000000000000d3", Kind: store.SpanKindRequest, Origin: "app", Status: "ok", CostState: "known", CostUSD: &ledger, StartedAt: time.Now()}
	if sum = store.SummarizeTraceDeltas([]store.SpanRow{via, conn, req3}); *sum[0].CostUSD != "0.001" {
		t.Fatalf("a call served through a connector counted twice: %s", *sum[0].CostUSD)
	}
	if tot := computeAppTotals([]store.SpanRow{via, conn, req3}, true); tot.ServedByGateway != 1 || tot.ModelSpans != 0 {
		t.Fatalf("app totals through a connector: %+v", tot)
	}
	// Another team's request span never serves this team's span.
	other := req3
	other.TeamID = "u"
	if tot := computeAppTotals([]store.SpanRow{via, conn, other}, true); tot.ServedByGateway != 0 {
		t.Fatal("another team's request served the span")
	}
}

// TestOTLPOtherDialectsTypeAndTag: another dialect's observation or span
// kind types the span by value, and its tags (an array, or a JSON string)
// are read (bench rule).
func TestOTLPOtherDialectsTypeAndTag(t *testing.T) {
	rows, _, _, _ := mapUpload(t, testIngest(), jsonUpload(t,
		tjSpan("00000000000000e7", "", strKV("acme.observation.type", "generation")+","+strKV("acme.trace.tags", `["vip","beta"]`)),
		tjSpan("00000000000000e8", "", strKV("loop.span.kind", "tool")),
		tjSpan("00000000000000e9", "", strKV("acme.observation.type", "mystery"))))
	gen := rowBySpan(rows, "00000000000000e7")
	if gen.Subkind != corekit.AppSubkindLLM || gen.Tags["vip"] != "true" || gen.Tags["beta"] != "true" || corekit.ContainsString(issueCodes(t, gen), "unsupported_dialect") {
		t.Fatal("generation", gen.Subkind, gen.Tags, issueCodes(t, gen))
	}
	if rowBySpan(rows, "00000000000000e8").Subkind != appSubkindTool {
		t.Fatal("span kind tool")
	}
	if m := rowBySpan(rows, "00000000000000e9"); m.Subkind != appSubkindUntyped || !corekit.ContainsString(issueCodes(t, m), "unsupported_dialect") {
		t.Fatal("unknown value", m.Subkind)
	}
}

// TestOTLPAppSentViewMasksAndKeepsRaw: the received view keeps the
// attributes as sent beside the normalized messages; the sent view a judge
// reads is masked, its answer too.
func TestOTLPAppSentViewMasksAndKeepsRaw(t *testing.T) {
	raw := keepRaw(nil, "gen_ai.input.messages", otlpAny{kind: 's', str: `[{"role":"user","parts":[{"type":"text","content":"hi a@b.io"}]}]`})
	doc := withRaw(textMessages("user", "hi a@b.io"), raw)
	if !strings.Contains(string(doc), `"raw":{"gen_ai.input.messages":[{"role":"user","parts"`) {
		t.Fatal("raw not kept", string(doc))
	}
	guards := []config.Guardrail{{ID: "m", Mode: "mask", Detectors: []string{"email"}}}
	sent := appSentView(guards, doc, textMessages("assistant", "mailed a@b.io"))
	if strings.Contains(string(sent), "a@b.io") || !strings.Contains(string(sent), `"answer":"mailed [REDACTED:email]"`) {
		t.Fatal("sent view", string(sent))
	}
	out, err := sentViewOf(contentPlain{Sent: &contentSide{Format: "body", Body: string(sent), Dialect: "chat"}, Response: &contentSide{Format: "body", Body: `{"messages":[]}`}}, "app_span")
	if err != nil || out.Output != "mailed [REDACTED:email]" || strings.Contains(string(out.Input), "a@b.io") {
		t.Fatal("judge view", err, out.Output, string(out.Input))
	}
	// A text part beside an image is masked too.
	blocks := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"card for a@b.io"},{"type":"image"}]}]}`)
	if v := appSentView(guards, blocks, textMessages("assistant", "ok")); v == nil || strings.Contains(string(v), "a@b.io") || !strings.Contains(string(v), `"type":"image"`) {
		t.Fatal("blocks", string(v))
	}
	if appSentView(guards, doc, textMessages("assistant", "")) != nil {
		t.Fatal("a span with no answer text is judgeable")
	}
}

// TestOTLPClientCallUnderGenAIIsKept: the HTTP call an agent makes is kept
// as a connector, so a gateway request stored after the upload hangs off a
// span the trace has; a client call outside any GenAI span is not.
func TestOTLPClientCallUnderGenAIIsKept(t *testing.T) {
	client := func(span, parent string) string {
		return strings.Replace(tjSpan(span, parent, strKV("http.request.method", "POST")), `"name":`, `"kind":3,"name":`, 1)
	}
	rows, _, _, dropped := mapUpload(t, testIngest(), jsonUpload(t,
		tjSpan("00000000000000c1", "", strKV("gen_ai.operation.name", "invoke_agent")),
		client("00000000000000c2", "00000000000000c1"),
		client("00000000000000c3", "")))
	if c := rowBySpan(rows, "00000000000000c2"); c.Subkind != appSubkindConnector {
		t.Fatal("the agent's HTTP call was dropped", c.Subkind)
	}
	if rowBySpan(rows, "00000000000000c3").SpanID != "" || dropped != 1 {
		t.Fatal("a client call outside GenAI was kept", dropped)
	}
}

// FuzzOTLPUploadDecompression sends arbitrary bytes to the upload reader as
// they are, gzip-compressed, or labelled gzip without being so, in either
// media type, under a byte bound. The reader never panics, refuses with
// 400, 413 or 415 only, and never accepts more than the bound once
// decompressed: a body that expands past it is 413, however small it was
// on the wire.
func FuzzOTLPUploadDecompression(f *testing.F) {
	start := uint64(time.Now().Add(-time.Minute).UnixNano())
	pb := otlpProtobuf("shop", agentSpans(start))
	js := `{"resourceSpans":[{"resource":{},"scopeSpans":[{"spans":[{"traceId":"` + testTrace + `","spanId":"` + testChat + `","name":"chat"}]}]}]}`
	for encoding := range uint8(3) {
		f.Add(pb, encoding, true, uint16(4096))
		f.Add([]byte(js), encoding, false, uint16(4096))
	}
	f.Add(bytes.Repeat([]byte{0}, 9000), uint8(1), true, uint16(512))
	f.Fuzz(func(t *testing.T, data []byte, encoding uint8, protobuf bool, bound uint16) {
		limit := int64(bound%8192) + 1
		body, header := data, ""
		switch encoding % 3 {
		case 1:
			var z bytes.Buffer
			zw := gzip.NewWriter(&z)
			_, _ = zw.Write(data)
			_ = zw.Close()
			body, header = z.Bytes(), "gzip"
		case 2:
			header = "gzip"
		}
		r := httptest.NewRequest("POST", "/v1/traces", bytes.NewReader(body))
		r.Header.Set("Content-Type", map[bool]string{true: "application/x-protobuf", false: "application/json"}[protobuf])
		r.Header.Set("Content-Encoding", header)
		w := httptest.NewRecorder()
		res, _, ok := otlpBody(w, r, limit, 100)
		if !ok {
			if w.Code != 400 && w.Code != 413 && w.Code != 415 {
				t.Fatalf("refused with %d", w.Code)
			}
			if encoding%3 != 2 && int64(len(data)) > limit && w.Code != 413 {
				t.Fatalf("%d bytes expanding to %d past the bound %d refused with %d, want 413", len(body), len(data), limit, w.Code)
			}
			return
		}
		if encoding%3 != 2 && int64(len(data)) > limit {
			t.Fatalf("accepted %d bytes past the bound %d", len(data), limit)
		}
		spans := 0
		for _, resource := range res {
			for _, scope := range resource.scopes {
				spans += len(scope.spans)
			}
		}
		if spans > 100 {
			t.Fatalf("accepted %d spans past the bound 100", spans)
		}
	})
}

// FuzzAgentTranscriptUpload drives the agent transcript ingest's input stage
// (read, gzip, JSON, span bound) and the row builder with arbitrary bytes,
// plain, gzip-compressed or falsely labelled gzip. The reader refuses only
// with 400 or 413, answers 413 to anything past the bound once
// decompressed, never accepts more spans than allowed, and every row built
// from an accepted upload belongs to the uploading team and organization.
func FuzzAgentTranscriptUpload(f *testing.F) {
	at := time.Now().Add(-time.Minute).UnixNano()
	span := func(id, parent, op string) string {
		p := ""
		if parent != "" {
			p = `"parentSpanId":"` + parent + `",`
		}
		return `{"traceId":"aaaabbbbccccddddeeeeffff00001111","spanId":"` + id + `",` + p + `"name":"x","kind":1,"startTimeUnixNano":"` + tItoa(at) + `","endTimeUnixNano":"` + tItoa(at+1e9) +
			`","attributes":[{"key":"gen_ai.operation.name","value":{"stringValue":"` + op + `"}},{"key":"gen_ai.conversation.id","value":{"stringValue":"c-1"}},{"key":"gen_ai.agent.name","value":{"stringValue":"claude-code"}},{"key":"gen_ai.usage.input_tokens","value":{"intValue":"20"}}],"status":{"code":1}}`
	}
	transcript := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"claude-code"}}]},"scopeSpans":[{"scope":{"name":"plugin"},"spans":[` +
		span("1111111111111111", "", "invoke_agent") + "," + span("2222222222222222", "1111111111111111", "chat") + "," + span("3333333333333333", "1111111111111111", "execute_tool") + `]}]}]}`
	for encoding := range uint8(3) {
		f.Add([]byte(transcript), encoding, uint16(8192), uint8(10))
	}
	f.Add([]byte(`{"resourceSpans":[]}`), uint8(0), uint16(64), uint8(0))
	f.Add(bytes.Repeat([]byte(" "), 9000), uint8(1), uint16(512), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, encoding uint8, bound uint16, spans uint8) {
		limit, maxSpans := int64(bound%16384)+1, int(spans%32)
		body, header := data, ""
		switch encoding % 3 {
		case 1:
			var z bytes.Buffer
			zw := gzip.NewWriter(&z)
			_, _ = zw.Write(data)
			_ = zw.Close()
			body, header = z.Bytes(), "gzip"
		case 2:
			header = "gzip"
		}
		r := httptest.NewRequest("POST", "/v1/traces", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Content-Encoding", header)
		w := httptest.NewRecorder()
		payload, total, ok := transcriptPayload(w, r, limit, maxSpans)
		if !ok {
			if w.Code != 400 && w.Code != 413 {
				t.Fatalf("refused with %d", w.Code)
			}
			if encoding%3 != 2 && int64(len(data)) > limit && w.Code != 413 {
				t.Fatalf("%d bytes expanding to %d past the bound %d refused with %d, want 413", len(body), len(data), limit, w.Code)
			}
			return
		}
		if encoding%3 != 2 && int64(len(data)) > limit {
			t.Fatalf("accepted %d bytes past the bound %d", len(data), limit)
		}
		if total > maxSpans {
			t.Fatalf("accepted %d spans past the bound %d", total, maxSpans)
		}
		now := time.Now().UTC()
		rows, _, _, _ := buildTranscriptRows(payload, []byte("transcript-test-key-of-32-bytes!"), agentScope{organization: "org-a", team: "team-a", keyID: "k1"}, "app", now.AddDate(0, 0, -14), now.Add(5*time.Minute))
		for _, row := range rows {
			if row.TeamID != "team-a" || row.OrganizationID != "org-a" {
				t.Fatalf("a row of team %q, organization %q", row.TeamID, row.OrganizationID)
			}
		}
	})
}
