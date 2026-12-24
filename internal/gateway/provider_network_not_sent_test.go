package gateway

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/quotarepo"
)

type providerNetworkLateTransport struct {
	base    *http.Transport
	before  func(*http.Request)
	failAll bool
}

func (t *providerNetworkLateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.failAll || strings.Contains(r.URL.Path, "/unsent/") {
		return nil, &providerNetworkUnavailable{}
	}
	if t.before != nil {
		t.before(r)
	}
	return t.base.RoundTrip(r)
}
func (t *providerNetworkLateTransport) CloseIdleConnections() {
	if t.base != nil {
		t.base.CloseIdleConnections()
	}
}
func TestProviderNetworkGeminiNoSentAndFallbackValuation(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "early", true: "late"}[late], func(t *testing.T) {
			var sent atomic.Int64
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`)
			}))
			defer origin.Close()
			var policy *config.ProviderNetwork
			if !late {
				policy = &config.ProviderNetwork{}
			}
			s := providerNetworkServer(t, origin.URL+"/unsent/v1beta", policy)
			c := s.config.Load()
			c.Features["gemini_generate_content"], c.Features["usage_valuation"] = true, true
			c.Providers[0].Protocol = "gemini"
			c.Models[0].Capabilities = []string{"generate_content"}
			c.Providers[0].ID = "first"
			c.Models[0].Targets[0].Provider = "first"
			c.Providers = append(c.Providers, config.Provider{ID: "second", Protocol: "gemini", BaseURL: origin.URL + "/v1beta", APIKeyEnv: "TEST_PROVIDER_KEY"})
			c.Models[0].Targets = append(c.Models[0].Targets, config.Target{Provider: "second", Model: "upstream-model"})
			addTestTextPrices(c, "first", "upstream-model")
			addTestTextPrices(c, "second", "upstream-model")
			next, err := cloneConfig(c)
			if err != nil {
				t.Fatal(err)
			}
			if !late {
				next.Features["provider_network"] = false
			}
			s.controlMu.Lock()
			err = s.publishProviderNetworkSnapshot(next)
			s.controlMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			transport := &providerNetworkLateTransport{base: &http.Transport{}, before: func(r *http.Request) {
				u, _ := r.Context().Value(usageContextKey{}).(*usageState)
				if u == nil || u.attempts != 0 || u.sends != 1 || u.targetSwitches != 0 || u.valuation == nil || u.valuation.attempts != 1 {
					t.Error("unsent Gemini target tainted dispatch/valuation")
				}
			}}
			defer transport.CloseIdleConnections()
			s.client.Transport = transport
			var logs bytes.Buffer
			s.log = slog.New(slog.NewJSONHandler(&logs, nil))
			request := func() *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/v1beta/models/public:generateContent", strings.NewReader(`{"contents":[{"parts":[{"text":"hello"}]}]}`))
				r.Header.Set("Authorization", "Bearer "+testToken)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			got := request()
			if got.Code != 200 || sent.Load() != 1 || strings.Count(logs.String(), `"msg":"upstream_attempt"`) != 1 || strings.Contains(logs.String(), `"provider":"first"`) {
				t.Fatal("Gemini known-unsent fallback invented call records", got.Code, sent.Load(), logs.String())
			}
			// With no lawful fallback the same admission outcome is finite503 and
			// emits no provider call; the previously successful B is not replayed.
			single, err := cloneConfig(s.config.Load())
			if err != nil {
				t.Fatal(err)
			}
			single.Models[0].Targets = single.Models[0].Targets[:1]
			s.controlMu.Lock()
			err = s.publishProviderNetworkSnapshot(single)
			s.controlMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			logs.Reset()
			got = request()
			if got.Code != 503 || !strings.Contains(got.Body.String(), "provider_network_unavailable") || sent.Load() != 1 || strings.Contains(logs.String(), `"msg":"upstream_attempt"`) {
				t.Fatal("Gemini refusal invented an upstream attempt", got.Code, sent.Load(), logs.String())
			}
		})
	}
}
func TestProviderNetworkResourceNoSentSuppressesCallRecords(t *testing.T) {
	for _, late := range []bool{false, true} {
		var policy *config.ProviderNetwork
		if !late {
			policy = &config.ProviderNetwork{}
		}
		s := providerNetworkServer(t, "http://127.0.0.1:1/v1", policy)
		if !late {
			next, _ := cloneConfig(s.config.Load())
			next.Features["provider_network"] = false
			s.controlMu.Lock()
			err := s.publishProviderNetworkSnapshot(next)
			s.controlMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		if late {
			s.client.Transport = &providerNetworkLateTransport{failAll: true}
		}
		var logs bytes.Buffer
		s.log = slog.New(slog.NewJSONHandler(&logs, nil))
		r := s.withProviderNetworkSnapshot(httptest.NewRequest("GET", "http://gateway/resource", nil))
		p := &s.current(r).Providers[0]
		w := httptest.NewRecorder()
		s.relayConversation(w, r, p, "owner", "GET", "/conversations/id", nil)
		if w.Code != 503 || !strings.Contains(w.Body.String(), "provider_network_unavailable") {
			t.Fatal("conversation refusal not finite", w.Code)
		}
		if _, err := s.containerCall(r.Context(), p, "GET", "/containers/id", "", nil); !networkUnavailable(err) {
			t.Fatal("container refusal not known-unsent", err)
		}
		if strings.Contains(logs.String(), `"msg":"upstream_attempt"`) {
			t.Fatal("resource refusal emitted provider attempt", logs.String())
		}
	}
}

type providerNetworkVideoRepository struct {
	quotarepo.Repository
	job             quotarepo.QuotaVideoJob
	claims, updates int
}

func (f *providerNetworkVideoRepository) QuotaSubjectExists(_ context.Context, subject, id string) (bool, error) {
	return subject == "team" && id == "platform", nil
}

func (f *providerNetworkVideoRepository) QuotaVideoJob(context.Context, string, string, string) (quotarepo.QuotaVideoJob, error) {
	return f.job, nil
}
func (f *providerNetworkVideoRepository) ClaimQuotaVideo(_ context.Context, _, _, _, lease string, version int64) (quotarepo.QuotaVideoJob, error) {
	f.claims++
	j := f.job
	j.Lease = lease
	return j, nil
}
func (f *providerNetworkVideoRepository) UpdateQuotaVideo(_ context.Context, j quotarepo.QuotaVideoJob, state, provider, proof string) (quotarepo.QuotaVideoJob, error) {
	f.updates++
	if state != f.job.State || provider != f.job.ProviderJobID || proof != f.job.TerminalProof || j.ReservationID != f.job.ReservationID || j.Lease == "" {
		return j, io.ErrUnexpectedEOF
	}
	j.State, j.ProviderJobID, j.TerminalProof = state, provider, proof
	j.Lease = ""
	f.job = j
	return j, nil
}
func TestProviderNetworkVideoObservationPreservesPinnedProof(t *testing.T) {
	for _, late := range []bool{false, true} {
		var policy *config.ProviderNetwork
		if !late {
			policy = &config.ProviderNetwork{}
		}
		s := providerNetworkServer(t, "http://127.0.0.1:1/v1", policy)
		c := s.config.Load()
		c.Features["quota_video"], c.Features["video_generation"] = true, true
		c.Providers[0].Protocol = "runway"
		c.Providers[0].APIVersion = "2024-11-06"
		c.Models[0].Capabilities = []string{"video"}
		c.Models[0].Targets[0].Model = "gen4.5"
		c.Models[0].Targets[0].Paths = map[string]string{"video": "/text_to_video"}
		next, err := cloneConfig(c)
		if err != nil {
			t.Fatal(err)
		}
		if !late {
			next.Features["provider_network"] = false
		}
		s.controlMu.Lock()
		err = s.publishProviderNetworkSnapshot(next)
		s.controlMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		repository := &providerNetworkVideoRepository{job: quotarepo.QuotaVideoJob{ID: strings.Repeat("a", 32), KeyID: "test", TeamID: "platform", Model: "public", ProviderID: "a", ProviderJobID: "task-fixture", UpstreamModel: "gen4.5", Connection: config.QuotaConnection(next.Providers[0]), State: "succeeded", TerminalProof: strings.Repeat("b", 64), ReservationID: "prior-reservation", Version: 7}}
		s.quota = repository
		if late {
			s.client.Transport = &providerNetworkLateTransport{failAll: true}
		}
		var logs bytes.Buffer
		s.log = slog.New(slog.NewJSONHandler(&logs, nil))
		original := repository.job
		r := httptest.NewRequest("POST", "/v1/video-jobs/"+repository.job.ID+"/refresh", strings.NewReader(`{"version":7}`))
		r.Header.Set("Authorization", "Bearer "+testToken)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 503 || !strings.Contains(w.Body.String(), "provider_network_unavailable") || repository.job.State != original.State || repository.job.TerminalProof != original.TerminalProof || repository.job.ReservationID != original.ReservationID || strings.Contains(logs.String(), "video_observation_failed") || strings.Contains(logs.String(), `"msg":"upstream_attempt"`) {
			t.Fatal("unsent poll changed proof or fabricated observation", late, w.Code, logs.String())
		}
		if !late && (repository.claims != 0 || repository.updates != 0) {
			t.Fatal("staged poll claimed job")
		}
		if late && (repository.claims != 1 || repository.updates != 1 || repository.job.Lease != "") {
			t.Fatal("late admission refusal did not release unchanged claim")
		}
	}
}
