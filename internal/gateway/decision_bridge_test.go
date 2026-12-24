package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDecisionBridgeRoutesPreserveTypedValuesAndCorrelation(t *testing.T) {
	for _, protocol := range []string{"systemone", "cloudflare_ai"} {
		t.Run(protocol, func(t *testing.T) {
			var calls atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				expected := "/systemone"
				if protocol == "cloudflare_ai" {
					expected = "/ai/run/@cf/cloudflare/clef"
				}
				if r.URL.Path != expected || r.Header.Get("Authorization") != "Bearer upstream-secret" || r.Header.Get("X-Request-Id") != "decision-bridge-1" || !strings.Contains(r.Header.Get("traceparent"), "0123456789abcdef0123456789abcdef") {
					t.Errorf("upstream routing/auth/correlation mismatch")
				}
				var body map[string]json.RawMessage
				if json.NewDecoder(r.Body).Decode(&body) != nil || string(body["state"]) != `"ticket"` || strings.Contains(string(body["questions"]), `"name"`) {
					t.Errorf("invalid translated payload: %s", body)
				}
				result := `{"model":"clef","answers":{"q000":{"type":"choice","choice":"c001","confidence":0.8,"probabilities":{"c000":0.1,"c001":0.9}}},"usage":{"input_tokens":9,"output_tokens":2}}`
				if protocol == "cloudflare_ai" {
					result = `{"success":true,"result":` + result + `}`
				}
				_, _ = io.WriteString(w, result)
			}))
			defer upstream.Close()
			s := fixture(t, upstream.URL)
			c := s.config.Load()
			c.Features["systemone_decisions"], c.Features["decision_translation"] = true, true
			c.Providers[0].Protocol = protocol
			c.Models[0].Capabilities = []string{"decisions", "systemone"}
			c.Models[0].Targets[0].Model = "clef"
			addTestTextPrices(c, c.Providers[0].ID, "clef")
			payload := `{"model":"public","input":"ticket","questions":[{"type":"choice","name":"typed","instructions":"Pick","choices":[{"value":true},{"value":"true"}]}]}`
			request := httptest.NewRequest("POST", "/v1/decisions", strings.NewReader(payload))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+testToken)
			request.Header.Set("X-Request-Id", "decision-bridge-1")
			request.Header.Set("traceparent", "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
			response := httptest.NewRecorder()
			s.Handler().ServeHTTP(response, request)
			var result struct {
				Answers []struct {
					Choice any
					Name   string
				}
			}
			_ = json.Unmarshal(response.Body.Bytes(), &result)
			if response.Code != 200 || len(result.Answers) != 1 || result.Answers[0].Choice != "true" || result.Answers[0].Name != "typed" {
				t.Fatalf("typed result = %d %s", response.Code, response.Body.String())
			}
			c.Features["decision_translation"] = false
			request = httptest.NewRequest("POST", "/v1/decisions", strings.NewReader(payload))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+testToken)
			response = httptest.NewRecorder()
			s.Handler().ServeHTTP(response, request)
			if response.Code != 422 || calls.Load() != 1 {
				t.Fatalf("disabled bridge called provider: %d calls=%d", response.Code, calls.Load())
			}
		})
	}
}

