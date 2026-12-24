package gateway

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The upstream answers below are the shapes the Gemini API returned on
// 2026-11-25 for a six-page PDF (gemini-4-hydrogen and
// gemini-3.5-flash-lite): page images under the IMAGE modality, 1,040
// tokens for two pages at the default resolution and 532 at low.

const (
	fileAPIRef = "https://generativelanguage.googleapis.com/v1beta/files/abc123"
	fileV1Ref  = "https://generativelanguage.googleapis.com/v1/files/abc123"
)

var filePDF = base64.StdEncoding.EncodeToString([]byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n"))

// fileLab is a gateway with one Gemini target that records the bodies it
// was sent and answers like a sliced document request.
type fileLab struct {
	s    *Server
	c    *config.Config
	mu   sync.Mutex
	sent []map[string]any
	uris []string
}

func newFileLab(t *testing.T) *fileLab {
	t.Helper()
	lab := &fileLab{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		lab.mu.Lock()
		lab.sent, lab.uris = append(lab.sent, body), append(lab.uris, r.URL.RequestURI())
		lab.mu.Unlock()
		answer := `{"candidates":[{"content":{"role":"model","parts":[{"text":"CHARLIE, DELTA"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":1053,"candidatesTokenCount":5,"totalTokenCount":1058,"promptTokensDetails":[{"modality":"TEXT","tokenCount":13},{"modality":"IMAGE","tokenCount":1040}],"serviceTier":"standard"},"modelVersion":"gemini-3.5-flash-lite","responseId":"r"}`
		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+answer+"\r\n\r\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(upstream.Close)
	lab.s = fixture(t)
	lab.c = lab.s.config.Load()
	lab.c.Providers = append(lab.c.Providers, config.Provider{ID: "g", Protocol: "gemini", BaseURL: upstream.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
	lab.c.Models[0].Targets = []config.Target{{Provider: "g", Model: "gemini-3.5-flash-lite"}}
	addTestTextPrices(lab.c, "g", "gemini-3.5-flash-lite")
	return lab
}

func (l *fileLab) post(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

// parts are the user parts of the last body the provider received.
func (l *fileLab) parts(t *testing.T) []any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.sent) == 0 {
		t.Fatal("the provider was not called")
	}
	contents, _ := l.sent[len(l.sent)-1]["contents"].([]any)
	last, _ := contents[len(contents)-1].(map[string]any)
	parts, _ := last["parts"].([]any)
	return parts
}

func (l *fileLab) calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sent)
}

func chatFile(file string) string {
	return `{"model":"public","messages":[{"role":"user","content":[{"type":"text","text":"List the markers."},{"type":"file","file":` + file + `}]}]}`
}

func wantJSON(t *testing.T, name string, got any, want string) {
	t.Helper()
	var expected any
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("%s: bad expectation: %v", name, err)
	}
	if !reflect.DeepEqual(got, expected) {
		encoded, _ := json.Marshal(got)
		t.Fatalf("%s:\n got %s\nwant %s", name, encoded, want)
	}
}

