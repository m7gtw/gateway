package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
)

// speechAdapterFixture is speechFixture with the alias's target changed to
// one of the adapters and its flag on.
func speechAdapterFixture(t *testing.T, upstream, protocol, model, flag string) *Server {
	t.Helper()
	s := speechFixture(t, upstream)
	c := s.config.Load()
	p := &c.Providers[0]
	p.Protocol = protocol
	c.Models[0].Targets[0].Model = model
	c.PriceBook[0].ModelID = model
	if tokenPricedSpeech(*p, "audio_speech") {
		c.PriceBook = nil
		addTestTextPrices(c, p.ID, model)
	}
	c.Features[flag] = true
	switch protocol {
	case config.ProtocolPolly:
		p.APIKeyEnv = ""
		p.Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "env"}
		env := map[string]string{"AWS_ACCESS_KEY_ID": "AKIDSTANDIN", "AWS_SECRET_ACCESS_KEY": "stand-in-secret"}
		s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
	case config.ProtocolAzureSpeech:
		p.Auth = &config.ProviderAuth{Type: "header", Header: "Ocp-Apim-Subscription-Key"}
	}
	return s
}

func eventCost(t *testing.T, e map[string]any) string {
	t.Helper()
	cost := e["cost"].(map[string]any)
	amount, _ := cost["amount"].(string)
	if cost["state"] != "known" {
		t.Fatalf("cost: %v", cost)
	}
	return strings.TrimRight(amount, "0")
}

// Amazon Polly: SynthesizeSpeech signed for the polly service, the audio
// relayed, and the characters Polly says it billed as the charged units.
func TestSpeechPolly(t *testing.T) {
	var sends atomic.Int32
	polly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		auth := r.Header.Get("Authorization")
		if r.Method != "POST" || r.URL.Path != "/v1/speech" || !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDSTANDIN/") || !strings.Contains(auth, "/us-east-1/polly/aws4_request") ||
			in["Engine"] != "neural" || in["VoiceId"] != "Joanna" || in["OutputFormat"] != "ogg_opus" || in["TextType"] != "text" || in["Text"] != "Olá" || len(in) != 5 {
			t.Errorf("polly request: %s %s %q %v", r.Method, r.URL.Path, auth, in)
		}
		w.Header().Set("Content-Type", "audio/ogg")
		w.Header().Set("x-amzn-RequestCharacters", "3")
		_, _ = w.Write([]byte("OggS-audio"))
	}))
	defer polly.Close()
	s := speechAdapterFixture(t, polly.URL, config.ProtocolPolly, "neural", "speech_polly")
	drain := attachEvents(t, s)
	got := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"Olá","voice":"Joanna","response_format":"opus"}`)
	if got.Code != 200 || got.Body.String() != "OggS-audio" || got.Header().Get("Content-Type") != "audio/ogg" {
		t.Fatalf("polly answer: %d %q %q", got.Code, got.Header().Get("Content-Type"), got.Body.String())
	}
	// Three billed characters at 0.000015.
	if amount := eventCost(t, oneEvent(t, drain())); amount != "0.000045" {
		t.Fatalf("polly cost %s", amount)
	}
	for body, want := range map[string]string{
		`{"model":"public","input":"x","voice":"alloy-1"}`:                        "voice must be an Amazon Polly voice ID",
		`{"model":"public","input":"x","voice":"Joanna","response_format":"pcm"}`: "response_format is mp3 or opus",
		`{"model":"public","input":"x","voice":"Joanna","speed":1.5}`:             "speed and instructions are not supported",
		`{"model":"public","input":"","voice":"Joanna"}`:                          "input is 1-3000 characters",
		`{"model":"public","input":"x","voice":"Joanna","instructions":"calmly"}`: "speed and instructions are not supported",
	} {
		if got := jsonCallAs(s, "/v1/audio/speech", testToken, body); got.Code != 422 || !strings.Contains(got.Body.String(), want) {
			t.Errorf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["speech_polly"] = false })
	if got := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"Olá","voice":"Joanna"}`); got.Code != 404 || !strings.Contains(got.Body.String(), "feature_disabled") {
		t.Fatalf("flag off: %d %s", got.Code, got.Body.String())
	}
	if sends.Load() != 1 {
		t.Fatalf("a refused request reached the provider: %d sends", sends.Load())
	}
}

