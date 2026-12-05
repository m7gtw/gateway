package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOCRPassesTheDocumentToTheTargetModel(t *testing.T) {
	var path, model string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&body)
		path = r.URL.Path
		json.Unmarshal(body["model"], &model)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"pages":[{"index":0,"markdown":"# Invoice 42"}],"model":"mistral-ocr","usage_info":{"pages_processed":1}}`))
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL+"/v1")
	c := s.config.Load()
	c.Features["ocr"] = true
	c.Models[0].Capabilities = []string{"ocr"}
	ok := jsonCall(s, "/v1/ocr", `{"model":"public","document":{"type":"document_url","document_url":"data:application/pdf;base64,JVBERi0="}}`)
	if ok.Code != 200 || path != "/v1/ocr" || model != "upstream-model" || !strings.Contains(ok.Body.String(), "Invoice 42") {
		t.Fatal(ok.Code, path, model, ok.Body.String())
	}
	for _, doc := range []string{
		`{"type":"document_url","document_url":"http://intranet/doc.pdf"}`,
		`{"type":"image_url","document_url":"https://a.example/x.png"}`,
		`{"type":"file","file_id":"f"}`,
		`"just text"`,
	} {
		if got := jsonCall(s, "/v1/ocr", `{"model":"public","document":`+doc+`}`); got.Code != 400 {
			t.Errorf("%s accepted: %d", doc, got.Code)
		}
	}
	c.Models[0].Capabilities = []string{"chat"}
	if got := jsonCall(s, "/v1/ocr", `{"model":"public","document":{"type":"image_url","image_url":"https://a.example/x.png"}}`); got.Code != 422 {
		t.Fatal("model without ocr", got.Code)
	}
	c.Features["ocr"] = false
	if got := jsonCall(s, "/v1/ocr", `{"model":"public","document":{"type":"image_url","image_url":"https://a.example/x.png"}}`); got.Code != 404 {
		t.Fatal("flag off", got.Code)
	}
}

func jsonCall(s *Server, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}