// The six cases of the acceptance table, through the translated chat
// route, with the exact part the provider receives.
func TestFileInputsTranslatedChat(t *testing.T) {
	lab := newFileLab(t)
	// Flag off: the refusal before this change, with no provider call.
	if w := lab.post("/v1/chat/completions", chatFile(`{"file_id":"`+fileAPIRef+`","format":"application/pdf"}`)); w.Code != 422 || !strings.Contains(w.Body.String(), `content part \"file\" is not supported`) || lab.calls() != 0 {
		t.Fatalf("flag off: %d %s (calls %d)", w.Code, w.Body.String(), lab.calls())
	}
	lab.c.Features["gemini_file_inputs"] = true
	// A reference is refused until the operator approves its prefix.
	if w := lab.post("/v1/chat/completions", chatFile(`{"file_id":"`+fileAPIRef+`","format":"application/pdf"}`)); w.Code != 422 || !strings.Contains(w.Body.String(), "file_inputs.reference_prefixes") || lab.calls() != 0 {
		t.Fatalf("unapproved reference: %d %s", w.Code, w.Body.String())
	}
	lab.c.FileInputs.ReferencePrefixes = []string{config.GeminiFilePrefixes[0], "gs://docs/reports/"}
	if err := lab.c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, file, want string }{
		{"whole pdf", `{"file_id":"` + fileAPIRef + `","format":"application/pdf"}`,
			`{"fileData":{"fileUri":"` + fileAPIRef + `","mimeType":"application/pdf"}}`},
		{"pages 3-4", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":3,"end_page":4}}`,
			`{"fileData":{"fileUri":"` + fileAPIRef + `","mimeType":"application/pdf"},"documentMetadata":{"startPage":3,"endPage":4}}`},
		{"sheet 2", `{"file_id":"gs://docs/reports/q3.xlsx","spreadsheet_metadata":{"sheet_index":2,"visible_cells":"A1:H50","content_layers":["data","visual"]},"resolution":"high"}`,
			`{"fileData":{"fileUri":"gs://docs/reports/q3.xlsx","mimeType":"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},"spreadsheetMetadata":{"sheetIndex":2,"visibleCells":"A1:H50","contentLayers":["DATA","VISUAL"]},"mediaResolution":{"level":"MEDIA_RESOLUTION_HIGH"}}`},
		{"v1 uri", `{"file_id":"` + fileV1Ref + `","format":"application/pdf","document_metadata":{"end_page":2,"content_layers":["PAGE_TEXT"]},"resolution":"low"}`,
			`{"fileData":{"fileUri":"` + fileV1Ref + `","mimeType":"application/pdf"},"documentMetadata":{"endPage":2,"contentLayers":["PAGE_TEXT"]},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}}`},
		{"inline", `{"file_data":"data:application/pdf;base64,` + filePDF + `","filename":"a.pdf","document_metadata":{"start_page":1,"end_page":1}}`,
			`{"inlineData":{"mimeType":"application/pdf","data":"` + filePDF + `"},"documentMetadata":{"startPage":1,"endPage":1}}`},
		{"video", `{"file_id":"gs://docs/reports/demo.mp4","video_metadata":{"start_offset":"10s","end_offset":"40s","fps":0.5}}`,
			`{"fileData":{"fileUri":"gs://docs/reports/demo.mp4","mimeType":"video/mp4"},"videoMetadata":{"startOffset":"10s","endOffset":"40s","fps":0.5}}`},
	} {
		before := lab.calls()
		w := lab.post("/v1/chat/completions", chatFile(tc.file))
		if w.Code != 200 || lab.calls() != before+1 {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
		parts := lab.parts(t)
		if len(parts) != 2 {
			t.Fatalf("%s: parts %v", tc.name, parts)
		}
		wantJSON(t, tc.name, parts[1], tc.want)
	}
	// Streamed: the same part, on the streaming method.
	body := strings.Replace(chatFile(`{"file_id":"`+fileAPIRef+`","format":"application/pdf","document_metadata":{"start_page":3,"end_page":4}}`), `{"model"`, `{"stream":true,"model"`, 1)
	if w := lab.post("/v1/chat/completions", body); w.Code != 200 || !strings.Contains(w.Body.String(), "CHARLIE, DELTA") {
		t.Fatalf("stream: %d %s", w.Code, w.Body.String())
	}
	wantJSON(t, "stream", lab.parts(t)[1], `{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"},"documentMetadata":{"startPage":3,"endPage":4}}`)
	if uri := lab.uris[len(lab.uris)-1]; !strings.Contains(uri, ":streamGenerateContent") {
		t.Fatalf("stream went to %s", uri)
	}
	// A file in a tool result becomes parts of the function response.
	tool := `{"model":"public","messages":[{"role":"user","content":"Fetch the report."},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"fetch_report","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":[{"type":"text","text":"attached"},{"type":"file","file":{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":5,"end_page":5},"resolution":"low"}}]}]}`
	if w := lab.post("/v1/chat/completions", tool); w.Code != 200 {
		t.Fatalf("tool result: %d %s", w.Code, w.Body.String())
	}
	wantJSON(t, "tool result", lab.parts(t)[0], `{"functionResponse":{"name":"fetch_report","response":{"content":"attached"},"parts":[{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"},"documentMetadata":{"startPage":5,"endPage":5},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}}]}}`)
	// Responses, through the canonical chat format.
	responses := `{"model":"public","input":[{"role":"user","content":[{"type":"input_text","text":"List the markers."},{"type":"input_file","file_url":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":3,"end_page":4}}]}]}`
	lab.c.Features["openai_responses"] = true
	lab.c.Models[0].Capabilities = []string{"responses"}
	if w := lab.post("/v1/responses", responses); w.Code != 200 {
		t.Fatalf("responses: %d %s", w.Code, w.Body.String())
	}
	wantJSON(t, "responses", lab.parts(t)[1], `{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"},"documentMetadata":{"startPage":3,"endPage":4}}`)
}

