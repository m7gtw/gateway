package cachebackend

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func tlsBridge(t *testing.T, target string) (address, certFile, keyFile string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "cache.local"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, DNSNames: []string{"cache.local"}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, public, private)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(private)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile = filepath.Join(dir, "certificate.pem")
	keyFile = filepath.Join(dir, "key.pem")
	if err = os.WriteFile(certFile, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(keyFile, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certPEM)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	var wg sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, client)
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer client.Close()
				_ = client.SetDeadline(time.Now().Add(3 * time.Second))
				upstream, err := net.DialTimeout("tcp", target, time.Second)
				if err != nil {
					return
				}
				defer upstream.Close()
				mu.Lock()
				conns = append(conns, upstream)
				mu.Unlock()
				_ = upstream.SetDeadline(time.Now().Add(3 * time.Second))
				copyDone := make(chan struct{})
				go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close(); close(copyDone) }()
				_, _ = io.Copy(client, upstream)
				_ = client.Close()
				<-copyDone
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
		mu.Lock()
		for _, conn := range conns {
			_ = conn.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return listener.Addr().String(), certFile, keyFile
}

func TestRealBackendsTLSAndMutualTLSValidation(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			env := "GATEWAY_TEST_REDIS_URL"
			if kind == "memcached" {
				env = "GATEWAY_TEST_MEMCACHED_ADDRESS"
			}
			endpoint := os.Getenv(env)
			if endpoint == "" {
				t.Skip("set " + env + " for real-service TLS integration")
			}
			target := strings.TrimPrefix(endpoint, "redis://")
			target = strings.TrimSuffix(target, "/0")
			address, certFile, keyFile := tlsBridge(t, target)
			t.Setenv("TLS_CACHE_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			cfg := config.CacheBackendConfig{Backend: kind, Namespace: "tls_validation", KeyEnv: "TLS_CACHE_KEY", Timeout: "1s", TLS: config.CacheTLSConfig{Enabled: true, CAFile: certFile, ServerName: "cache.local", CertFile: certFile, KeyFile: keyFile}}
			if kind == "redis" {
				t.Setenv("TLS_CACHE_URL", "rediss://"+address+"/0")
				cfg.URLEnv = "TLS_CACHE_URL"
			} else {
				cfg.Addresses = []string{address}
			}
			b, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			ctx := context.Background()
			identity := sha256.Sum256([]byte("TLSconfig"))
			if err = b.Validate(ctx, identity); err != nil {
				t.Fatal("trusted mutual TLS rejected", err)
			}
			wrong := cfg
			wrong.TLS.ServerName = "attacker.invalid"
			invalid, err := New(wrong)
			if err == nil {
				defer invalid.Close()
				if invalid.Ping(ctx) == nil {
					t.Fatal("invalid TLS hostname trusted")
				}
			}
			noClient := cfg
			noClient.TLS.CertFile = ""
			noClient.TLS.KeyFile = ""
			invalid, err = New(noClient)
			if err == nil {
				defer invalid.Close()
				if invalid.Ping(ctx) == nil {
					t.Fatal("missing required client certificate accepted")
				}
			}
			badCA := cfg
			badCA.TLS.CAFile = filepath.Join(t.TempDir(), "missing.pem")
			invalid, err = New(badCA)
			if err == nil {
				defer invalid.Close()
				if invalid.Ping(ctx) == nil {
					t.Fatal("missing CA trusted")
				}
			}
		})
	}
}
