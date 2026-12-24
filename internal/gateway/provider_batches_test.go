package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// Provider-native batches, on a stand-in for each provider protocol.

type providerBatchLab struct {
	t     *testing.T
	s     *Server
	db    *store.Store
	url   string
	conn  *pgx.Conn
	stand *batchStandIn
}

// Batch prices are half the standard ones, as the providers publish them.
const (
	pbInput, pbOutput           = "2", "4"
	pbBatchInput, pbBatchOutput = "1", "2"
)

func TestProviderBatchTotalsUseBatchContextPrices(t *testing.T) {
	raw := json.RawMessage(`{"input_cost_per_token_batches":5e-8,"output_cost_per_token_batches":2.5e-7,
		"input_cost_per_token_above_100k_tokens_batches":2.5e-7,"output_cost_per_token_above_100k_tokens_batches":1.25e-6}`)
	tiers, _ := costMapServiceTiers(raw)
	rate := &store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "0.1", OutputPerMillion: "0.5", ServiceTiers: tiers}
	input, output := int64(100_001), int64(0)
	u := &usageState{operation: "embeddings", providerBatch: true, inputTokens: &input, outputTokens: &output, valuation: &valuationAttempt{rate: rate, batch: true}}
	for _, tc := range []struct {
		name, amount, reason string
		input                int64
	}{
		{"at", "0.005", "text_token_estimate", 100_000},
		{"above", "0.02500025", "text_token_estimate", 100_001},
		{"unpriced batch", "0.0100001", "nearest_field_estimate", 100_001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input = tc.input
			if tc.name == "unpriced batch" {
				rate.ServiceTiers = nil
			}
			selected, reason, split := u.valuationInputs()
			event := store.UsageEvent{Status: 200, InputTokens: &input, OutputTokens: &output, ServiceTier: config.BatchServiceTier, Tokens: split}
			v := u.requestValuation(event, selected, reason)
			if amount, _ := costAmount(v); amount != tc.amount || v.Reason != tc.reason {
				t.Fatalf("amount %q, valuation %+v", amount, v)
			}
			if tc.name == "unpriced batch" && (v.State != "estimated" || len(v.Basis) == 0) {
				t.Fatalf("standard price fallback has no estimate evidence: %+v", v)
			}
			for _, reported := range []string{"", config.BatchServiceTier} {
				send := u.valuation.evaluate(countsEvent(200, streamCounts{input: &input, output: &output, tier: reported}, nil, nil, split), selected, reason)
				if amount, _ := costAmount(send); amount != tc.amount || send.Reason != v.Reason {
					t.Fatalf("reported tier %q, send amount %q, valuation %+v", reported, amount, send)
				}
			}
		})
	}
}

func providerBatchServer(t *testing.T, stand *batchStandIn, db *store.Store, url string) *Server {
	return providerBatchServerBudget(t, stand, db, url, "100")
}

func providerBatchServerBudget(t *testing.T, stand *batchStandIn, db *store.Store, url, budget string) *Server {
	t.Helper()
	protocol := stand.protocol
	base := stand.srv.URL
	switch protocol {
	case "gemini":
		base += "/v1beta"
	case "vertex":
		googleADC(t)
		base += vertexTestBase
	case "vertex_openai":
		googleADC(t)
		base += vertexOpenAITestBase
	}
	if stand.maritaca {
		base = maritacaBase
	}
	s := fixture(t, base)
	c := s.base
	p := &c.Providers[0]
	target := "upstream-model"
	if stand.maritaca {
		// Maritaca AI's Batch API at its official base URL: the
		// gateway's requests reach the stand-in without the /api prefix.
		p.Preset = "maritaca"
		srv, _ := neturl.Parse(stand.srv.URL)
		s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			path, ok := strings.CutPrefix(r.URL.Path, "/api/")
			if r.URL.Host != "chat.maritaca.ai" || !ok {
				t.Errorf("sent to %s", r.URL)
			}
			r.URL.Scheme, r.URL.Host, r.URL.Path = srv.Scheme, srv.Host, "/"+path
			return http.DefaultTransport.RoundTrip(r)
		})
	}
	switch protocol {
	case "anthropic":
		p.Protocol = "anthropic"
		c.Models[0].Capabilities = []string{"chat"}
	case "gemini":
		p.Protocol = "gemini"
	case "vertex":
		p.Protocol, p.APIKeyEnv, p.Auth = "gemini", "", &config.ProviderAuth{Type: "gcp_adc"}
		p.Batch = &config.ProviderBatchStorage{InputURI: "gs://in-bucket/batch-in", OutputURI: "gs://out-bucket/batch-out", StorageURL: stand.srv.URL}
	case "vertex_openai":
		// A partner model on Vertex AI's OpenAI-compatible endpoint:
		// Chat Completions on the wire, a Vertex AI batch job.
		p.Protocol, p.APIKeyEnv, p.Auth = "openai", "", &config.ProviderAuth{Type: "gcp_adc"}
		p.Batch = &config.ProviderBatchStorage{InputURI: "gs://in-bucket/batch-in", OutputURI: "gs://out-bucket/batch-out", StorageURL: stand.srv.URL}
		target = "openai/gpt-oss-120b-maas"
	case "bedrock":
		// The stand-in takes small jobs; TestProviderBatchBedrockMinimum
		// keeps the real minimum.
		saved := bedrockMinRecords
		bedrockMinRecords = 1
		t.Cleanup(func() { bedrockMinRecords = saved })
		p.Protocol, p.APIKeyEnv, p.CustomEndpoint, p.AllowInsecureHTTP = "bedrock", "", true, true
		p.Auth = &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "container"}
		p.Batch = &config.ProviderBatchStorage{InputURI: "s3://in-bucket/batch-in", OutputURI: "s3://out-bucket/batch-out", RoleARN: "arn:aws:iam::111122223333:role/batch", StorageURL: stand.srv.URL, ControlURL: stand.srv.URL}
		agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]string{"AccessKeyId": "ASIA", "SecretAccessKey": "s", "Token": "tok", "Expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		}))
		t.Cleanup(agent.Close)
		env := map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": agent.URL}
		s.cloudAuth.env = cloudauth.Env{Getenv: func(k string) string { return env[k] }}
	}
	p.ID, c.Models[0].Targets[0].Provider = "pbprov", "pbprov"
	c.Models[0].Targets[0].Model = target
	c.Models[0].Batch = config.BatchModeProvider
	c.Keys[0].Team = "batchers"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "batches:write")
	for _, flag := range []string{"batches", "provider_batches", "message_batches", "anthropic_messages", "budget_limits", "durable_usage", "usage_analytics", "usage_valuation", "manual_price_catalog"} {
		c.Features[flag] = true
	}
	c.ProviderBatches.PollSeconds = 5
	tiers := map[string]config.QuotaTierRate{"batch": {InputUSDPerMillion: pbBatchInput, OutputUSDPerMillion: pbBatchOutput}}
	c.Quotas = config.QuotaConfig{
		Policies: []config.QuotaPolicy{{ID: "pb", Subject: "key", SubjectID: "test", BudgetUSD: budget, BudgetPeriod: "month"}},
		Rates:    []config.QuotaRate{{ProviderID: p.ID, Model: target, Connection: config.QuotaConnection(*p), InputUSDPerMillion: pbInput, OutputUSDPerMillion: pbOutput, Revision: "pb_v1", ServiceTiers: tiers}},
	}
	c.PriceBook = []config.ManualPrice{{ProviderID: p.ID, ModelID: target, InputPerMillion: pbInput, OutputPerMillion: pbOutput, EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices", ServiceTiers: map[string]config.ManualTierPrice{"batch": {InputPerMillion: pbBatchInput, OutputPerMillion: pbBatchOutput}}}}
	if err := config.ValidateQuotaConfig(c.Quotas); err != nil {
		t.Fatal(err)
	}
	c.Storage.DatabaseURLEnv = "TEST_PROVIDER_BATCH_DB"
	t.Setenv("TEST_PROVIDER_BATCH_DB", url)
	s.bg.timing = fastWork
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	if protocol != "vertex" && protocol != "vertex_openai" {
		// A Vertex AI stand-in is not on a Google host: the configuration
		// is used as built, without the boot validation.
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	s.Handler()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		s.StopBackgroundWork(ctx)
		cancel()
	})
	return s
}