func TestDecisionBridgeSystemOneToOpenAIAndMalformedResponse(t *testing.T) {
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"public","state":{"ticket":"refund"},"questions":{"refund":{"type":"noul","instructions":"Refund?"},"priority":{"type":"score","instructions":"Rate","criteria":["low","high"]}}}`), &body)
	converted, bridge, err := prepareDecisionBridge(body, "systemone", "decisions")
	if err != nil || !validDecision(converted) || !strings.Contains(string(converted["input"]), "input_json") {
		t.Fatalf("invalid OpenAI conversion: %s %v", converted, err)
	}
	good := `{"model":"luna","answers":[{"type":"score","name":"priority","score":0.9,"confidence":0.8,"probabilities":[{"value":0,"label":"low","probability":0.1},{"value":1,"label":"high","probability":0.9}]},{"type":"predicate","name":"refund","probability":0.95}],"usage":{"input_tokens":4,"output_tokens":0}}`
	for _, sample := range []struct {
		body  string
		valid bool
	}{{good, true}, {strings.Replace(good, `"name":"refund"`, `"name":"other"`, 1), false}, {strings.Replace(good, `"probability":0.95`, `"probability":1.95`, 1), false}, {strings.Replace(good, `"probability":0.95`, `"probability":null`, 1), false}} {
		response := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sample.body))}
		result, err := bridge.normalizeResponse(response)
		if (err == nil) != sample.valid {
			t.Fatalf("valid=%v err=%v", sample.valid, err)
		}
		if sample.valid {
			data, _ := io.ReadAll(result.Body)
			if !strings.Contains(string(data), `"noul":0.95`) || !strings.Contains(string(data), `"legend"`) {
				t.Fatalf("bad System One answer: %s", data)
			}
		}
	}
}

func TestDecisionBridgeRejectsLossyFieldsBeforeProvider(t *testing.T) {
	for _, payload := range []string{
		`{"model":"public","input":"x","safety_identifier":"secret-user","questions":[{"type":"predicate","instructions":"yes?"}]}`,
		`{"model":"public","input":[{"role":"user","content":"x"}],"questions":[{"type":"predicate","instructions":"yes?"}]}`,
		`{"model":"public","input":"x","questions":[{"type":"box","instructions":"where?"}]}`,
		`{"model":"public","input":"x","questions":[{"type":"predicate","instructions":"yes?","extra":"drop-me"}]}`,
	} {
		var body map[string]json.RawMessage
		_ = json.Unmarshal([]byte(payload), &body)
		if _, _, err := prepareDecisionBridge(body, "decisions", "systemone"); err == nil {
			t.Fatalf("accepted lossy profile: %s", payload)
		}
	}
}

func TestDecisionBridgeRejectsUnknownNestedFieldsAndStructuredInstructions(t *testing.T) {
	for _, payload := range []string{
		`{"model":"public","input":"x","questions":[{"type":"choice","instructions":"Pick","choices":[{"value":"a","metadata":"discarded"},{"value":"b"}]}]}`,
		`{"model":"public","input":"x","questions":[{"type":"choice","instructions":"Pick","choices":[{"value":"a","description":null},{"value":"b"}]}]}`,
		`{"model":"public","input":"x","questions":[{"type":"score","instructions":"Rate","levels":[{"label":"low","metadata":"discarded"},{"label":"high"}]}]}`,
		`{"model":"public","input":"x","questions":[{"type":"predicate","instructions":[{"type":"input_text","text":"Yes?"}]}]}`,
		`{"model":"public","input":"x","questions":[{"type":"choice","instructions":"Pick","choices":[{"value":"a"},{"value":"\u0061"}]}]}`,
	} {
		var body map[string]json.RawMessage
		_ = json.Unmarshal([]byte(payload), &body)
		if _, _, err := prepareDecisionBridge(body, "decisions", "systemone"); err == nil {
			t.Fatalf("silently dropped nested semantics: %s", payload)
		}
	}
	for _, payload := range []string{
		`{"model":"public","state":"x","questions":{"q":{"type":"noul","instructions":{"task":"Yes?"}}}}`,
		`{"model":"public","state":"x","questions":{"q":{"type":"choice","criteria":{"a":"first","b":"second"}}}}`,
		`{"model":"public","state":"x","questions":{"q":{"type":"noul","instructions":"Yes?","criteria":{"true":"yes","false":"no"}}}}`,
		`{"model":"public","state":[1,2],"questions":{"q":{"type":"noul","instructions":"Yes?"}}}`,
		`{"model":"public","state":"x","questions":{"q":{"type":"choice","instructions":"Pick","criteria":{"a":null,"b":"second"}}}}`,
	} {
		var body map[string]json.RawMessage
		_ = json.Unmarshal([]byte(payload), &body)
		if !validSystemOne(body) {
			t.Fatalf("native structured profile unexpectedly invalid: %s", payload)
		}
		if _, _, err := prepareDecisionBridge(body, "systemone", "decisions"); err == nil {
			t.Fatalf("silently reinterpreted native semantics: %s", payload)
		}
	}
}

func TestDecisionBridgePreservesStructuredIntegerPrecision(t *testing.T) {
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"public","state":{"id":9007199254740993},"questions":{"q":{"type":"noul","instructions":"ID present?"}}}`), &body)
	converted, _, err := prepareDecisionBridge(body, "systemone", "decisions")
	if err != nil || !strings.Contains(string(converted["input"]), "9007199254740993") {
		t.Fatalf("integer precision lost: %s %v", converted, err)
	}
}

