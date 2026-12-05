package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderNetworkAuthenticatedProxyErrorPrivacy(t *testing.T) {
	for _, password := range []string{"p", "long-private-password-that-is-not-shown"} {
		t.Run(fmt.Sprint(len(password)), func(t *testing.T) {
			expected := "Basic " + base64.StdEncoding.EncodeToString([]byte("private-user:"+password))
			var proxyCalls, originCalls atomic.Int64
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originCalls.Add(1)
				if r.Header.Get("Proxy-Authorization") != "" {
					t.Error("proxy credential reached direct origin")
				}
				w.Header().Set("X-Origin-Detail", "visible")
				w.WriteHeader(418)
				io.WriteString(w, `{"error":{"message":"ordinary origin error"}}`)
			}))
			defer origin.Close()
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyCalls.Add(1)
				if r.Header.Get("Proxy-Authorization") != expected {
					t.Error("positive proxy authentication witness absent")
				}
				w.Header().Set("X-Proxy-Echo", expected)
				w.Header().Set("Retry-After", expected)
				w.WriteHeader(407)
				fmt.Fprintf(w, `{"error":{"message":%q}}`, expected)
			}))
			defer proxy.Close()
			u, _ := url.Parse(proxy.URL)
			u.User = url.UserPassword("private-user", password)
			t.Setenv("NETWORK_PRIVACY_PROXY", u.String())
			policy := &config.ProviderNetwork{ProxyURLEnv: "NETWORK_PRIVACY_PROXY"}
			s := providerNetworkServer(t, origin.URL+"/v1", policy)
			got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
			if got.Code != 407 || !strings.Contains(got.Body.String(), "provider_proxy_error_withheld") || strings.Contains(got.Body.String(), expected) || got.Header().Get("X-Proxy-Echo") != "" || got.Header().Get("Retry-After") != "" || proxyCalls.Load() != 1 || originCalls.Load() != 0 {
				t.Fatal("proxy error privacy boundary failed", got.Code, proxyCalls.Load(), originCalls.Load())
			}
			// Direct bypass deliberately retains ordinary origin errors and sends no
			// proxy credentials; it must not inherit the authenticated-proxy sanitizer.
			direct := config.CloneProviderNetwork(policy)
			host, _ := url.Parse(origin.URL)
			direct.NoProxy = []string{host.Hostname()}
			if err := direct.Capture(); err != nil {
				t.Fatal(err)
			}
			next, err := cloneConfig(s.config.Load())
			if err != nil {
				t.Fatal(err)
			}
			next.Providers[0].Network = direct
			s.controlMu.Lock()
			err = s.publishProviderNetworkSnapshot(next)
			s.controlMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			fresh := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil))
			client, release, err := s.providerNetworkClient(fresh.Context(), &next.Providers[0])
			if err != nil {
				t.Fatal(err)
			}
			// Observe headers directly at the transport boundary. The normal
			// inference relay has its own independent public-header allowlist.
			resp, err := client.Get(origin.URL + "/direct")
			if err != nil {
				release()
				t.Fatal(err)
			}
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			release()
			if resp.StatusCode != 418 || !strings.Contains(string(data), "ordinary origin error") || resp.Header.Get("X-Origin-Detail") != "visible" || proxyCalls.Load() != 1 || originCalls.Load() != 1 {
				t.Fatal("no_proxy changed unproxied error behavior", resp.StatusCode, proxyCalls.Load(), originCalls.Load())
			}
		})
	}
}
func TestProviderNetworkProxyPrivacyNativeVideoCatalogAndTransportCause(t *testing.T) {
	secret := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != secret {
			t.Error("proxy authentication absent")
		}
		w.Header().Set("X-Proxy-Echo", secret)
		if r.Header.Get("Upgrade") == "websocket" {
			w.WriteHeader(200)
		} else {
			w.WriteHeader(407)
		}
		io.WriteString(w, secret)
	}))
	defer proxy.Close()
	u, _ := url.Parse(proxy.URL)
	u.User = url.UserPassword("u", "p")
	t.Setenv("NETWORK_NATIVE_PROXY", u.String())
	s := providerNetworkServer(t, "http://127.0.0.1:1/v1", &config.ProviderNetwork{ProxyURLEnv: "NETWORK_NATIVE_PROXY"})
	r := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil))
	p := &s.current(r).Providers[0]
	resp, err := s.quotaVideoForward(r.Context(), p, "GET", "/poll", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 407 || strings.Contains(string(body), secret) || !strings.Contains(string(body), "provider_proxy_error_withheld") || resp.Header.Get("X-Proxy-Echo") != "" {
		t.Fatal("video proxy error leaked")
	}
	if _, _, err = s.discoverConnection(r.Context(), p); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("catalog proxy error leaked or accepted", err)
	}
	for _, protocol := range []string{"openai", "anthropic", "gemini"} {
		copy := *p
		copy.Protocol = protocol
		client, release, err := s.providerNetworkClient(r.Context(), &copy)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequestWithContext(r.Context(), "GET", copy.BaseURL+"/realtime", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		resp, err := client.Do(req)
		if err != nil {
			release()
			t.Fatal(err)
		}
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		release()
		if resp.StatusCode != 200 || strings.Contains(string(body), secret) || !strings.Contains(string(body), "provider_proxy_error_withheld") || resp.Header.Get("X-Proxy-Echo") != "" {
			t.Fatal("non101 native handshake error leaked", protocol)
		}
	}
	malicious := errors.New("CONNECT reason PRIVATE_PROXY_SECRET")
	wrapped := fmt.Errorf("outer: %w", &url.Error{Op: "Get", URL: "https://provider.invalid", Err: &providerProxyTransportError{cause: malicious}})
	if upstreamCause(wrapped) != "provider proxy transport unavailable" || !errors.Is(wrapped, malicious) {
		t.Fatal("private transport cause escaped or classification lost")
	}
	canceled := &providerProxyTransportError{cause: context.Canceled}
	if !errors.Is(canceled, context.Canceled) {
		t.Fatal("client cancellation identity lost")
	}
}

