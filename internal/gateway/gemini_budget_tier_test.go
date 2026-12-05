package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
)

// A Gemini request's serviceTier is the tier its budget reserves at and
// the one its answer must report, as the valuation reads it.
func TestGeminiBudgetReservesTheRequestedTier(t *testing.T) {
	s := fixture(t, "https://generativelanguage.googleapis.com")
	c := s.base
	m := &c.Models[0]
	c.Features["quota_native_protocols"] = true
	c.Providers[0].Protocol = "gemini"
	request := func(tier string) []byte {
		extra := ""
		if tier != "" {
			extra = `,"serviceTier":` + tier
		}
		return []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":8}` + extra + `}`)
	}
	for tier, want := range map[string]string{``: "", `"standard"`: "default", `"STANDARD"`: "default", `"flex"`: "flex", `"Priority"`: "priority", `"batch"`: "batch", `null`: ""} {
		a, reason := quotaProfile(c, m, "generate_content", request(tier))
		if reason != "" || a.ServiceTier != want {
			t.Errorf("serviceTier %s: %q %q", tier, a.ServiceTier, reason)
		}
	}
	for _, tier := range []string{`"turbo"`, `""`, `1`, `"provisioned"`} {
		if _, reason := quotaProfile(c, m, "generate_content", request(tier)); reason != "unsupported_service_tier" {
			t.Errorf("serviceTier %s: %q", tier, reason)
		}
	}
	// The reservation prices the requested tier like a chat request's.
	rate := config.QuotaRate{InputUSDPerMillion: "1", OutputUSDPerMillion: "2", ServiceTiers: map[string]config.QuotaTierRate{"priority": {InputUSDPerMillion: "2", OutputUSDPerMillion: "4"}}}
	standard, err := config.QuotaReserveTierCost(rate, "default", 100, 10)
	if err != nil {
		t.Fatal(err)
	}
	priority, err := config.QuotaReserveTierCost(rate, "priority", 100, 10)
	if err != nil || priority != 2*standard {
		t.Fatalf("priority reservation %d (standard %d): %v", priority, standard, err)
	}
	if _, err := config.QuotaReserveTierCost(rate, "flex", 100, 10); err == nil {
		t.Fatal("an unapproved requested tier was reserved")
	}
	// The valuation agrees on what was asked.
	if got := valuationRequestedTier("generate_content", request(`"flex"`)); got != "flex" {
		t.Fatalf("valuation requested %q", got)
	}
}

// The ledger reserves and settles a Gemini request at the tier its
// serviceTier names, on PostgreSQL.
func TestGeminiRequestedTierLedgerPostgres(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	ctx := context.Background()
	base := config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "team_usd", Subject: "team", SubjectID: "platform", BudgetUSD: "1", BudgetPeriod: "day"}}, Rates: []config.QuotaRate{{ProviderID: "openai", Model: "model", Connection: strings.Repeat("a", 64), InputUSDPerMillion: "1", OutputUSDPerMillion: "2", Revision: "approved_1",
		ServiceTiers: map[string]config.QuotaTierRate{"flex": {InputUSDPerMillion: "0.5", OutputUSDPerMillion: "1"}}}}}
	admit := func(serviceTier string) (*store.QuotaReservation, error) {
		body := map[string]any{"contents": []any{}}
		if serviceTier != "" {
			body["serviceTier"] = serviceTier
		}
		tier, ok := quotaGeminiRequestedTier(body)
		if !ok {
			t.Fatalf("serviceTier %q refused", serviceTier)
		}
		a := authorQuotaAdmission() // 20 input + 30 output tokens
		a.ServiceTier, a.EnforceTPM = tier, false
		return db.ReserveQuota(ctx, base, a)
	}
	if _, err := admit("priority"); err == nil {
		t.Fatal("an unapproved Gemini tier was reserved")
	}
	standard, err := admit("standard")
	if err != nil || standard.ReservedUSD != "0.00008" {
		t.Fatalf("standard reservation %+v %v", standard, err)
	}
	// flex never reserves below the standard price.
	flex, err := admit("flex")
	if err != nil || flex.ReservedUSD != "0.00008" {
		t.Fatalf("flex reservation %+v %v", flex, err)
	}
	tokens := config.QuotaTokens{Input: 20, Output: 30, ServiceTier: "flex"}
	if err := db.SettleQuotaTokens(ctx, flex.ID, &tokens, true, false); err != nil {
		t.Fatal(err)
	}
	// Provisioned throughput settles at the standard price.
	provisioned := config.QuotaTokens{Input: 20, Output: 30, ServiceTier: config.ProvisionedServiceTier}
	if err := db.SettleQuotaTokens(ctx, standard.ID, &provisioned, true, false); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	// flex: 20 * 0.5 + 30 * 1 = 40 USD per million tokens; standard 80 (1e-12 USD units).
	for id, want := range map[string]int64{flex.ID: 40_000_000, standard.ID: 80_000_000} {
		var state string
		var actual *int64
		if err := conn.QueryRow(ctx, `SELECT state,actual_units FROM gateway_quota_reservations WHERE id=$1`, id).Scan(&state, &actual); err != nil || state != "settled" || actual == nil || *actual != want {
			t.Fatalf("%s: %s %v %v", id, state, actual, err)
		}
	}
}