// Azure AI Speech: SSML with the voice and its locale, the text escaped,
// the output format in its header and the resource key in its own.
func TestSpeechAzure(t *testing.T) {
	var sends atomic.Int32
	azure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		ssml, _ := io.ReadAll(r.Body)
		want := `<speak version="1.0" xmlns="http://www.w3.org/2001/10/synthesis" xml:lang="pt-BR"><voice name="pt-BR-FranciscaNeural"><prosody rate="1.25">a &lt; b &amp; c</prosody></voice></speak>`
		if r.URL.Path != "/cognitiveservices/v1" || r.Header.Get("Ocp-Apim-Subscription-Key") != "upstream-secret" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("X-Microsoft-OutputFormat") != "riff-24khz-16bit-mono-pcm" || r.Header.Get("Content-Type") != "application/ssml+xml" || r.Header.Get("User-Agent") != "m7gtw" || string(ssml) != want {
			t.Errorf("azure request: %s %v %s", r.URL.Path, r.Header, ssml)
		}
		w.Header().Set("Content-Type", "audio/x-wav")
		_, _ = w.Write([]byte("RIFF-audio"))
	}))
	defer azure.Close()
	s := speechAdapterFixture(t, azure.URL, config.ProtocolAzureSpeech, "neural", "speech_azure")
	drain := attachEvents(t, s)
	got := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"a < b & c","voice":"pt-BR-FranciscaNeural","response_format":"wav","speed":1.25}`)
	if got.Code != 200 || got.Body.String() != "RIFF-audio" {
		t.Fatalf("azure answer: %d %q", got.Code, got.Body.String())
	}
	// Nine characters at 0.000015.
	if amount := eventCost(t, oneEvent(t, drain())); amount != "0.000135" {
		t.Fatalf("azure cost %s", amount)
	}
	for body, want := range map[string]string{
		`{"model":"public","input":"x","voice":"alloy"}`:                                               "voice must be an Azure voice short name",
		`{"model":"public","input":"x","voice":"en-US-AvaNeural\"><x>"}`:                               "voice must be an Azure voice short name",
		`{"model":"public","input":"x","voice":"en-US-AvaNeural","response_format":"flac"}`:            "response_format is mp3, opus, pcm or wav",
		`{"model":"public","input":"x","voice":"en-US-AvaNeural","speed":3}`:                           "speed is 0.5-2",
		`{"model":"public","input":"x","voice":"en-US-AvaNeural","instructions":"whisper"}`:            "instructions are not supported",
		`{"model":"public","input":" ","voice":"en-US-Ava:DragonHDLatestNeural","response_format":""}`: "input is required",
	} {
		if got := jsonCallAs(s, "/v1/audio/speech", testToken, body); got.Code != 422 || !strings.Contains(got.Body.String(), want) {
			t.Errorf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["speech_azure"] = false })
	if got := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"x","voice":"en-US-AvaNeural"}`); got.Code != 404 {
		t.Fatalf("flag off: %d %s", got.Code, got.Body.String())
	}
	if sends.Load() != 1 {
		t.Fatalf("a refused request reached the provider: %d sends", sends.Load())
	}
}

func geminiSpeechEvent(pcm []byte, finish string, usage string) string {
	event := `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"audio/L16;codec=pcm;rate=24000","data":"` + base64.StdEncoding.EncodeToString(pcm) + `"}}]}`
	if finish != "" {
		event += `,"finishReason":"` + finish + `"`
	}
	event += `}]`
	if usage != "" {
		event += `,"usageMetadata":` + usage
	}
	return "data: " + event + "}\n\n"
}

