package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/m7gtw/gateway/internal/config"
)

// The hot-path guards measure what one request through the whole root
// handler allocates, with a zero-delay upstream stand-in in the same process:
// a ceiling per path, the growth with the body size (linear, never
// quadratic), zero allocations for a feature that is configured but off, and
// the gateway's overhead against calling the stand-in directly (reported,
// never gated: wall-clock time depends on the machine).
//
// Allocation counts are process-wide, so a test running beside them, or a
// worker an earlier test left behind, would be counted too. They therefore
// run alone: scripts/quality-gate.sh full and release set
// GATEWAY_HOT_PATH_GUARDS=1 and run only TestHotPath* in a fresh test binary
// without the race detector; the ordinary Go rounds leave them out.
func requireHotPathGuards(t *testing.T) {
	t.Helper()
	if os.Getenv("GATEWAY_HOT_PATH_GUARDS") != "1" {
		t.Skip("hot-path guards run alone in the full and release gates (GATEWAY_HOT_PATH_GUARDS=1)")
	}
}

// hotPathCeilings are the recorded allocations per request of each guarded
// path. A request may allocate up to the headroom above the recorded value;
// one that allocates more fails, and so does one that allocates less than
// the recorded value minus the headroom, so that the ceiling follows an
// improvement instead of hiding the next regression. The failure message
// prints the measured values to record.
var hotPathCeilings = map[string]pathCost{
	"chat buffered":             {allocs: 166, bytes: 18720},
	"chat streamed":             {allocs: 154, bytes: 17880},
	"chat buffered to messages": {allocs: 260, bytes: 23544},
	"chat streamed to messages": {allocs: 507, bytes: 41248},
}

type pathCost struct{ allocs, bytes uint64 }

// The counts are exact: the same on linux/amd64, linux/arm64 and
// darwin/arm64 and from run to run, so the headroom is small. It absorbs a
// toolchain's change of a size class or an inlining decision, not a new
// step on the request path: the canary lookup that returns early without a
// policy costs 8 allocations and about 1.1 KB per request when it does not,
// which a 10% headroom let through.

// allocHeadroom is the slack around a recorded count: 1%, at least 2.
func allocHeadroom(recorded uint64) uint64 { return max(2, recorded/100) }

// byteHeadroom is the slack around recorded bytes: 2%, at least 256.
func byteHeadroom(recorded uint64) uint64 { return max(256, recorded/50) }

