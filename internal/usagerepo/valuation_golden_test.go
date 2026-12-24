package usagerepo

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The valuation of every price unit and every state and reason the
// valuation can give, pinned in testdata/valuation_golden.txt at prices
// shaped like published ones. A changed amount, a unit read a thousand
// times off, or a state that moved shows as a diff of that file. The test
// fails when a unit or a reason string is added without a golden case, and
// it checks the invariants every valuation keeps: an amount exactly when
// the state is known, never negative, and the sum of its parts.

var updateValuationGolden = flag.Bool("update-valuation-golden", false, "rewrite testdata/valuation_golden.txt")

const valuationGolden = "testdata/valuation_golden.txt"

type goldenValuation struct {
	name string
	v    UsageValuation
	// unit is the price unit the case values, for the coverage check.
	unit string
}

func i64(n int64) *int64   { return &n }
func str(s string) *string { return &s }

// sonnet is a text rate shaped like a published one: $3 input, $15
// output, $0.30 cache read, $3.75 and $6 cache writes per million tokens.
func sonnet() *RateSnapshot {
	return &RateSnapshot{ProviderID: "p", ModelID: "m", Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "3", OutputPerMillion: "15", CacheReadPerMillion: "0.3", CacheWritePerMillion: "3.75", CacheWrite1hPerMillion: "6"}
}

// publishedGoldenValuation pins the existing exact-rate arithmetic and its
// refusal reasons before the conservative fallback is applied.
func publishedGoldenValuation(e UsageEvent, rate *RateSnapshot, reason string) UsageValuation {
	v := composeModelParts(e, rate, evaluateUsage(e, rate, reason))
	v.FillNative()
	return v
}

