package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// GPT Image models are priced per token by category, from the
// cost map rows the community map publishes for them (input_cost_per_token,
// input_cost_per_image_token, output_cost_per_image_token and, for some,
// output_cost_per_token), and valued from the usage each answer reports.
func imageTokenCatalog() catalogSnapshot {
	m := func(id, pricing string) catalogModel {
		return catalogModel{ID: id, Source: "cost_map", Provider: "openai", Mode: "image_generation", Pricing: json.RawMessage(pricing)}
	}
	return catalogSnapshot{Source: "cost_map", SourceURL: catalogURLs["cost_map"], FetchedAt: time.Now(), Models: []catalogModel{
		m("gpt-image-1", `{"cache_read_input_image_token_cost":2.5e-06,"cache_read_input_token_cost":1.25e-06,"input_cost_per_image_token":1e-05,"input_cost_per_image_token_batches":5e-06,"input_cost_per_token":5e-06,"input_cost_per_token_batches":2.5e-06,"output_cost_per_image_token":4e-05}`),
		m("gpt-image-1.5", `{"input_cost_per_token":5e-06,"output_cost_per_token":1e-05,"input_cost_per_image_token":8e-06,"output_cost_per_image_token":3.2e-05}`),
		m("dall-e-3", `{"output_cost_per_image":0.04}`),
		m("half-priced", `{"input_cost_per_token":5e-06,"output_cost_per_image_token":4e-05}`),
		m("tiered-image", `{"input_cost_per_token":5e-06,"input_cost_per_image_token":1e-05,"output_cost_per_image_token":4e-05,"input_cost_per_token_above_200k_tokens":1e-05}`),
	}}
}

func imageTokenConfig() *config.Config {
	openai, _ := config.LookupProviderPreset("openai")
	alias := func(id, model string) config.Model {
		return config.Model{ID: id, Capabilities: []string{"images"}, Targets: []config.Target{{Provider: "openai", Model: model}}}
	}
	return &config.Config{
		Features:  map[string]bool{"price_source_cost_map": true, "automatic_price_catalog": true, "external_model_catalog": true, "usage_valuation": true, "image_token_pricing": true},
		Providers: []config.Provider{{ID: "openai", Preset: "openai", Protocol: openai.Protocol, BaseURL: openai.BaseURL}},
		Models:    []config.Model{alias("img-1", "gpt-image-1"), alias("img-15", "gpt-image-1.5"), alias("dalle", "dall-e-3"), alias("half", "half-priced"), alias("tiered", "tiered-image")},
	}
}

func TestImageTokenPricesFromTheCostMap(t *testing.T) {
	feeds := map[string]pricingFeed{"cost_map": {snapshot: imageTokenCatalog()}}
	got := map[string]resolvedPrice{}
	for _, it := range resolvePrices(imageTokenConfig(), feeds, time.Now()) {
		got[it.Alias] = it
	}
	one := got["img-1"]
	if one.Status != "available" || one.Unit != store.ImageTokenUnit || one.ImageTokens == nil || *one.ImageTokens != (imageTokenPrices{TextInputPerMillion: "5", ImageInputPerMillion: "10", ImageOutputPerMillion: "40"}) || one.InputPerMillion != "" || one.OutputPerMillion != "" || one.UnitPrice != "" || one.Source != "cost_map" {
		t.Fatalf("gpt-image-1: %+v %+v", one, one.ImageTokens)
	}
	if p := got["img-15"]; p.ImageTokens == nil || p.ImageTokens.TextOutputPerMillion != "10" || p.ImageTokens.ImageOutputPerMillion != "32" {
		t.Fatalf("gpt-image-1.5: %+v", p.ImageTokens)
	}
	// A per-image price keeps its unit; an incomplete or tiered row is not read.
	if p := got["dalle"]; p.Unit != "per_image" || p.UnitPrice != "0.04" {
		t.Fatalf("dall-e-3: %+v", p)
	}
	for _, alias := range []string{"half", "tiered"} {
		if p := got[alias]; p.Status == "available" || p.Reason != "media_unit_unpublished" {
			t.Fatalf("%s priced: %+v", alias, p)
		}
	}
	// Off by default: the token rows stay unpublished media units.
	off := imageTokenConfig()
	off.Features["image_token_pricing"] = false
	for _, it := range resolvePrices(off, feeds, time.Now()) {
		if it.Unit == store.ImageTokenUnit {
			t.Fatalf("priced per token with the flag off: %+v", it)
		}
	}
	// Nothing that reads text rates sees a GPT Image price.
	if prices := pricesFrom([]resolvedPrice{one}); len(prices) != 0 {
		t.Fatalf("cost routing read image token prices: %v", prices)
	}
}

