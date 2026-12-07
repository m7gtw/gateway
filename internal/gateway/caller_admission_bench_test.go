package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

// admitAllRepository admits every RPM request, so the benchmark measures
// the admission path and not a counter store.
type admitAllRepository struct{ quotarepo.Repository }

func (admitAllRepository) AdmitRPM(context.Context, []config.RatePolicy) error { return nil }

// BenchmarkCallerAdmission measures callerFor for one chat request of a
// static key: authentication, scope, plan, attribution and the key's
// limits. "limits_off" is the shipped default (no rate or concurrency
// feature); "limits_on" has an RPM policy and a max_concurrent cap on the key.
func BenchmarkCallerAdmission(b *testing.B) {
	for _, limits := range []bool{false, true} {
		name := "limits_off"
		if limits {
			name = "limits_on"
		}
		b.Run(name, func(b *testing.B) {
			hash := sha256.Sum256([]byte(testToken))
			c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true},
				Keys:      []config.Key{{ID: "test", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}},
				Models:    []config.Model{{ID: "public", Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}}},
				Providers: []config.Provider{{ID: "a", Protocol: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}}}
			if limits {
				c.Features["rate_limits"], c.Features["concurrency_limits"] = true, true
				c.RatePolicies = []config.RatePolicy{{ID: "key-limits", Subject: "key", SubjectID: c.Keys[0].ID, RPM: 1_000_000, MaxConcurrent: 8}}
			}
			s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if limits {
				s.SetQuotaRepository(admitAllRepository{})
			}
			cfg, network := s.providerNetworkSnapshot()
			base := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			base.Header.Set("Authorization", "Bearer "+testToken)
			w := &discardWriter{header: http.Header{}}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				u := &usageState{}
				r := base.WithContext(&requestRoot{Context: base.Context(), config: cfg, network: network, usage: u})
				if s.callerFor(w, r, "route:chat") == nil {
					b.Fatal("the request was refused")
				}
				u.releaseConcurrency()
			}
		})
	}
}