// checkCeiling compares a measured path with its recorded value.
func checkCeiling(name string, recorded, measured pathCost) error {
	var problems []string
	if a := allocHeadroom(recorded.allocs); measured.allocs > recorded.allocs+a {
		problems = append(problems, fmt.Sprintf("allocates %d objects per request, more than the recorded %d plus %d of headroom", measured.allocs, recorded.allocs, a))
	} else if measured.allocs+a < recorded.allocs {
		problems = append(problems, fmt.Sprintf("allocates %d objects per request, %d fewer than the recorded %d: record the new value so the ceiling follows it", measured.allocs, recorded.allocs-measured.allocs, recorded.allocs))
	}
	if b := byteHeadroom(recorded.bytes); measured.bytes > recorded.bytes+b {
		problems = append(problems, fmt.Sprintf("allocates %d bytes per request, more than the recorded %d plus %d of headroom", measured.bytes, recorded.bytes, b))
	} else if measured.bytes+b < recorded.bytes {
		problems = append(problems, fmt.Sprintf("allocates %d bytes per request, %d fewer than the recorded %d: record the new value so the ceiling follows it", measured.bytes, recorded.bytes-measured.bytes, recorded.bytes))
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("%s %s (measured {allocs: %d, bytes: %d})", name, strings.Join(problems, "; "), measured.allocs, measured.bytes)
}

// checkLinear says whether a cost grows at most linearly with the size of
// the input. costs[0] is the empty input and costs[1..] are one unit and
// its multiples (×4 and ×16); the growth over the empty input may be at
// most twice the unit's growth times the multiple. A linear cost gives a
// ratio near 1 (buffer doubling moves it towards 2); a quadratic one gives
// the multiple itself, 4 and 16. A cost that hardly grows at ×1 is judged
// against 1% of the empty input's, so that a few bytes of noise over a flat
// unit never read as superlinear.
func checkLinear(name, unit string, multiples []uint64, value func(pathCost) uint64, costs []pathCost) error {
	if len(costs) != len(multiples)+1 || len(multiples) == 0 || multiples[0] != 1 {
		return fmt.Errorf("%s: %d costs for %d multiples", name, len(costs), len(multiples))
	}
	base := value(costs[0])
	growth := func(c pathCost) uint64 {
		if v := value(c); v > base {
			return v - base
		}
		return 0
	}
	one := max(growth(costs[1]), base/100, 1)
	for i, k := range multiples[1:] {
		if g := growth(costs[i+2]); g > 2*k*one {
			return fmt.Errorf("%s grows faster than linearly: %d %s over the empty input at ×1, %d at ×%d (at most %d)", name, one, unit, g, k, 2*k*one)
		}
	}
	return nil
}

// checkAddsNothing says whether a configuration that should change nothing
// on the request path left its cost exactly as it was.
func checkAddsNothing(name string, base, got pathCost) error {
	if got != base {
		return fmt.Errorf("%s configured but off: %d allocs and %d bytes per request, against %d and %d without it", name, got.allocs, got.bytes, base.allocs, base.bytes)
	}
	return nil
}

// standIn is a zero-delay upstream in the same process: it drains the
// request and answers a fixed body, with no socket, so the counts are the
// gateway's request path plus the constant cost of the request and of this
// answer.
type standIn struct {
	contentType string
	body        []byte
}

func (u standIn) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	return &http.Response{StatusCode: 200, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {u.contentType}}, ContentLength: int64(len(u.body)), Body: io.NopCloser(bytes.NewReader(u.body)), Request: r}, nil
}

// discardWriter is the client side: it keeps the status, the byte count and
// the last bytes of the answer and nothing else, so a growing recorder
// buffer is never counted as the gateway's.
type discardWriter struct {
	header  http.Header
	code, n int
	tail    [16]byte
}

func (w *discardWriter) Header() http.Header { return w.header }

func (w *discardWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}

func (w *discardWriter) Write(p []byte) (int, error) {
	w.WriteHeader(200)
	w.n += len(p)
	if len(p) >= len(w.tail) {
		copy(w.tail[:], p[len(p)-len(w.tail):])
	} else {
		copy(w.tail[:], w.tail[len(p):])
		copy(w.tail[len(w.tail)-len(p):], p)
	}
	return len(p), nil
}

func (*discardWriter) Flush() {}

func hotPathGateway(t testing.TB, protocol string, upstream http.RoundTripper, mutate func(*config.Config)) http.Handler {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "upstream-secret")
	hash := sha256.Sum256([]byte(testToken))
	c := &config.Config{Version: 1, Features: map[string]bool{"chat_completions": true},
		Keys:      []config.Key{{ID: "test", Principal: "app", Kind: "service_account", SHA256: hex.EncodeToString(hash[:]), AllowedModels: []string{"public"}, Scopes: []string{"route:*"}}},
		Models:    []config.Model{{ID: "public", Targets: []config.Target{{Provider: "a", Model: "upstream-model"}}}},
		Providers: []config.Provider{{ID: "a", Protocol: protocol, BaseURL: "http://upstream.invalid/v1", APIKeyEnv: "TEST_PROVIDER_KEY"}}}
	if mutate != nil {
		mutate(c)
	}
	s := New(c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.client = &http.Client{Transport: upstream}
	s.clientHTTP1 = s.client
	return s.Handler()
}