func imageAnswer(b64 string, usage string) string {
	return `{"created":1713833628,"background":"opaque","data":[{"b64_json":"` + b64 + `"}],"output_format":"png","quality":"high","size":"1024x1024","usage":` + usage + `}`
}

const imageUsage = `{"input_tokens":50,"input_tokens_details":{"image_tokens":0,"text_tokens":50},"output_tokens":4160,"total_tokens":4210}`

func scanImage(t *testing.T, answer string, chunk int) (*store.ImageTokens, string) {
	t.Helper()
	s := &imageUsageScanner{}
	for i := 0; i < len(answer); i += chunk {
		end := min(i+chunk, len(answer))
		_, _ = s.Write([]byte(answer[i:end]))
	}
	return s.result()
}

func TestImageUsageScanner(t *testing.T) {
	big := strings.Repeat("iVBORw0KGgo+/=", 40000) // about 560 KB of base64
	for _, chunk := range []int{1, 7, 4096, len(big) * 2} {
		tokens, reason := scanImage(t, imageAnswer(big, imageUsage), chunk)
		if reason != "" || tokens == nil || *tokens != (store.ImageTokens{TextInput: 50, ImageInput: 0, ImageOutput: 4160}) {
			t.Fatalf("chunk %d: %q %+v", chunk, reason, tokens)
		}
	}
	split := `{"input_tokens":120,"input_tokens_details":{"image_tokens":100,"text_tokens":20},"output_tokens":300,"output_tokens_details":{"image_tokens":280,"text_tokens":20},"total_tokens":420}`
	if tokens, reason := scanImage(t, imageAnswer("AA==", split), 3); reason != "" || *tokens != (store.ImageTokens{TextInput: 20, ImageInput: 100, TextOutput: 20, ImageOutput: 280, OutputSplit: true}) {
		t.Fatalf("split: %q %+v", reason, tokens)
	}
	// The usage may come before the images, with nested objects in between.
	if _, reason := scanImage(t, `{"usage":`+imageUsage+`,"data":[{"b64_json":"AA==","revised_prompt":"a \"usage\": {} ,]"}]}`, 5); reason != "" {
		t.Fatalf("usage first: %q", reason)
	}
	for name, answer := range map[string]string{
		"no usage":             `{"data":[{"b64_json":"AA=="}]}`,
		"usage null":           imageAnswer("AA==", `null`),
		"truncated":            imageAnswer("AA==", imageUsage)[:120],
		"trailing data":        imageAnswer("AA==", imageUsage) + `{"x":1}`,
		"two usages":           `{"usage":` + imageUsage + `,"data":[],"usage":` + imageUsage + `}`,
		"escaped key":          `{"us` + string(rune(92)) + `u0061ge":` + imageUsage + `}`,
		"svg usage":            `{"data":[],"usage":` + imageUsage + `,"svg_usage":{"input_tokens":5}}`,
		"error member":         `{"error":{"message":"x"},"usage":` + imageUsage + `}`,
		"not an object":        `[` + imageUsage + `]`,
		"sum off":              imageAnswer("AA==", `{"input_tokens":50,"input_tokens_details":{"image_tokens":1,"text_tokens":50},"output_tokens":4160,"total_tokens":4211}`),
		"total off":            imageAnswer("AA==", `{"input_tokens":50,"input_tokens_details":{"image_tokens":0,"text_tokens":50},"output_tokens":4160,"total_tokens":4000}`),
		"details missing":      imageAnswer("AA==", `{"input_tokens":50,"output_tokens":4160,"total_tokens":4210}`),
		"cached count":         imageAnswer("AA==", `{"input_tokens":50,"input_tokens_details":{"image_tokens":0,"text_tokens":50,"cached_tokens":20},"output_tokens":4160,"total_tokens":4210}`),
		"unknown usage field":  imageAnswer("AA==", `{"input_tokens":50,"input_tokens_details":{"image_tokens":0,"text_tokens":50},"output_tokens":4160,"total_tokens":4210,"partial_image_tokens":100}`),
		"output split off":     imageAnswer("AA==", `{"input_tokens":50,"input_tokens_details":{"image_tokens":0,"text_tokens":50},"output_tokens":4160,"output_tokens_details":{"image_tokens":4000,"text_tokens":1},"total_tokens":4210}`),
		"negative":             imageAnswer("AA==", `{"input_tokens":-1,"input_tokens_details":{"image_tokens":0,"text_tokens":-1},"output_tokens":1,"total_tokens":0}`),
		"fractional":           imageAnswer("AA==", `{"input_tokens":1.5,"input_tokens_details":{"image_tokens":0,"text_tokens":1.5},"output_tokens":1,"total_tokens":2.5}`),
		"oversized usage":      imageAnswer("AA==", `{"input_tokens":50,"input_tokens_details":{"image_tokens":0,"text_tokens":50},"output_tokens":4160,"total_tokens":4210,"pad":"`+strings.Repeat("x", imageUsageMemberLimit)+`"}`),
		"string counts":        imageAnswer("AA==", `{"input_tokens":"50","input_tokens_details":{"image_tokens":0,"text_tokens":"50"},"output_tokens":4160,"total_tokens":4210}`),
		"usage as array":       imageAnswer("AA==", `[50]`),
		"unterminated string":  `{"data":[{"b64_json":"AA==`,
		"garbage before":       `x{"usage":` + imageUsage + `}`,
		"unbalanced container": `{"data":[{"b64_json":"AA=="}],"usage":` + imageUsage + `]`,
		// Answers no client can parse are never valued.
		"mismatched array":     `{"data":[1},"usage":` + imageUsage + `}`,
		"mismatched object":    `{"data":{"a":1],"usage":` + imageUsage + `}`,
		"leading comma":        `{,"usage":` + imageUsage + `}`,
		"double comma":         `{"a":1,,"usage":` + imageUsage + `}`,
		"trailing comma":       `{"usage":` + imageUsage + `,}`,
		"array trailing comma": `{"data":[1,],"usage":` + imageUsage + `}`,
		"missing colon":        `{"x" "usage":` + imageUsage + `}`,
		"key without value":    `{"data","usage":` + imageUsage + `}`,
		"bad literal":          `{"data":@@@,"usage":` + imageUsage + `}`,
		"bad word":             `{"data":nul,"usage":` + imageUsage + `}`,
		"bad number":           `{"data":01,"usage":` + imageUsage + `}`,
		"stray value":          `{"usage":` + imageUsage + ` {"x":1}}`,
		"bad escape":           `{"data":"\q","usage":` + imageUsage + `}`,
		"control character":    "{\"data\":\"a\nb\",\"usage\":" + imageUsage + "}",
		"duplicate in usage":   imageAnswer("AA==", `{"input_tokens":999,"input_tokens_details":{"image_tokens":0,"text_tokens":30},"output_tokens":4160,"total_tokens":4190,"input_tokens":30}`),
		"too deep":             `{"data":` + strings.Repeat("[", imageUsageMaxDepth+1) + strings.Repeat("]", imageUsageMaxDepth+1) + `,"usage":` + imageUsage + `}`,
	} {
		if tokens, reason := scanImage(t, answer, 11); reason == "" || tokens != nil {
			t.Errorf("%s: valued %+v", name, tokens)
		}
	}
	// Ordinary JSON around the usage still values it.
	odd := `{ "created" : 1e3 , "background":null, "flags":[true,false,-0.5,{"k":"a\"b\\cé}{]["}], "data":[], "usage" : ` + imageUsage + ` }` + "\n"
	if _, reason := scanImage(t, odd, 2); reason != "" {
		t.Fatalf("well-formed odd answer: %q", reason)
	}
	// Memory stays bounded however many members an answer has.
	s := &imageUsageScanner{}
	_, _ = s.Write([]byte("{"))
	for i := 0; i < 10000 && !s.bad; i++ {
		_, _ = s.Write([]byte(`"k` + strings.Repeat("x", i%50) + string(rune('a'+i%26)) + `usage":"x",`))
	}
	if !s.bad || len(s.keys) > imageUsageMaxMembers || len(s.members) > 2 {
		t.Fatalf("unbounded scanner: bad %v keys %d members %d", s.bad, len(s.keys), len(s.members))
	}
	many := &imageUsageScanner{}
	_, _ = many.Write([]byte("{"))
	for i := 0; i < 200; i++ {
		_, _ = many.Write([]byte(`"m` + strings.Repeat("y", i%60) + string(rune('a'+i%26)) + `":1,`))
	}
	if !many.bad || len(many.keys) > imageUsageMaxMembers {
		t.Fatalf("member count unbounded: %d", len(many.keys))
	}
}

