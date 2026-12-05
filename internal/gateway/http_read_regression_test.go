package gateway

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPReadReviewGatewaySlowBodyCannotRetainAdmission(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[]}`)
	}))
	defer provider.Close()
	s := fixture(t, provider.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].Capabilities = []string{"embeddings"} })
	server := httptest.NewUnstartedServer(s.Handler())
	server.Config.ReadTimeout = 40 * time.Millisecond
	server.Start()
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	fmt.Fprintf(conn, "POST /v1/embeddings HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{", address, testToken)
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal("slow ingress did not end", err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode < 400 || calls.Load() != 0 || len(s.heavyLimit) != 0 {
		t.Fatalf("partial ingress escaped bound: status=%d calls=%d slots=%d", response.StatusCode, calls.Load(), len(s.heavyLimit))
	}
	request, _ := http.NewRequest("POST", server.URL+"/v1/embeddings", strings.NewReader(`{"model":"public","input":"synthetic-only"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+testToken)
	response, err = server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || calls.Load() != 1 {
		t.Fatalf("valid inverse ingress changed: status=%d calls=%d", response.StatusCode, calls.Load())
	}
}
func TestHTTPReadReviewGatewayStreamOutlivesBodyReadBudget(t *testing.T) {
	const stream = "data: {\"choices\":[]}\n\ndata: [DONE]\n\n"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[]}\n\n")
		w.(http.Flusher).Flush()
		timer := time.NewTimer(90 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer provider.Close()
	s := fixture(t, provider.URL)
	server := httptest.NewUnstartedServer(s.Handler())
	server.Config.ReadTimeout = 30 * time.Millisecond
	server.Start()
	defer server.Close()
	request, _ := http.NewRequest("POST", server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"public","stream":true,"messages":[{"role":"user","content":"synthetic-only"}]}`))
	request.Header.Set("Authorization", "Bearer "+testToken)
	client := server.Client()
	client.Timeout = time.Second
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 || string(body) != stream {
		t.Fatalf("response stream was tied to ingress budget: body=%q error=%v status=%d", body, err, response.StatusCode)
	}
	models, _ := http.NewRequest("GET", server.URL+"/v1/models", nil)
	models.Header.Set("Authorization", "Bearer "+testToken)
	response, err = client.Do(models)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("next request lost keepalive semantics")
	}
}
func TestHTTPReadReviewChatRequiresWholeBoundedJSONBeforeProvider(t *testing.T) {
	s := fixture(t, "https://synthetic.example/v1")
	var calls atomic.Int32
	s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[]}`))}, nil
	})
	body := `{"model":"public","messages":[{"role":"user","content":"synthetic-only"}]}`
	for name, suffix := range map[string]string{
		"second object":        `{"unexpected":"second-object"}`,
		"trailing junk":        `not-json`,
		"oversized whitespace": strings.Repeat(" ", (1<<20)+1),
	} {
		t.Run(name, func(t *testing.T) {
			got := call(s, "POST", "/v1/chat/completions", testToken, body+suffix)
			if got.Code != 400 || calls.Load() != 0 {
				t.Fatalf("ambiguous/unbounded chat JSON reached provider: status=%d calls=%d", got.Code, calls.Load())
			}
		})
	}
	got := call(s, "POST", "/v1/chat/completions", testToken, body+" \r\n\t ")
	if got.Code != 200 || calls.Load() != 1 {
		t.Fatalf("bounded JSON whitespace rejected or sent twice: status=%d calls=%d", got.Code, calls.Load())
	}
}
