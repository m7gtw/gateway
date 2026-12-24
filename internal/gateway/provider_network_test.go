package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func providerNetworkOrigin(t *testing.T, h http.Handler, mtls bool) (*httptest.Server, *config.ProviderNetwork) {
	t.Helper()
	server := httptest.NewUnstartedServer(h)
	server.EnableHTTP2 = true
	policy := &config.ProviderNetwork{CAFileEnv: "NETWORK_CA_FILE"}
	dir := t.TempDir()
	if mtls {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(132), Subject: pkix.Name{CommonName: "network-client"}, NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(parsed)
		server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		certPath, keyPath := filepath.Join(dir, "client.pem"), filepath.Join(dir, "client-key.pem")
		if os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600) != nil || os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600) != nil {
			t.Fatal("write client material")
		}
		t.Setenv("NETWORK_CLIENT_CERT", certPath)
		t.Setenv("NETWORK_CLIENT_KEY", keyPath)
		policy.ClientCertFileEnv, policy.ClientKeyFileEnv = "NETWORK_CLIENT_CERT", "NETWORK_CLIENT_KEY"
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NETWORK_CA_FILE", ca)
	return server, policy
}
func providerNetworkServer(t *testing.T, url string, policy *config.ProviderNetwork, network ...config.Network) *Server {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	hash := sha256.Sum256([]byte(testToken))
	c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true, "provider_network": true}, Keys: []config.Key{{ID: "test", Team: "platform", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}}, Providers: []config.Provider{{ID: "a", Protocol: "openai", BaseURL: url, APIKeyEnv: "TEST_PROVIDER_KEY", Network: policy}}, Models: []config.Model{{ID: "public", Capabilities: []string{"chat"}, Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}}}}
	addTestTextPrices(c, "a", "upstream-model")
	if len(network) > 0 {
		c.Network = network[0]
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(s.CloseIdleConnections)
	return s
}
func TestProviderNetworkActualTLSMTLSHTTPVersionsAndCapturedFiles(t *testing.T) {
	var protocols sync.Map
	origin, policy := providerNetworkOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) != 1 || r.TLS.PeerCertificates[0].Subject.CommonName != "network-client" {
			t.Error("client identity absent")
		}
		protocols.Store(r.Proto, true)
		io.WriteString(w, `{"choices":[]}`)
	}), true)
	s := providerNetworkServer(t, origin.URL+"/v1", policy)
	if err := s.ValidateNetwork(); err != nil {
		t.Fatal(err)
	}
	body := `{"model":"public","messages":[{"role":"user","content":"hi"}]}`
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 {
		t.Fatal("mTLS call failed", got.Code, got.Body.String())
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].HTTPVersion = "http1" })
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 {
		t.Fatal("forced HTTP1 failed", got.Code)
	}
	if _, ok := protocols.Load("HTTP/2.0"); !ok {
		t.Fatal("normal client did not negotiate HTTP2")
	}
	if _, ok := protocols.Load("HTTP/1.1"); !ok {
		t.Fatal("forced client did not preserve HTTP1")
	}
	if err := os.Remove(os.Getenv(policy.ClientKeyFileEnv)); err != nil {
		t.Fatal(err)
	}
	if got := call(s, "POST", "/v1/chat/completions", testToken, body); got.Code != 200 {
		t.Fatal("request reread mounted key", got.Code)
	}
	captured := s.config.Load().Providers[0].Network
	if _, err := captured.CapturedTLS(); err != nil {
		t.Fatal("captured material lost", err)
	}
	candidate, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	if candidate.CaptureProviderNetworks() == nil {
		t.Fatal("reload accepted absent key")
	}
	if _, err := captured.CapturedTLS(); err != nil {
		t.Fatal("rejected candidate mutated active trust")
	}
}
func TestProviderNetworkAtomicSnapshotDoesNotWaitForControlAndRetainsGeneration(t *testing.T) {
	origin, policy := providerNetworkOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"choices":[]}`) }), false)
	s := providerNetworkServer(t, origin.URL+"/v1", policy)
	first := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil))
	old := first.Context().Value(providerNetworkContextKey{}).(*providerNetworkBundle)
	// Positive barrier: hold the exact lock a blocked refresh owns. The request
	// snapshot still completes before the lock is released, without elapsed tests.
	s.controlMu.Lock()
	done := make(chan *http.Request, 1)
	go func() { done <- s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil)) }()
	snapshot := <-done
	s.controlMu.Unlock()
	if s.current(snapshot) != old.config {
		t.Fatal("snapshot became unpaired")
	}
	next, err := cloneConfig(s.config.Load())
	if err != nil {
		t.Fatal(err)
	}
	next.Features["provider_network"] = false
	if err = next.CaptureProviderNetworks(); err != nil {
		t.Fatal(err)
	}
	s.controlMu.Lock()
	err = s.publishProviderNetworkSnapshot(next)
	s.controlMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	fresh := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil))
	if s.current(fresh) != next || fresh.Context().Value(providerNetworkContextKey{}).(*providerNetworkBundle) == old || !old.retired.Load() {
		t.Fatal("publication did not move pair together")
	}
	oldProvider := &s.current(first).Providers[0]
	if err := s.providerNetworkCheck(first.Context(), oldProvider); err != nil {
		t.Fatal("retirement changed admitted operation", err)
	}
	if err := s.providerNetworkCheck(fresh.Context(), &next.Providers[0]); !networkUnavailable(err) || !providerNotSent(err) {
		t.Fatal("new operation ignored disabled policy")
	}
}
func TestProviderNetworkVideoAndCatalogSelectCapturedTLS(t *testing.T) {
	var calls atomic.Int64
	origin, policy := providerNetworkOrigin(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"fixture-model"}]}`)
			return
		}
		io.WriteString(w, `{"id":"task_fixture"}`)
	}), true)
	s := providerNetworkServer(t, origin.URL+"/v1", policy)
	r := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil))
	p := &s.current(r).Providers[0]
	snap, _, err := s.discoverConnection(r.Context(), p)
	if err != nil || len(snap.Models) != 1 {
		t.Fatal("connection catalog ignored captured TLS", err)
	}
	response, err := s.quotaVideoForward(r.Context(), p, "GET", "/video", nil, false)
	if err != nil || response.StatusCode != 200 {
		t.Fatal("direct video path ignored captured TLS", err)
	}
	response.Body.Close()
	if calls.Load() != 2 {
		t.Fatal("unexpected provider sends", calls.Load())
	}
	s.current(r).Features["provider_network"] = false
	// The already captured operation keeps its admission; new publication does not.
	next, _ := cloneConfig(s.current(r))
	s.controlMu.Lock()
	err = s.publishProviderNetworkSnapshot(next)
	s.controlMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	fresh := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil))
	if _, _, err = s.discoverConnection(fresh.Context(), &next.Providers[0]); !networkUnavailable(err) || calls.Load() != 2 {
		t.Fatal("catalog hit bypassed staged transport", err)
	}
}
func TestProviderNetworkLeasePreservesDuplexAndKnownNotSent(t *testing.T) {
	var release atomic.Int64
	body := &providerNetworkTestDuplex{Reader: strings.NewReader("hello")}
	resp := &http.Response{Body: body}
	holdProviderNetwork(resp, func() { release.Add(1) })
	rw, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		t.Fatal("WebSocket body lost writer")
	}
	if _, err := rw.Write([]byte("sent")); err != nil {
		t.Fatal(err)
	}
	rw.Close()
	rw.Close()
	if release.Load() != 1 || body.closed != 1 || body.String() != "sent" {
		t.Fatal("duplex lease close ownership")
	}
	err := &providerNetworkUnavailable{}
	if upstreamErrorStatus(context.Background(), err) != 503 || retryableFailure(err) || !errors.Is(err, errAttemptNotSent) {
		t.Fatal("network refusal became sent/retryable/provider failure")
	}
	w := httptest.NewRecorder()
	writeUpstreamProblem(w, context.Background(), err)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "provider_network_unavailable") {
		t.Fatal("network refusal mislabeled")
	}
}

