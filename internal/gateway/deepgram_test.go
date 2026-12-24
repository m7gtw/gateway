package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func transcriptionForm(t *testing.T, fields map[string]string, audio []byte) (*bytes.Buffer, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		w.WriteField(k, v)
	}
	if audio != nil {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="file"; filename="a.wav"`)
		h.Set("Content-Type", "audio/wav")
		part, _ := w.CreatePart(h)
		part.Write(audio)
	}
	w.Close()
	return &buf, w.FormDataContentType()
}

func TestDeepgramTranscription(t *testing.T) {
	var got struct {
		path, query, auth, contentType string
		body                           []byte
	}
	answer := `{"metadata":{"duration":2.5},"results":{"channels":[{"detected_language":"pt","alternatives":[{"transcript":"Olá, mundo."}]}]}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.query, got.auth, got.contentType = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		got.body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	defer upstream.Close()
	t.Setenv("TEST_DEEPGRAM_KEY", "dg-secret")
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "deepgram", "TEST_DEEPGRAM_KEY", nil
	c.Models[0].Capabilities = []string{"audio_transcriptions"}
	c.Models[0].Targets[0].Model = "nova-3"
	addTestMediaPrices(c, "a", "per_audio_second", "nova-3", "whisper-large")
	transcribe := func(fields map[string]string, audio []byte) *httptest.ResponseRecorder {
		fields["model"] = "public"
		body, ct := transcriptionForm(t, fields, audio)
		r := httptest.NewRequest("POST", "/v1/audio/transcriptions", body)
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", ct)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := transcribe(map[string]string{"language": "pt-BR"}, []byte("RIFF-fake-wav"))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"text":"Olá, mundo.","usage":{"seconds":2.5,"type":"duration"}}` {
		t.Fatalf("json %d %s", w.Code, w.Body.String())
	}
	if got.path != "/v1/listen" || got.query != "language=pt-BR&model=nova-3&smart_format=true" || got.auth != "Token dg-secret" || got.contentType != "audio/wav" || string(got.body) != "RIFF-fake-wav" {
		t.Fatalf("upstream %+v", got)
	}
	// Without a language nova uses its multilingual mode, other models
	// detect it; text and verbose_json map too.
	w = transcribe(map[string]string{"response_format": "text"}, []byte("x"))
	if w.Code != 200 || w.Body.String() != "Olá, mundo." || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || got.query != "language=multi&model=nova-3&smart_format=true" {
		t.Fatalf("text %d %q %s", w.Code, w.Body.String(), got.query)
	}
	// A language the caller gave is reported when Deepgram detects none.
	answer = `{"metadata":{"duration":1},"results":{"channels":[{"alternatives":[{"transcript":"Oi."}]}]}}`
	w = transcribe(map[string]string{"response_format": "verbose_json", "language": "pt-BR"}, []byte("x"))
	if !strings.Contains(w.Body.String(), `"language":"pt-BR"`) {
		t.Fatalf("given language %s", w.Body.String())
	}
	answer = `{"metadata":{"duration":2.5},"results":{"channels":[{"detected_language":"pt","alternatives":[{"transcript":"Olá, mundo."}]}]}}`
	c.Models[0].Targets[0].Model = "whisper-large"
	if transcribe(map[string]string{}, []byte("x")); got.query != "detect_language=true&model=whisper-large&smart_format=true" {
		t.Fatalf("detect for other models: %s", got.query)
	}
	c.Models[0].Targets[0].Model = "nova-3"
	w = transcribe(map[string]string{"response_format": "verbose_json"}, []byte("x"))
	var verbose map[string]any
	json.Unmarshal(w.Body.Bytes(), &verbose)
	if w.Code != 200 || verbose["text"] != "Olá, mundo." || verbose["language"] != "pt" || verbose["duration"] != 2.5 {
		t.Fatalf("verbose %d %s", w.Code, w.Body.String())
	}
	// What Deepgram has no equivalent for is refused before the call.
	got.path = ""
	for _, c := range []struct {
		fields map[string]string
		audio  []byte
		want   string
	}{
		{map[string]string{"response_format": "srt"}, []byte("x"), "json, text or verbose_json"},
		{map[string]string{"prompt": "names"}, []byte("x"), "prompt is not supported"},
		{map[string]string{"temperature": "0.2"}, []byte("x"), "temperature is not supported"},
		{map[string]string{"language": "portuguese!"}, []byte("x"), "language code"},
		{map[string]string{}, nil, "file is required"},
	} {
		if w := transcribe(c.fields, c.audio); w.Code != 422 || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%v: %d %s", c.fields, w.Code, w.Body.String())
		}
	}
	if got.path != "" {
		t.Fatal("a refused request reached Deepgram")
	}
	// An answer without a transcript is an invalid response, not an empty text.
	for _, bad := range []string{`{"results":{"channels":[]}}`, `{"results":{"channels":[{"alternatives":[{}]}]}}`} {
		answer = bad
		if w := transcribe(map[string]string{}, []byte("x")); w.Code != 502 || !strings.Contains(w.Body.String(), "upstream_error") {
			t.Fatalf("answer without transcript: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestDeepgramConfig(t *testing.T) {
	s := fixture(t, "https://api.deepgram.com")
	variant := func(change func(c *config.Config)) error {
		c, err := cloneConfig(s.config.Load())
		if err != nil {
			t.Fatal(err)
		}
		c.Providers[0].Protocol, c.Providers[0].Auth = "deepgram", nil
		c.Models[0].Capabilities = []string{"audio_transcriptions"}
		change(c)
		return c.Validate()
	}
	if err := variant(func(*config.Config) {}); err != nil {
		t.Fatal(err)
	}
	if err := variant(func(c *config.Config) { c.Models[0].Capabilities = []string{"audio_speech"} }); err == nil {
		t.Fatal("speech on Deepgram accepted")
	}
	if p, ok := config.LookupProviderPreset("deepgram"); !ok || p.Protocol != "deepgram" || p.KeyEnv != "DEEPGRAM_API_KEY" {
		t.Fatalf("preset %+v", p)
	}
}