func newProviderBatchLab(t *testing.T, protocol string) *providerBatchLab {
	t.Helper()
	db, url := isolatedPostgresStore(t)
	var stand *batchStandIn
	if protocol == "maritaca" {
		stand = newBatchStandIn(t, "openai")
		stand.maritaca = true
	} else {
		stand = newBatchStandIn(t, protocol)
	}
	return &providerBatchLab{t: t, s: providerBatchServer(t, stand, db, url), db: db, url: url, conn: reviewQuotaConnection(t, url), stand: stand}
}

func (l *providerBatchLab) setBatchMode(mode string) {
	editLiveConfig(l.s, func(c *config.Config) { c.Models[0].Batch = mode })
}

func (l *providerBatchLab) do(method, path string, body []byte, contentType string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testToken)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

func providerBatchFile(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString(`{"custom_id":"req-` + strconv.Itoa(i) + `","method":"POST","url":"/v1/chat/completions","body":{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"line ` + strings.Repeat("x", i%7) + strconv.Itoa(i) + `"}]}}` + "\n")
	}
	return b.String()
}

// createBatch uploads a file and creates a /v1/batches batch of it.
func (l *providerBatchLab) createBatch(content string) string {
	l.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("purpose", "batch")
	fw, _ := mw.CreateFormFile("file", "batches.jsonl")
	fw.Write([]byte(content))
	mw.Close()
	up := l.do("POST", "/v1/files", buf.Bytes(), mw.FormDataContentType())
	var file struct{ ID string }
	if json.Unmarshal(up.Body.Bytes(), &file); up.Code != 200 {
		l.t.Fatalf("upload: %d %s", up.Code, up.Body.String())
	}
	created := l.do("POST", "/v1/batches", []byte(`{"input_file_id":"`+file.ID+`","endpoint":"/v1/chat/completions","completion_window":"24h"}`), "application/json")
	var batch struct{ ID string }
	if json.Unmarshal(created.Body.Bytes(), &batch); created.Code != 200 || batch.ID == "" {
		l.t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	return batch.ID
}

func (l *providerBatchLab) batch(id string) map[string]any {
	var doc map[string]any
	json.Unmarshal(l.do("GET", "/v1/batches/"+id, nil, "").Body.Bytes(), &doc)
	return doc
}

// batchProgressDeadline bounds waiting for a batch to reach a state. It
// is a hang detector, not a speed claim: staging holds every line in the
// database one by one (260 in the largest test), and with other suites on
// the machine a step took seconds, so 20 s failed a batch that was still
// progressing.
const batchProgressDeadline = 2 * time.Minute

// drive runs the batch's leased job until it reaches one of want: every
// pass makes the batch due and sweeps, as the eval worker does.
func (l *providerBatchLab) drive(s *Server, id string, want ...string) map[string]any {
	l.t.Helper()
	deadline := time.Now().Add(batchProgressDeadline)
	for time.Now().Before(deadline) {
		doc := l.batch(id)
		for _, w := range want {
			if doc["status"] == w {
				return doc
			}
		}
		if _, err := l.conn.Exec(context.Background(), `UPDATE gateway_batches SET next_poll_at=now() WHERE id=$1 AND next_poll_at>now()`, id); err != nil {
			l.t.Fatal(err)
		}
		s.ResumeBatches(context.Background())
		time.Sleep(40 * time.Millisecond)
	}
	l.t.Fatalf("batch %s never reached %v: %v", id, want, l.batch(id))
	return nil
}

func (l *providerBatchLab) phase(id string) string {
	var phase *string
	if err := l.conn.QueryRow(context.Background(), `SELECT phase FROM gateway_batches WHERE id=$1`, id).Scan(&phase); err != nil {
		l.t.Fatal(err)
	}
	if phase == nil {
		return ""
	}
	return *phase
}

func (l *providerBatchLab) waitPhase(id, want string) {
	l.t.Helper()
	deadline := time.Now().Add(batchProgressDeadline)
	for time.Now().Before(deadline) {
		if l.phase(id) == want {
			return
		}
		l.s.ResumeBatches(context.Background())
		time.Sleep(40 * time.Millisecond)
	}
	l.t.Fatalf("batch %s never reached phase %s (at %q)", id, want, l.phase(id))
}

// holds counts the batch's line reservations by state.
func (l *providerBatchLab) holds(id string) map[string]int {
	rows, err := l.conn.Query(context.Background(), `SELECT state,count(*) FROM gateway_quota_reservations WHERE left(request_id,length($1))=$1 GROUP BY state`, "batch."+id+".")
	if err != nil {
		l.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var state string
		var n int
		rows.Scan(&state, &n)
		out[state] = n
	}
	return out
}

// resultFile is the batch's output file with the parts that differ between
// any two runs of the same file removed: its own request IDs and the IDs
// and times the gateway mints.
func (l *providerBatchLab) resultFile(doc map[string]any) []string {
	l.t.Helper()
	id, _ := doc["output_file_id"].(string)
	got := l.do("GET", "/v1/files/"+id+"/content", nil, "")
	if got.Code != 200 {
		l.t.Fatalf("output file: %d %s", got.Code, got.Body.String())
	}
	lines := []string{}
	for _, raw := range strings.Split(strings.TrimSpace(got.Body.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(raw), &entry) != nil {
			l.t.Fatalf("output line %q", raw)
		}
		delete(entry, "id")
		if resp, ok := entry["response"].(map[string]any); ok {
			rid, _ := resp["request_id"].(string)
			resp["request_id"] = rid[strings.LastIndex(rid, "."):]
			if body, ok := resp["body"].(map[string]any); ok {
				delete(body, "created")
				delete(body, "id")
			}
		}
		out, _ := json.Marshal(entry)
		lines = append(lines, string(out))
	}
	sort.Strings(lines)
	return lines
}

// TestProviderBatchesMatchLineByLineWithPostgres is the acceptance on
// each protocol: a 100-line file gives the same result file through the
// provider's batch API as line by line, uploaded once and never sent line
// by line; every line is held at submission and settled at the batch price
// in the ledger.
func TestProviderBatchesMatchLineByLineWithPostgres(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic", "gemini", "vertex", "vertex_openai", "bedrock", "maritaca"} {
		t.Run(protocol, func(t *testing.T) {
			l := newProviderBatchLab(t, protocol)
			file := providerBatchFile(100)

			l.setBatchMode(config.BatchModeGateway)
			gateway := l.drive(l.s, l.createBatch(file), "completed", "failed")
			if gateway["status"] != "completed" {
				t.Fatalf("line by line: %v", gateway)
			}
			syncCalls, uploads, _, _ := l.stand.counts()
			if syncCalls != 100 || uploads != 0 {
				t.Fatalf("line by line sent %d lines and %d uploads", syncCalls, uploads)
			}

			l.setBatchMode(config.BatchModeProvider)
			id := l.createBatch(file)
			native := l.drive(l.s, id, "completed", "failed")
			if native["status"] != "completed" {
				t.Fatalf("provider batch: %v", native)
			}
			syncCalls, uploads, creates, _ := l.stand.counts()
			if syncCalls != 100 || uploads != 1 || creates != 1 {
				t.Fatalf("provider batch: %d synchronous calls, %d uploads, %d creates", syncCalls-100, uploads, creates)
			}
			want, got := l.resultFile(gateway), l.resultFile(native)
			if len(got) != 100 || strings.Join(want, "\n") != strings.Join(got, "\n") {
				t.Fatalf("result files differ:\nline by line %v\nprovider %v", want[:2], got[:min(2, len(got))])
			}
			// Every line was held and settled at the batch price: one
			// million units per input token at 1 USD per million, two per
			// output token.
			if h := l.holds(id); h["settled"] != 100 || len(h) != 1 {
				t.Fatalf("holds %v", h)
			}
			var wrong int
			if err := l.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_reservations WHERE left(request_id,length($1))=$1 AND actual_units<>input_tokens*1000000+output_tokens*2000000`, "batch."+id+".").Scan(&wrong); err != nil || wrong != 0 {
				t.Fatalf("%d lines not settled at the batch price (%v)", wrong, err)
			}
			var batchTier, valued int
			var amount string
			if err := l.conn.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE e.service_tier='batch'),count(v.amount_usd),COALESCE(sum(v.amount_usd),0)::text FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id AND v.state='known' WHERE left(e.request_id,length($1))=$1`, "batch."+id+".").Scan(&batchTier, &valued, &amount); err != nil {
				t.Fatal(err)
			}
			var expected string
			l.conn.QueryRow(context.Background(), `SELECT (sum(input_tokens)*0.000001+sum(output_tokens)*0.000002)::numeric::text FROM gateway_quota_reservations WHERE left(request_id,length($1))=$1`, "batch."+id+".").Scan(&expected)
			if batchTier != 100 || valued != 100 || !batchSameDecimal(amount, expected) {
				t.Fatalf("ledger: %d lines at the batch tier, %d valued, %s USD (want %s)", batchTier, valued, amount, expected)
			}
		})
	}
}