// measurePath serves body n times and returns the mallocs and bytes per
// request: the lowest of three rounds, so that a background allocation in
// one round never decides the result. The answer must be a 200 that ends
// with want.
func measurePath(t testing.TB, h http.Handler, body, want string, n int) pathCost {
	t.Helper()
	w := &discardWriter{header: http.Header{}}
	serve := func() {
		clear(w.header)
		w.code, w.n = 0, 0
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+testToken)
		h.ServeHTTP(w, r)
	}
	serve()
	if tail := strings.TrimRight(string(w.tail[:]), "\n"); w.code != 200 || !strings.HasSuffix(tail, want) {
		t.Fatalf("status %d after %d bytes ending %q, want 200 ending %q", w.code, w.n, tail, want)
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	best := pathCost{allocs: ^uint64(0), bytes: ^uint64(0)}
	var before, after runtime.MemStats
	for range 3 {
		runtime.ReadMemStats(&before)
		for range n {
			serve()
		}
		runtime.ReadMemStats(&after)
		best.allocs = min(best.allocs, (after.Mallocs-before.Mallocs)/uint64(n))
		best.bytes = min(best.bytes, (after.TotalAlloc-before.TotalAlloc)/uint64(n))
	}
	return best
}

func hotPathChat(content string, stream bool) string {
	s := `{"model":"public","messages":[{"role":"user","content":` + strconv.Quote(content) + `}]`
	if stream {
		s += `,"stream":true`
	}
	return s + `}`
}

