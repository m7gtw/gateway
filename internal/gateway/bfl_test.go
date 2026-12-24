package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Submit, poll the task until it is ready, answer as OpenAI.
func TestBFLImages(t *testing.T) {
	old, oldFor := bflPollEvery, bflPollFor
	bflPollEvery, bflPollFor = time.Millisecond, time.Second
	t.Cleanup(func() { bflPollEvery, bflPollFor = old, oldFor })
	var submitted map[string]any
	var submitPath, submitKey, pollKey string
	var polls atomic.Int32
	final := `{"id":"task-1","status":"Ready","result":{"sample":"https://delivery-eu1.bfl.ai/results/a.png"}}`
	pollingURL, pollStatus := "", 200
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" {
			submitPath, submitKey = r.URL.Path, r.Header.Get("x-key")
			raw, _ := io.ReadAll(r.Body)
			submitted = nil
			json.Unmarshal(raw, &submitted)
			url := pollingURL
			if url == "" {
				url = srv.URL + "/v1/get_result?id=task-1"
			}
			io.WriteString(w, `{"id":"task-1","polling_url":"`+url+`"}`)
			return
		}
		pollKey = r.Header.Get("x-key")
		if r.URL.Query().Get("id") != "task-1" {
			w.WriteHeader(404)
			return
		}
		if polls.Add(1) < 3 {
			io.WriteString(w, `{"id":"task-1","status":"Pending"}`)
			return
		}
		w.WriteHeader(pollStatus)
		io.WriteString(w, final)
	}))
	defer srv.Close()
	t.Setenv("TEST_BFL_KEY", "bfl-secret")
	s := fixture(t, srv.URL+"/v1")
	c := s.config.Load()
	c.Providers[0].Protocol, c.Providers[0].APIKeyEnv, c.Providers[0].Auth = "bfl", "TEST_BFL_KEY", nil
	c.Models[0].Capabilities = []string{"images"}
	c.Models[0].Targets[0].Model = "flux-pro-1.1"
	addTestMediaPrices(c, "a", "per_image", "flux-pro-1.1", "flux-pro-1.1-ultra", "dall-e-3")
	draw := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	w := draw(`{"model":"public","prompt":"a lighthouse","size":"1792x1024"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"url":"https://delivery-eu1.bfl.ai/results/a.png"`) {
		t.Fatalf("images %d %s", w.Code, w.Body.String())
	}
	if submitPath != "/v1/flux-pro-1.1" || submitKey != "bfl-secret" || pollKey != "bfl-secret" || submitted["prompt"] != "a lighthouse" || submitted["width"] != 1344.0 || submitted["height"] != 768.0 || submitted["aspect_ratio"] != nil || polls.Load() != 3 {
		t.Fatalf("submit %s %v polls=%d", submitPath, submitted, polls.Load())
	}
	// Ultra and kontext take an aspect ratio instead.
	c.Models[0].Targets[0].Model = "flux-pro-1.1-ultra"
	polls.Store(5)
	if w := draw(`{"model":"public","prompt":"x","size":"1024x1792"}`); w.Code != 200 || submitted["aspect_ratio"] != "9:16" || submitted["width"] != nil {
		t.Fatalf("ultra %d %v", w.Code, submitted)
	}
	// Moderation is the client's 400; a failed task or a bad image is 502.
	for answer, code := range map[string]int{
		`{"status":"Request Moderated"}`:                             400,
		`{"status":"Error"}`:                                         502,
		`{"status":"Ready","result":{"sample":"http://evil/x.png"}}`: 502,
		`not json`: 502,
	} {
		final = answer
		polls.Store(5)
		w := draw(`{"model":"public","prompt":"x"}`)
		if w.Code != code || code == 400 && !strings.Contains(w.Body.String(), "content_policy_violation") {
			t.Errorf("%s: %d %s", answer, w.Code, w.Body.String())
		}
	}
	// A failed poll is not read as an answer, even with a ready body.
	final, pollStatus = `{"status":"Ready","result":{"sample":"https://delivery-eu1.bfl.ai/a.png"}}`, 503
	polls.Store(5)
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 502 {
		t.Errorf("poll 503: %d", w.Code)
	}
	pollStatus = 200
	// A task that never finishes is cut at the deadline.
	final = `{"status":"Pending"}`
	bflPollFor = 20 * time.Millisecond
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 502 {
		t.Errorf("never ready: %d", w.Code)
	}
	bflPollFor = time.Second
	// The polling URL may not send the key anywhere but bfl.ai.
	final = `{"status":"Ready","result":{"sample":"https://delivery-eu1.bfl.ai/a.png"}}`
	pollingURL = "https://evil.example/v1/get_result?id=task-1"
	pollKey = ""
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 502 || pollKey != "" {
		t.Errorf("outside bfl.ai: %d key=%q", w.Code, pollKey)
	}
	pollingURL = ""
	for body, want := range map[string]string{
		`{"model":"public","prompt":"x","n":2}`:                        "n is 1",
		`{"model":"public","prompt":"x","response_format":"b64_json"}`: "does not fetch",
		`{"model":"public","prompt":"x","size":"256x256"}`:             "size is",
		`{"model":"public","prompt":"x","style":"vivid"}`:              "quality and style",
		`{"model":"public","prompt":"  "}`:                             "prompt is",
	} {
		if w := draw(body); w.Code != 422 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	c.Models[0].Targets[0].Model = "dall-e-3"
	if w := draw(`{"model":"public","prompt":"x"}`); w.Code != 422 {
		t.Errorf("non-flux model: %d", w.Code)
	}
}

func TestBFLPollTarget(t *testing.T) {
	p := &config.Provider{BaseURL: "https://api.bfl.ai/v1"}
	for url, ok := range map[string]bool{
		"https://api.us1.bfl.ai/v1/get_result?id=a": true,
		"https://api.bfl.ai/v1/get_result?id=a":     true,
		"https://api.bfl.ai.evil.example/x":         false,
		"http://api.us1.bfl.ai/v1/get_result":       false,
		"https://api.us1.bfl.ai:8443/v1/get_result": false,
		"https://user@api.us1.bfl.ai/v1":            false,
		"https://evilbfl.ai/v1":                     false,
	} {
		poll, path, err := bflPollTarget(p, "a", url)
		if (err == nil) != ok {
			t.Errorf("%s: %v", url, err)
		}
		if ok && (poll.BaseURL+path != url || p.BaseURL != "https://api.bfl.ai/v1") {
			t.Errorf("%s became %s%s", url, poll.BaseURL, path)
		}
	}
	if _, path, _ := bflPollTarget(p, "a b", ""); path != "/get_result?id=a+b" {
		t.Errorf("no polling url: %s", path)
	}
}