func batchSameDecimal(a, b string) bool {
	trim := func(s string) string {
		if strings.Contains(s, ".") {
			s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
		}
		return s
	}
	return trim(a) == trim(b)
}

// TestProviderMessageBatchesWithPostgres: /v1/messages/batches on the
// Anthropic Message Batches API, results in the Anthropic shape.
func TestProviderMessageBatchesWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "anthropic")
	editLiveConfig(l.s, func(c *config.Config) {
		c.Models[0].Capabilities = []string{"messages"}
		c.Features["quota_native_protocols"] = true
	})
	var requests []string
	for i := 1; i <= 3; i++ {
		requests = append(requests, `{"custom_id":"m`+strconv.Itoa(i)+`","params":{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"hi `+strconv.Itoa(i)+`"}]}}`)
	}
	created := l.do("POST", "/v1/messages/batches", []byte(`{"requests":[`+strings.Join(requests, ",")+`]}`), "application/json")
	var doc struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(created.Body.Bytes(), &doc); created.Code != 200 {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	deadline := time.Now().Add(batchProgressDeadline)
	for {
		var b map[string]any
		json.Unmarshal(l.do("GET", "/v1/messages/batches/"+doc.ID, nil, "").Body.Bytes(), &b)
		if b["processing_status"] == "ended" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never ended: %v", b)
		}
		l.conn.Exec(context.Background(), `UPDATE gateway_batches SET next_poll_at=now() WHERE id=$1`, doc.ID)
		l.s.ResumeBatches(context.Background())
		time.Sleep(40 * time.Millisecond)
	}
	results := l.do("GET", "/v1/messages/batches/"+doc.ID+"/results", nil, "").Body.String()
	if strings.Count(results, `"type":"succeeded"`) != 3 || !strings.Contains(results, `"text":"echo:hi 2"`) || !strings.Contains(results, `"custom_id":"m3"`) {
		t.Fatalf("results %s", results)
	}
	if syncCalls, uploads, _, _ := l.stand.counts(); syncCalls != 0 || uploads != 1 {
		t.Fatalf("%d synchronous calls, %d uploads", syncCalls, uploads)
	}
	// The Message Batches API reports service_tier batch in the usage: the
	// native Messages measurement accepts it at the batch price.
	var wrong int
	if h := l.holds(doc.ID); h["settled"] != 3 || len(h) != 1 {
		t.Fatalf("holds %v", h)
	}
	if err := l.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_reservations WHERE left(request_id,length($1))=$1 AND actual_units<>input_tokens*1000000+output_tokens*2000000`, "batch."+doc.ID+".").Scan(&wrong); err != nil || wrong != 0 {
		t.Fatalf("%d lines not at the batch price (%v)", wrong, err)
	}
}

// TestProviderBatchCancelReleasesHoldWithPostgres: a cancel while the
// provider runs the batch cancels it there and releases every hold.
func TestProviderBatchCancelReleasesHoldWithPostgres(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic", "gemini", "vertex", "vertex_openai", "bedrock"} {
		t.Run(protocol, func(t *testing.T) {
			l := newProviderBatchLab(t, protocol)
			l.stand.setHold(true)
			id := l.createBatch(providerBatchFile(5))
			l.waitPhase(id, "submitted")
			if h := l.holds(id); h["reserved"] != 5 {
				t.Fatalf("holds before cancel %v", h)
			}
			var used int64
			l.conn.QueryRow(context.Background(), `SELECT coalesce(sum(used),0)::bigint FROM gateway_quota_counters WHERE subject='key' AND dimension='month'`).Scan(&used)
			if used <= 0 {
				t.Fatal("the hold is not on the budget")
			}
			if got := l.do("POST", "/v1/batches/"+id+"/cancel", []byte(`{}`), "application/json"); got.Code != 200 || !strings.Contains(got.Body.String(), `"status":"cancelling"`) {
				t.Fatalf("cancel: %d %s", got.Code, got.Body.String())
			}
			done := l.drive(l.s, id, "cancelled", "failed", "completed")
			if done["status"] != "cancelled" {
				t.Fatalf("after cancel: %v", done)
			}
			if _, _, _, cancels := l.stand.counts(); cancels != 1 {
				t.Fatalf("provider cancels %d", cancels)
			}
			if h := l.holds(id); h["released"] != 5 || len(h) != 1 {
				t.Fatalf("holds after cancel %v", h)
			}
			var reserved int64
			l.conn.QueryRow(context.Background(), `SELECT coalesce(sum(used),0)::bigint FROM gateway_quota_counters WHERE subject='key' AND dimension='month'`).Scan(&reserved)
			if reserved != 0 {
				t.Fatalf("budget still holds %d", reserved)
			}
		})
	}
}

// TestProviderBatchResumesAfterCrashWithPostgres: the replica polling a
// provider batch dies; another replica takes the lease over, keeps polling
// and collects, and nothing is uploaded a second time.
func TestProviderBatchResumesAfterCrashWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	stand := newBatchStandIn(t, "openai")
	stand.setHold(true)
	a := providerBatchServer(t, stand, db, url)
	l := &providerBatchLab{t: t, s: a, db: db, url: url, conn: reviewQuotaConnection(t, url), stand: stand}
	id := l.createBatch(providerBatchFile(10))
	l.waitPhase(id, "submitted")
	// Replica A dies mid-poll: its lease is held and left to expire.
	if _, err := l.conn.Exec(context.Background(), `UPDATE gateway_batches SET lease_owner='dead-replica',lease_until=now()+interval '1 hour',next_poll_at=now() WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	b := providerBatchServer(t, stand, db, url)
	b.ResumeBatches(context.Background())
	if _, uploads, _, _ := stand.counts(); uploads != 1 {
		t.Fatalf("a live lease was taken: %d uploads", uploads)
	}
	l.conn.Exec(context.Background(), `UPDATE gateway_batches SET lease_until=now()-interval '1 second' WHERE id=$1`, id)
	stand.setHold(false)
	done := l.drive(b, id, "completed", "failed")
	if done["status"] != "completed" {
		t.Fatalf("after resume: %v", done)
	}
	if syncCalls, uploads, creates, _ := stand.counts(); syncCalls != 0 || uploads != 1 || creates != 1 {
		t.Fatalf("after resume: %d synchronous calls, %d uploads, %d creates", syncCalls, uploads, creates)
	}
	if h := l.holds(id); h["settled"] != 10 || len(h) != 1 {
		t.Fatalf("holds %v", h)
	}
	// A replica that died during the upload, before the provider batch was
	// recorded, never uploads again: the outcome is unknown and the holds
	// are kept for reconciliation.
	stand.setHold(true)
	second := l.createBatch(providerBatchFile(3))
	l.waitPhase(second, "submitted")
	if _, err := l.conn.Exec(context.Background(), `UPDATE gateway_batches SET phase='submitting',provider_batch_id=NULL,provider_meta='{"started":true}',next_poll_at=now() WHERE id=$1`, second); err != nil {
		t.Fatal(err)
	}
	failed := l.drive(b, second, "failed", "completed")
	if failed["status"] != "failed" || !strings.Contains(failed["errors"].(map[string]any)["data"].([]any)[0].(map[string]any)["message"].(string), "outcome was known") {
		t.Fatalf("uncertain upload: %v", failed)
	}
	if _, uploads, _, _ := stand.counts(); uploads != 2 {
		t.Fatalf("uploaded again: %d", uploads)
	}
	if h := l.holds(second); h["unknown"] != 3 {
		t.Fatalf("uncertain holds %v", h)
	}
}

