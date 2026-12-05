package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The real-call plan: through the gateway, one generation, one
// edit and one streamed generation with one partial image of
// gpt-image-2.6-flare, at the cheapest documented options (1024x1024, the
// smallest documented fixed size; quality low; jpeg; n 1), the edit from a
// 16x16 PNG. Each JSON answer must carry a cost header from its reported
// usage; the stream is not valued by the gateway (image_stream_unpriced),
// so the plan prices its completed event's usage itself. By default the
// requests go to a mock that answers in the documented shape;
// GATEWAY_IMAGE_EDIT_REAL_OPENAI=1 sends them to the OpenAI API, with
// OPENAI_API_KEY from the environment or, with GATEWAY_REAL_KEYS_FILE,
// read as data from that file (never printed). Only run it that way when
// the owner has authorized the paid calls.
//
// Estimate (no 2.6 output table is published; the pre-gpt-image-2 table
// gives 272 output tokens for low 1024x1024): per call about 20 text input
// tokens ($0.0001), at most 1,000 image input tokens for the edit ($0.008),
// 272 image output tokens ($0.00816) and 100 more per partial image
// ($0.003), so about $0.03 for the three. The plan stops before a call
// when what was spent plus the cap per call would pass imageEditTotalUSD.
const (
	imageEditCapUSD   = "0.10"
	imageEditTotalUSD = "0.40"
)

// realKey returns a provider key from the environment or, when
// GATEWAY_REAL_KEYS_FILE names a dotenv file, from that file's NAME=value
// line, read as data. The value is never logged.
func realKey(t *testing.T, name string) string {
	t.Helper()
	if v := os.Getenv(name); v != "" {
		return v
	}
	path := os.Getenv("GATEWAY_REAL_KEYS_FILE")
	if path == "" {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("keys file unreadable")
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimPrefix(strings.TrimSpace(scanner.Text()), "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != name {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		return value
	}
	return ""
}

// redact removes a secret from text that may be printed.
func redact(text, secret string) string {
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, "[redacted]")
}