func TestProviderNetworkUnauthenticatedProxyPreservesErrors(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("unexpected proxy authentication")
		}
		w.Header().Set("X-Ordinary-Proxy", "visible")
		w.WriteHeader(407)
		io.WriteString(w, "ordinary unauthenticated proxy error")
	}))
	defer proxy.Close()
	t.Setenv("NETWORK_UNAUTH_PROXY", proxy.URL)
	s := providerNetworkServer(t, "http://127.0.0.1:1/v1", &config.ProviderNetwork{ProxyURLEnv: "NETWORK_UNAUTH_PROXY"})
	r := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/", nil))
	client, release, err := s.providerNetworkClient(r.Context(), &s.current(r).Providers[0])
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	resp, err := client.Get("http://127.0.0.1:1/test")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 407 || string(data) != "ordinary unauthenticated proxy error" || resp.Header.Get("X-Ordinary-Proxy") != "visible" {
		t.Fatal("non-authenticated proxy behavior changed")
	}
}

func TestProviderNetworkInheritedAuthenticatedProxyPrivacy(t *testing.T) {
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))
	var calls atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Proxy-Authorization") != expected {
			t.Error("captured inherited authentication absent")
		}
		w.Header().Set("X-Proxy-Echo", expected)
		w.WriteHeader(407)
		io.WriteString(w, expected)
	}))
	defer proxy.Close()
	u, _ := url.Parse(proxy.URL)
	u.User = url.UserPassword("u", "p")
	t.Setenv("NETWORK_GLOBAL_PROXY", u.String())
	s := providerNetworkServer(t, "http://127.0.0.1:1/v1", nil, config.Network{ProxyURLEnv: "NETWORK_GLOBAL_PROXY"})
	// Neither privacy nor transport selection may re-resolve this new value.
	t.Setenv("NETWORK_GLOBAL_PROXY", "http://changed-user:changed-password@127.0.0.1:1")
	for _, version := range []string{"auto", "http1"} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Providers[0].HTTPVersion = version })
		got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"public","messages":[{"role":"user","content":"hi"}]}`)
		if got.Code != 407 || !strings.Contains(got.Body.String(), "provider_proxy_error_withheld") || strings.Contains(got.Body.String(), expected) || got.Header().Get("X-Proxy-Echo") != "" {
			t.Fatal("inherited owned proxy privacy failed", version, got.Code)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("inherited transport changed captured proxy selection", calls.Load())
	}
}