// TestProviderBatchBudgetAndGuardrailsWithPostgres: a file over the
// remaining budget is refused before upload with every hold released; a
// line a guardrail blocks is never sent; a job the provider fails as a
// whole falls back to the line-by-line engine only with on_failure gateway.
func TestProviderBatchBudgetAndGuardrailsWithPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	stand := newBatchStandIn(t, "openai")
	// A budget of a few lines' worst case.
	l := &providerBatchLab{t: t, s: providerBatchServerBudget(t, stand, db, url, "0.0003"), db: db, url: url, conn: reviewQuotaConnection(t, url), stand: stand}
	id := l.createBatch(providerBatchFile(20))
	over := l.drive(l.s, id, "failed", "completed")
	if over["status"] != "failed" || !strings.Contains(over["errors"].(map[string]any)["data"].([]any)[0].(map[string]any)["message"].(string), "remaining budget") {
		t.Fatalf("over budget: %v", over)
	}
	if _, uploads, _, _ := l.stand.counts(); uploads != 0 {
		t.Fatal("a file over budget was uploaded")
	}
	if h := l.holds(id); h["reserved"] != 0 || h["unknown"] != 0 {
		t.Fatalf("holds left %v", h)
	}
	l = newProviderBatchLab(t, "openai")
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["guardrails"] = true
		c.Guardrails = []config.Guardrail{{ID: "no-secret", Name: "No secret", Mode: "block", Patterns: []config.GuardrailPattern{{Name: "word", Regex: `forbidden`}}, Stages: []string{"input"}}}
	})
	file := providerBatchFile(3) + `{"custom_id":"bad","method":"POST","url":"/v1/chat/completions","body":{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"a forbidden word"}]}}` + "\n"
	id = l.createBatch(file)
	done := l.drive(l.s, id, "completed", "failed")
	if done["status"] != "completed" || done["request_counts"].(map[string]any)["failed"].(float64) != 1 {
		t.Fatalf("guarded batch: %v", done)
	}
	for _, j := range l.stand.jobs {
		for _, line := range j.lines {
			if strings.Contains(string(line.body), "forbidden") {
				t.Fatal("a blocked line reached the provider")
			}
		}
	}
	// A provider job that fails as a whole.
	l.stand.mu.Lock()
	l.stand.failJobs = true
	l.stand.mu.Unlock()
	id = l.createBatch(providerBatchFile(2))
	if failed := l.drive(l.s, id, "failed", "completed"); failed["status"] != "failed" {
		t.Fatalf("failed job without fallback: %v", failed)
	}
	if h := l.holds(id); h["released"] != 2 {
		t.Fatalf("failed job holds %v", h)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.ProviderBatches.OnFailure = "gateway" })
	before, _, _, _ := l.stand.counts()
	id = l.createBatch(providerBatchFile(2))
	if fallback := l.drive(l.s, id, "completed", "failed"); fallback["status"] != "completed" {
		t.Fatalf("fallback: %v", fallback)
	}
	if after, _, _, _ := l.stand.counts(); after-before != 2 {
		t.Fatalf("fallback sent %d lines", after-before)
	}
	// A file mixing an opted-in alias with another one is refused.
	editLiveConfig(l.s, func(c *config.Config) {
		c.Models = append(c.Models, config.Model{ID: "plain", Targets: []config.Target{{Provider: "pbprov", Model: "upstream-model"}}})
		c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "plain")
	})
	mixed := providerBatchFile(1) + strings.ReplaceAll(strings.ReplaceAll(providerBatchFile(1), `"model":"public"`, `"model":"plain"`), "req-1", "req-2")
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("purpose", "batch")
	fw, _ := mw.CreateFormFile("file", "mixed.jsonl")
	fw.Write([]byte(mixed))
	mw.Close()
	var f struct{ ID string }
	json.Unmarshal(l.do("POST", "/v1/files", buf.Bytes(), mw.FormDataContentType()).Body.Bytes(), &f)
	if got := l.do("POST", "/v1/batches", []byte(`{"input_file_id":"`+f.ID+`","endpoint":"/v1/chat/completions","completion_window":"24h"}`), "application/json"); got.Code != 400 || !strings.Contains(got.Body.String(), "batch: provider") {
		t.Fatalf("mixed file: %d %s", got.Code, got.Body.String())
	}
}