func goldenValuationCases() []goldenValuation {
	ok := func(in, out int64) UsageEvent {
		return UsageEvent{Status: 200, InputTokens: &in, OutputTokens: &out}
	}
	tokens := func(t config.QuotaTokens) UsageEvent {
		e := ok(t.Input, t.Output)
		e.Tokens = &t
		return e
	}
	with := func(f func(r *RateSnapshot)) *RateSnapshot {
		r := sonnet()
		f(r)
		return r
	}
	media := func(unit, price string, units *string) goldenValuation {
		r := &RateSnapshot{Currency: "USD", Unit: unit, UnitPrice: price}
		e := UsageEvent{Status: 200, MediaUnits: units}
		name := unit
		if units == nil {
			name += " without a count"
		} else {
			name += " x" + *units
		}
		return goldenValuation{name: "media/" + name, v: publishedGoldenValuation(e, r, ""), unit: unit}
	}
	gptImage := func(output string, t ImageTokens) UsageValuation {
		r := &RateSnapshot{Currency: "USD", Unit: ImageTokenUnit, InputPerMillion: "5", ImageInputPerMillion: "10", ImageOutputPerMillion: "40", OutputPerMillion: output}
		return publishedGoldenValuation(UsageEvent{Status: 200, ImageTokens: &t}, r, "")
	}
	advisor := func(rated bool, unit string) *RateSnapshot {
		r := sonnet()
		if rated {
			part := *sonnet()
			part.ModelID, part.InputPerMillion, part.OutputPerMillion, part.Unit = "advisor", "15", "75", unit
			r.PartRates = []PartRateSnapshot{{Kind: "advisor", Rate: part}}
		}
		return r
	}
	withParts := config.QuotaTokens{Input: 1000, Output: 100, Parts: &config.QuotaModelParts{List: []config.QuotaModelPart{{Kind: "advisor", Model: "advisor-20260101", Tokens: config.QuotaTokens{Input: 2000, Output: 200}}}}}
	known := func(amount string) ChargeLine {
		return ChargeLine{State: "known", AmountUSD: &amount}
	}
	final := publishedGoldenValuation(ok(1000, 500), sonnet(), "")
	status := func(n int) *int { return &n }
	bare := &RateSnapshot{Currency: "USD", Unit: "per_million_text_tokens", InputPerMillion: "3", OutputPerMillion: "15"}
	earlier := EstimateEarlierLine("p", "m", LineTransportFailure, nil, sonnet(), UsageEvent{EstimatedInput: 1, EstimatedOutput: 1}, EstimateEvidence{})
	return []goldenValuation{
		{name: "fallback/unpriceable model", v: EvaluateUsage(ok(1, 1), nil, "")},
		{name: "fallback/counters", v: EvaluateUsage(UsageEvent{Status: 200, EstimatedInput: 1, EstimatedOutput: 1}, sonnet(), "")},
		{name: "fallback/cache read", v: EvaluateUsage(tokens(config.QuotaTokens{Input: 1, Output: 1, CacheRead: 1}), bare, "")},
		{name: "fallback/cache write", v: EvaluateUsage(tokens(config.QuotaTokens{Input: 1, Output: 1, CacheWrite: 1}), bare, "")},
		{name: "fallback/media units", v: EvaluateUsage(UsageEvent{Status: 200}, &RateSnapshot{Currency: "USD", Unit: "per_image", UnitPrice: "0.04"}, "")},
		{name: "fallback/unpriceable media", v: EvaluateUsage(UsageEvent{Status: 200, MediaUnits: str("1")}, &RateSnapshot{Currency: "USD", Unit: "per_image"}, "")},
		{name: "fallback/earlier attempt", v: ComposeAttempts(final, []ChargeLine{earlier}, ChargeLine{})},
		{name: "fallback/tool model", v: EvaluateUsageWithEvidence(tokens(withParts), advisor(false, ""), "", EstimateEvidence{Provider: []*EstimateScope{{Text: TokenPrices{Input: "3", Output: "15"}}}})},
		// Text, from plain counters and from a measurement split by category.
		{name: "text/counters", v: publishedGoldenValuation(ok(1000, 500), sonnet(), ""), unit: "per_million_text_tokens"},
		{name: "text/categories", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 10000, CacheRead: 4000, CacheWrite: 2000, CacheWrite1h: 1000, Output: 1000}), sonnet(), "")},
		{name: "text/zero tokens", v: publishedGoldenValuation(ok(0, 0), sonnet(), "")},
		{name: "text/one token at a sub-cent price", v: publishedGoldenValuation(ok(1, 0), with(func(r *RateSnapshot) { r.InputPerMillion = "0.000000000000000001" }), "")},
		{name: "text/input only", v: publishedGoldenValuation(UsageEvent{Status: 200, InputTokens: i64(1000)}, sonnet(), "")},
		{name: "text/no counters", v: publishedGoldenValuation(UsageEvent{Status: 200}, sonnet(), "")},
		{name: "text/negative counter", v: publishedGoldenValuation(ok(-1, 5), sonnet(), "")},
		{name: "text/category above its total", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 10, CacheRead: 11}), sonnet(), "")},
		{name: "text/error answer", v: publishedGoldenValuation(UsageEvent{Status: 500, InputTokens: i64(10), OutputTokens: i64(10)}, sonnet(), "")},
		{name: "text/no rate", v: publishedGoldenValuation(ok(10, 10), nil, "")},
		{name: "text/profile not priced", v: publishedGoldenValuation(ok(10, 10), sonnet(), "non_text_or_stateful_profile")},
		{name: "text/rate in another currency", v: publishedGoldenValuation(ok(10, 10), with(func(r *RateSnapshot) { r.Currency = "EUR" }), "")},
		{name: "text/rate without an output price", v: publishedGoldenValuation(ok(10, 10), with(func(r *RateSnapshot) { r.OutputPerMillion = "" }), "")},
		{name: "text/cache read without a price", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 100, CacheRead: 50, Output: 1}), with(func(r *RateSnapshot) { r.CacheReadPerMillion = "" }), "")},
		// Service tiers and the long-context tier.
		{name: "tier/priced priority", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 1000, Output: 100, ServiceTier: "priority"}), with(func(r *RateSnapshot) {
			r.ServiceTiers = map[string]RateSnapshotServiceTier{"priority": {InputPerMillion: "6", OutputPerMillion: "30"}}
		}), "")},
		{name: "tier/unpriced priority", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 1000, Output: 100, ServiceTier: "priority"}), sonnet(), "")},
		{name: "tier/unpriced tier without a measurement", v: publishedGoldenValuation(UsageEvent{Status: 200, InputTokens: i64(1), OutputTokens: i64(1), ServiceTier: "priority"}, sonnet(), "")},
		{name: "tier/provisioned at the standard price", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 1000, Output: 100, ServiceTier: config.ProvisionedServiceTier}), sonnet(), "")},
		{name: "long context/priced, above the threshold", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 300000, Output: 1000}), with(func(r *RateSnapshot) {
			r.LongContext = &RateSnapshotLongTier{ThresholdTokens: 200000, InputPerMillion: "6", OutputPerMillion: "22.5"}
		}), "")},
		{name: "long context/at the threshold", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 200000, Output: 1000}), with(func(r *RateSnapshot) {
			r.LongContext = &RateSnapshotLongTier{ThresholdTokens: 200000, InputPerMillion: "6", OutputPerMillion: "22.5"}
		}), "")},
		{name: "long context/unpriced tier above the threshold", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 300000, Output: 1000, ServiceTier: "priority"}), with(func(r *RateSnapshot) {
			r.LongContext = &RateSnapshotLongTier{ThresholdTokens: 200000, InputPerMillion: "6", OutputPerMillion: "22.5"}
			r.ServiceTiers = map[string]RateSnapshotServiceTier{"priority": {InputPerMillion: "6", OutputPerMillion: "30"}}
		}), "")},
		// Media tokens priced by modality.
		{name: "media tokens/audio input priced", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 2000, Output: 100, Media: config.QuotaMediaTokens{InputAudio: 1000}}), with(func(r *RateSnapshot) { r.AudioInputPerMillion = "10" }), "")},
		{name: "media tokens/video input unpriced", v: publishedGoldenValuation(tokens(config.QuotaTokens{Input: 2000, Output: 100, Media: config.QuotaMediaTokens{InputVideo: 1000}}), sonnet(), "")},
		// Discount, margin and fixed fee, in that order.
		{name: "adjusted/discount, margin and fee", v: publishedGoldenValuation(ok(1000, 500), with(func(r *RateSnapshot) {
			r.DiscountPercent, r.MarginPercent, r.MarginFixedUSD = "0.05", "0.10", "0.001"
		}), "")},
		// Native currency: the USD amount at the frozen rate.
		{name: "native/BRL", v: publishedGoldenValuation(ok(1000, 500), with(func(r *RateSnapshot) { r.NativeCurrency, r.NativePerUSD = "BRL", "5.5" }), "")},
		// Media units.
		media("per_image", "0.04", str("3")),
		media("per_character", "0.000015", str("1000")),
		media("per_audio_second", "0.0001", str("60")),
		media("per_video_second", "0.5", str("8")),
		media("per_image", "0.04", nil),
		media("per_image", "", str("1")),
		media("per_image", "0.04", str("-1")),
		{name: "media/error answer", v: publishedGoldenValuation(UsageEvent{Status: 400, MediaUnits: str("1")}, &RateSnapshot{Currency: "USD", Unit: "per_image", UnitPrice: "0.04"}, "")},
		// Image tokens (GPT Image).
		{name: "image tokens/split output", v: gptImage("10", ImageTokens{TextInput: 100, ImageInput: 1000, TextOutput: 50, ImageOutput: 4000, OutputSplit: true}), unit: ImageTokenUnit},
		{name: "image tokens/output not split", v: gptImage("10", ImageTokens{TextInput: 100, ImageOutput: 4000})},
		{name: "image tokens/text output unpriced", v: gptImage("", ImageTokens{TextInput: 100, TextOutput: 50, ImageOutput: 4000, OutputSplit: true})},
		{name: "image tokens/no usage", v: publishedGoldenValuation(UsageEvent{Status: 200}, &RateSnapshot{Currency: "USD", Unit: ImageTokenUnit, InputPerMillion: "5", ImageInputPerMillion: "10", ImageOutputPerMillion: "40"}, "")},
		{name: "image tokens/negative counter", v: gptImage("10", ImageTokens{TextInput: -1, OutputSplit: true})},
		{name: "image tokens/rate without an image price", v: publishedGoldenValuation(UsageEvent{Status: 200, ImageTokens: &ImageTokens{TextInput: 1}}, &RateSnapshot{Currency: "USD", Unit: ImageTokenUnit, InputPerMillion: "5"}, "")},
		// Other models reached through a provider tool.
		{name: "parts/advisor priced", v: publishedGoldenValuation(tokens(withParts), advisor(true, "per_million_text_tokens"), "")},
		{name: "parts/advisor without a rate", v: publishedGoldenValuation(tokens(withParts), advisor(false, ""), "")},
		{name: "parts/advisor rate of another unit", v: publishedGoldenValuation(tokens(withParts), advisor(true, "per_image"), "")},
		{name: "parts/main valuation not resolved", v: composeModelParts(tokens(withParts), advisor(true, "per_million_text_tokens"), UsageValuation{State: "partial", Reason: "partial_counters"})},
		// Charge lines: earlier sends and the request's sum.
		{name: "lines/earlier refusal is a known zero", v: ComposeAttempts(final, []ChargeLine{EarlierLine("p", "m", LineProviderError, status(429), nil)}, ChargeLine{})},
		{name: "lines/earlier server error", v: ComposeAttempts(final, []ChargeLine{EarlierLine("p", "m", LineProviderError, status(500), nil)}, ChargeLine{})},
		{name: "lines/earlier send unanswered", v: ComposeAttempts(final, []ChargeLine{EarlierLine("p", "m", LineTransportFailure, nil, nil)}, ChargeLine{})},
		{name: "lines/earlier answer unmeasured", v: ComposeAttempts(final, []ChargeLine{EarlierLine("p", "m", LineUnmeasured, status(200), nil)}, ChargeLine{})},
		{name: "lines/earlier known amount", v: ComposeAttempts(final, []ChargeLine{known("0.002")}, ChargeLine{})},
		{name: "lines/earlier amount unreadable", v: ComposeAttempts(final, []ChargeLine{known("x")}, ChargeLine{})},
		{name: "lines/final unknown", v: ComposeAttempts(publishedGoldenValuation(UsageEvent{Status: 200}, sonnet(), ""), []ChargeLine{known("0")}, ChargeLine{})},
	}
}