func geminiTierChunk(text, finish, tier string) string {
	f := ""
	if finish != "" {
		f = `,"finishReason":"` + finish + `"`
	}
	t := ""
	if tier != "" {
		t = `,"serviceTier":"` + tier + `"`
	}
	return sseEvent("", `{"candidates":[{"content":{"parts":[{"text":"`+text+`"}],"role":"model"},"index":0`+f+`}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12`+t+`},"modelVersion":"m"}`)
}

// Two chunks of one stream that name different tiers prove neither, in
// the valuation, the budget and the adapter's meter; a chunk
// that names no tier does not clash.
func TestGeminiStreamTierChangeBetweenChunks(t *testing.T) {
	for name, tc := range map[string]struct {
		stream, reason, tier string
	}{
		"flex then priority":   {geminiTierChunk("Hel", "", "flex") + geminiTierChunk("lo", "STOP", "priority"), "service_tier_conflict", ""},
		"standard then flex":   {geminiTierChunk("Hel", "", "standard") + geminiTierChunk("lo", "STOP", "flex"), "service_tier_conflict", ""},
		"flex on every chunk":  {geminiTierChunk("Hel", "", "flex") + geminiTierChunk("lo", "STOP", "flex"), "", "flex"},
		"flex only at the end": {geminiTierChunk("Hel", "", "") + geminiTierChunk("lo", "STOP", "flex"), "", "flex"},
		// A tier an earlier chunk named holds when the final usage names
		// none, never the standard price by omission.
		"priority, then none": {geminiTierChunk("Hel", "", "priority") + geminiTierChunk("lo", "STOP", ""), "", "priority"},
	} {
		v := &valuationAttempt{rate: geminiTierRate(), profile: "generate_content"}
		result := copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(tc.stream), "generate_content", v)
		if v.reason != tc.reason || result.ServiceTier != tc.tier {
			t.Errorf("%s: valuation %q, result tier %q", name, v.reason, result.ServiceTier)
		}
		q := &quotaStreamObservation{request: &quotaRequest{profile: "generate_content", reservation: &store.QuotaReservation{UpstreamModel: "m"}}}
		for _, event := range strings.Split(strings.TrimSuffix(tc.stream, "\n\n"), "\n\n") {
			q.observe([]byte(strings.TrimPrefix(event, "data: ")), "")
		}
		if q.invalid != (tc.reason != "") || !q.invalid && q.tokens.ServiceTier != tc.tier {
			t.Errorf("%s: budget invalid %t tier %q", name, q.invalid, q.tokens.ServiceTier)
		}
		var g geminiMeter
		for _, event := range strings.Split(strings.TrimSuffix(tc.stream, "\n\n"), "\n\n") {
			g.chunk([]byte(strings.TrimPrefix(event, "data: ")))
		}
		if g.invalid != (tc.reason != "") || !g.invalid && g.tokens.ServiceTier != tc.tier {
			t.Errorf("%s: meter invalid %t tier %q", name, g.invalid, g.tokens.ServiceTier)
		}
		if tc.reason == "" && (v.tokens == nil || v.tokens.ServiceTier != tc.tier) {
			t.Errorf("%s: valued tier %+v", name, v.tokens)
		}
	}
}