// TestProviderBatchOrganizationIsolationWithPostgres: a provider batch of
// one organization is invisible to the other's keys and sessions, cannot
// be cancelled by them, and its holds charge its own organization.
func TestProviderBatchOrganizationIsolationWithPostgres(t *testing.T) {
	stand := newBatchStandIn(t, "openai")
	stand.setHold(true)
	l := newTenantLab(t, stand.srv.URL)
	editLiveConfig(l.s, func(c *config.Config) {
		for _, flag := range []string{"batches", "provider_batches"} {
			c.Features[flag] = true
		}
		c.Models[0].Batch = config.BatchModeProvider
		for i := range c.Keys {
			c.Keys[i].Scopes = append(c.Keys[i].Scopes, "batches:write")
		}
	})
	l.s.bg.timing = fastWork
	acme := &providerBatchLab{t: t, s: l.s, conn: l.sql, stand: stand}
	id := acme.createBatch(providerBatchFile(2))
	acme.waitPhase(id, "submitted")
	for _, path := range []string{"/v1/batches/" + id} {
		if got := l.send(globexToken, "GET", path, "", ""); got.Code != 404 {
			t.Fatalf("Globex key reads Acme's batch: %d", got.Code)
		}
	}
	if got := l.send(globexToken, "POST", "/v1/batches/"+id+"/cancel", "", `{}`); got.Code != 404 {
		t.Fatalf("Globex key cancels Acme's batch: %d", got.Code)
	}
	if got := l.send(globexToken, "GET", "/v1/batches", "", ""); strings.Contains(got.Body.String(), id) {
		t.Fatal("Globex lists Acme's batch")
	}
	if got := adminProviderRequest(l.s, "GET", "/api/admin/batches", l.globexUser, "", ""); strings.Contains(got.Body.String(), id) {
		t.Fatal("Globex console lists Acme's batch")
	}
	if got := adminProviderRequest(l.s, "POST", "/api/admin/batches/"+id+"/cancel", l.globexUser, l.globexUserCSRF, `{}`); got.Code != 404 && got.Code != 403 {
		t.Fatalf("Globex console cancels Acme's batch: %d", got.Code)
	}
	if acme.batch(id)["status"] == "cancelling" {
		t.Fatal("cancelled by another organization")
	}
	var teams []string
	rows, _ := acme.conn.Query(context.Background(), `SELECT DISTINCT team_id FROM gateway_batches WHERE id=$1`, id)
	for rows.Next() {
		var team string
		rows.Scan(&team)
		teams = append(teams, team)
	}
	rows.Close()
	if len(teams) != 1 || teams[0] != l.acmeTeam {
		t.Fatalf("batch team %v", teams)
	}
}