func TestDecisionBridgeRejectsNullScoreWrongTypeAndUnknownResponseFields(t *testing.T) {
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"public","input":"x","questions":[{"type":"score","instructions":"Rate","levels":[{"label":"low"},{"label":"high"}]}]}`), &body)
	_, bridge, err := prepareDecisionBridge(body, "decisions", "systemone")
	if err != nil {
		t.Fatal(err)
	}
	good := `{"model":"jev","answers":{"q000":{"type":"score","score":0.9,"confidence":0.8,"legend":{"0":"low","1":"high"},"probabilities":{"0":0.1,"1":0.9}}}}`
	for _, sample := range []struct {
		body  string
		valid bool
	}{
		{good, true},
		{strings.Replace(good, `"score":0.9`, `"score":null`, 1), false},
		{strings.Replace(good, `"type":"score"`, `"type":"choice"`, 1), false},
		{strings.Replace(good, `"confidence":0.8`, `"confidence":null`, 1), false},
		{strings.Replace(good, `"0":"low"`, `"0":"different"`, 1), false},
		{strings.Replace(good, `"model":"jev"`, `"model":"jev","metadata":"lost"`, 1), false},
		{strings.Replace(good, `"score":0.9`, `"score":0.9,"metadata":"lost"`, 1), false},
	} {
		response := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sample.body))}
		_, err := bridge.normalizeResponse(response)
		if (err == nil) != sample.valid {
			t.Fatalf("valid=%v error=%v body=%s", sample.valid, err, sample.body)
		}
	}
}

func TestDecisionBridgeMatchesProbabilityValuesWithoutAssumingArrayOrder(t *testing.T) {
	var body map[string]json.RawMessage
	_ = json.Unmarshal([]byte(`{"model":"public","state":"x","questions":{"q":{"type":"choice","instructions":"Pick","criteria":{"a":"first","b":"second"}}}}`), &body)
	_, bridge, err := prepareDecisionBridge(body, "systemone", "decisions")
	if err != nil {
		t.Fatal(err)
	}
	good := `{"model":"luna","answers":[{"name":"q","type":"choice","choice":"b","confidence":0.8,"probabilities":[{"value":"b","probability":0.9},{"value":"a","probability":0.1}]}]}`
	for _, sample := range []struct {
		body  string
		valid bool
	}{
		{good, true},
		{strings.Replace(good, `"value":"a"`, `"value":"b"`, 1), false},
		{strings.Replace(good, `"value":"a"`, `"value":"unknown"`, 1), false},
		{strings.Replace(good, `"choice":"b"`, `"choice":null`, 1), false},
		{strings.Replace(good, `"type":"choice"`, `"type":"refusal"`, 1), false},
	} {
		response := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sample.body))}
		_, err := bridge.normalizeResponse(response)
		if (err == nil) != sample.valid {
			t.Fatalf("valid=%v error=%v body=%s", sample.valid, err, sample.body)
		}
	}
}

func TestDecisionBridgeMalformedResponseFallsBackBeforeClientBytes(t *testing.T) {
	var firstCalls, secondCalls atomic.Int64
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCalls.Add(1)
		_, _ = io.WriteString(w, `{"model":"partial-first","answers":`)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalls.Add(1)
		_, _ = io.WriteString(w, `{"model":"jev","answers":{"q000":{"type":"noul","noul":0.75}}}`)
	}))
	defer second.Close()
	s := fixture(t, first.URL, second.URL)
	c := s.config.Load()
	c.Features["systemone_decisions"], c.Features["decision_translation"] = true, true
	for i := range c.Providers {
		c.Providers[i].Protocol = "systemone"
	}
	c.Models[0].Capabilities = []string{"decisions", "systemone"}
	got := decisionBridgeRequest(s, `{"model":"public","input":"x","questions":[{"type":"predicate","instructions":"Yes?"}]}`)
	if got.Code != 200 || strings.Contains(got.Body.String(), "partial-first") || !strings.Contains(got.Body.String(), `"probability":0.75`) || firstCalls.Load() != 1 || secondCalls.Load() != 1 {
		t.Fatalf("fallback leaked response or replayed target: %d %s calls=%d/%d", got.Code, got.Body.String(), firstCalls.Load(), secondCalls.Load())
	}
}

func TestDecisionBridgeUnsupportedProfileReturns422WithoutCallingProvider(t *testing.T) {
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	c := s.config.Load()
	c.Features["systemone_decisions"], c.Features["decision_translation"] = true, true
	c.Providers[0].Protocol = "systemone"
	c.Models[0].Capabilities = []string{"decisions", "systemone"}
	for _, payload := range []string{
		`{"model":"public","input":"x","questions":[{"type":"predicate","instructions":[{"type":"input_text","text":"Yes?"}]}]}`,
		`{"model":"public","input":[{"role":"user","content":"x"}],"questions":[{"type":"predicate","instructions":"Yes?"}]}`,
		`{"model":"public","input":"x","questions":[{"type":"choice","instructions":"Pick","choices":[{"value":"a","extra":"lost"},{"value":"b"}]}]}`,
	} {
		got := decisionBridgeRequest(s, payload)
		if got.Code != 422 || !strings.Contains(got.Body.String(), "decision_translation_unsupported") {
			t.Fatalf("unsupported profile %d %s", got.Code, got.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatal("unsupported translated fields reached the provider")
	}
}

func decisionBridgeRequest(s *Server, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest("POST", "/v1/decisions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+testToken)
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, request)
	return out
}
