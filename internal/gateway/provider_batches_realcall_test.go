package gateway

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/realcall"
	"github.com/m7gtw/gateway/internal/store"
)

// TestRealProviderBatches runs one 2-line provider batch and one
// 2-line batch cancelled at once against the real batch API of the
// provider named by GATEWAY_TEST_REAL_BATCHES. It runs live only (package
// realcall; a batch finishes in minutes to hours, so it is not recorded)
// and needs GATEWAY_TEST_DATABASE_URL; OpenAI, Anthropic and Gemini take
// their usual key, the cloud ones the host's credentials and a bucket. It
// logs the shape of the provider's own batch objects and results (field
// names and tiers, never a credential) and every line's usage, so the cost
// can be recorded.
func TestRealProviderBatches(t *testing.T) {
	rc := realcall.Start(t, realcall.Plan{PerCallUSD: "0.01"})
	rc.LiveOnly()
	protocol := os.Getenv("GATEWAY_TEST_REAL_BATCHES")
	target, known := map[string]struct{ base, model, key, bucketEnv string }{
		"openai":    {"https://api.openai.com/v1", "gpt-5.4-mini", "OPENAI_API_KEY", ""},
		"anthropic": {"https://api.anthropic.com", "claude-haiku-4-5", "ANTHROPIC_API_KEY", ""},
		"gemini":    {"https://generativelanguage.googleapis.com", "gemini-3.5-flash-lite", "GEMINI_API_KEY", ""},
		// Vertex AI uses the host's Application Default Credentials, the
		// project and region in GATEWAY_TEST_REAL_BATCHES_VERTEX_BASE and the bucket in
		// GATEWAY_TEST_REAL_BATCHES_BUCKET.
		"vertex": {os.Getenv("GATEWAY_TEST_REAL_BATCHES_VERTEX_BASE"), "gemini-3.5-flash-lite", "", "GATEWAY_TEST_REAL_BATCHES_BUCKET"},
		// A partner model on Vertex AI's OpenAI-compatible endpoint:
		// GATEWAY_TEST_REAL_BATCHES_VERTEX_BASE is then .../locations/<region>/endpoints/openapi.
		"vertex_openai": {os.Getenv("GATEWAY_TEST_REAL_BATCHES_VERTEX_BASE"), "openai/gpt-oss-120b-maas", "", "GATEWAY_TEST_REAL_BATCHES_BUCKET"},
		// Bedrock uses the AWS CLI session, the bucket in
		// GATEWAY_TEST_REAL_BATCHES_BUCKET and the role in GATEWAY_TEST_REAL_BATCHES_ROLE.
		"bedrock": {"https://bedrock-runtime.us-east-1.amazonaws.com", "amazon.nova-micro-v1:0", "", "GATEWAY_TEST_REAL_BATCHES_BUCKET"},
	}[protocol]
	base, model := target.base, target.model
	if !known || base == "" {
		t.Fatalf("GATEWAY_TEST_REAL_BATCHES must be openai, anthropic, gemini, vertex, vertex_openai or bedrock with its base, got %q", protocol)
	}
	bucket := ""
	if target.bucketEnv != "" {
		if bucket = os.Getenv(target.bucketEnv); bucket == "" {
			t.Fatalf("%s is unset", target.bucketEnv)
		}
	} else {
		rc.SetKeyEnv(target.key)
	}
	if v := os.Getenv("GATEWAY_TEST_REAL_BATCHES_MODEL"); v != "" {
		model = v
	}
	db, dbURL := isolatedPostgresStore(t)
	s := fixture(t, base)
	throughSession(s, rc)
	c := s.base
	p := &c.Providers[0]
	p.ID, p.Protocol, p.APIKeyEnv = "real", protocol, target.key
	if protocol == "bedrock" {
		p.APIKeyEnv, p.Auth = "", &config.ProviderAuth{Type: "aws_sigv4", Region: "us-east-1", Credential: "process"}
		p.Batch = &config.ProviderBatchStorage{InputURI: "s3://" + bucket + "/in", OutputURI: "s3://" + bucket + "/out", RoleARN: os.Getenv("GATEWAY_TEST_REAL_BATCHES_ROLE")}
	}
	if protocol == "vertex" {
		p.Protocol, p.APIKeyEnv, p.Auth = "gemini", "", &config.ProviderAuth{Type: "gcp_adc"}
		p.Batch = &config.ProviderBatchStorage{InputURI: "gs://" + bucket + "/in", OutputURI: "gs://" + bucket + "/out"}
	}
	if protocol == "vertex_openai" {
		p.Protocol, p.APIKeyEnv, p.Auth = "openai", "", &config.ProviderAuth{Type: "gcp_adc"}
		p.Batch = &config.ProviderBatchStorage{InputURI: "gs://" + bucket + "/in", OutputURI: "gs://" + bucket + "/out"}
	}
	c.Models[0].Targets[0] = config.Target{Provider: "real", Model: model}
	c.Models[0].Batch = config.BatchModeProvider
	c.Models[0].Capabilities = []string{"chat"}
	c.Keys[0].Team = "batchers"
	c.Keys[0].Scopes = append(c.Keys[0].Scopes, "batches:write")
	for _, flag := range []string{"batches", "provider_batches", "durable_usage", "usage_analytics"} {
		c.Features[flag] = true
	}
	c.ProviderBatches.PollSeconds = 15
	// GATEWAY_TEST_REAL_BATCHES_PRICES="input,output,batch input,batch output" (USD per
	// million tokens, the provider's published prices) also puts a budget
	// and a price book on the run, so the holds and the batch price in the
	// ledger are checked against the real answers.
	priced := false
	if v := strings.Split(os.Getenv("GATEWAY_TEST_REAL_BATCHES_PRICES"), ","); len(v) == 4 {
		priced = true
		for _, flag := range []string{"budget_limits", "usage_valuation", "manual_price_catalog"} {
			c.Features[flag] = true
		}
		tiers := map[string]config.QuotaTierRate{"batch": {InputUSDPerMillion: v[2], OutputUSDPerMillion: v[3]}}
		c.Quotas = config.QuotaConfig{
			Policies: []config.QuotaPolicy{{ID: "pb", Subject: "key", SubjectID: "test", BudgetUSD: "1", BudgetPeriod: "month"}},
			Rates:    []config.QuotaRate{{ProviderID: p.ID, Model: model, Connection: config.QuotaConnection(*p), InputUSDPerMillion: v[0], OutputUSDPerMillion: v[1], Revision: "real_v1", ServiceTiers: tiers}},
		}
		c.PriceBook = []config.ManualPrice{{ProviderID: p.ID, ModelID: model, InputPerMillion: v[0], OutputPerMillion: v[1], EffectiveFrom: "2026-01-01T00:00:00Z", SourceURL: "https://example.com/prices", ServiceTiers: map[string]config.ManualTierPrice{"batch": {InputPerMillion: v[2], OutputPerMillion: v[3]}}}}
		if err := config.ValidateQuotaConfig(c.Quotas); err != nil {
			t.Fatal(err)
		}
	}
	// ledger logs, and on a priced run checks, the batch's holds and the
	// valuation of each line (state, tier priced, amount; no content).
	budgetHeld := func() (used int64) {
		conn := reviewQuotaConnection(t, dbURL)
		conn.QueryRow(context.Background(), `SELECT coalesce(sum(used),0)::bigint FROM gateway_quota_counters WHERE subject='key' AND dimension='month'`).Scan(&used)
		return used
	}
	c.Storage.DatabaseURLEnv = "TEST_PROVIDER_BATCH_DB"
	t.Setenv("TEST_PROVIDER_BATCH_DB", dbURL)
	s.bg.timing = fastWork
	s.SetStore(db, 0)
	if err := db.EnsureDeclaredTeams(context.Background(), c.Keys); err != nil {
		t.Fatal(err)
	}
	if p.Batch != nil {
		t.Logf("batch storage: input %q output %q role set %v", p.Batch.InputURI, p.Batch.OutputURI, strings.Contains(p.Batch.RoleARN, ":role/batches-"))
	}
	if err := s.RefreshControl(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Handler()
	// The batch's own records: field names and line keys only.
	l := &providerBatchLab{t: t, s: s, db: db, url: dbURL, conn: reviewQuotaConnection(t, dbURL)}
	// GPT-5 models take max_completion_tokens; the others max_tokens.
	limit := `"max_tokens":16`
	if protocol == "openai" {
		limit = `"max_completion_tokens":64`
	}
	file := func(prefix string) string {
		var b strings.Builder
		lines := 2
		if protocol == "bedrock" {
			// Bedrock's minimum records per job.
			lines = 100
		}
		for i := 1; i <= lines; i++ {
			b.WriteString(`{"custom_id":"` + prefix + strconv.Itoa(i) + `","method":"POST","url":"/v1/chat/completions","body":{"model":"public",` + limit + `,"messages":[{"role":"user","content":"Reply with the single word OK."}]}}` + "\n")
		}
		return b.String()
	}
	wait := func(id string, want ...string) map[string]any {
		deadline := time.Now().Add(40 * time.Minute)
		for time.Now().Before(deadline) {
			doc := l.batch(id)
			for _, w := range want {
				if doc["status"] == w {
					return doc
				}
			}
			l.conn.Exec(context.Background(), `UPDATE gateway_batches SET next_poll_at=now() WHERE id=$1 AND next_poll_at>now()`, id)
			s.ResumeBatches(context.Background())
			time.Sleep(15 * time.Second)
		}
		t.Fatalf("batch %s never reached %v: %v", id, want, l.batch(id))
		return nil
	}
	providerBatch := func(id string) store.Batch {
		b, err := db.GetBatch(context.Background(), id, "")
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	// shape logs a JSON value's field names to depth 3, and a few scalars
	// the open points are about; never text content or a credential.
	var shape func(prefix string, v any, depth int)
	shape = func(prefix string, v any, depth int) {
		switch x := v.(type) {
		case map[string]any:
			keys := []string{}
			for k := range x {
				keys = append(keys, k)
			}
			t.Logf("%s{%s}", prefix, strings.Join(keys, ","))
			if depth > 0 {
				for k, child := range x {
					shape(prefix+"."+k, child, depth-1)
				}
			}
		case []any:
			t.Logf("%s[%d]", prefix, len(x))
			if len(x) > 0 && depth > 0 {
				shape(prefix+"[0]", x[0], depth-1)
			}
		case string:
			for _, k := range []string{"service_tier", "state", "status", "processing_status", "trafficType", "key", "custom_id", "model", "modelVersion", "recordId", "stopReason"} {
				if strings.HasSuffix(prefix, "."+k) {
					t.Logf("%s=%q", prefix, x)
				}
			}
		}
	}

	id := l.createBatch(file("ok"))
	done := wait(id, "completed", "failed", "expired")
	t.Logf("batch %s: %v %v", id, done["status"], done["errors"])
	if done["status"] != "completed" {
		t.FailNow()
	}
	b := providerBatch(id)
	t.Logf("provider batch state %q, polls %d", b.ProviderState, b.Polls)
	ctx := context.Background()
	switch protocol {
	case "openai":
		var meta struct {
			Output string `json:"output_file_id"`
			Errors string `json:"error_file_id"`
		}
		json.Unmarshal(b.ProviderMeta, &meta)
		for name, file := range map[string]string{"output": meta.Output, "errors": meta.Errors} {
			if file == "" {
				continue
			}
			if _, err := s.batchStream(ctx, p, "/files/"+url.PathEscape(file)+"/content", func(line []byte) error {
				var v any
				json.Unmarshal(line, &v)
				shape("openai."+name, v, 4)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
	case "anthropic":
		if _, err := s.batchStream(ctx, p, "/messages/batches/"+url.PathEscape(b.ProviderBatchID)+"/results", func(line []byte) error {
			var v any
			json.Unmarshal(line, &v)
			shape("anthropic.result", v, 4)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	case "vertex", "vertex_openai":
		var meta struct {
			Directory string `json:"output_directory"`
		}
		json.Unmarshal(b.ProviderMeta, &meta)
		t.Logf("vertex.job.name has the location path: %v; output directory %q", strings.Contains(b.ProviderBatchID, "/batchPredictionJobs/"), meta.Directory)
		bucket, prefix := splitStorageURI(meta.Directory)
		status, raw, err := s.batchAbsolute(ctx, p, http.MethodGet, "https://storage.googleapis.com/storage/v1/b/"+url.PathEscape(bucket)+"/o?prefix="+url.QueryEscape(prefix+"/"), "", nil, s.signAsProvider(ctx, p, nil), 1<<20)
		var listing struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		json.Unmarshal(raw, &listing)
		for _, item := range listing.Items {
			t.Logf("vertex.output object %s", strings.TrimPrefix(item.Name, prefix))
			if !strings.HasSuffix(item.Name, ".jsonl") {
				continue
			}
			s.batchAbsoluteStream(ctx, p, "https://storage.googleapis.com/storage/v1/b/"+url.PathEscape(bucket)+"/o/"+url.PathEscape(item.Name)+"?alt=media", s.signAsProvider(ctx, p, nil), func(line []byte) error {
				var v any
				json.Unmarshal(line, &v)
				shape("vertex.line", v, 3)
				return nil
			})
		}
		t.Logf("vertex listing status %d err %v", status, err)
	case "bedrock":
		t.Logf("bedrock job identifier is an ARN: %v", strings.HasPrefix(b.ProviderBatchID, "arn:aws:bedrock:"))
		outBucket, outPrefix := splitStorageURI(p.Batch.OutputURI)
		prefix := joinKey(outPrefix, b.ID) + "/"
		_, raw, _ := s.batchAbsolute(ctx, p, http.MethodGet, s3Endpoint(p)+"/"+url.PathEscape(outBucket)+"?list-type=2&prefix="+url.QueryEscape(prefix), "", nil, s.signS3(ctx, p, nil), 1<<20)
		var listing s3Listing
		xml.Unmarshal(raw, &listing)
		for _, c := range listing.Contents {
			t.Logf("bedrock.output object %s", strings.TrimPrefix(c.Key, prefix))
			if strings.HasSuffix(c.Key, ".jsonl.out") {
				n := 0
				s.batchAbsoluteStream(ctx, p, s3ObjectURL(p, outBucket, c.Key), s.signS3(ctx, p, nil), func(line []byte) error {
					if n++; n <= 1 {
						var v any
						json.Unmarshal(line, &v)
						shape("bedrock.record", v, 3)
					}
					return nil
				})
			}
		}
	case "gemini":
		doc, err := geminiBatches{}.get(ctx, s, p, b)
		if err != nil {
			t.Fatal(err)
		}
		shape("gemini.batch", doc, 4)
	}
	outputID, _ := done["output_file_id"].(string)
	out := l.do("GET", "/v1/files/"+outputID+"/content", nil, "")
	if want := map[bool]int{true: 100, false: 2}[protocol == "bedrock"]; out.Code != http.StatusOK || strings.Count(out.Body.String(), `"status_code":200`) != want {
		t.Fatalf("result file: %d %s", out.Code, out.Body.String())
	}
	rows, _ := l.conn.Query(ctx, `SELECT request_id,COALESCE(service_tier,''),COALESCE(input_tokens,0),COALESCE(output_tokens,0) FROM gateway_usage_events WHERE left(request_id,length($1))=$1 ORDER BY request_id`, "batch."+id+".")
	for rows.Next() {
		var rid, tier string
		var in, outTokens int64
		rows.Scan(&rid, &tier, &in, &outTokens)
		t.Logf("usage %s tier=%s input=%d output=%d", rid[strings.LastIndex(rid, "."):], tier, in, outTokens)
	}
	rows.Close()
	if priced {
		if h := l.holds(id); h["settled"] != 2 || len(h) != 1 {
			t.Errorf("holds after the batch %v", h)
		}
		var lines, batchTier, known int
		var amount string
		if err := l.conn.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE e.service_tier='batch'),count(v.amount_usd),COALESCE(sum(v.amount_usd),0)::text FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id AND v.state='known' WHERE left(e.request_id,length($1))=$1`, "batch."+id+".").Scan(&lines, &batchTier, &known, &amount); err != nil {
			t.Fatal(err)
		}
		t.Logf("ledger: %d lines, %d at tier batch, %d valued, US$%s; budget counter %d", lines, batchTier, known, amount, budgetHeld())
		if lines != 2 || batchTier != 2 || known != 2 {
			vrows, _ := l.conn.Query(ctx, `SELECT COALESCE(v.state,''),COALESCE(v.reason,'') FROM gateway_usage_events e LEFT JOIN gateway_usage_valuations v ON v.usage_id=e.id WHERE left(e.request_id,length($1))=$1`, "batch."+id+".")
			for vrows.Next() {
				var state, reason string
				vrows.Scan(&state, &reason)
				t.Logf("valuation %s %s", state, reason)
			}
			vrows.Close()
			t.Errorf("the batch price is not on every line")
		}
	}

	// The cancel test: a second 2-line batch cancelled as soon as it is
	// uploaded.
	id = l.createBatch(file("cx"))
	l.waitPhase(id, "submitted")
	before := budgetHeld()
	if priced {
		t.Logf("before the cancel: holds %v, budget counter %d", l.holds(id), before)
	}
	if got := l.do("POST", "/v1/batches/"+id+"/cancel", []byte(`{}`), "application/json"); got.Code != 200 {
		t.Fatalf("cancel: %d %s", got.Code, got.Body.String())
	}
	done = wait(id, "cancelled", "completed", "failed", "expired")
	t.Logf("cancelled batch %s: %v counts %v", id, done["status"], done["request_counts"])
	b = providerBatch(id)
	t.Logf("cancelled provider batch state %q, polls %d", b.ProviderState, b.Polls)
	if priced {
		h, after := l.holds(id), budgetHeld()
		t.Logf("after the cancel: holds %v, budget counter %d", h, after)
		// A line the provider ran before the cancel settles; every other
		// hold is released, and nothing stays reserved.
		if h["reserved"] != 0 || h["unknown"] != 0 || h["released"]+h["settled"] != 2 || after >= before {
			t.Errorf("the cancel left holds %v (budget %d -> %d)", h, before, after)
		}
	}
	rows, _ = l.conn.Query(ctx, `SELECT request_id,COALESCE(service_tier,''),COALESCE(input_tokens,0),COALESCE(output_tokens,0) FROM gateway_usage_events WHERE left(request_id,length($1))=$1 ORDER BY request_id`, "batch."+id+".")
	for rows.Next() {
		var rid, tier string
		var in, outTokens int64
		rows.Scan(&rid, &tier, &in, &outTokens)
		t.Logf("cancel usage %s tier=%s input=%d output=%d", rid[strings.LastIndex(rid, "."):], tier, in, outTokens)
	}
	rows.Close()
}