// Regressions, each with its test.

// A pass never reaches a provider: an alias repointed after upload makes
// the replay refuse the line, never send it, and keep its hold for
// reconciliation since the provider ran it.
func TestProviderBatchNeverSendsWhenRouteChangesWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	other := newBatchStandIn(t, "openai")
	l.stand.setHold(true)
	id := l.createBatch(providerBatchFile(3))
	l.waitPhase(id, "submitted")
	editLiveConfig(l.s, func(c *config.Config) {
		c.Providers = append(c.Providers, config.Provider{ID: "elsewhere", Protocol: "openai", BaseURL: other.srv.URL, APIKeyEnv: "TEST_PROVIDER_KEY"})
		c.Models[0].Targets[0].Provider = "elsewhere"
	})
	l.stand.setHold(false)
	done := l.drive(l.s, id, "completed", "failed")
	if done["request_counts"].(map[string]any)["failed"].(float64) != 3 {
		t.Fatalf("route changed: %v", done)
	}
	if syncCalls, _, _, _ := other.counts(); syncCalls != 0 {
		t.Fatalf("a replay reached another provider %d times", syncCalls)
	}
	if syncCalls, _, _, _ := l.stand.counts(); syncCalls != 0 {
		t.Fatalf("a replay reached the provider %d times", syncCalls)
	}
	if h := l.holds(id); h["unknown"] != 3 {
		t.Fatalf("holds %v", h)
	}
}

// Request rate limits never refuse a provider batch line: staging sends
// nothing and a replay carries an answer already paid for.
func TestProviderBatchIgnoresRequestRateLimitsWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	editLiveConfig(l.s, func(c *config.Config) {
		c.Features["rate_limits"] = true
		c.RatePolicies = []config.RatePolicy{{ID: "slow", Subject: "key", SubjectID: "test", RPM: 2}}
	})
	id := l.createBatch(providerBatchFile(8))
	done := l.drive(l.s, id, "completed", "failed")
	if done["status"] != "completed" || done["request_counts"].(map[string]any)["completed"].(float64) != 8 {
		t.Fatalf("under rpm 2: %v", done)
	}
	if h := l.holds(id); h["settled"] != 8 {
		t.Fatalf("holds %v", h)
	}
}