func TestImageTokenValuation(t *testing.T) {
	rate := &store.RateSnapshot{Currency: "USD", Unit: store.ImageTokenUnit, InputPerMillion: "5", ImageInputPerMillion: "10", ImageOutputPerMillion: "40", Source: "cost_map"}
	value := func(rate *store.RateSnapshot, tokens *store.ImageTokens) store.UsageValuation {
		return store.EvaluateUsage(store.UsageEvent{Status: 200, ImageTokens: tokens, EstimatedInput: 1}, rate, "")
	}
	// 50 text input tokens at 5 USD and 4160 image output tokens at 40 USD
	// per million: 0.00025 + 0.1664.
	v := value(rate, &store.ImageTokens{TextInput: 50, ImageOutput: 4160})
	if v.State != "known" || v.Reason != "image_token_estimate" || *v.AmountUSD != "0.166650000000000000000000" || *v.InputAmountUSD != "0.000250000000000000000000" || *v.OutputAmountUSD != "0.166400000000000000000000" {
		t.Fatalf("gpt-image-1: %+v", v)
	}
	// Image input (an edit) at the image input price.
	if v := value(rate, &store.ImageTokens{TextInput: 20, ImageInput: 100, ImageOutput: 272}); *v.AmountUSD != "0.011980000000000000000000" {
		t.Fatalf("image input: %s", *v.AmountUSD)
	}
	// Missing image categories use the closest published token field, and
	// unreported counters use the tokenizer evidence.
	for name, tc := range map[string]struct {
		tokens *store.ImageTokens
		amount string
	}{
		"text_output_unpriced": {&store.ImageTokens{TextInput: 1, TextOutput: 1, ImageOutput: 1, OutputSplit: true}, "0.000085"},
		"usage_unreported":     {nil, "0.000005"},
		"invalid_counters":     {&store.ImageTokens{TextInput: -1}, "0.000005"},
	} {
		if v := value(rate, tc.tokens); v.State != "estimated" || len(v.Basis) == 0 {
			t.Errorf("%s: %+v", name, v)
		} else {
			exactAmount(t, v.AmountUSD, tc.amount)
		}
	}
	// Unsplit output uses the higher of the two output rates as an estimate.
	priced := *rate
	priced.OutputPerMillion, priced.ImageOutputPerMillion = "10", "32"
	if v := value(&priced, &store.ImageTokens{TextInput: 50, ImageOutput: 4160}); v.State != "estimated" || v.Reason != "media_token_estimate" {
		t.Fatalf("unsplit output: %+v", v)
	} else {
		exactAmount(t, v.AmountUSD, "0.13337")
	}
	if v := value(&priced, &store.ImageTokens{TextInput: 50, TextOutput: 10, ImageOutput: 4150, OutputSplit: true}); v.State != "known" || *v.AmountUSD != "0.133150000000000000000000" {
		t.Fatalf("split output: %+v", v)
	}
	// Discounts and margins apply on top, as for any other estimate.
	adjusted := *rate
	adjusted.DiscountPercent = "0.1"
	if v := value(&adjusted, &store.ImageTokens{TextInput: 50, ImageOutput: 4160}); *v.AmountUSD != "0.149985000000000000000000" || v.BaseAmountUSD == nil {
		t.Fatalf("adjusted: %+v", v)
	}
	// A missing image output price uses the nearest available token rate.
	broken := *rate
	broken.ImageOutputPerMillion = ""
	if v := value(&broken, &store.ImageTokens{TextInput: 1, ImageOutput: 1}); v.State != "estimated" || len(v.Basis) == 0 {
		t.Fatalf("missing rate: %+v", v)
	} else {
		exactAmount(t, v.AmountUSD, "0.00001")
	}
	// The snapshot keeps the hash of a text rate unchanged.
	raw, _ := json.Marshal(store.RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "1", OutputPerMillion: "2"})
	if strings.Contains(string(raw), "image_") {
		t.Fatalf("text snapshot changed: %s", raw)
	}
}