// Every refusal happens before any provider call and names the field.
func TestFileInputsRefusals(t *testing.T) {
	lab := newFileLab(t)
	lab.c.Features["gemini_file_inputs"] = true
	lab.c.FileInputs.ReferencePrefixes = []string{config.GeminiFilePrefixes[0], "gs://docs/reports/"}
	for _, tc := range []struct{ name, file, fragment string }{
		{"two sources", `{"file_id":"` + fileAPIRef + `","file_data":"` + filePDF + `","format":"application/pdf"}`, "exactly one of"},
		{"plain id", `{"file_id":"file-abc123"}`, "gs:// object or a Files API URI"},
		{"other host", `{"file_id":"https://example.com/v1beta/files/abc","format":"application/pdf"}`, "gs:// object or a Files API URI"},
		{"files path", `{"file_id":"` + fileAPIRef + `/../x","format":"application/pdf"}`, "names one file"},
		{"query", `{"file_id":"` + fileAPIRef + `?alt=media","format":"application/pdf"}`, "gs:// object or a Files API URI"},
		{"other bucket", `{"file_id":"gs://other/a.pdf"}`, "operator-approved prefix"},
		{"climbs out", `{"file_id":"gs://docs/reports/../secret/a.pdf"}`, ".. segments"},
		{"untyped storage", `{"file_id":"gs://docs/reports/blob"}`, "needs format"},
		{"zero page", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":0}}`, "start_page"},
		{"reversed range", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":5,"end_page":4}}`, "end_page"},
		{"layer", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"content_layers":["data"]}}`, "page_image and page_text"},
		{"wrong kind", `{"file_id":"gs://docs/reports/q3.xlsx","document_metadata":{"start_page":1}}`, "document_metadata applies to"},
		{"sheet on pdf", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","spreadsheet_metadata":{"sheet_index":1}}`, "spreadsheet_metadata applies to"},
		{"cells", `{"file_id":"gs://docs/reports/q3.xlsx","spreadsheet_metadata":{"visible_cells":"A1;DROP"}}`, "visible_cells"},
		{"resolution", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","resolution":"ultra"}`, "resolution must be"},
		{"ultra on pdf", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","resolution":"ultra_high"}`, "images only"},
		{"unknown member", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","pages":"3-4"}`, "a file part accepts"},
		{"unknown type", `{"file_data":"` + filePDF + `","format":"application/x-msdownload"}`, "not one Gemini reads"},
		{"not base64", `{"file_data":"data:application/pdf;base64,***"}`, "must be base64"},
	} {
		w := lab.post("/v1/chat/completions", chatFile(tc.file))
		if w.Code != 422 || !strings.Contains(w.Body.String(), tc.fragment) {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
	}
	if lab.calls() != 0 {
		t.Fatalf("a refused request reached the provider %d times", lab.calls())
	}
}

// Organizations share the provider project: a Files API URI is refused in
// either spelling and through either field, before the provider.
func TestFileInputsOrganizationIsolation(t *testing.T) {
	lab := newFileLab(t)
	lab.c.Features["gemini_file_inputs"] = true
	lab.c.FileInputs.ReferencePrefixes = []string{config.GeminiFilePrefixes[0]}
	if _, allowed, _ := fileReference(fileV1Ref, fileOptions{prefixes: lab.c.FileInputs.ReferencePrefixes}); !allowed {
		t.Fatal("a /v1/files/ URI must be allowed by the /v1beta/files/ prefix in single-tenant mode")
	}
	for _, uri := range []string{fileAPIRef, fileV1Ref} {
		ref, allowed, why := fileReference(uri, fileOptions{prefixes: lab.c.FileInputs.ReferencePrefixes, sharedProject: true})
		if !ref || allowed || !strings.Contains(why, "every organization shares") {
			t.Fatalf("%s with organizations: ref=%v allowed=%v %q", uri, ref, allowed, why)
		}
	}
	// The pre-dispatch rule of the tenant check keeps applying to file_id.
	for _, uri := range []string{fileAPIRef, fileV1Ref} {
		var messages struct {
			Messages json.RawMessage `json:"messages"`
		}
		_ = json.Unmarshal([]byte(chatFile(`{"file_id":"`+uri+`","format":"application/pdf"}`)), &messages)
		if !chatReadsProviderFile(messages.Messages) {
			t.Fatalf("%s: the tenant check no longer sees the file_id", uri)
		}
	}
	// A Responses file_url is not a file_id; the encoder refuses it.
	opts := fileOptions{enabled: true, sharedProject: true, prefixes: lab.c.FileInputs.ReferencePrefixes}
	if _, err := geminiFilePart(json.RawMessage(`{"file_url":"`+fileV1Ref+`","format":"application/pdf"}`), opts); err == nil || !strings.Contains(err.Error(), "every organization shares") {
		t.Fatalf("file_url with organizations: %v", err)
	}
	// A file search store is provider state too, in every spelling.
	for _, tools := range []string{`[{"fileSearch":{"fileSearchStoreNames":["fileSearchStores/other"]}}]`, `[{"file_search":{"file_search_store_names":["fileSearchStores/other"]}}]`, `[{"retrieval":{"vertexRagStore":{}}}]`, `[{"functionDeclarations":[]},{"fileSearch":{}}]`} {
		if !geminiReadsProviderState(map[string]json.RawMessage{"contents": json.RawMessage(`[{"parts":[{"text":"x"}]}]`), "tools": json.RawMessage(tools)}) {
			t.Fatalf("%s: a file search tool passed with organizations sharing the project", tools)
		}
	}
	if geminiReadsProviderState(map[string]json.RawMessage{"contents": json.RawMessage(`[{"parts":[{"text":"x"}]}]`), "tools": json.RawMessage(`[{"functionDeclarations":[{"name":"search_files"}]},{"googleSearch":{}}]`)}) {
		t.Fatal("function and search tools were taken for provider state")
	}
	if !geminiReadsProviderState(map[string]json.RawMessage{"contents": json.RawMessage(`[{"parts":[{"fileData":{"fileUri":"` + fileV1Ref + `"},"documentMetadata":{"startPage":1}}]}]`)}) {
		t.Fatal("a sliced native fileData part with a /v1/files/ URI must stay refused in multi-tenant mode")
	}
}

// A target that is not Gemini has no slice: refuse names the field, drop
// sends the file whole and reports what it removed.
func TestFileSlicesOnOtherProviders(t *testing.T) {
	var sent []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sent = append(sent, string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	post := func() *httptest.ResponseRecorder {
		return chatJSON(s, chatFile(`{"file_data":"data:application/pdf;base64,`+filePDF+`","filename":"a.pdf","document_metadata":{"start_page":3,"end_page":4},"resolution":"low"}`))
	}
	// Flag off: the body is forwarded as it came, as before this change.
	if w := post(); w.Code != 200 || len(sent) != 1 || !strings.Contains(sent[0], "document_metadata") {
		t.Fatalf("flag off: %d %v", w.Code, sent)
	}
	c.Features["gemini_file_inputs"] = true
	if w := post(); w.Code != 422 || !strings.Contains(w.Body.String(), "file.document_metadata is not supported by this provider") || len(sent) != 1 {
		t.Fatalf("refuse: %d %s (calls %d)", w.Code, w.Body.String(), len(sent))
	}
	c.Features["request_parameter_policy"] = true
	c.Models[0].UnsupportedParameters = config.UnsupportedParametersDrop
	w := post()
	if w.Code != 200 || len(sent) != 2 {
		t.Fatalf("drop: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(sent[1], "document_metadata") || strings.Contains(sent[1], "resolution") || !strings.Contains(sent[1], filePDF) {
		t.Fatalf("drop sent %s", sent[1])
	}
	if got := w.Header().Get(droppedParametersHeader); got != "file.document_metadata,file.resolution" {
		t.Fatalf("dropped header %q", got)
	}
}

// models[].file_defaults applies where the request names nothing, never
// over what it names, on the translated and the native route.
func TestFileDefaults(t *testing.T) {
	lab := newFileLab(t)
	lab.c.Features["gemini_file_inputs"] = true
	lab.c.FileInputs.ReferencePrefixes = []string{config.GeminiFilePrefixes[0]}
	lab.c.Models[0].FileDefaults = &config.FileDefaults{Resolution: "low", StartPage: 1, EndPage: 10, DocumentLayers: []string{"page_image"}, SheetIndex: 1}
	if err := lab.c.Validate(); err != nil {
		t.Fatal(err)
	}
	whole := chatFile(`{"file_id":"` + fileAPIRef + `","format":"application/pdf"}`)
	// Flag off: configured, not applied.
	if w := lab.post("/v1/chat/completions", whole); w.Code != 200 || w.Header().Get(fileDefaultsHeader) != "" {
		t.Fatalf("flag off: %d %q", w.Code, w.Header().Get(fileDefaultsHeader))
	}
	wantJSON(t, "flag off", lab.parts(t)[1], `{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"}}`)
	lab.c.Features["gemini_file_defaults"] = true
	if w := lab.post("/v1/chat/completions", whole); w.Code != 200 {
		t.Fatalf("defaults: %d %s", w.Code, w.Body.String())
	}
	wantJSON(t, "defaults", lab.parts(t)[1], `{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"},"documentMetadata":{"startPage":1,"endPage":10,"contentLayers":["PAGE_IMAGE"]},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}}`)
	if w := lab.post("/v1/chat/completions", whole); w.Header().Get(fileDefaultsHeader) != "applied" {
		t.Fatalf("translated route: defaults header %q", w.Header().Get(fileDefaultsHeader))
	}
	// A default that changes the layer changes how the request is valued:
	// the valuation reads the body with the defaults in it.
	textDefault, applied := withChatFileDefaults(map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":[{"type":"file","file":{"file_data":"data:application/pdf;base64,` + filePDF + `"}}]}]`)}, &config.FileDefaults{DocumentLayers: []string{"page_text"}})
	encoded, _ := json.Marshal(textDefault)
	if _, media, _ := valuationChatFileProfile(encoded, false); applied != 1 || media.imageIn || !media.files {
		t.Fatalf("a text-layer default was valued as page images: %+v (applied %d)", media, applied)
	}
	// The request's own slice and resolution win.
	own := chatFile(`{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":30,"end_page":31},"resolution":"high"}`)
	if w := lab.post("/v1/chat/completions", own); w.Code != 200 {
		t.Fatalf("own slice: %d %s", w.Code, w.Body.String())
	}
	wantJSON(t, "own slice", lab.parts(t)[1], `{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"},"documentMetadata":{"startPage":30,"endPage":31},"mediaResolution":{"level":"MEDIA_RESOLUTION_HIGH"}}`)

	// Native GenerateContent: the same defaults, in the body that is sent.
	lab.c.Features["gemini_generate_content"] = true
	lab.c.Models[0].Capabilities = []string{"generate_content"}
	native := `{"contents":[{"role":"user","parts":[{"text":"List the markers."},{"fileData":{"fileUri":"` + fileAPIRef + `","mimeType":"application/pdf"}},{"inline_data":{"mime_type":"image/png","data":"AA=="}},{"fileData":{"fileUri":"` + fileAPIRef + `","mimeType":"application/pdf"},"documentMetadata":{"startPage":7}},{"inlineData":{"mimeType":"audio/wav","data":"AA=="}}]}],"generationConfig":{"maxOutputTokens":40}}`
	w := lab.post("/v1beta/models/public:generateContent", native)
	if w.Code != 200 || w.Header().Get(fileDefaultsHeader) != "applied" {
		t.Fatalf("native: %d %s header %q", w.Code, w.Body.String(), w.Header().Get(fileDefaultsHeader))
	}
	parts := lab.parts(t)
	wantJSON(t, "native text", parts[0], `{"text":"List the markers."}`)
	wantJSON(t, "native pdf", parts[1], `{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"},"documentMetadata":{"startPage":1,"endPage":10,"contentLayers":["PAGE_IMAGE"]},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}}`)
	wantJSON(t, "native image", parts[2], `{"inline_data":{"mime_type":"image/png","data":"AA=="},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}}`)
	wantJSON(t, "native own range", parts[3], `{"fileData":{"fileUri":"`+fileAPIRef+`","mimeType":"application/pdf"},"documentMetadata":{"startPage":7},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}}`)
	wantJSON(t, "native audio", parts[4], `{"inlineData":{"mimeType":"audio/wav","data":"AA=="}}`)
	// A request-wide resolution is the caller's choice for every part.
	global := `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}],"generationConfig":{"mediaResolution":"MEDIA_RESOLUTION_HIGH"}}`
	if w := lab.post("/v1beta/models/public:generateContent", global); w.Code != 200 || w.Header().Get(fileDefaultsHeader) != "" {
		t.Fatalf("global resolution: %d %q", w.Code, w.Header().Get(fileDefaultsHeader))
	}
	wantJSON(t, "global resolution", lab.parts(t)[0], `{"inlineData":{"mimeType":"image/png","data":"AA=="}}`)
	// Nothing to default: the client's bytes go on unchanged.
	plain := []byte(`{"contents":[{"parts":[{"text":"1e400 stays 1e400"}]}],"generationConfig":{"seed":12345678901234567890}}`)
	if out, n, untyped := withGeminiFileDefaults(plain, lab.c.Models[0].FileDefaults); n != 0 || untyped != 0 || string(out) != string(plain) {
		t.Fatalf("a body without files was rewritten: %s", out)
	}
	// A file without a declared type would escape the cost control.
	if w := lab.post("/v1beta/models/public:generateContent", `{"contents":[{"parts":[{"fileData":{"fileUri":"`+fileAPIRef+`"}}]}]}`); w.Code != 422 || !strings.Contains(w.Body.String(), "file_type_required") {
		t.Fatalf("untyped native file: %d %s", w.Code, w.Body.String())
	}
	lab.c.Models[0].Capabilities = nil
	if w := lab.post("/v1/chat/completions", chatFile(`{"file_id":"`+fileAPIRef+`"}`)); w.Code != 422 || !strings.Contains(w.Body.String(), "need the file's type") {
		t.Fatalf("untyped chat file: %d %s", w.Code, w.Body.String())
	}
	lab.c.Models[0].Capabilities = []string{"generate_content"}
	// A repeated member could hide a part from the rewrite.
	if w := lab.post("/v1beta/models/public:generateContent", `{"contents":[{"parts":[{"text":"a"}]}],"contents":[{"parts":[{"text":"b"}]}]}`); w.Code != 400 {
		t.Fatalf("repeated member: %d %s", w.Code, w.Body.String())
	}
}

func TestFileInputsConfigValidation(t *testing.T) {
	base := func() *config.Config {
		lab := newFileLab(t)
		return lab.c
	}
	for _, tc := range []struct {
		name   string
		mutate func(*config.Config)
		want   string
	}{
		{"page tokens low", func(c *config.Config) { c.FileInputs.PageTokens = 10 }, "file_inputs.page_tokens"},
		{"s3 prefix", func(c *config.Config) { c.FileInputs.ReferencePrefixes = []string{"s3://bucket/"} }, "file_inputs.reference_prefixes"},
		{"prefix without slash", func(c *config.Config) { c.FileInputs.ReferencePrefixes = []string{"gs://bucket"} }, "file_inputs.reference_prefixes"},
		{"other https", func(c *config.Config) { c.FileInputs.ReferencePrefixes = []string{"https://example.com/files/"} }, "file_inputs.reference_prefixes"},
		{"empty defaults", func(c *config.Config) { c.Models[0].FileDefaults = &config.FileDefaults{} }, "at least one default"},
		{"resolution", func(c *config.Config) { c.Models[0].FileDefaults = &config.FileDefaults{Resolution: "ultra_high"} }, "file_defaults.resolution"},
		{"range", func(c *config.Config) { c.Models[0].FileDefaults = &config.FileDefaults{StartPage: 5, EndPage: 2} }, "file_defaults.end_page"},
		{"layers", func(c *config.Config) {
			c.Models[0].FileDefaults = &config.FileDefaults{DocumentLayers: []string{"page_image", "page_image"}}
		}, "file_defaults.document_layers"},
		{"cells", func(c *config.Config) { c.Models[0].FileDefaults = &config.FileDefaults{VisibleCells: "1A"} }, "file_defaults.visible_cells"},
		{"sheet layers", func(c *config.Config) {
			c.Models[0].FileDefaults = &config.FileDefaults{SpreadsheetLayers: []string{"page_text"}}
		}, "file_defaults.spreadsheet_layers"},
	} {
		c := base()
		tc.mutate(c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	c := base()
	c.FileInputs = config.FileInputsConfig{PageTokens: 1120, ReferencePrefixes: []string{"gs://bucket/path/", config.GeminiFilePrefixes[1]}}
	c.Models[0].FileDefaults = &config.FileDefaults{Resolution: "medium", EndPage: 20, VisibleCells: "A1:G40", SpreadsheetLayers: []string{"data", "visual"}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.FileInputs.EffectivePageTokens() != 1120 || (config.FileInputsConfig{}).EffectivePageTokens() != config.DefaultFilePageTokens {
		t.Fatal("page token default")
	}
}

// A sliced file request is valued by modality, on both routes, from the
// usage the provider reported for the real calls.
func TestFileRequestsAreValuedByModality(t *testing.T) {
	rate := func() *store.RateSnapshot {
		return &store.RateSnapshot{ModelID: "gemini-3.5-flash-lite", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.3", OutputPerMillion: "2.5", ImageInputPerMillion: "0.3", AudioInputPerMillion: "1"}
	}
	usage := `{"promptTokenCount":1053,"candidatesTokenCount":5,"totalTokenCount":1058,"promptTokensDetails":[{"modality":"TEXT","tokenCount":13},{"modality":"IMAGE","tokenCount":1040}],"serviceTier":"standard"}`
	answer := `{"candidates":[{"content":{"parts":[{"text":"CHARLIE, DELTA"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":` + usage + `,"modelVersion":"gemini-3.5-flash-lite"}`
	sliced := `{"contents":[{"role":"user","parts":[{"text":"List."},{"fileData":{"fileUri":"` + fileAPIRef + `","mimeType":"application/pdf"},"documentMetadata":{"startPage":3,"endPage":4}}]}],"generationConfig":{"maxOutputTokens":40}}`
	for _, images := range []bool{true, false} {
		reason, media := valuationGeminiMediaProfile([]byte(sliced), images, true)
		if reason != "" || !media.files || media.fileImages != images || media.imageIn == images {
			t.Fatalf("images=%v: reason %q media %+v", images, reason, media)
		}
		state := &usageState{valuation: &valuationAttempt{rate: rate(), attempts: 1, profile: "generate_content", media: media, images: images && media.fileImages}}
		markValuationResponse(state, []byte(answer))
		r, why, tokens := state.valuationInputs()
		value := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: tokens}, r, why)
		if value.State != "known" || tokens == nil || tokens.Input != 1053 || tokens.Output != 5 {
			t.Fatalf("images=%v: %+v (%q) tokens %+v", images, value, why, tokens)
		}
		if want := int64(1040); !images && tokens.Media.InputImage != want || images && tokens.Media.InputImage != 0 {
			t.Fatalf("images=%v: image tokens %d", images, tokens.Media.InputImage)
		}
	}
	// Without gemini_file_inputs a file part stays outside the profile.
	if reason, media := valuationGeminiMediaProfile([]byte(sliced), true); reason == "" && media.asked() {
		t.Fatalf("flag off: a file part was valued: %+v", media)
	}
	// A missing page-image price requires an explicit modality estimate.
	unpriced := rate()
	unpriced.ImageInputPerMillion = ""
	_, media := valuationGeminiMediaProfile([]byte(sliced), false, true)
	state := &usageState{valuation: &valuationAttempt{rate: unpriced, attempts: 1, profile: "generate_content", media: media}}
	markValuationResponse(state, []byte(answer))
	r, why, tokens := state.valuationInputs()
	value := state.valuation.evaluate(store.UsageEvent{Status: 200, Tokens: tokens}, r, why)
	if value.State != "estimated" || value.AmountUSD == nil || value.Reason != "nearest_field_estimate" {
		t.Fatalf("page image valuation did not use a modality estimate: %+v", value)
	}
	// The text layer alone has nothing but text to prove.
	textOnly := strings.Replace(sliced, `"endPage":4`, `"endPage":4,"contentLayers":["PAGE_TEXT"]`, 1)
	if reason, media := valuationGeminiMediaProfile([]byte(textOnly), false, true); reason != "" || media.imageIn || !media.files {
		t.Fatalf("text layer: %q %+v", reason, media)
	}
	// An undeclared type stays unknown: it could be media counted as text.
	untyped := strings.Replace(sliced, `,"mimeType":"application/pdf"`, ``, 1)
	if reason := valuationRequestProfile("generate_content", []byte(untyped), true); reason != "non_text_or_stateful_profile" {
		t.Fatalf("untyped: %q", reason)
	}
	if reason, media := valuationGeminiMediaProfile([]byte(untyped), true, true); reason == "" && media.asked() {
		t.Fatalf("an untyped file left the unknown state: %+v", media)
	}
	// A file in a function response is read the same way.
	tool := `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"content":"x"},"parts":[{"fileData":{"fileUri":"` + fileAPIRef + `","mimeType":"audio/mpeg"}}]}}]}]}`
	if _, media := valuationGeminiMediaProfile([]byte(tool), true, true); !media.audioIn {
		t.Fatalf("tool result audio: %+v", media)
	}

	// The translated chat route: the canonical body is walked without its
	// file parts and the adapter's meter keeps the media split.
	chat := chatFile(`{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":3,"end_page":4}}`)
	for _, images := range []bool{true, false} {
		reason, media, rest := valuationChatFileProfile([]byte(chat), images)
		if reason != "" || !media.files || media.fileImages != images || media.imageIn == images || rest {
			t.Fatalf("chat images=%v: %q %+v rest=%v", images, reason, media, rest)
		}
		meter := geminiMeter{images: images && media.fileImages, media: true}
		meter.chunkFull([]byte(answer))
		proof := &providerMeter{}
		meter.prove(proof)
		v := &valuationAttempt{rate: rate(), attempts: 1, profile: "chat", media: media}
		v.useMeter(proof)
		value := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: v.tokens}, v.rate, v.reason)
		if value.State != "known" || v.tokens.Input != 1053 {
			t.Fatalf("chat images=%v: %+v (%q)", images, value, v.reason)
		}
	}
	// A budget measurement still refuses a media split.
	strict := geminiMeter{}
	strict.chunkFull([]byte(answer))
	proof := &providerMeter{}
	strict.prove(proof)
	if _, _, ok := proof.result(); ok {
		t.Fatal("the budget meter accepted image tokens without an approved ceiling")
	}
	// Audio by reference with no audio modality in the usage is unproven.
	audio := chatFile(`{"file_id":"` + fileAPIRef + `","format":"audio/mpeg"}`)
	_, media, _ = valuationChatFileProfile([]byte(audio), true)
	meter := geminiMeter{images: true, media: true}
	meter.chunkFull([]byte(answer))
	proof = &providerMeter{}
	meter.prove(proof)
	v := &valuationAttempt{rate: rate(), attempts: 1, profile: "chat", media: media}
	v.useMeter(proof)
	if v.reason != "media_usage_unreported" {
		t.Fatalf("audio without audio tokens: %q", v.reason)
	}
	// A file whose type nothing declares keeps the request unknown.
	if reason, _, _ := valuationChatFileProfile([]byte(chatFile(`{"file_id":"`+fileAPIRef+`"}`)), true); reason != "non_text_or_stateful_profile" {
		t.Fatalf("untyped chat file: %q", reason)
	}
}

// Under a budget only an inline PDF with a closed image-only page range is
// bounded: each page is reserved like an image.
func TestFilePagesReservation(t *testing.T) {
	decode := func(raw string) map[string]any {
		body, err := quotaJSONObject([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	inline := `"file_data":"data:application/pdf;base64,` + filePDF + `"`
	for _, tc := range []struct {
		name, file string
		defaults   *config.FileDefaults
		want       []int64
	}{
		{"pages 3-4", `{` + inline + `,"document_metadata":{"start_page":3,"end_page":4,"content_layers":["page_image"]}}`, nil, []int64{560, 560}},
		{"layer not named", `{` + inline + `,"document_metadata":{"start_page":3,"end_page":4}}`, nil, nil},
		{"low", `{` + inline + `,"document_metadata":{"start_page":3,"end_page":3,"content_layers":["page_image"]},"resolution":"low"}`, nil, []int64{280}},
		{"high", `{` + inline + `,"document_metadata":{"start_page":1,"end_page":1,"content_layers":["PAGE_IMAGE"]},"resolution":"high"}`, nil, []int64{1120}},
		{"alias default", `{` + inline + `}`, &config.FileDefaults{StartPage: 1, EndPage: 3, DocumentLayers: []string{"page_image"}, Resolution: "low"}, []int64{280, 280, 280}},
		{"alias default without the layer", `{` + inline + `}`, &config.FileDefaults{StartPage: 1, EndPage: 3}, nil},
		{"open range", `{` + inline + `,"document_metadata":{"start_page":3}}`, nil, nil},
		{"text layer", `{` + inline + `,"document_metadata":{"start_page":3,"end_page":4,"content_layers":["page_image","page_text"]}}`, nil, nil},
		{"whole file", `{` + inline + `}`, nil, nil},
		{"reference", `{"file_id":"` + fileAPIRef + `","format":"application/pdf","document_metadata":{"start_page":3,"end_page":4}}`, nil, nil},
		{"not a pdf", `{"file_data":"data:application/pdf;base64,` + base64.StdEncoding.EncodeToString([]byte("GIF89a not a pdf")) + `","document_metadata":{"start_page":3,"end_page":4}}`, nil, nil},
		{"ultra", `{` + inline + `,"document_metadata":{"start_page":3,"end_page":4,"content_layers":["page_image"]},"resolution":"ultra_high"}`, nil, nil},
	} {
		body := decode(chatFile(tc.file))
		got := quotaTakeChatFiles(body, tc.defaults, 560)
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: floors %v, want %v", tc.name, got, tc.want)
		}
		// What is left is what the text profile reads: a bounded part is
		// gone, an unbounded one is still there to be refused.
		reason := quotaChatContent(body["messages"].([]any)[0].(map[string]any)["content"], false, &quotaEstimate{})
		if (reason == "") != (tc.want != nil) {
			t.Fatalf("%s: profile reason %q", tc.name, reason)
		}
	}
	native := decode(`{"contents":[{"role":"user","parts":[{"text":"List."},{"inlineData":{"mimeType":"application/pdf","data":"` + filePDF + `"},"documentMetadata":{"startPage":2,"endPage":3,"contentLayers":["PAGE_IMAGE"]},"mediaResolution":{"level":"MEDIA_RESOLUTION_HIGH"}}]}],"generationConfig":{"maxOutputTokens":40}}`)
	if got := quotaTakeGeminiFiles(native, nil, 560); !reflect.DeepEqual(got, []int64{1120, 1120}) {
		t.Fatalf("native floors %v", got)
	}
	if _, _, reason := quotaGeminiRequest(native); reason != "" {
		t.Fatalf("native profile after the pages were set aside: %q", reason)
	}
	reference := decode(`{"contents":[{"parts":[{"fileData":{"fileUri":"` + fileAPIRef + `","mimeType":"application/pdf"},"documentMetadata":{"startPage":2,"endPage":3}}]}],"generationConfig":{"maxOutputTokens":40}}`)
	if got := quotaTakeGeminiFiles(reference, nil, 560); got != nil {
		t.Fatalf("a reference was bounded: %v", got)
	}
	if _, _, reason := quotaGeminiRequest(reference); reason != "text_contents_only" {
		t.Fatalf("a reference left the refusal: %q", reason)
	}
}

func TestFileSlicesInSpanStructure(t *testing.T) {
	var chat map[string]json.RawMessage
	_ = json.Unmarshal([]byte(chatFile(`{"file_id":"`+fileAPIRef+`","document_metadata":{"start_page":3}}`)), &chat)
	if st := structureOf("chat", chat); st.Attachments["file"] != 1 || st.FileSlices != 1 {
		t.Fatalf("chat structure %+v", st)
	}
	var native map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"contents":[{"parts":[{"fileData":{"fileUri":"x","mimeType":"application/pdf"},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}},{"fileData":{"fileUri":"y","mimeType":"application/pdf"}}]}]}`), &native)
	if st := structureOf("generate_content", native); st.Attachments["file"] != 2 || st.FileSlices != 1 {
		t.Fatalf("native structure %+v", st)
	}
}