// decimal trims an exact amount's trailing zeros for reading.
func decimal(s *string) string {
	if s == nil {
		return "-"
	}
	v := *s
	if strings.Contains(v, ".") {
		v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
	}
	return v
}

func goldenLine(c goldenValuation) string {
	v := c.v
	parts := []string{c.name, "state=" + v.State, "reason=" + v.Reason, "amount=" + decimal(v.AmountUSD), "input=" + decimal(v.InputAmountUSD), "output=" + decimal(v.OutputAmountUSD)}
	if v.BaseAmountUSD != nil {
		parts = append(parts, "base="+decimal(v.BaseAmountUSD))
	}
	if v.NativeAmount != nil {
		parts = append(parts, "native="+v.NativeCurrency+" "+decimal(v.NativeAmount))
	}
	for _, l := range v.Lines {
		parts = append(parts, "line"+strconv.Itoa(l.Attempt)+"="+l.State+"/"+l.Reason+"/"+decimal(l.AmountUSD))
	}
	for _, p := range v.ModelParts {
		parts = append(parts, "part="+p.Kind+"/"+p.State+"/"+p.Reason+"/"+decimal(p.AmountUSD))
	}
	return strings.Join(parts, " | ")
}

func TestValuationGolden(t *testing.T) {
	cases := goldenValuationCases()
	var lines []string
	seen := map[string]bool{}
	reasons := map[string]bool{}
	units := map[string]bool{}
	for _, c := range cases {
		if seen[c.name] {
			t.Fatalf("duplicate case %s", c.name)
		}
		seen[c.name] = true
		checkValuationInvariants(t, c)
		lines = append(lines, goldenLine(c))
		reasons[c.v.Reason] = true
		for _, l := range c.v.Lines {
			reasons[l.Reason] = true
		}
		for _, p := range c.v.ModelParts {
			reasons[p.Reason] = true
		}
		if c.unit != "" && c.v.State == "known" {
			units[c.unit] = true
		}
	}
	sort.Strings(lines)
	got := strings.Join(lines, "\n") + "\n"
	if *updateValuationGolden {
		if err := os.WriteFile(valuationGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if want, err := os.ReadFile(valuationGolden); err != nil {
		t.Fatalf("%v (run with -update-valuation-golden and review every amount)", err)
	} else if got != string(want) {
		t.Errorf("valuation changed; review the diff, then run with -update-valuation-golden:\n%s", lineDiff(string(want), got))
	}

	// Every unit a rate can price has a known case.
	for unit := range MediaUnits {
		if !units[unit] {
			t.Errorf("price unit %s has no known golden case", unit)
		}
	}
	for _, unit := range []string{"per_million_text_tokens", ImageTokenUnit} {
		if !units[unit] {
			t.Errorf("price unit %s has no known golden case", unit)
		}
	}
	// Every reason the valuation code can give has a case that gives it.
	for _, reason := range valuationReasonLiterals(t) {
		if !reasons[reason] {
			t.Errorf("valuation reason %q has no golden case", reason)
		}
	}
}

// checkValuationInvariants: an amount exactly when known or estimated; amounts
// are never negative, and a resolved amount is its input and output amounts after the
// discount, margin and fee (its base amount, when they changed it).
func checkValuationInvariants(t *testing.T, c goldenValuation) {
	t.Helper()
	v := c.v
	switch v.State {
	case "known", ValuationEstimated:
		if v.AmountUSD == nil {
			t.Errorf("%s: known without an amount", c.name)
		}
		if v.State == ValuationEstimated && len(v.Basis) == 0 {
			t.Errorf("%s: estimated without evidence", c.name)
		}
	case "partial", "unknown", ValuationCovered:
		if v.AmountUSD != nil || v.BaseAmountUSD != nil || v.NativeAmount != nil {
			t.Errorf("%s: %s with an amount", c.name, v.State)
		}
	default:
		t.Errorf("%s: state %q", c.name, v.State)
	}
	rat := func(s *string) *big.Rat {
		if s == nil {
			return nil
		}
		r, ok := new(big.Rat).SetString(*s)
		if !ok {
			t.Errorf("%s: amount %q is not a decimal", c.name, *s)
			return new(big.Rat)
		}
		if r.Sign() < 0 {
			t.Errorf("%s: negative amount %s", c.name, *s)
		}
		return r
	}
	amount, input, output, base := rat(v.AmountUSD), rat(v.InputAmountUSD), rat(v.OutputAmountUSD), rat(v.BaseAmountUSD)
	if amount != nil && input != nil && output != nil && len(v.Lines) == 0 {
		sum := new(big.Rat).Add(input, output)
		if base == nil {
			base = amount
		}
		if sum.Cmp(base) != 0 {
			t.Errorf("%s: input %s + output %s is not the base amount %s", c.name, input.FloatString(24), output.FloatString(24), base.FloatString(24))
		}
	}
	for _, l := range v.Lines {
		if (l.State == "known" || l.State == ValuationEstimated) != (l.AmountUSD != nil) {
			t.Errorf("%s: line %d %s with amount %v", c.name, l.Attempt, l.State, l.AmountUSD)
		}
	}
	for _, p := range v.ModelParts {
		if (p.State == "known" || p.State == ValuationEstimated) != (p.AmountUSD != nil) {
			t.Errorf("%s: part %s %s with amount %v", c.name, p.Kind, p.State, p.AmountUSD)
		}
	}
}

// valuationReasonLiterals are the snake_case strings the valuation code
// sets as a reason: every string literal of its files but struct tags and
// the words that are states, outcomes or units.
func valuationReasonLiterals(t *testing.T) []string {
	t.Helper()
	notReasons := map[string]bool{"known": true, "partial": true, "unknown": true, "covered": true, "0": true, "approved_rate": true, "tool_model_": true,
		LineAnswered: true, LineProviderError: true, LineTransportFailure: true, LineUnmeasured: true, "per_million_text_tokens": true, ImageTokenUnit: true, "per_": true}
	for unit := range MediaUnits {
		notReasons[unit] = true
	}
	set := map[string]bool{}
	for _, name := range []string{"valuation.go", "model_parts.go", "charge_lines.go"} {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if f, ok := n.(*ast.Field); ok && f.Tag != nil {
				return false
			}
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err == nil && !notReasons[s] && !config.ValidQuotaUnit(s) && s == strings.ToLower(s) && !strings.ContainsAny(s, " ./`^$(") && strings.Contains(s, "_") {
				set[s] = true
			}
			return true
		})
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	if len(out) < 20 {
		t.Fatalf("only %d reasons found in the valuation code: %v", len(out), out)
	}
	return out
}

func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for i := 0; i < max(len(w), len(g)); i++ {
		var a, c string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			c = g[i]
		}
		if a != c {
			b.WriteString("- " + a + "\n+ " + c + "\n")
		}
	}
	return b.String()
}