// imageServer answers /v1/images/generations at the official OpenAI host
// with a large base64 image and the given usage.
func imageServer(t *testing.T, usage *string, requests *int) *httptest.Server {
	t.Helper()
	big := strings.Repeat("iVBORw0KGgo+/=", 30000)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requests++
		if r.URL.Path != "/v1/images/generations" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, imageAnswer(big, *usage))
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

func imageTokenGateway(t *testing.T, s *Server, upstream *httptest.Server) {
	t.Helper()
	editLiveConfig(s, func(c *config.Config) {
		openai, _ := config.LookupProviderPreset("openai")
		c.Providers[0].Preset, c.Providers[0].Protocol, c.Providers[0].BaseURL = "openai", openai.Protocol, openai.BaseURL
		c.Models[0].Capabilities = []string{"images"}
		c.Models[0].Targets = []config.Target{{Provider: c.Providers[0].ID, Model: "gpt-image-1"}}
		for _, f := range []string{"usage_valuation", "usage_analytics", "automatic_price_catalog", "external_model_catalog", "price_source_cost_map", "image_token_pricing"} {
			c.Features[f] = true
		}
		c.Server.ResponseHeaders = config.ResponseHeaders{Cost: true}
	})
	target, _ := url.Parse(upstream.URL)
	s.client = &http.Client{Transport: rewriteHost{target}}
	s.catalogMu.Lock()
	s.catalogCache["cost_map"] = imageTokenCatalog()
	s.catalogMu.Unlock()
}

