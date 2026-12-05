package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A second pool competes for
// six cumulative dimensions, then an attributed user's membership changes.
func TestQuotaSixSubjectAtomicityAndMembershipLossPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn := reviewQuotaConnection(t, url)
	for _, statement := range []string{
		`INSERT INTO gateway_teams(id,name,source) VALUES('team_r71_review','Review','console')`,
		`INSERT INTO gateway_console_users(id,name,role,token_sha256) VALUES('usr_r71_review','Review','user',decode(repeat('31',32),'hex'))`,
		`INSERT INTO gateway_console_user_teams(user_id,team_id) VALUES('usr_r71_review','team_r71_review')`,
		`INSERT INTO gateway_managed_keys(id,alias,kind,principal,team_id,secret_sha256,allowed_models,scopes) VALUES('key_r71_review','Review','virtual','review','team_r71_review',decode(repeat('32',32),'hex'),ARRAY['public'],ARRAY['route:chat'])`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	org, err := db.WriteQuotaAccount(ctx, store.QuotaAccount{Kind: "organization", Name: "Review organization"}, "review-org")
	if err != nil {
		t.Fatal(err)
	}
	project, err := db.WriteQuotaAccount(ctx, store.QuotaAccount{Kind: "project", Name: "Review project", ParentID: org.ID}, "review-project")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.WriteQuotaAttribution(ctx, store.QuotaAttribution{KeyID: "key_r71_review", UserID: "usr_r71_review", ProjectID: project.ID, OrganizationID: org.ID}, "review-bind"); err != nil {
		t.Fatal(err)
	}
	base := config.QuotaConfig{}
	for subject, id := range map[string]string{"key": "key_r71_review", "team": "team_r71_review", "model": "public", "user": "usr_r71_review", "project": project.ID, "organization": org.ID} {
		limit := int64(1000)
		if subject == "organization" {
			limit = 50
		}
		base.Policies = append(base.Policies, config.QuotaPolicy{ID: "review_" + subject, Subject: subject, SubjectID: id, TPM: limit})
	}
	other, err := openTestStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	// TPM counts per database minute: reservations that straddle the turn of
	// a minute land in two windows and admit more. Start clear of it.
	var dbNow time.Time
	if err := conn.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	if sec := dbNow.Second(); sec >= 50 {
		time.Sleep(time.Duration(61-sec) * time.Second)
	}
	var workers sync.WaitGroup
	results := make(chan error, 18)
	for i := range 18 {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			pool := db
			if i%2 == 0 {
				pool = other
			}
			_, err := pool.ReserveQuota(ctx, base, store.QuotaAdmission{ID: fmt.Sprintf("%032x", i+1), KeyID: "key_r71_review", TeamID: "team_r71_review", Model: "public", ProviderID: "review", UpstreamModel: "review", Connection: strings.Repeat("f", 64), InputTokens: 10, OutputTokens: 10, EnforceTPM: true})
			results <- err
		}(i)
	}
	workers.Wait()
	close(results)
	admitted := 0
	for err := range results {
		var ceiling *store.QuotaExceeded
		if err == nil {
			admitted++
		} else if !errors.As(err, &ceiling) || ceiling.PolicyID != "review_organization" {
			t.Fatalf("admission: %v", err)
		}
	}
	if admitted != 2 {
		t.Fatalf("admitted=%d, want 2", admitted)
	}
	rows, err := conn.Query(ctx, `SELECT subject,used FROM gateway_quota_counters WHERE dimension='tokens' ORDER BY subject`)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for rows.Next() {
		var subject string
		var used int64
		if err = rows.Scan(&subject, &used); err != nil {
			t.Fatal(err)
		}
		if used != 40 {
			t.Fatalf("%s counted rejected work: %d", subject, used)
		}
		count++
	}
	rows.Close()
	if rows.Err() != nil || count != 6 {
		t.Fatalf("dimensions=%d err=%v", count, rows.Err())
	}
	if _, err = conn.Exec(ctx, `DELETE FROM gateway_console_user_teams WHERE user_id='usr_r71_review'`); err != nil {
		t.Fatal(err)
	}
	_, err = db.ReserveQuota(ctx, base, store.QuotaAdmission{ID: strings.Repeat("e", 32), KeyID: "key_r71_review", TeamID: "team_r71_review", Model: "public", InputTokens: 1, EnforceTPM: true})
	if !errors.Is(err, store.ErrQuotaGovernanceInvalid) {
		t.Fatalf("membership loss silently removed the ceiling: %v", err)
	}
	var historical []byte
	if err = conn.QueryRow(ctx, `SELECT attribution FROM gateway_quota_reservations ORDER BY id LIMIT 1`).Scan(&historical); err != nil {
		t.Fatal(err)
	}
	var captured store.QuotaAttribution
	if err = json.Unmarshal(historical, &captured); err != nil || captured.UserID != "usr_r71_review" || captured.OrganizationID != org.ID {
		t.Fatalf("lost historical attribution: %s %v", historical, err)
	}
}