// The x-gemini-service-tier header of a JSON answer is the tier of a
// usage that names none; it never overrides the usage's own.
func TestGeminiHeaderTierFallback(t *testing.T) {
	answer := func(tier string) []byte {
		extra := ""
		if tier != "" {
			extra = `,"serviceTier":"` + tier + `"`
		}
		return []byte(geminiAnswer(geminiTextPart, `{"promptTokenCount":1000,"candidatesTokenCount":100,"totalTokenCount":1100`+extra+`}`))
	}
	for name, tc := range map[string]struct {
		header, usage, reason, tier string
	}{
		"header only":          {"flex", "", "", "flex"},
		"header standard":      {"standard", "", "", ""},
		"both agree":           {"flex", "flex", "", "flex"},
		"usage only":           {"", "priority", "", "priority"},
		"they disagree":        {"priority", "flex", "service_tier_conflict", ""},
		"unknown header value": {"turbo", "", "billing_tier_unresolved", ""},
		"requested flex, none": {"", "", "service_tier_unreported", ""},
		"two values agree":     {"flex,flex", "", "", "flex"},
		"two values disagree":  {"flex,priority", "", "billing_tier_unresolved", ""},
	} {
		state := &usageState{valuation: &valuationAttempt{rate: geminiTierRate(), attempts: 1, profile: "generate_content", requestedTier: "flex"}}
		if name != "requested flex, none" {
			state.valuation.requestedTier = ""
		}
		state.noteGeminiHeaderTier(headerValues(tc.header))
		markValuationResponse(state, answer(tc.usage))
		_, reason, tokens := state.valuationInputs()
		if reason != tc.reason || reason == "" && (tokens == nil || tokens.ServiceTier != tc.tier) {
			t.Errorf("%s: %q %+v", name, reason, tokens)
		}
		// The budget measurement reads the header the same way.
		u := &usageState{quota: &quotaRequest{profile: "generate_content", reservation: &store.QuotaReservation{UpstreamModel: "m"}}}
		u.noteGeminiHeaderTier(headerValues(tc.header))
		observeQuotaResponse(u, answer(tc.usage))
		conflict := tc.reason == "service_tier_conflict" || tc.reason == "billing_tier_unresolved"
		if u.quota.responseValid == conflict {
			t.Errorf("%s: budget valid %t", name, u.quota.responseValid)
		}
		if u.quota.responseValid && u.quota.tokens() != nil && u.quota.tokens().ServiceTier != tc.tier {
			t.Errorf("%s: budget tier %q", name, u.quota.tokens().ServiceTier)
		}
	}
	// The request log shows the header tier when the usage names none.
	u := &usageState{}
	u.noteGeminiHeaderTier([]string{"flex"})
	(&usageCapture{body: answer("")}).parseGemini(u)
	if u.serviceTier != "flex" {
		t.Fatalf("event tier %q", u.serviceTier)
	}
}

// headerValues splits a test header into its values; empty is none.
func headerValues(header string) []string {
	if header == "" {
		return nil
	}
	return strings.Split(header, ",")
}

