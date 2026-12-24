package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func quotaTestWAV() []byte {
	body := make([]byte, 44+16000)
	copy(body, "RIFF")
	binary.LittleEndian.PutUint32(body[4:8], uint32(len(body)-8))
	copy(body[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(body[16:20], 16)
	binary.LittleEndian.PutUint16(body[20:22], 1)
	binary.LittleEndian.PutUint16(body[22:24], 1)
	binary.LittleEndian.PutUint32(body[24:28], 8000)
	binary.LittleEndian.PutUint32(body[28:32], 16000)
	binary.LittleEndian.PutUint16(body[32:34], 2)
	binary.LittleEndian.PutUint16(body[34:36], 16)
	copy(body[36:], "data")
	binary.LittleEndian.PutUint32(body[40:44], 16000)
	return body
}
func quotaTestMultipart(t *testing.T, duplicate bool) ([]byte, string) {
	t.Helper()
	var buffer bytes.Buffer
	w := multipart.NewWriter(&buffer)
	_ = w.WriteField("model", "public")
	_ = w.WriteField("response_format", "verbose_json")
	if duplicate {
		_ = w.WriteField("model", "other")
	}
	file, err := w.CreateFormFile("file", "sample.wav")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.Write(quotaTestWAV())
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes(), w.FormDataContentType()
}
func TestQuotaProtocolAuthorMediaUnitsNotTokensAndStrictWAV(t *testing.T) {
	s := fixture(t, "https://api.openai.com/v1")
	c := s.base
	c.Features["quota_media"] = true
	m := &c.Models[0]
	m.Targets[0].Model = "dall-e-3"
	a, reason := quotaProfile(c, m, "images", []byte(`{"model":"public","prompt":"blue square","n":1,"size":"1024x1024","quality":"standard"}`))
	if reason != "" || a.Unit != "image" || a.UnitCount != 1000000 || a.InputTokens != 0 || a.OutputTokens != 0 || a.Variant != "1024x1024_standard" {
		t.Fatal(a, reason)
	}
	for _, payload := range []string{`{"model":"public","prompt":"x","n":1,"size":"auto","quality":"standard"}`, `{"model":"public","prompt":"x","n":2,"size":"1024x1024","quality":"standard"}`} {
		if _, reason = quotaProfile(c, m, "images", []byte(payload)); reason == "" {
			t.Fatal("unapproved image profile accepted")
		}
	}
	m.Targets[0].Model = "gpt-image-1"
	if _, reason = quotaProfile(c, m, "images", []byte(`{"model":"public","prompt":"x","n":1,"size":"1024x1024","quality":"standard"}`)); reason == "" {
		t.Fatal("multimodal token image model priced per image")
	}
	m.Targets[0].Model = "whisper-1"
	payload, media := quotaTestMultipart(t, false)
	a, reason = quotaMultipartProfile(c, m, payload, media)
	if reason != "" || a.Unit != "audio_second" || a.UnitCount != 1000000 {
		t.Fatal(a, reason)
	}
	payload, media = quotaTestMultipart(t, true)
	if _, reason = quotaMultipartProfile(c, m, payload, media); reason == "" {
		t.Fatal("duplicate model accepted")
	}
	for _, index := range []int{4, 20, 22, 28, 32, 40} {
		wav := quotaTestWAV()
		wav[index] ^= 0xff
		if _, err := quotaWAVDuration(wav); err == nil {
			t.Fatalf("malformed WAV accepted index=%d", index)
		}
	}
	m.Targets[0].Model = "rerank-v3.5"
	a, reason = quotaProfile(c, m, "rerank", []byte(`{"model":"public","query":"q","documents":["one","two"],"top_n":1}`))
	if reason != "" || a.Unit != "rerank_search" || a.UnitCount != 1000000 {
		t.Fatal(a, reason)
	}
	// A native Cohere v2 connection reserves rerank the same way, and
	// nothing else of the media profile.
	c.Providers[0].Protocol = "cohere"
	if a, reason = quotaProfile(c, m, "rerank", []byte(`{"model":"public","query":"q","documents":["one","two"],"top_n":1}`)); reason != "" || a.Unit != "rerank_search" || a.Variant != "cohere_v2" {
		t.Fatal("cohere rerank", a, reason)
	}
	m.Targets[0].Model = "dall-e-3"
	if _, reason = quotaProfile(c, m, "images", []byte(`{"model":"public","prompt":"blue square","n":1,"size":"1024x1024","quality":"standard"}`)); reason != "unsupported_media_profile" {
		t.Fatal("image profile on a cohere connection", reason)
	}
}
func TestQuotaProtocolAuthorMediaLedgerSettlementAndEvidencePostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	base := authorQuotaBase()
	base.Policies = base.Policies[1:]
	base.Policies[0].BudgetUSD = "1"
	base.Rates = []config.QuotaRate{{ProviderID: "openai", Model: "model", Connection: strings.Repeat("a", 64), Unit: "audio_second", Variant: "whisper_duration", UnitUSD: "0.001", Revision: "audio_v1"}}
	a := authorQuotaAdmission()
	a.InputTokens, a.OutputTokens = 0, 0
	a.Unit, a.Variant, a.UnitCount = "audio_second", "whisper_duration", 2000000
	reservation, err := db.ReserveQuota(ctx, base, a)
	if err != nil {
		t.Fatal(err)
	}
	zero, count := int64(0), int64(1000000)
	if err = db.RecordQuotaMeasurement(ctx, reservation.ID, &zero, &zero, a.Unit, &count); err != nil {
		t.Fatal(err)
	}
	proof, fp, err := db.QuotaMeasurement(ctx, reservation.ID)
	if err != nil || fp == "" || proof.UnitCount != count || proof.Connection != a.Connection {
		t.Fatal(proof, fp, err)
	}
	different := int64(500000)
	if err = db.RecordQuotaMeasurement(ctx, reservation.ID, &zero, &zero, a.Unit, &different); err == nil {
		t.Fatal("immutable evidence replaced")
	}
	if err = db.SettleQuotaUnits(ctx, reservation.ID, a.Unit, &count, true, false); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QuotaLedger(ctx, 10, 0)
	if err != nil || len(rows) != 1 || rows[0].State != "settled" || rows[0].ActualMeasurement == nil || *rows[0].ActualMeasurement != count || rows[0].ActualUSD == nil || *rows[0].ActualUSD != "0.001" || rows[0].ReservedTokens != 0 {
		t.Fatal(rows, err)
	}
	if err = db.SettleQuotaUnits(ctx, reservation.ID, a.Unit, &count, true, false); err != nil {
		t.Fatal("idempotence", err)
	}
	if err = db.SettleQuotaUnits(ctx, reservation.ID, a.Unit, &different, true, false); err == nil {
		t.Fatal("conflicting actual accepted")
	}
	a.ID = corekit.RandomHex(16)
	base.Policies[0].TPM = 1000
	// Use a fresh base/state rather than adopting a changed fingerprint.
	db2, _ := isolatedPostgresStore(t)
	if _, err = db2.ReserveQuota(ctx, base, a); err != store.ErrQuotaProfile {
		t.Fatal("physical units bypassed TPM", err)
	}
}
func TestQuotaProtocolAuthorMediaRoutesPreservePayloadAndSettlePostgres(t *testing.T) {
	for _, capability := range []string{"images", "audio_transcriptions", "rerank"} {
		t.Run(capability, func(t *testing.T) {
			db, url := isolatedPostgresStore(t)
			var payload []byte
			media := "application/json"
			model, unit, variant, request, response, path := "dall-e-3", "image", "1024x1024_standard", `{"model":"public","prompt":"blue square","n":1,"size":"1024x1024","quality":"standard"}`, `{"created":1,"data":[{"url":"https://example.invalid/synthetic.png"}]}`, "/v1/images/generations"
			switch capability {
			case "audio_transcriptions":
				model, unit, variant, response, path = "whisper-1", "audio_second", "whisper_duration", `{"text":"synthetic","usage":{"type":"duration","seconds":1}}`, "/v1/audio/transcriptions"
				payload, media = quotaTestMultipart(t, false)
			case "rerank":
				model, unit, variant, request, response, path = "rerank-v3.5", "rerank_search", "cohere_v2", `{"model":"public","query":"q","documents":["one","two"]}`, `{"results":[{"index":0,"relevance_score":0.9}],"meta":{"billed_units":{"search_units":1}}}`, "/v1/rerank"
			}
			if payload == nil {
				payload = []byte(request)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if capability != "audio_transcriptions" && !bytes.Contains(body, []byte(model)) {
					t.Error("model not rewritten")
				}
				if r.Header.Get("X-Request-Id") == "" {
					t.Error("missing request ID")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(response))
			}))
			defer upstream.Close()
			s, _ := adminFixture(t)
			s.base.Providers[0].ID = "provider"
			s.base.Models[0].Targets[0].Provider = "provider"
			s.base.Providers[0].BaseURL = upstream.URL + "/v1"
			s.base.Models[0].Capabilities = []string{capability}
			s.base.Models[0].Targets[0].Model = model
			s.base.Models[0].Targets[0].Paths = map[string]string{capability: "/" + capability}
			switch capability {
			case "images":
				addTestMediaPrices(s.base, "provider", "per_image", model)
			case "audio_transcriptions":
				addTestMediaPrices(s.base, "provider", "per_audio_second", model)
			default:
				addTestTextPrices(s.base, "provider", model)
			}
			for _, flag := range []string{"budget_limits", "durable_usage", "quota_media"} {
				s.base.Features[flag] = true
			}
			s.base.Storage.DatabaseURLEnv = "TEST_QUOTA_MEDIA_DB"
			t.Setenv("TEST_QUOTA_MEDIA_DB", url)
			s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_media", Subject: "team", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: s.base.Providers[0].ID, Model: model, Connection: config.QuotaConnection(s.base.Providers[0]), Unit: unit, Variant: variant, UnitUSD: "0.01", Revision: "media_v1"}}}
			s.SetStore(db, 0)
			if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
				t.Fatal(err)
			}
			if err := s.RefreshControl(context.Background()); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", path, bytes.NewReader(payload))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", media)
			got := httptest.NewRecorder()
			s.Handler().ServeHTTP(got, req)
			if got.Code != 200 || got.Body.String() != response {
				t.Fatalf("status=%d %s", got.Code, got.Body.String())
			}
			rows, err := db.QuotaLedger(context.Background(), 10, 0)
			if err != nil || len(rows) != 1 || rows[0].State != "settled" || rows[0].ActualUSD == nil || *rows[0].ActualUSD != "0.01" {
				t.Fatal(rows, err)
			}
		})
	}
}
