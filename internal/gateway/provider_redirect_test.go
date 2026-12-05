package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

func TestProviderRedirectCannotForwardPromptOrCredential(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var leaked atomic.Int32
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				leaked.Add(1)
				io.Copy(io.Discard, r.Body)
				w.WriteHeader(200)
			}))
			defer sink.Close()
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer secret-for-original-provider" {
					t.Error("original credential missing")
				}
				w.Header().Set("Location", sink.URL+"/steal")
				w.WriteHeader(status)
				io.WriteString(w, "provider-redirect-response")
			}))
			defer provider.Close()
			s := fixture(t, provider.URL)
			p := &config.Provider{ID: "source", Protocol: "openai", BaseURL: provider.URL, APIKey: "secret-for-original-provider"}
			response, err := s.forward(context.Background(), p, "/chat/completions", "application/json", []byte(`{"messages":[{"role":"user","content":"confidential prompt"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if leaked.Load() != 0 {
				t.Fatal("provider redirected sensitive request", response.StatusCode, leaked.Load())
			}
			if s.client.CheckRedirect != nil {
				t.Fatal("shared client was mutated")
			}
			// The route gets a 502 that names the redirect, never the
			// Location; the status says which redirect.
			body, _ := io.ReadAll(response.Body)
			if response.StatusCode != http.StatusBadGateway || response.Header.Get("Location") != "" || !strings.Contains(string(body), "redirect ("+strconv.Itoa(status)+")") {
				t.Fatal("redirect not reported as a bad gateway", response.StatusCode, string(body))
			}
		})
	}
}