// bigGeminiImageAnswer is an answer with a generated image of n bytes of
// base64, far above the observation bounds.
func bigGeminiImageAnswer(n int) string {
	return geminiAnswer(geminiTextPart+`,{"inlineData":{"mimeType":"image/png","data":"`+strings.Repeat("A", n)+`"}}`, `{"promptTokenCount":1000,"candidatesTokenCount":100,"totalTokenCount":1100,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":90}]}`)
}

// A generated image larger than the observation bounds is observed with
// an empty blob, so its usage prices it: JSON and streamed.
func TestGeminiLargeMediaAnswersAreValued(t *testing.T) {
	answer := bigGeminiImageAnswer(3 << 20)
	// JSON: the blob is observed empty.
	state := &usageState{valuation: &valuationAttempt{rate: geminiTierRate(), attempts: 1, profile: "generate_content"}}
	capture := newUsageCapture(state)
	if _, err := io.Copy(io.Discard, io.TeeReader(strings.NewReader(answer), newGeminiReducingWriter(capture))); err != nil {
		t.Fatal(err)
	}
	capture.parseGemini(state)
	rate, reason, tokens := state.valuationInputs()
	if v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: tokens}, rate, reason); v.State != "known" || v.Reason != "media_token_estimate" {
		t.Fatalf("JSON: %+v", v)
	}
	if len(capture.body) > 2048 {
		t.Fatalf("the blob was kept: %d bytes", len(capture.body))
	}
	// Without the media reducer the capture's own skeleton cuts the blob,
	// and the answer is valued the same.
	plain := &usageState{valuation: &valuationAttempt{rate: geminiTierRate(), attempts: 1, profile: "generate_content"}}
	raw := newUsageCapture(plain)
	_, _ = raw.Write([]byte(answer))
	raw.parseGemini(plain)
	plainRate, plainReason, plainTokens := plain.valuationInputs()
	if v := store.EvaluateUsage(store.UsageEvent{Status: 200, Tokens: plainTokens}, plainRate, plainReason); v.State != "known" || v.Reason != "media_token_estimate" || !reflect.DeepEqual(plainTokens, tokens) || len(raw.body) > 4096 {
		t.Fatalf("JSON without the media reducer: %+v, %d bytes kept", v, len(raw.body))
	}
	// Streamed: one event of 3 MiB, observed in small reads; the client
	// still receives every byte.
	v := &valuationAttempt{rate: geminiTierRate(), profile: "generate_content"}
	recorder := httptest.NewRecorder()
	result := copyStreamWithUsage(context.Background(), recorder, &goldenChunks{data: sseEvent("", answer), size: 4093}, "generate_content", v)
	if result.Status != "reported" || v.reason != "" || v.tokens == nil || v.tokens.Media.OutputImage != 90 {
		t.Fatalf("stream: %s %q %+v", result.Status, v.reason, v.tokens)
	}
	if recorder.Body.Len() != len(sseEvent("", answer)) {
		t.Fatalf("client got %d bytes", recorder.Body.Len())
	}
	// A blob above the whole-stream bound still stops the observation.
	v = &valuationAttempt{rate: geminiTierRate(), profile: "generate_content"}
	result = copyStreamWithUsage(context.Background(), httptest.NewRecorder(), strings.NewReader(sseEvent("", bigGeminiImageAnswer(streamUsageMaxObservedBytes))), "generate_content", v)
	if result.Status == "reported" {
		t.Fatal("observation bound ignored")
	}
}