func drawImage(t *testing.T, gateway *httptest.Server, body string) (int, string, int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", gateway.URL+"/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	cost := resp.Header.Get(costHeader)
	if cost == "" {
		cost = resp.Trailer.Get(costHeader)
	}
	state := resp.Header.Get(costStateHeader)
	if state == "" {
		state = resp.Trailer.Get(costStateHeader)
	}
	return resp.StatusCode, cost, len(raw), state
}

// Through the gateway: the answer reaches the client byte for byte and its
// cost comes from the usage after the image or from available text evidence
// when the usage proof is incomplete.
func TestImageTokenCostThroughTheGateway(t *testing.T) {
	usage, requests := imageUsage, 0
	upstream := imageServer(t, &usage, &requests)
	s := fixture(t, upstream.URL)
	imageTokenGateway(t, s, upstream)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	body := `{"model":"public","prompt":"a lighthouse","size":"1024x1024","quality":"high"}`
	status, cost, size, _ := drawImage(t, gateway, body)
	if status != 200 || cost != "0.16665" || size < 400000 {
		t.Fatalf("status %d cost %q size %d", status, cost, size)
	}
	for name, tc := range map[string]struct{ body, usage string }{
		"stream":            {`{"model":"public","prompt":"x","stream":true}`, imageUsage},
		"priority tier":     {`{"model":"public","prompt":"x","service_tier":"priority"}`, imageUsage},
		"usage with cached": {body, `{"input_tokens":50,"input_tokens_details":{"image_tokens":0,"text_tokens":50,"cached_tokens":50},"output_tokens":4160,"total_tokens":4210}`},
		"no usage":          {body, `null`},
	} {
		usage = tc.usage
		if status, cost, _, state := drawImage(t, gateway, tc.body); status != 200 || cost == "" || cost == "0" || state != "estimated" {
			t.Errorf("%s: status %d cost %q state %q", name, status, cost, state)
		}
	}
	usage = imageUsage
	editLiveConfig(s, func(c *config.Config) { c.Features["image_token_pricing"] = false })
	s.catalogMu.Lock()
	catalog := imageTokenCatalog()
	catalog.Models = catalog.Models[:1] // The target has no same-unit substitute.
	s.catalogCache["cost_map"] = catalog
	s.catalogMu.Unlock()
	if status, cost, _, _ := drawImage(t, gateway, body); status != 422 || cost != "" {
		t.Fatalf("without the only applicable price: status %d, cost %q", status, cost)
	}
}