func hotPathAnswer(content string) standIn {
	return standIn{"application/json", []byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":` + strconv.Quote(content) + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`)}
}

func hotPathMessage(content string) standIn {
	return standIn{"application/json", []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"upstream-model","content":[{"type":"text","text":` + strconv.Quote(content) + `}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":11,"output_tokens":7}}`)}
}

func hotPathChatStream(events int) standIn {
	return standIn{"text/event-stream", []byte(goldenChat(`"model":"upstream-model",`, goldenContent(events), "stop", goldenUsage))}
}

func hotPathMessagesStream(events int) standIn {
	var b strings.Builder
	b.WriteString(goldenNamed("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"upstream-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":40,"output_tokens":1}}}`))
	b.WriteString(goldenNamed("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
	for range events {
		b.WriteString(goldenNamed("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok "}}`))
	}
	b.WriteString(goldenNamed("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(goldenNamed("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12}}`))
	b.WriteString(goldenNamed("message_stop", `{"type":"message_stop"}`))
	return standIn{"text/event-stream", []byte(b.String())}
}

type hotPath struct {
	protocol string
	upstream http.RoundTripper
	stream   bool
}

func (p hotPath) want() string {
	if p.stream {
		return "[DONE]"
	}
	return "}"
}

// hotPaths are the guarded paths: Chat Completions to the same dialect and
// translated to Messages, buffered and streamed (16 content events).
func hotPaths() map[string]hotPath {
	return map[string]hotPath{
		"chat buffered":             {"openai", hotPathAnswer("ok"), false},
		"chat streamed":             {"openai", hotPathChatStream(16), true},
		"chat buffered to messages": {"anthropic", hotPathMessage("ok"), false},
		"chat streamed to messages": {"anthropic", hotPathMessagesStream(16), true},
	}
}

func TestHotPathAllocationCeilings(t *testing.T) {
	requireHotPathGuards(t)
	paths := hotPaths()
	if len(paths) != len(hotPathCeilings) {
		t.Fatalf("%d guarded paths, %d recorded ceilings", len(paths), len(hotPathCeilings))
	}
	for _, name := range sortedKeys(paths) {
		p := paths[name]
		recorded, ok := hotPathCeilings[name]
		if !ok {
			t.Fatalf("%s has no recorded ceiling", name)
		}
		got := measurePath(t, hotPathGateway(t, p.protocol, p.upstream, nil), hotPathChat("hi", p.stream), p.want(), 200)
		t.Logf("%s: %d allocs, %d bytes per request (recorded %d, %d)", name, got.allocs, got.bytes, recorded.allocs, recorded.bytes)
		if err := checkCeiling(name, recorded, got); err != nil {
			t.Error(err)
		}
	}
}

// The growth with the request body, the buffered answer and the number of
// stream events, at ×1, ×4 and ×16 of a 32 KiB or 64-event unit (the request stays under the default 1 MiB body limit at ×16).
func TestHotPathAllocationShape(t *testing.T) {
	requireHotPathGuards(t)
	multiples := []uint64{1, 4, 16}
	for _, tc := range []struct {
		name     string
		unitSize int
		path     func(size int) (hotPath, string)
	}{
		{"request body", shapeBytes, func(size int) (hotPath, string) {
			return hotPath{"openai", hotPathAnswer("ok"), false}, hotPathChat(strings.Repeat("a", size), false)
		}},
		{"buffered answer", shapeBytes, func(size int) (hotPath, string) {
			return hotPath{"openai", hotPathAnswer(strings.Repeat("a", size)), false}, hotPathChat("hi", false)
		}},
		{"buffered answer to messages", shapeBytes, func(size int) (hotPath, string) {
			return hotPath{"anthropic", hotPathMessage(strings.Repeat("a", size)), false}, hotPathChat("hi", false)
		}},
		{"stream events", 64, func(size int) (hotPath, string) {
			return hotPath{"openai", hotPathChatStream(size), true}, hotPathChat("hi", true)
		}},
		{"stream events to messages", 64, func(size int) (hotPath, string) {
			return hotPath{"anthropic", hotPathMessagesStream(size), true}, hotPathChat("hi", true)
		}},
	} {
		costs := make([]pathCost, 0, len(multiples)+1)
		for _, k := range append([]uint64{0}, multiples...) {
			p, body := tc.path(int(k) * tc.unitSize)
			costs = append(costs, measurePath(t, hotPathGateway(t, p.protocol, p.upstream, nil), body, p.want(), 10))
		}
		t.Logf("%s at 0, ×1, ×4, ×16 (allocs, bytes): %v", tc.name, costs)
		if err := checkLinear(tc.name, "bytes", multiples, func(c pathCost) uint64 { return c.bytes }, costs); err != nil {
			t.Error(err)
		}
		if err := checkLinear(tc.name, "allocations", multiples, func(c pathCost) uint64 { return c.allocs }, costs); err != nil {
			t.Error(err)
		}
	}
}

// disabledFeatures configure a feature whose flag is off. Each must leave
// the request path's allocations exactly as they are without it. The keys
// are config.Model field names for alias policies.
var disabledFeatures = map[string]func(*config.Config){
	"LatencyRouting": func(c *config.Config) {
		c.Models[0].LatencyRouting = &config.LatencyRoutingPolicy{MaxAge: "5m", ProbeEvery: 10}
	},
	"AdaptiveRouting": func(c *config.Config) {
		c.Models[0].AdaptiveRouting = &config.AdaptiveRoutingPolicy{History: 10, FailureThreshold: 3, Cooldown: "30s"}
	},
	"Affinity": func(c *config.Config) { c.Models[0].Affinity = &config.RoutingAffinityPolicy{Mode: "key"} },
	"PromptCompression": func(c *config.Config) {
		c.Models[0].PromptCompression = &config.PromptCompressionPolicy{Mode: "structural"}
	},
	"ContextOverflow": func(c *config.Config) {
		escalate := true
		c.Models[0].ContextOverflow = &config.ContextOverflowPolicy{Escalate: &escalate}
	},
	"Retry": func(c *config.Config) {
		c.Models[0].Retry = &config.RetryPolicy{MaxAttempts: 2, InitialBackoff: "100ms", MaxBackoff: "1s"}
	},
	"SemanticCache": func(c *config.Config) {
		c.Models[0].SemanticCache = &config.SemanticCachePolicy{Enabled: true, TTL: "5m"}
	},
	"Cache":          func(c *config.Config) { c.Models[0].Cache = &config.ExactCachePolicy{Enabled: true, TTL: "5m"} },
	"AttemptTimeout": func(c *config.Config) { c.Models[0].AttemptTimeout = "10s" },
	"Passthrough": func(c *config.Config) {
		c.Models[0].Passthrough = &config.PassthroughPolicy{Method: "POST", UpstreamPath: "/v1/native"}
	},
	"Hub": func(c *config.Config) {
		c.Models[0].Hub = &config.ModelHubPublication{Published: true, Title: "Public"}
	},
	"StreamTimeouts": func(c *config.Config) { c.Models[0].StreamTimeouts = &config.StreamTimeouts{FirstByte: "30s"} },
	"Codex":          func(c *config.Config) { c.Models[0].Codex = &config.CodexModelSettings{BaseInstructions: "Be brief."} },
	"Speech":         func(c *config.Config) { c.Models[0].Speech = &config.SpeechPolicy{Delivery: "buffer"} },
	"FileDefaults":   func(c *config.Config) { c.Models[0].FileDefaults = &config.FileDefaults{Resolution: "low"} },
	"Guardrails": func(c *config.Config) {
		c.Guardrails = []config.Guardrail{{ID: "pii", Name: "PII", Mode: "mask", Detectors: []string{"email"}}}
	},
	"RequestCeilings": func(c *config.Config) {
		c.RequestCeilings = []config.RequestCeiling{{Key: "test", MaxOutputTokens: 100}}
	},
}

// notMeasuredOff names the alias policies the zero-allocation check leaves
// out, each with its reason.
var notMeasuredOff = map[string]string{
	"Canary":       "canary_routing off is the kill switch: a policy still keeps requests on the stable targets",
	"SystemPrompt": "a mandatory system prompt fails closed: with system_prompt off the alias refuses (503) instead of serving without it",
	"Follows":      "follows makes the entry a name for another model: with model_follows off it resolves to nothing (404)",
	"AutoRoute":    "auto_route makes the alias a router with no targets of its own: another kind of alias, not an option of this one",
}

// Every alias policy (a pointer-to-struct field of config.Model) is either
// measured off or named with a reason, so a new one cannot be left out
// silently. This runs in every Go round.
func TestHotPathEveryAliasPolicyIsMeasuredOff(t *testing.T) {
	model := reflect.TypeOf(config.Model{})
	for i := range model.NumField() {
		f := model.Field(i)
		if f.Type.Kind() != reflect.Pointer || f.Type.Elem().Kind() != reflect.Struct {
			continue
		}
		_, measured := disabledFeatures[f.Name]
		_, named := notMeasuredOff[f.Name]
		if measured == named {
			t.Errorf("alias policy %s: measured %v, named %v; it must be exactly one", f.Name, measured, named)
		}
	}
}

// Compare paired observations. Reversing the order on a mismatch allows
// one noisy observation without combining costs from different samples.
func pairedPathCosts(name string, baseline, feature func() pathCost) error {
	base, got := baseline(), feature()
	first := checkAddsNothing(name, base, got)
	if first == nil {
		return nil
	}
	got = feature()
	base = baseline()
	if err := checkAddsNothing(name, base, got); err != nil {
		return fmt.Errorf("first measurement: %v; second measurement: %w", first, err)
	}
	return nil
}

func TestPairedPathCostsRequireAnEqualPair(t *testing.T) {
	samples := func(costs ...pathCost) func() pathCost {
		return func() pathCost { v := costs[0]; costs = costs[1:]; return v }
	}
	if err := pairedPathCosts("planted",
		samples(pathCost{167, 18928}, pathCost{167, 18929}),
		samples(pathCost{168, 18928}, pathCost{167, 18930}),
	); err == nil {
		t.Fatal("two more expensive observations passed")
	}
	if err := pairedPathCosts("noise",
		samples(pathCost{167, 18929}, pathCost{167, 18928}),
		samples(pathCost{167, 18928}, pathCost{167, 18928}),
	); err != nil {
		t.Fatal(err)
	}
}

func TestHotPathDisabledFeaturesAddNothing(t *testing.T) {
	requireHotPathGuards(t)
	p := hotPaths()["chat buffered"]
	measure := func(t *testing.T, mutate func(*config.Config)) pathCost {
		t.Helper()
		return measurePath(t, hotPathGateway(t, p.protocol, p.upstream, mutate), hotPathChat("hi", false), p.want(), 200)
	}
	for _, name := range sortedKeys(disabledFeatures) {
		t.Run(name, func(t *testing.T) {
			// A single noisy reference from the parent would affect every
			// feature. Sample both handlers together in this subtest.
			if err := pairedPathCosts(name,
				func() pathCost { return measure(t, nil) },
				func() pathCost { return measure(t, disabledFeatures[name]) },
			); err != nil {
				t.Error(err)
			}
		})
	}
}

// The overhead over calling the stand-in directly, both over loopback HTTP:
// reported, not gated.
func TestHotPathOverhead(t *testing.T) {
	requireHotPathGuards(t)
	answer := hotPathAnswer("ok").body
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	}))
	defer upstream.Close()
	s := fixture(t, upstream.URL)
	gateway := httptest.NewServer(s.Handler())
	defer gateway.Close()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 4}}
	defer client.CloseIdleConnections()
	body := hotPathChat("hi", false)
	call := func(b *testing.B, url string, auth bool) {
		b.ReportAllocs()
		for b.Loop() {
			r, _ := http.NewRequest("POST", url, strings.NewReader(body))
			if auth {
				r.Header.Set("Authorization", "Bearer "+testToken)
			}
			resp, err := client.Do(r)
			if err != nil {
				b.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				b.Fatalf("status %d", resp.StatusCode)
			}
		}
	}
	direct := testing.Benchmark(func(b *testing.B) { call(b, upstream.URL+"/chat/completions", false) })
	through := testing.Benchmark(func(b *testing.B) { call(b, gateway.URL+"/v1/chat/completions", true) })
	if direct.N == 0 || through.N == 0 {
		t.Fatal("a measurement failed")
	}
	t.Logf("gateway overhead over a zero-delay upstream: %+.1f µs per request (direct %.1f µs, %d allocs; through the gateway %.1f µs, %d allocs; %d and %d requests, GOMAXPROCS %d)",
		float64(through.NsPerOp()-direct.NsPerOp())/1e3, float64(direct.NsPerOp())/1e3, direct.AllocsPerOp(), float64(through.NsPerOp())/1e3, through.AllocsPerOp(), direct.N, through.N, runtime.GOMAXPROCS(0))
}

// plantedSink keeps the planted allocations on the heap.
var plantedSink []byte

// extraAllocations allocates count objects on every call, as a regression
// on the request path would.
type extraAllocations struct {
	http.RoundTripper
	count int
}

func (u extraAllocations) RoundTrip(r *http.Request) (*http.Response, error) {
	for range u.count {
		plantedSink = make([]byte, 64)
	}
	return u.RoundTripper.RoundTrip(r)
}

// quadraticAllocations allocates the request body's size once per shapeBytes of
// it: bytes grow with the square of the body.
type quadraticAllocations struct{ http.RoundTripper }

func (u quadraticAllocations) RoundTrip(r *http.Request) (*http.Response, error) {
	for range r.ContentLength / shapeBytes {
		plantedSink = make([]byte, r.ContentLength)
	}
	return u.RoundTripper.RoundTrip(r)
}

// Each guard fails on a planted violation measured the same way.
func TestHotPathGuardsCatchPlantedViolations(t *testing.T) {
	requireHotPathGuards(t)
	p := hotPaths()["chat buffered"]
	body := hotPathChat("hi", false)
	clean := measurePath(t, hotPathGateway(t, p.protocol, p.upstream, nil), body, p.want(), 200)
	if err := checkCeiling("clean", clean, clean); err != nil {
		t.Fatal(err)
	}
	extra := allocHeadroom(clean.allocs) + 1
	planted := measurePath(t, hotPathGateway(t, p.protocol, extraAllocations{p.upstream, int(extra)}, nil), body, p.want(), 200)
	if err := checkCeiling("planted", clean, planted); err == nil {
		t.Fatalf("%d planted allocations per request passed the ceiling (%v against %v)", extra, planted, clean)
	}
	if err := checkAddsNothing("planted", clean, planted); err == nil {
		t.Fatal("planted allocations passed the zero-allocation check")
	}
	// A feature that is on is measured as a difference.
	on := measurePath(t, hotPathGateway(t, p.protocol, p.upstream, func(c *config.Config) {
		disabledFeatures["Guardrails"](c)
		c.Features["guardrails"] = true
	}), body, p.want(), 200)
	if err := checkAddsNothing("guardrails on", clean, on); err == nil {
		t.Fatal("an enabled guardrail measured as no work")
	}
	multiples := []uint64{1, 4, 16}
	var costs []pathCost
	for _, k := range []uint64{0, 1, 4, 16} {
		h := hotPathGateway(t, p.protocol, quadraticAllocations{p.upstream}, nil)
		costs = append(costs, measurePath(t, h, hotPathChat(strings.Repeat("a", int(k)*shapeBytes), false), p.want(), 10))
	}
	if err := checkLinear("planted", "bytes", multiples, func(c pathCost) uint64 { return c.bytes }, costs); err == nil {
		t.Fatalf("quadratic growth passed the shape check: %v", costs)
	}
}

// The checks themselves, on numbers: these run in every Go round.
func TestHotPathChecks(t *testing.T) {
	recorded := pathCost{allocs: 200, bytes: 40 << 10}
	for _, tc := range []struct {
		measured pathCost
		fails    string
	}{
		{pathCost{200, 40 << 10}, ""},
		{pathCost{202, 40<<10 + 819}, ""},
		{pathCost{198, 40<<10 - 819}, ""},
		{pathCost{203, 40 << 10}, "more than the recorded 200"},
		{pathCost{197, 40 << 10}, "record the new value"},
		{pathCost{200, 40<<10 + 820}, "bytes per request, more than"},
		{pathCost{200, 40<<10 - 820}, "fewer than the recorded 40960"},
	} {
		err := checkCeiling("path", recorded, tc.measured)
		if (err == nil) != (tc.fails == "") || err != nil && !strings.Contains(err.Error(), tc.fails) {
			t.Errorf("%v: %v, want %q", tc.measured, err, tc.fails)
		}
	}
	if got := allocHeadroom(20); got != 2 {
		t.Fatalf("headroom of 20 is %d", got)
	}
	bytesOf := func(c pathCost) uint64 { return c.bytes }
	multiples := []uint64{1, 4, 16}
	for _, tc := range []struct {
		name   string
		costs  []pathCost
		linear bool
	}{
		{"linear", []pathCost{{bytes: 100}, {bytes: 1100}, {bytes: 4100}, {bytes: 16100}}, true},
		{"buffer doubling", []pathCost{{bytes: 100}, {bytes: 1100}, {bytes: 8100}, {bytes: 32100}}, true},
		{"constant", []pathCost{{bytes: 100}, {bytes: 100}, {bytes: 100}, {bytes: 100}}, true},
		{"flat unit, small noise", []pathCost{{bytes: 17880}, {bytes: 17880}, {bytes: 17944}, {bytes: 18200}}, true},
		{"flat unit, then quadratic", []pathCost{{bytes: 17880}, {bytes: 17880}, {bytes: 18900}, {bytes: 40000}}, false},
		{"quadratic", []pathCost{{bytes: 100}, {bytes: 1100}, {bytes: 16100}, {bytes: 256100}}, false},
		{"quadratic only at ×16", []pathCost{{bytes: 100}, {bytes: 1100}, {bytes: 4100}, {bytes: 40100}}, false},
	} {
		if err := checkLinear(tc.name, "bytes", multiples, bytesOf, tc.costs); (err == nil) != tc.linear {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if err := checkLinear("short", "bytes", multiples, bytesOf, []pathCost{{}, {}}); err == nil {
		t.Fatal("too few costs passed")
	}
	if err := checkAddsNothing("same", pathCost{1, 2}, pathCost{1, 2}); err != nil {
		t.Fatal(err)
	}
	if err := checkAddsNothing("one more", pathCost{1, 2}, pathCost{2, 2}); err == nil {
		t.Fatal("an added allocation passed")
	}
	if err := checkAddsNothing("more bytes", pathCost{1, 2}, pathCost{1, 3}); err == nil {
		t.Fatal("added bytes passed")
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// shapeBytes is the unit of the byte-sized shape inputs.
const shapeBytes = 32 << 10
