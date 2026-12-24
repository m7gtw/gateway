package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const quotaResponseAlias = "model-alias"
const quotaResponseRevision = "model-revision-2026"

func TestQuotaResponseModelsAuthorAllTextProfilesAndStableStreamIdentity(t *testing.T) {
	responses := map[string]string{
		"chat":             `{"model":"model-revision-2026","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`,
		"messages":         `{"id":"msg_test","type":"message","model":"model-revision-2026","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`,
		"generate_content": `{"modelVersion":"model-revision-2026","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}`,
		"embeddings":       `{"model":"model-revision-2026","object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`,
	}
	for profile, response := range responses {
		t.Run(profile, func(t *testing.T) {
			rate := &config.QuotaRate{Model: quotaResponseAlias, ResponseModels: []string{quotaResponseRevision}}
			u := &usageState{quota: &quotaRequest{profile: profile, reservation: &store.QuotaReservation{UpstreamModel: quotaResponseAlias, Rate: rate}}}
			observeQuotaResponse(u, []byte(response))
			if !u.quota.responseValid || u.quota.responseModel != quotaResponseRevision {
				t.Fatal("approved response revision remained unknown")
			}
			for _, bad := range []string{strings.ReplaceAll(response, quotaResponseRevision, "unapproved"), strings.ReplaceAll(response, quotaResponseRevision, "")} {
				observeQuotaResponse(u, []byte(bad))
				if u.quota.responseValid {
					t.Fatal("unapproved revision refunded")
				}
			}
			u.quota.reservation.Rate = nil
			observeQuotaResponse(u, []byte(response))
			if u.quota.responseValid {
				t.Fatal("TPM-only alias expanded without approval")
			}
			observeQuotaResponse(u, []byte(strings.ReplaceAll(response, quotaResponseRevision, quotaResponseAlias)))
			if !u.quota.responseValid {
				t.Fatal("exact TPM-only profile regressed")
			}
		})
	}
	stream := sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"model-revision-2026","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`) + sseEvent("", `{"id":"chat1","object":"chat.completion.chunk","model":"model-revision-2026","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1}}`) + sseEvent("", "[DONE]")
	for _, variant := range []string{"approved", "unapproved", "switch-approved", "cancelled"} {
		q := &quotaRequest{profile: "chat", reservation: &store.QuotaReservation{UpstreamModel: quotaResponseAlias, Rate: &config.QuotaRate{Model: quotaResponseAlias, ResponseModels: []string{quotaResponseRevision, "second-approved"}}}}
		data := stream
		switch variant {
		case "unapproved":
			data = strings.ReplaceAll(data, quotaResponseRevision, "not-approved")
		case "switch-approved":
			first := strings.Index(data, quotaResponseRevision) + len(quotaResponseRevision)
			data = data[:first] + strings.ReplaceAll(data[first:], quotaResponseRevision, "second-approved")
		}
		o := newStreamUsageObserver("chat")
		o.quota = &quotaStreamObservation{request: q}
		o.write([]byte(data))
		interrupted := ""
		if variant == "cancelled" {
			interrupted = "cancelled"
		}
		o.finish(interrupted)
		if q.responseValid != (variant == "approved") {
			t.Fatal("stream approval boundary", variant)
		}
	}
}
func TestQuotaResponseModelsAuthorCapturedApprovalAndEvidencePostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	var actual atomic.Value
	actual.Store(quotaResponseRevision)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"` + actual.Load().(string) + `","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
	}))
	defer upstream.Close()
	s, _ := adminFixture(t)
	s.base.Providers[0].ID = "provider"
	s.base.Providers[0].BaseURL = upstream.URL + "/v1"
	s.base.Models[0].Targets[0].Provider = "provider"
	s.base.Models[0].Targets[0].Model = quotaResponseAlias
	for _, flag := range []string{"budget_limits", "tpm_limits", "durable_usage"} {
		s.base.Features[flag] = true
	}
	s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_ALIAS_DB"
	t.Setenv("TEST_QUOTA_ALIAS_DB", url)
	s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_limit", Subject: "team", SubjectID: "platform", TPM: 100000, BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "provider", Model: quotaResponseAlias, Connection: config.QuotaConnection(s.base.Providers[0]), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "alias_v1", ResponseModels: []string{quotaResponseRevision}}}}
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(ctx, s.base.Keys); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshControl(ctx); err != nil {
		t.Fatal(err)
	}
	cloned, err := cloneConfig(s.base)
	if err != nil {
		t.Fatal(err)
	}
	cloned.Quotas.Rates[0].ResponseModels[0] = "mutated"
	if s.base.Quotas.Rates[0].ResponseModels[0] != quotaResponseRevision {
		t.Fatal("private snapshot clone aliases approval")
	}
	public, _ := json.Marshal(s.base)
	if strings.Contains(string(public), quotaResponseRevision) {
		t.Fatal("approval leaked in generic public config")
	}
	request := `{"model":"public","messages":[{"role":"user","content":"hi"}],"max_tokens":8}`
	first := call(s, "POST", "/v1/chat/completions", testToken, request)
	if first.Code != 200 {
		t.Fatal(first.Code, first.Body.String())
	}
	id := first.Header().Get("X-Gateway-Quota-Reservation")
	proof, _, err := db.QuotaMeasurement(ctx, id)
	if err != nil || proof.ResponseModel != quotaResponseRevision || proof.UpstreamModel != quotaResponseAlias {
		t.Fatal(proof, err)
	}
	rows, err := db.QuotaLedger(ctx, 10, 0)
	if err != nil || len(rows) != 1 || rows[0].State != "settled" || rows[0].ActualUSD == nil || *rows[0].ActualUSD != "0.000003" {
		t.Fatal(rows, err)
	}
	actual.Store("unapproved-revision")
	second := call(s, "POST", "/v1/chat/completions", testToken, request)
	if second.Code != 200 {
		t.Fatal(second.Code)
	}
	rows, err = db.QuotaLedger(ctx, 10, 0)
	if err != nil || len(rows) != 2 || rows[0].State != "unknown" {
		t.Fatal("unapproved response refunded", rows, err)
	}
	catalog, err := db.QuotaCatalog(ctx, s.base.Quotas)
	if err != nil || len(catalog.Rates) != 1 || len(catalog.Rates[0].ResponseModels) != 1 {
		t.Fatal(catalog, err)
	}
	catalog.Rates[0].ResponseModels[0] = "changed-after-read"
	unchanged, err := db.QuotaCatalog(ctx, s.base.Quotas)
	if err != nil || len(unchanged.Rates) != 1 || len(unchanged.Rates[0].ResponseModels) != 1 ||
		unchanged.Rates[0].ResponseModels[0] != quotaResponseRevision {
		t.Fatal("catalog caller modified base", err)
	}
	rates := config.CloneQuotaRates(s.base.Quotas.Rates)
	if len(rates) != 1 {
		t.Fatalf("expected the bootstrap rate, got %d rates", len(rates))
	}
	rates[0].ResponseModels = []string{"another-revision"}
	if _, err = db.ReplaceQuotaRates(ctx, s.base.Quotas, rates, unchanged.Version, unchanged.BaseFingerprint, "attempt-reuse-approval"); !errors.Is(err, store.ErrConflict) {
		t.Fatal("reused revision approval changed", err)
	}
	rates[0].Revision = "alias_v2"
	if _, err = db.ReplaceQuotaRates(ctx, s.base.Quotas, rates, unchanged.Version, unchanged.BaseFingerprint, "new-reviewed-approval"); err != nil {
		t.Fatal(err)
	}
	// Previously captured proof remains tied to v1 despite a new current catalog.
	proof, _, err = db.QuotaMeasurement(ctx, id)
	if err != nil || proof.ResponseModel != quotaResponseRevision {
		t.Fatal("historical approval rewritten", proof, err)
	}
}

func TestQuotaResponseModelsAuthorAdministrativeProfileParityPostgres(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic", "gemini", "runway", "systemone"} {
		t.Run(protocol, func(t *testing.T) {
			f := newRotationFixture(t)
			p := config.Provider{ID: "native_provider", Protocol: protocol, BaseURL: "https://example.invalid/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}
			if protocol == "anthropic" {
				p.APIVersion = "2023-06-01"
			}
			if protocol == "runway" {
				p.APIVersion = "2024-11-06"
			}
			f.server.base.Providers = append(f.server.base.Providers, p)
			f.server.base.Features["quota_management"] = true
			f.server.config.Store(f.server.base)
			view, err := f.db.QuotaCatalog(context.Background(), f.server.base.Quotas)
			if err != nil {
				t.Fatal(err)
			}
			rate := config.QuotaRate{ProviderID: p.ID, Model: quotaResponseAlias, Connection: config.QuotaConnection(p), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "approved_native", ResponseModels: []string{quotaResponseRevision}}
			if protocol == "runway" {
				rate.Model = "gen4.5"
				rate.Unit = "video_second"
				rate.Variant = "runway_gen45_mp4"
				rate.UnitUSD = "0.12"
				rate.InputUSDPerMillion, rate.OutputUSDPerMillion = "0", "0"
				rate.ResponseModels = nil
			}
			envelope := func(r config.QuotaRate) string {
				body, _ := json.Marshal(map[string]any{"version": view.Version, "base_fingerprint": view.BaseFingerprint, "rates": []config.QuotaRate{r}})
				return string(body)
			}
			mismatch := rate
			mismatch.Connection = strings.Repeat("b", 64)
			if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-rates", f.cookie, f.csrf, envelope(mismatch)); got.Code != 422 {
				t.Fatal("wrong connection approved", got.Code)
			}
			if protocol == "runway" {
				wrong := rate
				wrong.Variant = "unsupported"
				if got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-rates", f.cookie, f.csrf, envelope(wrong)); got.Code != 422 {
					t.Fatal("unsupported video variant approved", got.Code)
				}
			}
			got := adminProviderRequest(f.server, "PUT", "/api/v1/admin/quota-rates", f.cookie, f.csrf, envelope(rate))
			want := 200
			if protocol == "systemone" {
				want = 422
			}
			if got.Code != want {
				t.Fatal("protocol approval parity", got.Code, got.Body.String())
			}
		})
	}
}
