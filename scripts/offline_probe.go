// offline_probe is a synthetic UI/core probe for an isolated gateway container.
// It uses only the standard library and never connects outside IPv4 loopback.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

func main() {
	if err := probe(); err != nil {
		fmt.Fprintln(os.Stderr, "offline UI/core probe failed:", err)
		os.Exit(1)
	}
	fmt.Println("offline UI/core probe PASS: health, embedded assets, contract, authorization and one synthetic provider request")
}
func demand(ok bool, detail string) error {
	if !ok {
		return errors.New(detail)
	}
	return nil
}
func probe() error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	key, providerKey := os.Getenv("OFFLINE_PROBE_CLIENT_KEY"), os.Getenv("GATEWAY_OFFLINE_PROVIDER_KEY")
	if len(key) < 32 || len(providerKey) < 32 {
		return errors.New("synthetic credentials missing")
	}
	var calls atomic.Int32
	var providerValid atomic.Bool
	listener, err := net.Listen("tcp4", "127.0.0.1:19090")
	if err != nil {
		return errors.New("synthetic provider listener unavailable")
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct {
			Model    string                           `json:"model"`
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		valid := err == nil && r.Method == "POST" && r.URL.Path == "/v1/chat/completions" && r.Header.Get("Authorization") == "Bearer "+providerKey && r.Header.Get("X-Request-Id") == "offline-probe-request" && strings.Contains(r.Header.Get("traceparent"), "1234567890abcdef1234567890abcdef") && body.Model == "offline-model" && len(body.Messages) == 1 && body.Messages[0].Role == "user" && body.Messages[0].Content == "synthetic-offline-input"
		providerValid.Store(valid)
		if !valid {
			http.Error(w, "synthetic contract mismatch", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"offline-synthetic","object":"chat.completion","created":1,"model":"offline-model","choices":[{"index":0,"message":{"role":"assistant","content":"synthetic-offline-output"},"finish_reason":"stop"}]}`)
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	defer func() { _ = server.Close(); <-done }()
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil || host != "127.0.0.1" {
			return nil, errors.New("non-loopback address rejected")
		}
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, address)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request := func(path, auth string, payload []byte) (int, []byte, http.Header, error) {
		method := "GET"
		if payload != nil {
			method = "POST"
		}
		r, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:8080"+path, bytes.NewReader(payload))
		if err != nil {
			return 0, nil, nil, err
		}
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Request-Id", "offline-probe-request")
		r.Header.Set("traceparent", "00-1234567890abcdef1234567890abcdef-1234567890abcdef-01")
		response, err := client.Do(r)
		if err != nil {
			return 0, nil, nil, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		return response.StatusCode, body, response.Header, err
	}
	status, _, _, err := request("/health/ready", "", nil)
	if err != nil {
		return errors.New("gateway readiness request failed")
	}
	if err = demand(status == 200, "gateway not ready"); err != nil {
		return err
	}
	status, body, head, err := request("/ui", "", nil)
	if err != nil {
		return err
	}
	if err = demand(status == 200 && head.Get("Content-Security-Policy") != "", "embedded UI/CSP unavailable"); err != nil {
		return err
	}
	scripts := regexp.MustCompile(`(?s)<script type="module">(.*?)</script>`).FindAllSubmatch(body, -1)
	styles := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindAllSubmatch(body, -1)
	if err = demand(len(scripts) == 1 && len(styles) == 1, "closed inline UI assets missing"); err != nil {
		return err
	}
	for _, asset := range [][]byte{scripts[0][1], styles[0][1]} {
		sum := sha256.Sum256(asset)
		if err = demand(strings.Contains(head.Get("Content-Security-Policy"), "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'"), "inline UI/CSP hash mismatch"); err != nil {
			return err
		}
	}
	status, body, _, err = request("/ui/asset-manifest.json", "", nil)
	var manifest map[string]struct {
		File string
		CSS  []string
	}
	if err != nil {
		return err
	}
	if err = demand(status == 200 && json.Unmarshal(body, &manifest) == nil && len(manifest) == 1, "embedded asset manifest unavailable"); err != nil {
		return err
	}
	entry := manifest["index.html"]
	if err = demand(len(entry.CSS) == 1, "embedded stylesheet manifest missing"); err != nil {
		return err
	}
	for _, asset := range []string{entry.File, entry.CSS[0]} {
		if err = demand(regexp.MustCompile(`^assets/[A-Za-z0-9_-]+\.(js|css)$`).MatchString(asset), "unsafe embedded asset path"); err != nil {
			return err
		}
		status, body, _, err = request("/ui/"+asset, "", nil)
		if err != nil {
			return err
		}
		if err = demand(status == 200 && len(body) > 0, "embedded UI asset unavailable"); err != nil {
			return err
		}
	}
	status, body, _, err = request("/openapi.yaml", "", nil)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(body)
	if err = demand(status == 200 && hex.EncodeToString(digest[:]) == os.Getenv("OFFLINE_PROBE_OPENAPI_SHA256"), "embedded OpenAPI differs from bundle"); err != nil {
		return err
	}
	payload := []byte(`{"model":"offline-chat","messages":[{"role":"user","content":"synthetic-offline-input"}]}`)
	status, _, _, err = request("/v1/chat/completions", "synthetic-invalid-key", payload)
	if err != nil {
		return err
	}
	if err = demand(status == 401 && calls.Load() == 0, "authorization denial reached provider"); err != nil {
		return err
	}
	status, body, head, err = request("/v1/chat/completions", key, payload)
	if err != nil {
		return err
	}
	return demand(status == 200 && bytes.Contains(body, []byte("synthetic-offline-output")) && head.Get("X-Request-Id") == "offline-probe-request" && calls.Load() == 1 && providerValid.Load(), "synthetic inference contract failed")
}
