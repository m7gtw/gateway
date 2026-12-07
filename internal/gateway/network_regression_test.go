package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testwait"
)

// A boot-only infrastructure field must still obey the immutable snapshot
// contract: an editor's candidate cannot change the active/base pool config.
func TestReviewStorageSnapshotDoesNotAliasPoolMinimum(t *testing.T) {
	minimum := int32(2)
	base := &config.Config{Storage: config.Storage{Database: config.DatabaseConfig{MinConns: &minimum}}}
	candidate, err := cloneConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	*candidate.Storage.Database.MinConns = 9
	if *base.Storage.Database.MinConns != 2 {
		t.Fatal("candidate mutation changed the immutable base PostgreSQL pool minimum")
	}
}

// Auto_migrate is a *bool too; a candidate must not alias the boot value.
func TestReviewStorageSnapshotDoesNotAliasAutoMigrate(t *testing.T) {
	off := false
	base := &config.Config{Storage: config.Storage{Database: config.DatabaseConfig{AutoMigrate: &off}}}
	candidate, err := cloneConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	*candidate.Storage.Database.AutoMigrate = true
	if base.Storage.Database.AutoMigrateEnabled() {
		t.Fatal("candidate mutation changed the immutable base auto_migrate")
	}
}

// An mTLS configuration must supply a real client identity, while continuing
// to verify the server independently. Client authentication is not trust.
func TestReviewUpstreamMTLSRequiresClientIdentity(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(31337), Subject: pkix.Name{CommonName: "gateway-review-client"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	clientCert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(clientCert)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) != 1 || r.TLS.PeerCertificates[0].Subject.CommonName != "gateway-review-client" {
			t.Error("missing or wrong verified client identity")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	upstream.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clientRoots, MinVersion: tls.VersionTLS12}
	upstream.StartTLS()
	defer upstream.Close()
	paths := []string{"server.pem", "client.pem", "client-key.pem"}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	contents := [][]byte{pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})}
	envs := []string{"REVIEW_SERVER_CA", "REVIEW_CLIENT_CERT", "REVIEW_CLIENT_KEY"}
	for i, name := range paths {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, contents[i], 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(envs[i], path)
	}
	plain, err := upstreamClient(config.Network{CAFileEnv: envs[0]})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.CloseIdleConnections()
	if r, err := plain.Get(upstream.URL); err == nil {
		r.Body.Close()
		t.Fatal("server accepted transport without required client identity")
	}
	authenticated, err := upstreamClient(config.Network{CAFileEnv: envs[0], ClientCertFileEnv: envs[1], ClientKeyFileEnv: envs[2]})
	if err != nil {
		t.Fatal(err)
	}
	defer authenticated.CloseIdleConnections()
	r, err := authenticated.Get(upstream.URL)
	if err != nil {
		t.Fatal("valid mutual TLS identity rejected", err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusNoContent {
		t.Fatal(r.StatusCode)
	}
}

// Receipt of HTTP headers does not end the total deadline. A stalled stream
// must terminate, preserve bytes already delivered, and never start a fallback.
func TestReviewConfiguredDeadlineEndsStreamWithoutFallback(t *testing.T) {
	var fallback atomic.Int32
	upstreamCanceled := make(chan struct{}, 1)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[]}\n\n")
		w.(http.Flusher).Flush()
		testwait.Gone(t, r)
		upstreamCanceled <- struct{}{}
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallback.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer second.Close()
	s := fixture(t, first.URL, second.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Network.RequestTimeout = "150ms" })
	start := time.Now()
	r := call(s, http.MethodPost, "/v1/chat/completions", testToken, `{"model":"public","stream":true,"messages":[{"role":"user","content":"synthetic"}]}`)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "data:") || strings.Contains(r.Body.String(), "[DONE]") {
		t.Fatalf("stream was replaced or completion invented: status=%d body=%q", r.Code, r.Body.String())
	}
	if fallback.Load() != 0 || time.Since(start) > 2*time.Second {
		t.Fatalf("stream deadline/fallback violated: fallback=%d elapsed=%s", fallback.Load(), time.Since(start))
	}
	select {
	case <-upstreamCanceled:
	case <-time.After(time.Second):
		t.Fatal("stream deadline failed to cancel upstream")
	}
}

// Caller cancellation is the upper bound even if an alias permits a longer
// timeout; transport setup must not detach inference from its caller.
func TestReviewAliasTimeoutCannotExtendCallerDeadline(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		testwait.Gone(t, r)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Models[0].RequestTimeout = "5s" })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"synthetic"}]}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+testToken)
	response := httptest.NewRecorder()
	start := time.Now()
	s.Handler().ServeHTTP(response, req)
	if response.Code < 400 || time.Since(start) > time.Second {
		t.Fatalf("alias extended caller deadline: status=%d elapsed=%s", response.Code, time.Since(start))
	}
}