// A cancel that lands while the lines are staged stops the upload.
func TestProviderBatchCancelDuringStagingWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	ctx := context.Background()
	content := []byte(providerBatchFile(3))
	f, err := l.db.CreateFile(ctx, store.File{ID: "file-batchesrace", TeamID: "batchers", KeyID: "test", Filename: "race.jsonl", Purpose: "batch", Content: content, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	items, models, err := l.s.parseBatchFile(l.s.config.Load(), &l.s.config.Load().Keys[0], content, "/v1/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	b := store.Batch{ID: "batch_batchesrace", TeamID: "batchers", KeyID: "test", InputFileID: f.ID, Endpoint: "/v1/chat/completions", Models: models, ExpiresAt: time.Now().Add(time.Hour), Mode: "provider", ProviderID: "pbprov", ProviderConnection: config.QuotaConnection(l.s.config.Load().Providers[0])}
	stale, err := l.db.CreateBatch(ctx, b, items)
	if err != nil {
		t.Fatal(err)
	}
	stale.Phase = "staging"
	// The cancel is stored after the worker read the batch.
	if _, err := l.conn.Exec(ctx, `UPDATE gateway_batches SET status='cancelling' WHERE id=$1`, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := l.s.executeProviderBatch(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if got := l.batch(b.ID); got["status"] != "cancelled" {
		t.Fatalf("after a cancel during staging: %v", got)
	}
	if _, uploads, _, _ := l.stand.counts(); uploads != 0 {
		t.Fatal("uploaded after a cancel")
	}
	if h := l.holds(b.ID); h["reserved"] != 0 || h["unknown"] != 0 {
		t.Fatalf("holds %v", h)
	}
}

// A cancel keeps the results of the lines the provider already ran, in
// the output file, settled; the rest is released.
func TestProviderBatchCancelKeepsWhatRanWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	l.stand.setHold(true)
	l.stand.mu.Lock()
	l.stand.partialOnCancel = true
	l.stand.mu.Unlock()
	id := l.createBatch(providerBatchFile(4))
	l.waitPhase(id, "submitted")
	l.do("POST", "/v1/batches/"+id+"/cancel", []byte(`{}`), "application/json")
	done := l.drive(l.s, id, "cancelled", "failed", "completed")
	if done["status"] != "cancelled" || done["output_file_id"] == nil {
		t.Fatalf("cancelled: %v", done)
	}
	if lines := l.resultFile(done); len(lines) != 1 || !strings.Contains(lines[0], `"custom_id":"req-1"`) {
		t.Fatalf("output %v", lines)
	}
	if h := l.holds(id); h["settled"] != 1 || h["released"] != 3 {
		t.Fatalf("holds %v", h)
	}
}

// A job Bedrock fails may have run some lines: nothing is released or run
// again line by line; the holds are kept for reconciliation.
func TestProviderBatchFailedJobMayHaveRunWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "bedrock")
	editLiveConfig(l.s, func(c *config.Config) { c.ProviderBatches.OnFailure = "gateway" })
	l.stand.mu.Lock()
	l.stand.failJobs = true
	l.stand.mu.Unlock()
	id := l.createBatch(providerBatchFile(2))
	if done := l.drive(l.s, id, "failed", "completed"); done["status"] != "failed" {
		t.Fatalf("failed job: %v", done)
	}
	if syncCalls, _, _, _ := l.stand.counts(); syncCalls != 0 {
		t.Fatal("ran line by line after a job that may have run")
	}
	if h := l.holds(id); h["unknown"] != 2 {
		t.Fatalf("holds %v", h)
	}
}

// A replay that stopped after settling a line and before storing its
// result rebuilds it without a second usage event or charge.
func TestProviderBatchReplayAfterSettleRecordsOnceWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	id := l.createBatch(providerBatchFile(2))
	if done := l.drive(l.s, id, "completed"); done["status"] != "completed" {
		t.Fatal(done)
	}
	ctx := context.Background()
	// Line 1's result is lost after its settlement.
	for _, q := range []string{
		`UPDATE gateway_batch_items SET status='pending',response=NULL,status_code=0 WHERE batch_id=$1 AND line=1`,
		`UPDATE gateway_batches SET status='in_progress',phase='collecting',completed=completed-1,finished_at=NULL,output_file_id=NULL,next_poll_at=now() WHERE id=$1`,
	} {
		if _, err := l.conn.Exec(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	if done := l.drive(l.s, id, "completed"); done["request_counts"].(map[string]any)["completed"].(float64) != 2 {
		t.Fatal(done)
	}
	var events int
	l.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE request_id=$1`, "batch."+id+".1").Scan(&events)
	if events != 1 {
		t.Fatalf("%d usage events for one line", events)
	}
	if h := l.holds(id); h["settled"] != 2 || len(h) != 1 {
		t.Fatalf("holds %v", h)
	}
}

// A file below Bedrock's minimum records per job is refused before the
// upload with a message naming the minimum; on_failure decides the rest.
func TestProviderBatchBedrockMinimumWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "bedrock")
	bedrockMinRecords = 100
	id := l.createBatch(providerBatchFile(2))
	done := l.drive(l.s, id, "failed", "completed")
	msg := done["errors"].(map[string]any)["data"].([]any)[0].(map[string]any)["message"].(string)
	if done["status"] != "failed" || !strings.Contains(msg, "at least 100 records") || !strings.Contains(msg, "has 2") {
		t.Fatalf("below the minimum: %v", done)
	}
	if _, uploads, _, _ := l.stand.counts(); uploads != 0 {
		t.Fatal("uploaded below the minimum")
	}
	if h := l.holds(id); h["released"] != 2 {
		t.Fatalf("holds %v", h)
	}
	editLiveConfig(l.s, func(c *config.Config) { c.ProviderBatches.OnFailure = "gateway" })
	id = l.createBatch(providerBatchFile(2))
	if done := l.drive(l.s, id, "completed", "failed"); done["status"] != "completed" {
		t.Fatalf("below the minimum with on_failure gateway: %v", done)
	}
	if syncCalls, _, _, _ := l.stand.counts(); syncCalls != 2 {
		t.Fatalf("line by line sent %d", syncCalls)
	}
}

// A result file larger than any whole-file bound is collected as a stream:
// 260 lines of 2.5 MiB, 650 MiB in all, with the gateway's heap
// growth far below the file's size.
func TestProviderBatchStreamsLargeResultsWithPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("streams 650 MiB")
	}
	l := newProviderBatchLab(t, "openai")
	l.stand.setHold(true)
	l.stand.mu.Lock()
	l.stand.pad = 5 << 19
	l.stand.mu.Unlock()
	id := l.createBatch(providerBatchFile(260))
	l.waitPhase(id, "submitted")
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
		}
	}()
	l.stand.setHold(false)
	done := l.drive(l.s, id, "completed", "failed")
	close(stop)
	<-sampled
	if done["status"] != "completed" || done["request_counts"].(map[string]any)["completed"].(float64) != 260 {
		t.Fatalf("large results: %v", done)
	}
	growth := int64(peak.Load()) - int64(before.HeapAlloc)
	if growth > 300<<20 {
		t.Fatalf("heap grew %d MiB while streaming 650 MiB of results", growth>>20)
	}
	t.Logf("heap growth while streaming 650 MiB of results: %d MiB", growth>>20)
	if h := l.holds(id); h["settled"] != 260 {
		t.Fatalf("holds %v", h)
	}
}

// A result download cut short replays what it read; the next attempt
// replays the rest, and no line twice.
func TestProviderBatchResumesCutResultsWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	l.stand.mu.Lock()
	l.stand.cutAfter = 3
	l.stand.mu.Unlock()
	id := l.createBatch(providerBatchFile(8))
	done := l.drive(l.s, id, "completed", "failed")
	if done["status"] != "completed" || done["request_counts"].(map[string]any)["completed"].(float64) != 8 {
		t.Fatalf("after a cut download: %v", done)
	}
	var events, lines int
	l.conn.QueryRow(context.Background(), `SELECT count(*),count(DISTINCT request_id) FROM gateway_usage_events WHERE left(request_id,length($1))=$1`, "batch."+id+".").Scan(&events, &lines)
	if events != 8 || lines != 8 {
		t.Fatalf("%d usage events for %d lines", events, lines)
	}
	if h := l.holds(id); h["settled"] != 8 || len(h) != 1 {
		t.Fatalf("holds %v", h)
	}
}

// driveStatus is drive reading the batch's status from the database, for
// a test in which the API itself is refused (the usage backlog).
func (l *providerBatchLab) driveStatus(id string, want ...string) string {
	l.t.Helper()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(batchProgressDeadline)
	for time.Now().Before(deadline) {
		var status string
		if err := l.conn.QueryRow(context.Background(), `SELECT status FROM gateway_batches WHERE id=$1`, id).Scan(&status); err != nil {
			l.t.Fatal(err)
		}
		if slices.Contains(want, status) {
			return status
		}
		if _, err := l.conn.Exec(context.Background(), `UPDATE gateway_batches SET next_poll_at=now() WHERE id=$1 AND next_poll_at>now()`, id); err != nil {
			l.t.Fatal(err)
		}
		l.s.ResumeBatches(context.Background())
		<-tick.C
	}
	l.t.Fatalf("batch %s never reached %v", id, want)
	return ""
}

// TestProviderBatchReplaysWhileUsageBacklogIsFullWithPostgres: the
// provider ran and billed a batch's lines; while charged usage records of
// earlier requests fill the deferred writer, their replay is not refused
// (it calls no provider): every line keeps the provider's answer and its
// tokens are recorded at the batch tier. Before, each replay answered 503
// before reaching the stored answer: the line was stored as failed, its
// answer thrown away and its tokens never recorded.
func TestProviderBatchReplaysWhileUsageBacklogIsFullWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	id := l.createBatch(providerBatchFile(3))
	l.waitPhase(id, "submitted")
	answer := fillUsageBacklog(l.s)
	defer answer()
	if status := l.driveStatus(id, "completed", "failed"); status != "completed" {
		t.Fatal("batch", status)
	}
	ctx := context.Background()
	var completed, recorded int
	if err := l.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_batch_items WHERE batch_id=$1 AND status='completed' AND status_code=200`, id).Scan(&completed); err != nil {
		t.Fatal(err)
	}
	if err := l.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_usage_events WHERE left(request_id,length($1))=$1 AND service_tier='batch' AND input_tokens>0 AND output_tokens>0`, "batch."+id+".").Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if completed != 3 || recorded != 3 {
		t.Fatalf("%d lines completed and %d recorded of 3", completed, recorded)
	}
	if h := l.holds(id); h["settled"] != 3 || len(h) != 1 {
		t.Fatalf("holds %v", h)
	}
	if syncCalls, _, _, _ := l.stand.counts(); syncCalls != 0 {
		t.Fatal("lines sent one by one", syncCalls)
	}
}

// TestGatewayBatchLinesWaitForTheUsageBacklogWithPostgres: a batch run
// line by line does not fail its lines while the usage backlog refuses
// inference: they stay pending, no provider is called, and the batch
// completes once the backlog drains. Before, every line refused with 503
// was stored as a failed line of a completed batch.
func TestGatewayBatchLinesWaitForTheUsageBacklogWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	l.setBatchMode(config.BatchModeGateway)
	// Creating a batch is not inference: it is accepted with the backlog
	// full, and its lines wait.
	answer := fillUsageBacklog(l.s)
	id := l.createBatch(providerBatchFile(3))
	ctx := context.Background()
	for range 5 {
		if _, err := l.conn.Exec(ctx, `UPDATE gateway_batches SET next_poll_at=now() WHERE id=$1 AND next_poll_at>now()`, id); err != nil {
			t.Fatal(err)
		}
		l.s.ResumeBatches(ctx)
		waitUntil(t, "the batch pass", batchProgressDeadline, func() bool { return l.s.localWork() == 0 })
	}
	var failed, pending int
	if err := l.conn.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='failed'),count(*) FILTER (WHERE status='pending') FROM gateway_batch_items WHERE batch_id=$1`, id).Scan(&failed, &pending); err != nil {
		t.Fatal(err)
	}
	if syncCalls, _, _, _ := l.stand.counts(); failed != 0 || pending != 3 || syncCalls != 0 {
		t.Fatalf("while the backlog is full: %d failed, %d pending, %d provider calls", failed, pending, syncCalls)
	}
	answer()
	r := l.s.usageRetries()
	waitUntil(t, "the backlog to drain", time.Minute, func() bool { return r.charged.Load() == 0 })
	if status := l.driveStatus(id, "completed", "failed"); status != "completed" {
		t.Fatal("batch", status)
	}
	var completed int
	if err := l.conn.QueryRow(ctx, `SELECT count(*) FROM gateway_batch_items WHERE batch_id=$1 AND status='completed' AND status_code=200`, id).Scan(&completed); err != nil || completed != 3 {
		t.Fatal("completed lines", completed, err)
	}
}

// TestUsageBacklogRefusesBeforeTheQuotaReservationWithPostgres: the
// backlog's refusal comes before anything is reserved or counted, so a
// refused request costs the struggling database nothing. Before, the
// request reserved its budget and released it again.
func TestUsageBacklogRefusesBeforeTheQuotaReservationWithPostgres(t *testing.T) {
	l := newProviderBatchLab(t, "openai")
	answer := fillUsageBacklog(l.s)
	defer answer()
	got := l.do("POST", "/v1/chat/completions", []byte(`{"model":"public","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`), "application/json")
	if got.Code != 503 || !strings.Contains(got.Body.String(), "storage_unavailable") {
		t.Fatal(got.Code, got.Body.String())
	}
	var reservations int
	if err := l.conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_quota_reservations`).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if syncCalls, _, _, _ := l.stand.counts(); reservations != 0 || syncCalls != 0 {
		t.Fatalf("a refused request reserved %d and called the provider %d times", reservations, syncCalls)
	}
}