func TestQuotaUnknownEmbeddingUsageCategoryIsNotZero(t *testing.T) {
	// Unknown nonzero usage is not a free text category, including an empty
	// object key. The valid inverse must still support ordinary embeddings.
	for _, unknown := range []string{`"novel_billed_units":3`, `"":3`} {
		body, err := jwtJSONObject([]byte(`{"model":"review","object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":2,"total_tokens":2,` + unknown + `}}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, known := quotaJSONResponse("embeddings", "review", body, nil, false); known {
			t.Fatalf("unpriced category accepted: %s", unknown)
		}
	}
	body, _ := jwtJSONObject([]byte(`{"model":"review","object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`))
	if tokens, known := quotaJSONResponse("embeddings", "review", body, nil, false); !known || tokens.Input != 2 || tokens.Output != 0 {
		t.Fatalf("valid inverse=%+v known=%v", tokens, known)
	}
}

func TestQuotaStreamUnknownAndDisabledProfilePostgres(t *testing.T) {
	valid := sseEvent("", `{"id":"review1","object":"chat.completion.chunk","model":"review-model","choices":[{"index":0,"delta":{"content":"synthetic"},"finish_reason":"stop"}]}`) + sseEvent("", `{"id":"review1","object":"chat.completion.chunk","model":"review-model","choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`) + sseEvent("", "[DONE]")
	for _, tc := range []struct {
		name, response string
		enabled, known bool
	}{
		{"valid_inverse", valid, true, true},
		{"missing_terminal", strings.TrimSuffix(valid, sseEvent("", "[DONE]")), true, false},
		{"model_changed", strings.Replace(valid, "review-model", "other-model", 1), true, false},
		{"nonzero_cached_usage", strings.Replace(valid, `"total_tokens":3`, `"total_tokens":3,"prompt_tokens_details":{"cached_tokens":1}`, 1), true, false},
		{"flag_disabled", valid, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, url := isolatedPostgresStore(t)
			var sent atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(tc.response))
			}))
			defer upstream.Close()
			s, _ := adminFixture(t)
			p, m := &s.base.Providers[0], &s.base.Models[0]
			p.ID, p.BaseURL = "review", upstream.URL+"/v1"
			m.Targets[0].Provider, m.Targets[0].Model = "review", "review-model"
			for _, flag := range []string{"budget_limits", "durable_usage", "stream_usage"} {
				s.base.Features[flag] = true
			}
			s.base.Features["quota_streaming"] = tc.enabled
			s.base.Storage.DatabaseURLEnv = "TEST_R71_REVIEW_STREAM_DATABASE"
			t.Setenv("TEST_R71_REVIEW_STREAM_DATABASE", url)
			s.base.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "stream_review", Subject: "team", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: p.ID, Model: "review-model", Connection: config.QuotaConnection(*p), InputUSDPerMillion: "1", OutputUSDPerMillion: "1", Revision: "review_v1"}}}
			s.SetStore(db, 0)
			if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
				t.Fatal(err)
			}
			if err := s.RefreshControl(context.Background()); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"public","messages":[{"role":"user","content":"review"}],"max_tokens":8,"stream":true,"stream_options":{"include_usage":true}}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", "application/json")
			got := httptest.NewRecorder()
			s.Handler().ServeHTTP(got, req)
			ledger, err := db.QuotaLedger(context.Background(), 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.enabled {
				if got.Code != 422 || sent.Load() != 0 || len(ledger) != 0 {
					t.Fatalf("disabled profile status=%d sends=%d ledger=%+v", got.Code, sent.Load(), ledger)
				}
				return
			}
			if got.Code != 200 || got.Body.String() != tc.response || sent.Load() != 1 || len(ledger) != 1 {
				t.Fatalf("passthrough status=%d sends=%d ledger=%+v", got.Code, sent.Load(), ledger)
			}
			conn := reviewQuotaConnection(t, url)
			var proofCount int
			if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_measurements WHERE id=$1`, ledger[0].ID).Scan(&proofCount); err != nil {
				t.Fatal(err)
			}
			if tc.known {
				if ledger[0].State != "settled" || proofCount != 1 || ledger[0].ActualUSD == nil || *ledger[0].ActualUSD != "0.000003" {
					t.Fatalf("valid terminal lost measurement: %+v proofs=%d", ledger, proofCount)
				}
			} else if ledger[0].State != "unknown" || proofCount != 0 || ledger[0].ActualUSD != nil {
				t.Fatalf("unsafe refund/evidence: %+v proofs=%d", ledger, proofCount)
			}
		})
	}
}

func TestQuotaAnthropicBlockOrderCannotProveCompletion(t *testing.T) {
	start := sseEvent("message_start", `{"type":"message_start","message":{"id":"msg_review","type":"message","role":"assistant","model":"review","content":[],"usage":{"input_tokens":2,"output_tokens":0}}}`)
	block := sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	delta := sseEvent("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"synthetic"}}`)
	stop := sseEvent("content_block_stop", `{"type":"content_block_stop","index":0}`)
	end := sseEvent("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`) + sseEvent("message_stop", `{"type":"message_stop"}`)
	for _, tc := range []struct {
		name, stream string
		known        bool
	}{
		{"valid_inverse", start + block + delta + stop + end, true},
		{"delta_without_start", start + delta + end, false},
		{"unclosed_block", start + block + delta + end, false},
		{"wrong_index", start + block + strings.Replace(delta, `"index":0`, `"index":1`, 1) + stop + end, false},
		{"repeated_block", start + block + delta + stop + block + stop + end, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &quotaRequest{profile: "messages", reservation: &store.QuotaReservation{UpstreamModel: "review"}}
			got := httptest.NewRecorder()
			copyStreamWithUsage(context.Background(), got, strings.NewReader(tc.stream), "messages", nil, q)
			if q.responseValid != tc.known || got.Body.String() != tc.stream {
				t.Fatalf("known=%v want=%v, bytes preserved=%v", q.responseValid, tc.known, got.Body.String() == tc.stream)
			}
		})
	}
}