// Emptying a blob never makes an undecodable answer decodable: a control
// character or an invalid escape inside it is observed as one.
func TestGeminiMediaReducerKeepsMalformedBlobsMalformed(t *testing.T) {
	for _, blob := range []string{`AAAA`, `A\\"B`, `\u00e9\/`, `\q`, `\u12`, `\u12zz`, "A\x01B", "A\tB", `\`} {
		original := `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + blob + `"}}]}}],"usageMetadata":{"promptTokenCount":1}}`
		var out bytes.Buffer
		_, _ = newGeminiReducingWriter(&out).Write([]byte(original))
		if json.Valid([]byte(original)) != json.Valid(out.Bytes()) {
			t.Errorf("%q: original valid %t, reduced %q valid %t", blob, json.Valid([]byte(original)), out.String(), json.Valid(out.Bytes()))
		}
	}
	// A first line that starts with a byte order mark is reduced too.
	var s geminiSSEReducer
	var kept []byte
	for _, b := range []byte("\xef\xbb\xbfdata: {\"inlineData\":{\"data\":\"AAAA\"}}") {
		if out, ok := s.keep(b); ok {
			kept = append(kept, out)
		}
	}
	if string(kept) != "\xef\xbb\xbfdata: {\"inlineData\":{\"data\":\"\"}}" {
		t.Fatalf("BOM line: %q", kept)
	}
}

func TestGeminiMediaReducer(t *testing.T) {
	reduce := func(in string, size int) string {
		var out bytes.Buffer
		w := newGeminiReducingWriter(&out)
		for len(in) > 0 {
			n := min(size, len(in))
			_, _ = w.Write([]byte(in[:n]))
			in = in[n:]
		}
		return out.String()
	}
	for in, want := range map[string]string{
		`{"parts":[{"inlineData":{"mimeType":"image/png","data":"AAAA"}}]}`:                  `{"parts":[{"inlineData":{"mimeType":"image/png","data":""}}]}`,
		`{"inlineData":{"data":"A\"B\\C","mimeType":"audio/wav"},"text":"data"}`:             `{"inlineData":{"data":"","mimeType":"audio/wav"},"text":"data"}`,
		`{"data":"keep","x":{"data":"keep"}}`:                                                `{"data":"keep","x":{"data":"keep"}}`,
		`{"inlineData":{"d\u0061ta":"keep"}}`:                                                `{"inlineData":{"d\u0061ta":"keep"}}`,
		`{"inl\u0069neData":{"data":"keep"}}`:                                                `{"inl\u0069neData":{"data":"keep"}}`,
		`{"inlineData":{"mimeType":"data","data":"AA"},"next":{"inlineData":{"data":"BB"}}}`: `{"inlineData":{"mimeType":"data","data":""},"next":{"inlineData":{"data":""}}}`,
		`{"inlineData":[{"data":"keep"}]}`:                                                   `{"inlineData":[{"data":"keep"}]}`,
		`{"inlineData":{"data":{"nested":"keep"}}}`:                                          `{"inlineData":{"data":{"nested":"keep"}}}`,
		strings.Repeat("[", 70) + `{"inlineData":{"data":"keep"}}` + strings.Repeat("]", 70): strings.Repeat("[", 70) + `{"inlineData":{"data":"keep"}}` + strings.Repeat("]", 70),
	} {
		for _, size := range []int{1, 3, 1 << 20} {
			if got := reduce(in, size); got != want {
				t.Errorf("%s in %d-byte writes:\n got %s\nwant %s", in, size, got, want)
			}
		}
	}
	// SSE: only data lines are reduced, a JSON text may span data lines,
	// and an empty line starts the next event.
	var s geminiSSEReducer
	var lines []string
	for _, line := range []string{`event: {"inlineData":{"data":"keep"}}`, `data: {"inlineData":{"data":"AA`, `data:AA"}}`, ``, `data:{"inlineData":{"data":"BB"}}`, `id: "x"`} {
		var kept []byte
		for i := 0; i < len(line); i++ {
			if out, ok := s.keep(line[i]); ok {
				kept = append(kept, out)
			}
		}
		s.endLine(len(line) == 0)
		lines = append(lines, string(kept))
	}
	want := []string{`event: {"inlineData":{"data":"keep"}}`, `data: {"inlineData":{"data":"`, `data:"}}`, ``, `data:{"inlineData":{"data":""}}`, `id: "x"`}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d: %s, want %s", i, lines[i], want[i])
		}
	}
}