type providerNetworkTestDuplex struct {
	*strings.Reader
	strings.Builder
	closed int
}

func (b *providerNetworkTestDuplex) Close() error                { b.closed++; return nil }
func (b *providerNetworkTestDuplex) Write(p []byte) (int, error) { return b.Builder.Write(p) }

func TestProviderNetworkPrivateCacheNamespacesAndSemanticBypass(t *testing.T) {
	t.Setenv("NETWORK_PROXY_CAPTURE", "http://first-user:first-secret@proxy.invalid:8080")
	policy := &config.ProviderNetwork{ProxyURLEnv: "NETWORK_PROXY_CAPTURE"}
	if err := policy.Capture(); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Features: map[string]bool{"provider_network": true}, Providers: []config.Provider{{ID: "p", Protocol: "openai", BaseURL: "https://provider.invalid", APIKey: "same-key", Network: policy}}, Models: []config.Model{{ID: "answer", Targets: []config.Target{{Provider: "p", Model: "model"}}}, {ID: "embedding", Targets: []config.Target{{Provider: "p", Model: "embed"}}}, {ID: "router", AutoRoute: &config.AutoRoute{EmbeddingModel: "embedding"}}}}
	priorProvider := providerCredentialIdentity(&c.Providers[0])
	priorConnections := targetConnections(c, &c.Models[1])
	priorIndex := autoRouteIndexKey(c, &c.Models[2])
	cache := newExactResponseCache()
	priorExact := cache.snapshotIdentity(c)
	t.Setenv("NETWORK_PROXY_CAPTURE", "http://second-user:second-secret@proxy.invalid:8080")
	next := config.CloneProviderNetwork(policy)
	if err := next.Capture(); err != nil {
		t.Fatal(err)
	}
	c.Providers[0].Network = next
	if string(priorProvider) == string(providerCredentialIdentity(&c.Providers[0])) || string(priorConnections) == string(targetConnections(c, &c.Models[1])) || priorIndex == autoRouteIndexKey(c, &c.Models[2]) || priorExact == cache.snapshotIdentity(c) {
		t.Fatal("same-reference material rotation reused an account namespace")
	}
	legacy := c.Providers[0]
	legacy.Network = nil
	if string(providerCredentialIdentity(&legacy)) != legacy.APIKey {
		t.Fatal("unprofiled credential namespace changed")
	}
	if !modelProviderNetworkReady(c, &c.Models[0]) {
		t.Fatal("valid captured profile ineligible")
	}
	c.Features["provider_network"] = false
	if modelProviderNetworkReady(c, &c.Models[0]) {
		t.Fatal("flag off can consume warmed exact data")
	}
	c.Features["provider_network"] = true
	c.Providers[0].Network = &config.ProviderNetwork{}
	if modelProviderNetworkReady(c, &c.Models[0]) {
		t.Fatal("missing capture can consume warmed exact data")
	}
	s := fixture(t, "http://127.0.0.1:1/v1")
	sc := s.config.Load()
	sc.Providers[0].Network = policy
	sc.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true}
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if s.prepareSemanticCache(r, &sc.Keys[0], "public", &sc.Models[0], map[string]json.RawMessage{}, nil, false, "") != nil {
		t.Fatal("profiled answer used semantic cache")
	}
}