// On PostgreSQL the valued event keeps the exact amount and the frozen
// image token rate.
func TestImageTokenValuationPostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	usage, requests := imageUsage, 0
	upstream := imageServer(t, &usage, &requests)
	s := fixture(t, upstream.URL)
	s.SetStore(db, 0)
	imageTokenGateway(t, s, upstream)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	if status, cost, _, _ := drawImage(t, gateway, `{"model":"public","prompt":"a lighthouse","size":"1024x1024","quality":"high"}`); status != 200 || cost != "0.16665" {
		t.Fatalf("status %d cost %q", status, cost)
	}
	var rows []store.ValuationRow
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		report, err := db.UsageValuations(context.Background(), store.Filter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if rows = report.Items; len(rows) == 1 {
			break
		}
	}
	if len(rows) != 1 {
		t.Fatalf("rows %+v", rows)
	}
	row := rows[0]
	raw, _ := json.Marshal(row)
	if row.State != "known" || row.Reason != "image_token_estimate" || row.AmountUSD == nil || *row.AmountUSD != "0.166650000000000000000000" || !strings.Contains(string(raw), `"image_output_per_million":"40"`) || !strings.Contains(string(raw), `"unit":"per_million_image_tokens"`) {
		t.Fatalf("valuation %s", raw)
	}
}

// A valued answer is always valid JSON whose usage the standard decoder
// reads the same way, at any split of the answer.
func FuzzImageUsageScanner(f *testing.F) {
	f.Add(imageAnswer("AA==", imageUsage), 3)
	f.Add(`{"usage":`+imageUsage+`,"data":[{"b64_json":"A\"]}"}]}`, 1)
	f.Add(`{"data":[1},"usage":`+imageUsage+`}`, 5)
	f.Fuzz(func(t *testing.T, answer string, chunk int) {
		chunk = 1 + (chunk%64+64)%64
		s := &imageUsageScanner{}
		for i := 0; i < len(answer); i += chunk {
			_, _ = s.Write([]byte(answer[i:min(i+chunk, len(answer))]))
		}
		tokens, reason := s.result()
		if reason != "" {
			return
		}
		if !json.Valid([]byte(answer)) {
			t.Fatalf("valued invalid JSON %q", answer)
		}
		var parsed struct {
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal([]byte(answer), &parsed) != nil {
			t.Fatalf("valued an answer the decoder refuses %q", answer)
		}
		again, why := imageTokensFromUsage(parsed.Usage)
		if why != "" || *again != *tokens {
			t.Fatalf("decoder disagrees on %q: %+v %+v", answer, tokens, again)
		}
	})
}