// Gemini text to speech: the stream of events becomes the PCM they carry
// (behind a RIFF header for wav), and the usage of the last event is what
// the request is charged by. A stream without its finish reason is a cut
// clip, never a short whole one.
func TestSpeechGemini(t *testing.T) {
	first, second := bytes.Repeat([]byte{1, 2}, 600), bytes.Repeat([]byte{3, 4}, 300)
	var cut atomic.Bool
	var sends atomic.Int32
	gemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		var in struct {
			Contents []struct {
				Parts []struct{ Text string }
			}
			GenerationConfig struct {
				ResponseModalities []string
				SpeechConfig       struct {
					VoiceConfig struct {
						PrebuiltVoiceConfig struct{ VoiceName string }
					}
				}
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if r.URL.Path != "/v1beta/models/gemini-tts-model:streamGenerateContent" || r.URL.RawQuery != "alt=sse" || r.Header.Get("x-goog-api-key") != "upstream-secret" ||
			len(in.Contents) != 1 || in.Contents[0].Parts[0].Text != "Say: Diga olá" && in.Contents[0].Parts[0].Text != "Speak slowly: Diga olá" || len(in.GenerationConfig.ResponseModalities) != 1 || in.GenerationConfig.ResponseModalities[0] != "AUDIO" ||
			in.GenerationConfig.SpeechConfig.VoiceConfig.PrebuiltVoiceConfig.VoiceName != "Kore" {
			t.Errorf("gemini request: %s?%s %+v", r.URL.Path, r.URL.RawQuery, in)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, geminiSpeechEvent(first, "", ""))
		_ = http.NewResponseController(w).Flush()
		if cut.Load() {
			return
		}
		_, _ = io.WriteString(w, geminiSpeechEvent(second, "STOP", `{"promptTokenCount":4,"candidatesTokenCount":50,"totalTokenCount":54}`))
	}))
	defer gemini.Close()
	s := speechAdapterFixture(t, gemini.URL, "gemini", "gemini-tts-model", "speech_gemini")
	c := s.config.Load()
	c.PriceBook = []config.ManualPrice{{ProviderID: "a", ModelID: "gemini-tts-model", InputPerMillion: "0.5", OutputPerMillion: "10", EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices"}}
	drain := attachEvents(t, s)
	got := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"Diga olá","voice":"kore","response_format":"pcm"}`)
	if got.Code != 200 || !bytes.Equal(got.Body.Bytes(), append(append([]byte{}, first...), second...)) || got.Header().Get("Content-Type") != "audio/pcm;rate=24000" {
		t.Fatalf("pcm answer: %d %q %d bytes", got.Code, got.Header().Get("Content-Type"), got.Body.Len())
	}
	e := oneEvent(t, drain())
	tokens := e["tokens"].(map[string]any)
	if tokens["input"] != float64(4) || tokens["output"] != float64(50) || e["error_code"] != nil {
		t.Fatalf("gemini event: %v", e)
	}
	// 4 × 0.5 / 1M + 50 × 10 / 1M.
	if amount := eventCost(t, e); amount != "0.000502" {
		t.Fatalf("gemini cost %s", amount)
	}
	// The request's instructions are the direction before the transcript.
	wav := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"Diga olá","voice":"Kore","response_format":"wav","instructions":"Speak slowly."}`)
	if wav.Code != 200 || wav.Body.Len() != 44+1800 || string(wav.Body.Bytes()[:4]) != "RIFF" || string(wav.Body.Bytes()[8:16]) != "WAVEfmt " || !bytes.Equal(wav.Body.Bytes()[44:44+1200], first) || wav.Header().Get("Content-Type") != "audio/wav" {
		t.Fatalf("wav answer: %d %d bytes", wav.Code, wav.Body.Len())
	}
	drain()
	for body, want := range map[string]string{
		`{"model":"public","input":"x","voice":"alloy","response_format":"pcm"}`:            "voice must be a Gemini prebuilt voice",
		`{"model":"public","input":"x","voice":"Kore"}`:                                     "response_format must be pcm or wav",
		`{"model":"public","input":"x","voice":"Kore","response_format":"mp3"}`:             "response_format must be pcm or wav",
		`{"model":"public","input":"x","voice":"Kore","response_format":"pcm","speed":1.1}`: "speed is not supported",
		`{"model":"public","input":"","voice":"Kore","response_format":"pcm"}`:              "input is required",
	} {
		if got := jsonCallAs(s, "/v1/audio/speech", testToken, body); got.Code != 422 || !strings.Contains(got.Body.String(), want) {
			t.Errorf("%s: %d %s", body, got.Code, got.Body.String())
		}
	}
	if sends.Load() != 2 {
		t.Fatalf("a refused request reached the provider: %d sends", sends.Load())
	}
	// A stream that stops before its finish reason: a cut clip, with no
	// reported output usage. The gateway estimates its cost from available evidence.
	cut.Store(true)
	drain = attachEvents(t, s)
	got = jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"Diga olá","voice":"Kore","response_format":"pcm"}`)
	e = oneEvent(t, drain())
	if got.Code != 200 || e["error_code"] != "stream_interrupted" || e["truncated"] != true || e["tokens"].(map[string]any)["output"] != nil || e["cost"].(map[string]any)["state"] != "estimated" || e["cost"].(map[string]any)["amount"] == nil {
		t.Fatalf("cut gemini clip: %d %v", got.Code, e)
	}
	c.Features["speech_gemini"] = false
	if got := jsonCallAs(s, "/v1/audio/speech", testToken, `{"model":"public","input":"x","voice":"Kore","response_format":"pcm"}`); got.Code != 404 {
		t.Fatalf("flag off: %d %s", got.Code, got.Body.String())
	}
}

// The decoder refuses what is not a whole clip. Before any audio the answer
// is an error status, 422 when Gemini refused the text and 502 when the
// stream failed; after the first audio it is a read error, so the relay
// records a cut clip.
func TestGeminiSpeechBodyRefusesIncompleteStreams(t *testing.T) {
	read := func(stream string) (int, []byte, error) {
		resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
		out := geminiSpeechResponse(resp, "pcm", &geminiSpeechUsage{})
		body, err := io.ReadAll(out.Body)
		return out.StatusCode, body, err
	}
	pcm := []byte{9, 9, 9, 9}
	if status, out, err := read(geminiSpeechEvent(pcm, "STOP", "")); status != 200 || err != nil || !bytes.Equal(out, pcm) {
		t.Fatalf("whole clip: %d %v %v", status, out, err)
	}
	// CRLF framing and no space after the field name are the same events.
	if status, out, err := read(strings.ReplaceAll(strings.Replace(geminiSpeechEvent(pcm, "STOP", ""), "data: ", "data:", 1), "\n", "\r\n")); status != 200 || err != nil || !bytes.Equal(out, pcm) {
		t.Fatalf("crlf clip: %d %v %v", status, out, err)
	}
	for name, test := range map[string]struct {
		stream string
		status int
		code   string
		cause  error
	}{
		"error after audio":  {geminiSpeechEvent(pcm, "", "") + "data: {\"error\":{\"code\":500}}\n\n", 200, "", errGeminiSpeechStream},
		"no finish":          {geminiSpeechEvent(pcm, "", ""), 200, "", errGeminiSpeechStream},
		"max tokens":         {geminiSpeechEvent(pcm, "MAX_TOKENS", ""), 200, "", errGeminiSpeechRefused},
		"safety after audio": {geminiSpeechEvent(pcm, "", "") + "data: {\"candidates\":[{\"finishReason\":\"SAFETY\"}]}\n\n", 200, "", errGeminiSpeechRefused},
		"safety":             {"data: {\"candidates\":[{\"finishReason\":\"SAFETY\"}]}\n\n", 422, "speech_refused", nil},
		"blocked prompt":     {"data: {\"promptFeedback\":{\"blockReason\":\"PROHIBITED_CONTENT\"}}\n\n", 422, "speech_refused", nil},
		"no audio":           {"data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n", 502, "provider_response_invalid", nil},
		"error event":        {"data: {\"error\":{\"code\":500}}\n\n", 502, "provider_response_invalid", nil},
		"not json":           {"data: nope\n\n", 502, "provider_response_invalid", nil},
		"bad base64":         {"data: {\"candidates\":[{\"content\":{\"parts\":[{\"inlineData\":{\"data\":\"!!\"}}]},\"finishReason\":\"STOP\"}]}\n\n", 502, "provider_response_invalid", nil},
		"empty stream":       {"", 502, "provider_response_invalid", nil},
		"comment only":       {": keepalive\n\n", 502, "provider_response_invalid", nil},
		"truncated event":    {geminiSpeechEvent(pcm, "STOP", "")[:20], 502, "provider_response_invalid", nil},
	} {
		status, body, err := read(test.stream)
		if status != test.status || !errors.Is(err, test.cause) || (test.cause == nil && err != nil) || (test.code != "" && !strings.Contains(string(body), `"code":"`+test.code+`"`)) || (test.cause != nil && !bytes.Equal(body, pcm)) {
			t.Errorf("%s: status %d, body %q, error %v", name, status, body, err)
		}
	}
}

// A clip Gemini refuses is the request's outcome, not the destination's
// failure: before any audio the client gets 422, and neither that nor a
// clip stopped for its content after it started counts as a provider error
// or a circuit failure. A stream that fails before any audio is a 502 that
// does.
func TestSpeechGeminiRefusalsDoNotBlameTheDestination(t *testing.T) {
	var mode atomic.Value
	mode.Store("safety")
	gemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch mode.Load() {
		case "safety":
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"finishReason\":\"SAFETY\"}]}\n\n")
		case "late":
			_, _ = io.WriteString(w, geminiSpeechEvent([]byte{1, 2, 3, 4}, "", "")+"data: {\"candidates\":[{\"finishReason\":\"SAFETY\"}]}\n\n")
		case "broken":
			_, _ = io.WriteString(w, "data: {\"error\":{\"code\":503}}\n\n")
		}
	}))
	defer gemini.Close()
	s := speechAdapterFixture(t, gemini.URL, "gemini", "gemini-tts-model", "speech_gemini")
	c := s.config.Load()
	threshold := 1
	c.Features["circuit_breaker"] = true
	c.Resiliency.CircuitBreaker = config.CircuitBreakerConfig{FailureThreshold: &threshold, OpenDuration: "1m"}
	const request = `{"model":"public","input":"x","voice":"Kore","response_format":"wav"}`
	for i := 0; i < 3; i++ {
		got := jsonCallAs(s, "/v1/audio/speech", testToken, request)
		if got.Code != 422 || !strings.Contains(got.Body.String(), "speech_refused") || strings.Contains(got.Body.String(), "RIFF") {
			t.Fatalf("refusal %d: %d %s", i, got.Code, got.Body.String())
		}
	}
	mode.Store("late")
	drain := attachEvents(t, s)
	got := jsonCallAs(s, "/v1/audio/speech", testToken, request)
	e := oneEvent(t, drain())
	if got.Code != 200 || e["error_code"] != "stream_aborted" || e["truncated"] != true {
		t.Fatalf("clip stopped for its content: %d %v", got.Code, e)
	}
	var metrics strings.Builder
	s.metrics.Write(&metrics)
	if strings.Contains(metrics.String(), `class="stream_interrupted"`) {
		t.Fatalf("a refusal counted as a provider error:\n%s", linesWith(metrics.String(), "gateway_provider_errors_total"))
	}
	// The circuit is still closed after four refusals at a threshold of one.
	mode.Store("broken")
	if got := jsonCallAs(s, "/v1/audio/speech", testToken, request); got.Code != 502 {
		t.Fatalf("failed stream: %d %s", got.Code, got.Body.String())
	}
	if got := jsonCallAs(s, "/v1/audio/speech", testToken, request); got.Code != 503 {
		t.Fatalf("the failed stream did not open the circuit: %d %s", got.Code, got.Body.String())
	}
}