// writeReceipt appends the plan's sanitized receipt under the ignored
// test-results/ folder of the checkout.
func writeReceipt(t *testing.T, file string, receipt any) {
	t.Helper()
	dir := filepath.Join("..", "..", "test-results", "image-edit")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.MarshalIndent(receipt, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, file), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func imageEditTinyPNG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for x := 0; x < 16; x++ {
		for y := 0; y < 16; y++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 16), G: 64, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

const imageEditMockUsage = `{"input_tokens":120,"input_tokens_details":{"text_tokens":20,"image_tokens":100},"output_tokens":272,"total_tokens":392}`

// flareCost prices a reported usage at gpt-image-2.6-flare's published
// prices, the same way the gateway does.
func flareCost(t *testing.T, usage []byte) string {
	t.Helper()
	tokens, reason := imageTokensFromUsage(usage)
	if reason != "" {
		t.Fatalf("usage unproven: %s", reason)
	}
	rate := &store.RateSnapshot{Currency: "USD", Unit: store.ImageTokenUnit, InputPerMillion: "5", ImageInputPerMillion: "8", ImageOutputPerMillion: "30"}
	v := store.EvaluateUsage(store.UsageEvent{Status: 200, ImageTokens: tokens}, rate, "")
	if v.State != "known" || v.AmountUSD == nil {
		t.Fatalf("usage unpriced: %s", v.Reason)
	}
	amount, _ := new(big.Rat).SetString(*v.AmountUSD)
	return strings.TrimRight(strings.TrimRight(amount.FloatString(12), "0"), ".")
}

func TestImageEditRealCallPlan(t *testing.T) {
	real := os.Getenv("GATEWAY_IMAGE_EDIT_REAL_OPENAI") == "1"
	key := ""
	if real {
		if key = realKey(t, "OPENAI_API_KEY"); key == "" {
			t.Fatal("OPENAI_API_KEY is required for the real run")
		}
	}
	var mock *httptest.Server
	if !real {
		// The documented answer shapes: b64_json images and usage, and for
		// a stream the partial and completed events.
		mock = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if r.URL.Path != "/v1/images/generations" && r.URL.Path != "/v1/images/edits" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Request-Id", "req_mock")
			if bytes.Contains(body, []byte(`"stream":true`)) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "event: image_generation.partial_image\ndata: {\"type\":\"image_generation.partial_image\",\"b64_json\":\"AAAA\",\"partial_image_index\":0}\n\n")
				io.WriteString(w, "event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"AAAA\",\"usage\":{\"input_tokens\":20,\"input_tokens_details\":{\"text_tokens\":20,\"image_tokens\":0},\"output_tokens\":372,\"total_tokens\":392}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, imageAnswer(strings.Repeat("A", 4000), imageEditMockUsage))
		}))
		defer mock.Close()
	}
	upstream := "https://api.openai.com/v1"
	if mock != nil {
		upstream = mock.URL
	}
	s := fixture(t, upstream)
	if real {
		t.Setenv("IMAGE_EDIT_OPENAI_KEY", key)
	}
	editLiveConfig(s, func(c *config.Config) {
		openai, _ := config.LookupProviderPreset("openai")
		c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].BaseURL = "openai", openai.Protocol, openai.BaseURL
		if real {
			c.Providers[0].APIKeyEnv = "IMAGE_EDIT_OPENAI_KEY"
		}
		c.Models[0].Capabilities = []string{"images", "image_edits"}
		c.Providers[0].ID = "openai"
		c.Models[0].Targets = []config.Target{{Provider: "openai", Model: "gpt-image-2.6-flare"}}
		for _, f := range []string{"usage_valuation", "automatic_price_catalog", "external_model_catalog", "price_source_cost_map", "image_token_pricing"} {
			c.Features[f] = true
		}
		c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	})
	if mock != nil {
		target, _ := url.Parse(mock.URL)
		s.client = &http.Client{Transport: rewriteHost{target}}
	} else {
		s.client = &http.Client{Timeout: 180 * time.Second}
	}
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{{ID: "gpt-image-2.6-flare", Source: "cost_map", Provider: "openai", Mode: "image_generation", Pricing: []byte(flareRow)}}}
	s.catalogMu.Unlock()
	// The plan rides on the same calls: with
	// GATEWAY_TEST_DATABASE_URL set, the key of the two JSON calls is under
	// a budget at gpt-image-2.6-flare's published prices, and each must
	// settle at the cost its header reports. The stream goes with a second
	// key outside the budget (a budget refuses streams before the call).
	streamToken := testToken
	var db *store.Store
	if os.Getenv("GATEWAY_TEST_DATABASE_URL") != "" {
		var dbURL string
		db, dbURL = isolatedPostgresStore(t)
		streamToken = "gw_image_edit_stream_key_with_enough_entropy"
		hash := sha256.Sum256([]byte(streamToken))
		editLiveConfig(s, func(c *config.Config) {
			for _, f := range []string{"budget_limits", "ui", "usage_analytics", "durable_usage", "quota_media", "quota_image_tokens"} {
				c.Features[f] = true
			}
			c.Keys = append(c.Keys, config.Key{ID: "stream", Principal: "stream", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}})
			c.Storage.DatabaseURLEnv = "TEST_IMAGE_EDIT_DB"
			c.Admin = config.Admin{TokenSHA256Env: "TEST_IMAGE_EDIT_ADMIN_HASH", SessionKeyEnv: "TEST_IMAGE_EDIT_SESSION_KEY", AllowInsecureHTTP: true}
			rate := config.QuotaRate{ProviderID: c.Providers[0].ID, Model: "gpt-image-2.6-flare", Connection: config.QuotaConnection(c.Providers[0]), InputUSDPerMillion: "5", OutputUSDPerMillion: "30", ImageInputUSDPerMillion: "8", ImageOutputUSDPerMillion: "30", ImageInputTokens: 2000, ImageOutputTokens: 6240, Revision: "image_edit_plan"}
			c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "plan_budget", Subject: "key", SubjectID: "test", BudgetUSD: imageEditTotalUSD, BudgetPeriod: "day"}}, Rates: []config.QuotaRate{rate}}
		})
		t.Setenv("TEST_IMAGE_EDIT_DB", dbURL)
		t.Setenv("TEST_IMAGE_EDIT_ADMIN_HASH", strings.Repeat("a", 64))
		t.Setenv("TEST_IMAGE_EDIT_SESSION_KEY", strings.Repeat("x", 40))
		s.SetStore(db, 0)
		if err := db.EnsureDeclaredTeams(context.Background(), s.base.Keys); err != nil {
			t.Fatal(err)
		}
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	perCall, _ := new(big.Rat).SetString(imageEditCapUSD)
	ceiling, _ := new(big.Rat).SetString(imageEditTotalUSD)
	spent := new(big.Rat)
	type receiptLine struct {
		Path, Mode, RequestID, ProviderRequestID, CostUSD, Source string
		Status                                                    int
		Usage                                                     json.RawMessage `json:",omitempty"`
		Partials                                                  int             `json:",omitempty"`
	}
	receipt := struct {
		Task, Model, Date string
		Calls             []receiptLine
		TotalUSD          string
	}{Task: "image_edits_realcall", Model: "gpt-image-2.6-flare", Date: time.Now().Format(time.RFC3339)}
	defer func() {
		if real {
			receipt.TotalUSD = spent.FloatString(6)
			writeReceipt(t, "openai-receipt.json", receipt)
		}
	}()
	for _, call := range []struct {
		path, body string
		stream     bool
	}{
		{"/v1/images/generations", `{"model":"public","prompt":"a small red circle on white","size":"1024x1024","quality":"low","output_format":"jpeg","n":1}`, false},
		{"/v1/images/edits", `{"model":"public","prompt":"make the background white","images":[{"image_url":"` + imageEditTinyPNG(t) + `"}],"size":"1024x1024","quality":"low","output_format":"jpeg","n":1}`, false},
		{"/v1/images/generations", `{"model":"public","prompt":"a small blue square on white","size":"1024x1024","quality":"low","output_format":"jpeg","n":1,"stream":true,"partial_images":1}`, true},
	} {
		if next := new(big.Rat).Add(spent, perCall); next.Cmp(ceiling) > 0 {
			t.Fatalf("stopping before %s: spent %s + cap %s would pass %s", call.path, spent.FloatString(6), imageEditCapUSD, imageEditTotalUSD)
		}
		req, _ := http.NewRequest("POST", gateway.URL+call.path, strings.NewReader(call.body))
		token := testToken
		if call.stream {
			token = streamToken
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(redact(err.Error(), key))
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		line := receiptLine{Path: call.path, Mode: map[bool]string{false: "json", true: "stream"}[call.stream], Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-Id"), ProviderRequestID: resp.Header.Get("X-Gateway-Provider-Request-Id")}
		if resp.StatusCode != 200 {
			receipt.Calls = append(receipt.Calls, line)
			// An error body names no credential; redact it anyway.
			t.Fatalf("%s: HTTP %d %.400s", call.path, resp.StatusCode, redact(string(raw), key))
		}
		cost := resp.Header.Get(costHeader)
		if cost == "" {
			cost = resp.Trailer.Get(costHeader)
		}
		line.Source = "gateway cost header"
		if call.stream {
			if cost != "" {
				t.Fatalf("stream valued by the gateway: %q", cost)
			}
			// Price the completed event's usage, and count the partials.
			for _, block := range strings.Split(string(raw), "\n\n") {
				for _, l := range strings.Split(block, "\n") {
					data, ok := strings.CutPrefix(l, "data: ")
					if !ok {
						continue
					}
					var event struct {
						Type  string          `json:"type"`
						Usage json.RawMessage `json:"usage"`
					}
					if json.Unmarshal([]byte(data), &event) != nil {
						continue
					}
					switch event.Type {
					case "image_generation.partial_image":
						line.Partials++
					case "image_generation.completed":
						line.Usage = event.Usage
					}
				}
			}
			if len(line.Usage) == 0 {
				t.Fatalf("stream: no completed usage (%d bytes)", len(raw))
			}
			cost, line.Source = flareCost(t, line.Usage), "completed event usage at published prices"
		} else {
			var answer struct {
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(raw, &answer) == nil {
				line.Usage = answer.Usage
			}
		}
		value, ok := new(big.Rat).SetString(cost)
		if !ok || value.Cmp(perCall) > 0 {
			receipt.Calls = append(receipt.Calls, line)
			t.Fatalf("%s: cost %q outside the per-call cap %s", call.path, cost, imageEditCapUSD)
		}
		spent.Add(spent, value)
		line.CostUSD = cost
		receipt.Calls = append(receipt.Calls, line)
		t.Logf("%s (%s): request %s cost %s USD usage %s partials %d", call.path, line.Mode, line.RequestID, cost, line.Usage, line.Partials)
	}
	t.Logf("total %s USD", spent.FloatString(6))
	if db == nil {
		return
	}
	// Both budgeted calls settled at the reported cost.
	rows, err := db.QuotaLedger(context.Background(), 10, 0)
	if err != nil || len(rows) != 2 {
		t.Fatalf("budget ledger %+v %v", rows, err)
	}
	for _, row := range rows {
		if row.State != "settled" || row.ActualUSD == nil {
			t.Fatalf("budget row %+v", row)
		}
		t.Logf("budget: reserved %s settled %s USD", row.ReservedUSD, *row.ActualUSD)
	}
	settled := map[string]bool{}
	for _, row := range rows {
		settled[*row.ActualUSD] = true
	}
	for _, line := range receipt.Calls {
		if line.Mode == "json" && !settled[line.CostUSD] {
			t.Fatalf("%s: valued %s, no budget row settled at it", line.Path, line.CostUSD)
		}
	}
}