func TestQuotaMultipartNeverPricesATruncatedPrefix(t *testing.T) {
	wav := make([]byte, 8<<20)
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-8))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)
	binary.LittleEndian.PutUint16(wav[20:22], 1)
	binary.LittleEndian.PutUint16(wav[22:24], 1)
	binary.LittleEndian.PutUint32(wav[24:28], 8000)
	binary.LittleEndian.PutUint32(wav[28:32], 16000)
	binary.LittleEndian.PutUint16(wav[32:34], 2)
	binary.LittleEndian.PutUint16(wav[34:36], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:44], uint32(len(wav)-44))
	s := fixture(t, "https://api.openai.com/v1")
	s.base.Features["quota_media"] = true
	s.base.Models[0].Targets[0].Model = "whisper-1"
	for _, extra := range []bool{false, true} {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.WriteField("model", "public"); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("response_format", "verbose_json"); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreateFormFile("file", "bounded.wav")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(wav); err != nil {
			t.Fatal(err)
		}
		if extra {
			if _, err = part.Write([]byte("tail that cannot be discarded")); err != nil {
				t.Fatal(err)
			}
		}
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}
		a, reason := quotaMultipartProfile(s.base, &s.base.Models[0], body.Bytes(), writer.FormDataContentType())
		if extra && reason == "" {
			t.Fatal("file beyond parser bound was priced from its valid prefix")
		}
		if !extra && (reason != "" || a.UnitCount <= 0) {
			t.Fatalf("bounded inverse: %+v reason=%s", a, reason)
		}
	}
}
