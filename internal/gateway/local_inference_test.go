package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/localinference"
	"github.com/m7gtw/gateway/internal/testwait"
)

// fakeReplica stands in for one self-hosted model server replica (the
// NVIDIA and vLLM side is covered here, with no GPU and no cloud):
// the OpenAI chat API, /health, /v1/models and vLLM-style metrics.
type fakeReplica struct {
	*httptest.Server
	healthy atomic.Bool
	chats   atomic.Int64
	probes  atomic.Int64
	scrapes atomic.Int64
	auth    atomic.Value
	hold    chan struct{}
}

func newFakeReplica(t *testing.T) *fakeReplica {
	t.Helper()
	f := &fakeReplica{}
	f.healthy.Store(true)
	f.auth.Store("")
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			f.probes.Add(1)
			f.auth.Store(r.Header.Get("Authorization"))
			if !f.healthy.Load() {
				w.WriteHeader(503)
			}
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen05"}]}`))
		case "/metrics":
			f.scrapes.Add(1)
			_, _ = fmt.Fprintf(w, "# TYPE vllm:num_requests_running gauge\nvllm:num_requests_running{model_name=\"qwen05\"} 2.0\n# TYPE vllm:num_requests_waiting gauge\nvllm:num_requests_waiting{model_name=\"qwen05\"} 1.0\n")
		case "/v1/chat/completions":
			f.chats.Add(1)
			if f.hold != nil {
				testwait.Hold(t, r, f.hold, "f.hold")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"qwen05","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// localFixture is a gateway with one registered pool over the replicas
// and its generated alias, the supervisor running at a test pace.
func localFixture(t *testing.T, edit func(*config.LocalInferencePool), replicas ...*fakeReplica) *Server {
	t.Helper()
	s := fixture(t)
	c := s.config.Load()
	pool := config.LocalInferencePool{ID: "qwen", Backend: "vllm", Model: "qwen05", Alias: "local-qwen"}
	for i, r := range replicas {
		pool.Endpoints = append(pool.Endpoints, config.LocalInferenceEndpoint{URL: r.URL + "/v1", Device: fmt.Sprintf("MIG-%04d", i+1)})
	}
	if edit != nil {
		edit(&pool)
	}
	c.LocalInference.Pools = []config.LocalInferencePool{pool}
	for _, f := range []string{"local_inference", "routing_strategies", "circuit_breaker"} {
		c.Features[f] = true
	}
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "local-qwen")
	if err := c.ExpandLocalInference(true); err != nil {
		t.Fatal(err)
	}
	for _, provider := range c.Providers {
		addTestTextPrices(c, provider.ID, pool.Model)
	}
	if err := c.ValidateLocalInference(); err != nil {
		t.Fatal(err)
	}
	return s
}

func startLocal(t *testing.T, s *Server) {
	t.Helper()
	s.localTick = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := s.StartLocalInference(ctx)
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func waitReplica(t *testing.T, s *Server, id, state string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, st := range s.local.Load().Status() {
			if st.ID == id && st.State == state {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("replica %s never reached %s: %+v", id, state, s.local.Load().Status())
}

const localChat = `{"model":"local-qwen","messages":[{"role":"user","content":"hi"}]}`

// The pool becomes provider connections and a least_busy alias; a replica
// receives traffic only once its own health check passed, an unhealthy
// one is skipped without an error, and when none is ready the request is
// refused before any send.
func TestLocalInferenceRoutesOnlyToReadyReplicas(t *testing.T) {
	one, two := newFakeReplica(t), newFakeReplica(t)
	s := localFixture(t, nil, one, two)
	c := s.config.Load()
	var alias *config.Model
	for i := range c.Models {
		if c.Models[i].ID == "local-qwen" {
			alias = &c.Models[i]
		}
	}
	if alias == nil || alias.RoutingStrategy != "least_busy" || len(alias.Targets) != 2 || alias.Targets[0].Provider != "qwen-r1" || alias.Targets[1].Model != "qwen05" || alias.Source != config.LocalInferenceSource {
		t.Fatalf("generated alias: %+v", alias)
	}
	if p := s.providerByID(c, "qwen-r2"); p == nil || p.BaseURL != two.URL+"/v1" || p.AuthType() != "none" || p.MetricsPath != "/metrics" || p.Source != config.LocalInferenceSource {
		t.Fatalf("derived provider: %+v", p)
	}

	// No supervisor yet (and so no passed health check): nothing is sent.
	if got := call(s, "POST", "/v1/chat/completions", testToken, localChat); got.Code != 503 || !strings.Contains(got.Body.String(), "replica_not_ready") {
		t.Fatalf("before any probe: %d %s", got.Code, got.Body.String())
	}
	if one.chats.Load()+two.chats.Load() != 0 {
		t.Fatal("a replica that never passed its health check received traffic")
	}

	startLocal(t, s)
	waitReplica(t, s, "qwen-r1", localinference.StateReady)
	waitReplica(t, s, "qwen-r2", localinference.StateReady)
	for range 6 {
		if got := call(s, "POST", "/v1/chat/completions", testToken, localChat); got.Code != 200 {
			t.Fatalf("ready pool: %d %s", got.Code, got.Body.String())
		}
	}
	if one.chats.Load() != 6 {
		// Sequential requests with nothing in flight: least_busy keeps the
		// declared order, so all six go to the first replica.
		t.Fatalf("idle least_busy split: %d / %d", one.chats.Load(), two.chats.Load())
	}

	// The first replica stops answering its health check: it leaves
	// routing with no client error, and its circuit is never involved.
	one.healthy.Store(false)
	waitReplica(t, s, "qwen-r1", localinference.StateUnhealthy)
	before := one.chats.Load()
	for range 4 {
		if got := call(s, "POST", "/v1/chat/completions", testToken, localChat); got.Code != 200 {
			t.Fatalf("one replica down: %d %s", got.Code, got.Body.String())
		}
	}
	if one.chats.Load() != before || two.chats.Load() != 4 {
		t.Fatalf("an unhealthy replica received traffic: %d / %d", one.chats.Load()-before, two.chats.Load())
	}
	text := allMetricsText(s)
	for _, want := range []string{
		`gateway_local_inference_replica_ready{pool="qwen",replica="qwen-r1",backend="vllm"} 0`,
		`gateway_local_inference_replica_ready{pool="qwen",replica="qwen-r2",backend="vllm"} 1`,
		`gateway_local_inference_replica_state{pool="qwen",replica="qwen-r1",backend="vllm",state="unhealthy"} 1`,
		`gateway_local_inference_replica_restarts_total{pool="qwen",replica="qwen-r2",backend="vllm"} 0`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Fatalf("missing %q in\n%s", want, linesWith(text, "gateway_local_inference"))
		}
	}

	two.healthy.Store(false)
	waitReplica(t, s, "qwen-r2", localinference.StateUnhealthy)
	if got := call(s, "POST", "/v1/chat/completions", testToken, localChat); got.Code != 503 || !strings.Contains(got.Body.String(), "replica_not_ready") {
		t.Fatalf("no replica ready: %d %s", got.Code, got.Body.String())
	}

	// Back: routable again without a restart of anything.
	one.healthy.Store(true)
	waitReplica(t, s, "qwen-r1", localinference.StateReady)
	if got := call(s, "POST", "/v1/chat/completions", testToken, localChat); got.Code != 200 {
		t.Fatalf("recovered replica: %d %s", got.Code, got.Body.String())
	}
}

// Under concurrent load least_busy spreads the streams over the replicas
// (one per GPU or MIG slice): with one request held on each, neither
// replica takes them all.
func TestLocalInferenceLeastBusySpreadsConcurrentRequests(t *testing.T) {
	one, two := newFakeReplica(t), newFakeReplica(t)
	one.hold, two.hold = make(chan struct{}), make(chan struct{})
	s := localFixture(t, nil, one, two)
	startLocal(t, s)
	waitReplica(t, s, "qwen-r1", localinference.StateReady)
	waitReplica(t, s, "qwen-r2", localinference.StateReady)
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = call(s, "POST", "/v1/chat/completions", testToken, localChat).Code
		}()
		// Each request is in flight before the next one is routed.
		deadline := time.Now().Add(5 * time.Second)
		for one.chats.Load()+two.chats.Load() != int64(i+1) && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
	}
	if one.chats.Load() != 2 || two.chats.Load() != 2 {
		t.Fatalf("least_busy split of four held requests: %d / %d", one.chats.Load(), two.chats.Load())
	}
	// The replicas count what this gateway has in flight on them.
	inflight := int64(0)
	for _, st := range s.local.Load().Status() {
		inflight += st.InFlight
	}
	if inflight != 4 {
		t.Fatalf("in flight on the replicas: %d", inflight)
	}
	close(one.hold)
	close(two.hold)
	wg.Wait()
	for _, code := range codes {
		if code != 200 {
			t.Fatalf("held requests: %v", codes)
		}
	}
}

// With the flag off nothing is probed, the generated alias is disabled
// and a model an operator wrote over the replicas is refused before any
// send: turning the flag off never breaks the configuration.
func TestLocalInferenceFlagOffSendsNothing(t *testing.T) {
	one := newFakeReplica(t)
	s := localFixture(t, nil, one)
	c := s.config.Load()
	c.Features["local_inference"] = false
	c.Features["provider_metrics_scrape"] = true
	c.Models = append(c.Models, config.Model{ID: "handmade", Targets: []config.Target{{Provider: "qwen-r1", Model: "qwen05"}}})
	c.Keys[0].AllowedModels = append(c.Keys[0].AllowedModels, "handmade")
	if err := c.ExpandLocalInference(true); err != nil {
		t.Fatal(err)
	}
	for _, m := range c.Models {
		if m.ID == "local-qwen" && !m.Disabled {
			t.Fatal("the generated alias is enabled with the flag off")
		}
	}
	startLocal(t, s)
	waitReplica(t, s, "qwen-r1", localinference.StateBlocked)
	if got := call(s, "POST", "/v1/chat/completions", testToken, `{"model":"handmade","messages":[{"role":"user","content":"hi"}]}`); got.Code != 503 || !strings.Contains(got.Body.String(), "replica_not_ready") {
		t.Fatalf("flag off: %d %s", got.Code, got.Body.String())
	}
	if one.probes.Load() != 0 || one.chats.Load() != 0 {
		t.Fatalf("flag off still called the replica: %d probes, %d chats", one.probes.Load(), one.chats.Load())
	}
	if strings.Contains(allMetricsText(s), "gateway_local_inference") {
		t.Fatal("replica series exported with the flag off")
	}
	// Nor is the replica scraped for its metrics while the flag is off.
	s.scrapeProviderMetrics(context.Background())
	if one.scrapes.Load() != 0 {
		t.Fatal("a replica was scraped with local_inference off")
	}
}

// Model-server metrics come through the scrape: the replica is a
// provider with a metrics path, its vllm: series reach /metrics with the
// provider label, and the pool view reads the replica's own load.
func TestLocalInferenceReplicaMetricsThroughTheScrape(t *testing.T) {
	one := newFakeReplica(t)
	s := localFixture(t, func(p *config.LocalInferencePool) { p.APIKeyEnv = "TEST_PROVIDER_KEY" }, one)
	c := s.config.Load()
	c.Features["provider_metrics_scrape"] = true
	if err := c.ValidateProviderMetrics(); err != nil {
		t.Fatal(err)
	}
	startLocal(t, s)
	waitReplica(t, s, "qwen-r1", localinference.StateReady)
	// A registered replica that asks for a key gets it on the probe.
	if got := one.auth.Load(); got != "Bearer upstream-secret" {
		t.Fatalf("probe credential: %q", got)
	}
	s.scrapeProviderMetrics(context.Background())
	if text := allMetricsText(s); !strings.Contains(text, `vllm:num_requests_running{provider="qwen-r1",model_name="qwen05"} 2`+"\n") {
		t.Fatalf("replica series missing:\n%s", linesWith(text, "vllm"))
	}
	raw, _ := json.Marshal(s.localInferenceView(c, 1))
	var view struct {
		Pools []struct {
			Replicas []struct {
				ID    string `json:"id"`
				State string `json:"state"`
				Load  *struct {
					Running float64 `json:"requests_running"`
					Waiting float64 `json:"requests_waiting"`
				} `json:"load"`
				Device *struct {
					ID, Kind string
				} `json:"device"`
				Circuit string `json:"circuit"`
			} `json:"replica_status"`
			EffectiveStrategy string   `json:"effective_routing_strategy"`
			RequiredFlags     []string `json:"required_flags"`
		} `json:"pools"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	r := view.Pools[0].Replicas[0]
	if r.ID != "qwen-r1" || r.State != "ready" || r.Load == nil || r.Load.Running != 2 || r.Load.Waiting != 1 || r.Device == nil || r.Device.ID != "MIG-0001" || r.Device.Kind != "mig" || r.Circuit != "closed" {
		t.Fatalf("replica view: %s", raw)
	}
	if strings.Contains(string(raw), "upstream-secret") {
		t.Fatal("the view carries a credential")
	}
}

func TestLocalInferenceConfigValidation(t *testing.T) {
	boot := config.LocalInferenceConfig{Supervise: true, ModelDirs: []string{"/models"}, ContainerImages: []string{"vllm/vllm-openai:v1"}, Runtimes: config.LocalInferenceRuntimes{LlamaCpp: "/opt/bin/llama-server", Container: "/usr/bin/docker", NvidiaSMI: "/usr/bin/nvidia-smi"}}
	llama := config.LocalInferencePool{ID: "a", Backend: "llama_cpp", Mode: "supervise", Model: "qwen05", Weights: "/models/q.gguf", PortBase: 14201}
	vllm := config.LocalInferencePool{ID: "v", Backend: "vllm", Mode: "supervise", Model: "qwen05", Weights: "/models/qwen", PortBase: 8001, Image: "vllm/vllm-openai:v1", GPU: config.LocalInferenceGPU{Mode: "nvidia", Devices: []string{"MIG-1", "MIG-2"}}, Replicas: 2}
	register := config.LocalInferencePool{ID: "r", Backend: "vllm", Model: "qwen05", Endpoints: []config.LocalInferenceEndpoint{{URL: "http://10.0.0.5:8000/v1"}}}
	if err := boot.ValidatePools([]config.LocalInferencePool{llama, vllm, register}); err != nil {
		t.Fatal(err)
	}
	if flags := vllm.GPUFlags(); strings.Join(flags, ",") != "local_inference_gpu,local_inference_nvidia,local_inference_mig" || llama.GPUFlags() != nil {
		t.Fatalf("flags: %v / %v", flags, llama.GPUFlags())
	}
	edit := func(p config.LocalInferencePool, change func(*config.LocalInferencePool)) config.LocalInferencePool {
		p.GPU.Devices = append([]string(nil), p.GPU.Devices...)
		change(&p)
		return p
	}
	for name, c := range map[string]struct {
		boot  config.LocalInferenceConfig
		pools []config.LocalInferencePool
		want  string
	}{
		"supervise needs the boot opt-in": {config.LocalInferenceConfig{ModelDirs: boot.ModelDirs, Runtimes: boot.Runtimes}, []config.LocalInferencePool{llama}, "local_inference.supervise: true"},
		"runtime not admitted":            {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.Backend = "ollama"; p.Weights = "/models/store" })}, "runtimes.ollama"},
		"weights outside model_dirs":      {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.Weights = "/etc/q.gguf" })}, "inside one of local_inference.model_dirs"},
		"weights sibling prefix":          {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.Weights = "/models-evil/q.gguf" })}, "inside one of local_inference.model_dirs"},
		"weights with parent segment":     {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.Weights = "/models/../etc/q.gguf" })}, "clean absolute path"},
		"image not admitted":              {boot, []config.LocalInferencePool{edit(vllm, func(p *config.LocalInferencePool) { p.Image = "evil/image:latest" })}, "container_images"},
		"more replicas than devices":      {boot, []config.LocalInferencePool{edit(vllm, func(p *config.LocalInferencePool) { p.Replicas = 3 })}, "gpu.share_device: true accepts more with a warning"},
		"device twice":                    {boot, []config.LocalInferencePool{edit(vllm, func(p *config.LocalInferencePool) { p.GPU.Devices = []string{"MIG-1", "MIG-1"} })}, "twice"},
		"device in two pools":             {boot, []config.LocalInferencePool{vllm, edit(vllm, func(p *config.LocalInferencePool) { p.ID = "w"; p.PortBase = 8101 })}, "already bound by pool"},
		"metal replicas without sharing":  {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.GPU.Mode = "metal"; p.Replicas = 3 })}, "share_device"},
		"gpu fields with mode off":        {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.GPU.ShareDevice = true })}, "need gpu.mode"},
		"mlx on the cpu":                  {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.Backend = "mlx" })}, "always runs on the Apple GPU"},
		"port overlap":                    {boot, []config.LocalInferencePool{llama, edit(llama, func(p *config.LocalInferencePool) { p.ID = "b" })}, "already used by pool"},
		"extra args take the model":       {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.ExtraArgs = []string{"--model-url=https://example.org/x.gguf"} })}, "never downloads weights"},
		"extra args take the host":        {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.ExtraArgs = []string{"--host", "0.0.0.0"} })}, "may not set --host"},
		"register with supervise fields":  {boot, []config.LocalInferencePool{edit(register, func(p *config.LocalInferencePool) { p.Weights = "/models/q.gguf" })}, "belong to mode supervise"},
		"register without endpoints":      {boot, []config.LocalInferencePool{edit(register, func(p *config.LocalInferencePool) { p.Endpoints = nil })}, "needs 1 to 16 endpoints"},
		"endpoint with credentials": {boot, []config.LocalInferencePool{edit(register, func(p *config.LocalInferencePool) {
			p.Endpoints = []config.LocalInferenceEndpoint{{URL: "http://u:p@10.0.0.5/v1"}}
		})}, "without credentials"},
		"two pools discover the devices":   {boot, []config.LocalInferencePool{edit(vllm, func(p *config.LocalInferencePool) { p.GPU.Devices = nil }), edit(vllm, func(p *config.LocalInferencePool) { p.ID = "w"; p.PortBase = 8101; p.GPU.Devices = nil })}, "already discovers"},
		"memory fraction out of bounds":    {boot, []config.LocalInferencePool{edit(vllm, func(p *config.LocalInferencePool) { p.GPU.MemoryFraction = 0.99 })}, "0.05 to 0.95"},
		"bad id":                           {boot, []config.LocalInferencePool{edit(llama, func(p *config.LocalInferencePool) { p.ID = "A_b" })}, "id must be"},
		"relative runtime is a boot error": {config.LocalInferenceConfig{Runtimes: config.LocalInferenceRuntimes{LlamaCpp: "llama-server"}}, nil, ""},
		"duplicate pool":                   {boot, []config.LocalInferencePool{register, register}, "declared twice"},
		"bad duration":                     {boot, []config.LocalInferencePool{edit(register, func(p *config.LocalInferencePool) { p.Health.Interval = "10ms" })}, "health.interval"},
		"discovery next to named devices":  {boot, []config.LocalInferencePool{vllm, edit(vllm, func(p *config.LocalInferencePool) { p.ID = "w"; p.PortBase = 8101; p.GPU.Devices = nil })}, "names its own"},
		"shared fraction over the device": {boot, []config.LocalInferencePool{edit(vllm, func(p *config.LocalInferencePool) {
			p.GPU.Devices = []string{"GPU-1"}
			p.GPU.ShareDevice = true
			p.GPU.MemoryFraction = 0.6
		})}, "more than the device has"},
		"one alias for two pools": {boot, []config.LocalInferencePool{edit(register, func(p *config.LocalInferencePool) { p.Alias = "same" }), edit(register, func(p *config.LocalInferencePool) {
			p.ID = "r2"
			p.Alias = "same"
			p.Endpoints = []config.LocalInferenceEndpoint{{URL: "http://10.0.0.6:8000/v1"}}
		})}, "one alias belongs to one pool"},
		"alias strategy outside the choice": {boot, []config.LocalInferencePool{edit(register, func(p *config.LocalInferencePool) { p.RoutingStrategy = "cost" })}, "least_busy or ordered"},
	} {
		err := c.boot.ValidatePools(c.pools)
		if name == "relative runtime is a boot error" {
			cfg := &config.Config{LocalInference: c.boot}
			if err := cfg.ValidateLocalInference(); err == nil || !strings.Contains(err.Error(), "clean absolute path") {
				t.Fatalf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: got %v, want %q", name, err, c.want)
		}
	}
	// What reaches a command line or sends a variable of the gateway's
	// environment is the YAML's alone: the API may only repeat it for the
	// same pool with the same executable, weights, image and endpoints.
	yaml := config.LocalInferenceConfig{Pools: []config.LocalInferencePool{
		edit(llama, func(p *config.LocalInferencePool) { p.ExtraArgs = []string{"-t", "8"} }),
		edit(register, func(p *config.LocalInferencePool) { p.APIKeyEnv = "REPLICA_KEY" }),
	}}
	for name, c := range map[string]struct {
		pool config.LocalInferencePool
		ok   bool
	}{
		"unchanged arguments":             {yaml.Pools[0], true},
		"unchanged key variable":          {yaml.Pools[1], true},
		"no bound field at all":           {edit(llama, func(p *config.LocalInferencePool) { p.Weights = "/models/other.gguf" }), true},
		"arguments on another backend":    {edit(yaml.Pools[0], func(p *config.LocalInferencePool) { p.Backend = "ollama" }), false},
		"arguments on other weights":      {edit(yaml.Pools[0], func(p *config.LocalInferencePool) { p.Weights = "/models/other.gguf" }), false},
		"arguments under another pool ID": {edit(yaml.Pools[0], func(p *config.LocalInferencePool) { p.ID = "b" }), false},
		"key sent to another endpoint": {edit(yaml.Pools[1], func(p *config.LocalInferencePool) {
			p.Endpoints = []config.LocalInferenceEndpoint{{URL: "https://elsewhere.example/v1"}}
		}), false},
		"another variable":                 {edit(yaml.Pools[1], func(p *config.LocalInferencePool) { p.APIKeyEnv = "GATEWAY_DATABASE_URL" }), false},
		"a variable on an undeclared pool": {edit(register, func(p *config.LocalInferencePool) { p.ID = "new"; p.APIKeyEnv = "REPLICA_KEY" }), false},
	} {
		if err := yaml.BootBound(c.pool); (err == nil) != c.ok {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A YAML provider may not take a replica's ID; a stored override may
	// not stop a refresh, so the replica replaces it there.
	cfg := &config.Config{Features: map[string]bool{"local_inference": true}, Providers: []config.Provider{{ID: "r-r1", Protocol: "openai", BaseURL: "https://example.org/v1"}}, LocalInference: config.LocalInferenceConfig{Pools: []config.LocalInferencePool{register}}}
	if err := cfg.ExpandLocalInference(true); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("collision at boot: %v", err)
	}
	if err := cfg.ExpandLocalInference(false); err != nil || len(cfg.Providers) != 1 || cfg.Providers[0].Source != config.LocalInferenceSource {
		t.Fatalf("collision in a candidate: %v %+v", err, cfg.Providers)
	}
	// Expanding twice derives the same thing once.
	_ = cfg.ExpandLocalInference(false)
	if len(cfg.Providers) != 1 {
		t.Fatalf("expansion is not idempotent: %+v", cfg.Providers)
	}
	// A shared device defaults the generated alias to ordered.
	shared := edit(vllm, func(p *config.LocalInferencePool) {
		p.GPU.ShareDevice = true
		p.Alias = "shared"
		p.GPU.Devices = []string{"GPU-1"}
	})
	cfg = &config.Config{Features: map[string]bool{"local_inference": true}, LocalInference: config.LocalInferenceConfig{Pools: []config.LocalInferencePool{shared}}}
	_ = cfg.ExpandLocalInference(true)
	if len(cfg.Models) != 1 || cfg.Models[0].RoutingStrategy != "" || len(cfg.Models[0].Targets) != 2 {
		t.Fatalf("shared-device alias: %+v", cfg.Models)
	}
}
