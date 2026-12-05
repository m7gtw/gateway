package config

import (
	"fmt"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Local inference (local_inference). The gateway registers the
// replicas of self-hosted model servers and, when the operator allows it at
// boot, starts, stops, health-checks and restarts them.
//
// Trust boundary:
// what may be executed is decided in the YAML alone. Supervise, Runtimes,
// ModelDirs and ContainerImages are boot settings the admin API can read
// and never change; a pool written through the API can only combine them.
// The gateway builds every argument itself from typed fields, runs no
// shell and never downloads weights or installs a model server.
type LocalInferenceConfig struct {
	// Supervise lets this process start model servers. Off (default): every
	// pool must be mode register. Boot setting, YAML only.
	Supervise bool `yaml:"supervise" json:"supervise"`
	// Runtimes are the absolute paths of the executables the gateway may
	// start, one per kind. Boot setting, YAML only.
	Runtimes LocalInferenceRuntimes `yaml:"runtimes" json:"runtimes"`
	// ModelDirs are the directories weights may be read from: a pool's
	// weights path must be inside one of them. Boot setting, YAML only.
	ModelDirs []string `yaml:"model_dirs" json:"model_dirs"`
	// ContainerImages are the images a vllm pool may run, written exactly
	// as the pool names them. Boot setting, YAML only.
	ContainerImages []string `yaml:"container_images" json:"container_images"`
	// Pools are the replica pools. YAML, or a console override that
	// replaces the whole list.
	Pools []LocalInferencePool `yaml:"pools" json:"pools"`
	// Source is yaml or console, for the admin view.
	Source string `yaml:"-" json:"-"`
}

// LocalInferenceRuntimes names one executable per kind; empty means the
// kind is not admitted on this host.
type LocalInferenceRuntimes struct {
	LlamaCpp  string `yaml:"llama_cpp" json:"llama_cpp"`
	MLX       string `yaml:"mlx" json:"mlx"`
	Ollama    string `yaml:"ollama" json:"ollama"`
	Container string `yaml:"container" json:"container"`
	NvidiaSMI string `yaml:"nvidia_smi" json:"nvidia_smi"`
}

// LocalInferencePool is a set of equal replicas of one model on one backend.
type LocalInferencePool struct {
	ID string `yaml:"id" json:"id"`
	// Backend is llama_cpp, mlx, ollama or vllm.
	Backend string `yaml:"backend" json:"backend"`
	// Mode is register (default: the operator runs the servers, the gateway
	// health-checks and routes) or supervise (the gateway starts them).
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Model is the model name the replicas serve; it is what the gateway
	// sends upstream.
	Model string `yaml:"model" json:"model"`
	// Alias, when set, makes the gateway declare a chat model with this ID
	// over every replica of the pool, unless a model with that ID exists.
	Alias string `yaml:"alias,omitempty" json:"alias,omitempty"`
	// RoutingStrategy of the generated alias: least_busy (default) or
	// ordered (default with gpu.share_device).
	RoutingStrategy string `yaml:"routing_strategy,omitempty" json:"routing_strategy,omitempty"`
	// Weights is where the operator put the model, inside model_dirs:
	// a .gguf file (llama_cpp), a model directory (mlx, vllm) or the model
	// store directory (ollama). Supervise only.
	Weights string `yaml:"weights,omitempty" json:"weights,omitempty"`
	// Replicas is how many servers a supervised pool runs (1..16; default 1).
	Replicas int `yaml:"replicas,omitempty" json:"replicas,omitempty"`
	// Slots is the parallel requests one replica serves (0: the server's
	// default; 1..256). Supervise only.
	Slots int `yaml:"slots,omitempty" json:"slots,omitempty"`
	// ContextTokens is the context window per replica (0: the server's
	// default; 256..1048576). Supervise only.
	ContextTokens int `yaml:"context_tokens,omitempty" json:"context_tokens,omitempty"`
	// PortBase is the loopback port of replica 1; replica n listens on
	// port_base+n-1. Supervise only.
	PortBase int `yaml:"port_base,omitempty" json:"port_base,omitempty"`
	// Image is the container image of a supervised vllm pool, one of
	// container_images.
	Image string            `yaml:"image,omitempty" json:"image,omitempty"`
	GPU   LocalInferenceGPU `yaml:"gpu,omitempty" json:"gpu,omitempty"`
	// Endpoints are the replicas of a register pool, one base URL each.
	Endpoints []LocalInferenceEndpoint `yaml:"endpoints,omitempty" json:"endpoints,omitempty"`
	// APIKeyEnv names the environment variable holding the bearer key the
	// registered replicas ask for; empty sends no credential.
	APIKeyEnv string                `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Health    LocalInferenceHealth  `yaml:"health,omitempty" json:"health,omitempty"`
	Restart   LocalInferenceRestart `yaml:"restart,omitempty" json:"restart,omitempty"`
	// StopGrace is how long a stop waits for requests in flight and then
	// for the process to end before it is killed (1s..5m; default 10s).
	StopGrace string `yaml:"stop_grace,omitempty" json:"stop_grace,omitempty"`
	// ScrapeMetrics declares the replicas' own metrics path for the model
	// server metrics scrape (provider_metrics_scrape). Default true on
	// llama_cpp and vllm, which publish Prometheus metrics.
	ScrapeMetrics *bool `yaml:"scrape_metrics,omitempty" json:"scrape_metrics,omitempty"`
	// ExtraArgs are appended to the model server's arguments. YAML only.
	ExtraArgs []string `yaml:"extra_args,omitempty" json:"extra_args,omitempty"`
	Disabled  bool     `yaml:"disabled,omitempty" json:"disabled,omitempty"`
}

// LocalInferenceGPU is how a pool uses GPUs. Every mode but off needs its
// feature flags (see LocalInferenceGPUFlags).
type LocalInferenceGPU struct {
	// Mode is off (default: CPU only), metal or nvidia.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Devices binds one replica to each entry: GPU or MIG UUIDs or GPU
	// indexes. Empty with mode nvidia: discovered with nvidia_smi.
	Devices []string `yaml:"devices,omitempty" json:"devices,omitempty"`
	// ShareDevice allows more replicas than devices (several replicas on
	// one GPU without MIG). Accepted with a warning.
	ShareDevice bool `yaml:"share_device,omitempty" json:"share_device,omitempty"`
	// MemoryFraction is the share of the device's memory one vllm replica
	// may take (0.05..0.95). Zero: 0.85 of a whole GPU, 0.70 of a MIG
	// slice, divided by the replicas sharing the device.
	MemoryFraction float64 `yaml:"memory_fraction,omitempty" json:"memory_fraction,omitempty"`
}

type LocalInferenceEndpoint struct {
	// URL is the replica's OpenAI-compatible base URL, such as
	// http://10.0.0.5:8000/v1.
	URL string `yaml:"url" json:"url"`
	// Device is a label for the GPU or MIG slice behind the replica, shown
	// in status; the gateway does not bind a registered replica.
	Device string `yaml:"device,omitempty" json:"device,omitempty"`
}

type LocalInferenceHealth struct {
	// Path is probed on the replica's origin (default per backend).
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
	// Interval between probes (1s..5m; default 5s).
	Interval string `yaml:"interval,omitempty" json:"interval,omitempty"`
	// ReadyTimeout is how long a started replica may take to answer its
	// first healthy probe before it is restarted (5s..1h; default 5m).
	ReadyTimeout string `yaml:"ready_timeout,omitempty" json:"ready_timeout,omitempty"`
	// UnhealthyAfter is the consecutive failed probes that take a ready
	// replica out of routing (1..20; default 3).
	UnhealthyAfter int `yaml:"unhealthy_after,omitempty" json:"unhealthy_after,omitempty"`
}

type LocalInferenceRestart struct {
	// Backoff is the wait before the first restart; it doubles up to one
	// minute (500ms..1m; default 2s).
	Backoff string `yaml:"backoff,omitempty" json:"backoff,omitempty"`
	// MaxPerHour is the restarts after which the replica is left failed
	// until an operator starts it (1..60; default 6).
	MaxPerHour int `yaml:"max_per_hour,omitempty" json:"max_per_hour,omitempty"`
}

const (
	MaxLocalInferencePools    = 16
	MaxLocalInferenceReplicas = 16
	// MaxLocalInferenceTotal bounds the replicas of all pools: each one is
	// a provider connection, a probe loop and a metrics target.
	MaxLocalInferenceTotal = 32
	// LocalInferenceSource marks the provider connections and the model
	// aliases the gateway derives from pools; they are never stored.
	LocalInferenceSource = "local_inference"
	// LocalInferenceHost is where every supervised replica listens: the
	// gateway is the only way in.
	LocalInferenceHost = "127.0.0.1"
)

var (
	localPoolID       = lazyregexp.New(`^[a-z][a-z0-9-]{0,39}$`)
	localModelName    = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	localImage        = lazyregexp.New(`^[a-z0-9][a-z0-9._/:@-]{0,254}$`)
	localDevice       = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,95}$`)
	localEnvName      = lazyregexp.New(`^[A-Z_][A-Z0-9_]{0,127}$`)
	localHealthPath   = lazyregexp.New(`^/[A-Za-z0-9._~/-]{0,127}$`)
	localBackends     = []string{"llama_cpp", "mlx", "ollama", "vllm"}
	localGPUModes     = []string{"off", "metal", "nvidia"}
	localOwnedArgs    = []string{"-m", "--model", "--host", "--port", "--api-key", "--api-key-file", "-hf", "-hfr", "--hf-repo", "-hff", "--hf-file", "-hfd", "-hfrd", "--hf-repo-draft", "-hfv", "-hfrv", "--hf-repo-v", "-hffv", "--hf-file-v", "-hft", "--hf-token", "-mu", "--model-url", "-mmu", "--mmproj-url", "-dr", "--docker-repo", "--served-model-name", "--served-model", "--download-dir", "--adapter-path", "--draft-model"}
	localMetricsPaths = map[string]string{"llama_cpp": "/metrics", "vllm": "/metrics"}
	localHealthPaths  = map[string]string{"llama_cpp": "/health", "vllm": "/health", "mlx": "/health", "ollama": "/api/version"}
)

// LocalInferenceFlags are the feature flags of local inference, in the
// order the console shows them.
var LocalInferenceFlags = []string{"local_inference", "local_inference_gpu", "local_inference_metal", "local_inference_nvidia", "local_inference_mig"}

func (p LocalInferencePool) ModeName() string {
	if p.Mode == "" {
		return "register"
	}
	return p.Mode
}

func (p LocalInferencePool) Supervised() bool { return p.ModeName() == "supervise" }

func (p LocalInferencePool) GPUMode() string {
	if p.GPU.Mode == "" {
		return "off"
	}
	return p.GPU.Mode
}

// ReplicaCount is the number of replicas the pool declares.
func (p LocalInferencePool) ReplicaCount() int {
	if !p.Supervised() {
		return len(p.Endpoints)
	}
	if p.Replicas == 0 {
		return 1
	}
	return p.Replicas
}

// ReplicaID is the provider connection ID of replica n (1-based).
func (p LocalInferencePool) ReplicaID(n int) string { return p.ID + "-r" + strconv.Itoa(n) }

// ReplicaBaseURL is replica n's OpenAI-compatible base URL.
func (p LocalInferencePool) ReplicaBaseURL(n int) string {
	if !p.Supervised() {
		return p.Endpoints[n-1].URL
	}
	return "http://" + LocalInferenceHost + ":" + strconv.Itoa(p.PortBase+n-1) + "/v1"
}

// LocalInferenceMLXModel is the only model name an mlx_lm server answers
// for the weights it was started with; any other name makes it look the
// name up as a repository.
const LocalInferenceMLXModel = "default_model"

// UpstreamModel is the model name the gateway sends to the pool's
// replicas: the pool's model, except on a supervised mlx pool.
func (p LocalInferencePool) UpstreamModel() string {
	if p.Backend == "mlx" && p.Supervised() {
		return LocalInferenceMLXModel
	}
	return p.Model
}

// MetricsPath is the replicas' own metrics path, or empty.
func (p LocalInferencePool) MetricsPath() string {
	if p.ScrapeMetrics != nil && !*p.ScrapeMetrics {
		return ""
	}
	return localMetricsPaths[p.Backend]
}

func (p LocalInferencePool) HealthPath() string {
	if p.Health.Path != "" {
		return p.Health.Path
	}
	return localHealthPaths[p.Backend]
}

func (p LocalInferencePool) HealthInterval() time.Duration {
	d, _ := boundedDuration(p.Health.Interval, 5*time.Second, time.Second, 5*time.Minute)
	return d
}

func (p LocalInferencePool) ReadyTimeout() time.Duration {
	d, _ := boundedDuration(p.Health.ReadyTimeout, 5*time.Minute, 5*time.Second, time.Hour)
	return d
}

func (p LocalInferencePool) UnhealthyAfter() int {
	if p.Health.UnhealthyAfter == 0 {
		return 3
	}
	return p.Health.UnhealthyAfter
}

func (p LocalInferencePool) RestartBackoff() time.Duration {
	d, _ := boundedDuration(p.Restart.Backoff, 2*time.Second, 500*time.Millisecond, time.Minute)
	return d
}

func (p LocalInferencePool) RestartsPerHour() int {
	if p.Restart.MaxPerHour == 0 {
		return 6
	}
	return p.Restart.MaxPerHour
}

func (p LocalInferencePool) StopGraceDuration() time.Duration {
	d, _ := boundedDuration(p.StopGrace, 10*time.Second, time.Second, 5*time.Minute)
	return d
}

// AliasStrategy is the routing strategy of the generated alias: least_busy
// across replicas that each have their own device (or none), ordered when
// they share one, where spreading costs throughput until one server
// saturates (measured on NVIDIA; https://m7gtw.com/docs/features/local-inference-vllm/).
func (p LocalInferencePool) AliasStrategy() string {
	if p.RoutingStrategy != "" {
		return p.RoutingStrategy
	}
	if p.GPU.ShareDevice {
		return "ordered"
	}
	return "least_busy"
}

// GPUFlags are the feature flags the pool's GPU settings need; nil for a
// CPU-only pool.
func (p LocalInferencePool) GPUFlags() []string {
	var flags []string
	switch p.GPUMode() {
	case "metal":
		flags = []string{"local_inference_gpu", "local_inference_metal"}
	case "nvidia":
		flags = []string{"local_inference_gpu", "local_inference_nvidia"}
	default:
		return nil
	}
	if p.UsesMIG() {
		flags = append(flags, "local_inference_mig")
	}
	return flags
}

// UsesMIG reports whether a device the pool names is a MIG slice. A pool
// that discovers its devices learns it when it starts.
func (p LocalInferencePool) UsesMIG() bool {
	for _, d := range p.GPU.Devices {
		if LocalInferenceMIGDevice(d) {
			return true
		}
	}
	for _, e := range p.Endpoints {
		if LocalInferenceMIGDevice(e.Device) {
			return true
		}
	}
	return false
}

// LocalInferenceMIGDevice tells a MIG slice from a whole GPU by its name.
func LocalInferenceMIGDevice(device string) bool { return strings.HasPrefix(device, "MIG-") }

// Warnings are the notes a valid pool still deserves, shown in status and
// logged once when the pool is applied.
func (p LocalInferencePool) Warnings() []string {
	var out []string
	if p.GPU.ShareDevice && p.GPUMode() != "off" && p.ReplicaCount() > 1 {
		out = append(out, "share_device: several replicas share one GPU without MIG. The gain depends on load: on NVIDIA, two replicas on one card served about half the tokens per second of one replica at low and middle load and only won once one server was saturated. One replica per GPU or MIG slice is the norm.")
	}
	if p.GPUMode() == "off" && p.Backend == "ollama" && p.Supervised() {
		out = append(out, "ollama decides GPU use itself: with gpu.mode off the gateway starts it with no layers offloaded (verified on 0.40.18); check `ollama ps` on another version.")
	}
	return out
}

// RuntimePath is the admitted executable for a pool's backend.
func (l LocalInferenceConfig) RuntimePath(backend string) string {
	switch backend {
	case "llama_cpp":
		return l.Runtimes.LlamaCpp
	case "mlx":
		return l.Runtimes.MLX
	case "ollama":
		return l.Runtimes.Ollama
	case "vllm":
		return l.Runtimes.Container
	}
	return ""
}

// CloneLocalInferencePools returns pools the caller may keep and change.
func CloneLocalInferencePools(in []LocalInferencePool) []LocalInferencePool {
	if in == nil {
		return nil
	}
	out := make([]LocalInferencePool, len(in))
	for i, p := range in {
		p.GPU.Devices = slices.Clone(p.GPU.Devices)
		p.Endpoints = slices.Clone(p.Endpoints)
		p.ExtraArgs = slices.Clone(p.ExtraArgs)
		if p.ScrapeMetrics != nil {
			v := *p.ScrapeMetrics
			p.ScrapeMetrics = &v
		}
		out[i] = p
	}
	return out
}

func localAbsPath(p string) bool {
	return p != "" && len(p) <= 1024 && filepath.IsAbs(p) && filepath.Clean(p) == p && strings.IndexFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}

// WeightsAdmitted reports whether path is inside one of model_dirs. The
// supervisor checks again, after resolving links, when it starts a replica.
func (l LocalInferenceConfig) WeightsAdmitted(path string) bool {
	for _, dir := range l.ModelDirs {
		if path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// ValidateLocalInference checks the boot settings and every pool, even
// with the flag off.
func (c *Config) ValidateLocalInference() error {
	l := c.LocalInference
	for name, path := range map[string]string{"llama_cpp": l.Runtimes.LlamaCpp, "mlx": l.Runtimes.MLX, "ollama": l.Runtimes.Ollama, "container": l.Runtimes.Container, "nvidia_smi": l.Runtimes.NvidiaSMI} {
		if path != "" && !localAbsPath(path) {
			return fmt.Errorf("local_inference.runtimes.%s must be a clean absolute path", name)
		}
	}
	if len(l.ModelDirs) > 16 {
		return fmt.Errorf("local_inference.model_dirs takes at most 16 directories")
	}
	for _, dir := range l.ModelDirs {
		if !localAbsPath(dir) || dir == string(filepath.Separator) {
			return fmt.Errorf("local_inference.model_dirs %q must be a clean absolute directory other than the root", dir)
		}
	}
	if len(l.ContainerImages) > 16 {
		return fmt.Errorf("local_inference.container_images takes at most 16 images")
	}
	for _, image := range l.ContainerImages {
		if !localImage.MatchString(image) {
			return fmt.Errorf("local_inference.container_images %q is not an image reference", image)
		}
	}
	return l.ValidatePools(l.Pools)
}

// ValidatePools checks a pool list against the boot settings: the YAML's
// own list, or one proposed through the admin API.
func (l LocalInferenceConfig) ValidatePools(pools []LocalInferencePool) error {
	if len(pools) > MaxLocalInferencePools {
		return fmt.Errorf("local_inference.pools takes at most %d pools", MaxLocalInferencePools)
	}
	ids, ports, urls, devices, total, discovering := map[string]bool{}, map[int]string{}, map[string]string{}, map[string]string{}, 0, ""
	aliases, naming := map[string]string{}, ""
	for _, p := range pools {
		if !localPoolID.MatchString(p.ID) {
			return fmt.Errorf("local_inference pool %q: id must be 1 to 40 lowercase letters, digits and hyphens, starting with a letter", p.ID)
		}
		if ids[p.ID] {
			return fmt.Errorf("local_inference pool %q is declared twice", p.ID)
		}
		ids[p.ID] = true
		fail := func(format string, args ...any) error {
			return fmt.Errorf("local_inference pool %q: "+format, append([]any{p.ID}, args...)...)
		}
		if !slices.Contains(localBackends, p.Backend) {
			return fail("backend must be llama_cpp, mlx, ollama or vllm")
		}
		if p.Mode != "" && p.Mode != "register" && p.Mode != "supervise" {
			return fail("mode must be register or supervise")
		}
		if !localModelName.MatchString(p.Model) {
			return fail("model must be the served model name, 1 to 128 letters, digits and ._:/- characters")
		}
		if p.Alias != "" && !localModelName.MatchString(p.Alias) {
			return fail("alias must be 1 to 128 letters, digits and ._:/- characters")
		}
		if p.Alias != "" {
			if other, taken := aliases[p.Alias]; taken {
				return fail("alias %q is already generated by pool %q; one alias belongs to one pool", p.Alias, other)
			}
			aliases[p.Alias] = p.ID
		}
		if p.RoutingStrategy != "" && p.RoutingStrategy != "least_busy" && p.RoutingStrategy != "ordered" {
			return fail("routing_strategy must be least_busy or ordered")
		}
		if !slices.Contains(localGPUModes, p.GPUMode()) {
			return fail("gpu.mode must be off, metal or nvidia")
		}
		if p.Backend == "mlx" && p.Supervised() && p.GPUMode() != "metal" {
			return fail("the mlx backend always runs on the Apple GPU: set gpu.mode to metal")
		}
		if p.Backend == "vllm" && p.GPUMode() == "metal" || p.Backend == "mlx" && p.GPUMode() == "nvidia" {
			return fail("gpu.mode %s does not apply to the %s backend", p.GPUMode(), p.Backend)
		}
		if p.GPUMode() == "off" && (len(p.GPU.Devices) > 0 || p.GPU.ShareDevice || p.GPU.MemoryFraction != 0) {
			return fail("gpu.devices, gpu.share_device and gpu.memory_fraction need gpu.mode metal or nvidia")
		}
		if p.GPU.MemoryFraction != 0 && (p.GPU.MemoryFraction < 0.05 || p.GPU.MemoryFraction > 0.95) {
			return fail("gpu.memory_fraction must be from 0.05 to 0.95")
		}
		if p.GPU.MemoryFraction != 0 && p.Backend != "vllm" {
			return fail("gpu.memory_fraction applies to the vllm backend only")
		}
		if len(p.GPU.Devices) > MaxLocalInferenceReplicas {
			return fail("gpu.devices takes at most %d devices", MaxLocalInferenceReplicas)
		}
		if p.GPUMode() == "metal" && len(p.GPU.Devices) > 0 {
			return fail("gpu.devices does not apply to gpu.mode metal: an Apple Silicon host has one GPU")
		}
		seenDevice := map[string]bool{}
		for _, d := range p.GPU.Devices {
			if !localDevice.MatchString(d) {
				return fail("gpu.devices %q is not a GPU index, a GPU UUID or a MIG UUID", d)
			}
			if seenDevice[d] {
				return fail("gpu.devices lists %q twice; use gpu.share_device to put several replicas on one device", d)
			}
			seenDevice[d] = true
			if other, taken := devices[d]; taken && other != p.ID {
				return fail("gpu.devices %q is already bound by pool %q", d, other)
			}
			devices[d] = p.ID
		}
		for label, v := range map[string]string{"health.interval": p.Health.Interval, "health.ready_timeout": p.Health.ReadyTimeout, "restart.backoff": p.Restart.Backoff, "stop_grace": p.StopGrace} {
			if v == "" {
				continue
			}
			var ok bool
			switch label {
			case "health.interval":
				_, ok = boundedDuration(v, 0, time.Second, 5*time.Minute)
			case "health.ready_timeout":
				_, ok = boundedDuration(v, 0, 5*time.Second, time.Hour)
			case "restart.backoff":
				_, ok = boundedDuration(v, 0, 500*time.Millisecond, time.Minute)
			default:
				_, ok = boundedDuration(v, 0, time.Second, 5*time.Minute)
			}
			if !ok {
				return fail("%s is not a duration inside its bounds", label)
			}
		}
		if p.Health.Path != "" && (!localHealthPath.MatchString(p.Health.Path) || strings.Contains(p.Health.Path, "//") || strings.Contains(p.Health.Path, "/../") || strings.HasSuffix(p.Health.Path, "/..")) {
			return fail("health.path must be an absolute path of letters, digits and ._~/- characters")
		}
		if p.Health.UnhealthyAfter < 0 || p.Health.UnhealthyAfter > 20 {
			return fail("health.unhealthy_after must be from 1 to 20")
		}
		if p.Restart.MaxPerHour < 0 || p.Restart.MaxPerHour > 60 {
			return fail("restart.max_per_hour must be from 1 to 60")
		}
		if p.Supervised() {
			if !l.Supervise {
				return fail("mode supervise needs local_inference.supervise: true in the gateway YAML")
			}
			if l.RuntimePath(p.Backend) == "" {
				name := p.Backend
				if p.Backend == "vllm" {
					name = "container"
				}
				return fail("mode supervise needs local_inference.runtimes.%s", name)
			}
			if len(p.Endpoints) > 0 || p.APIKeyEnv != "" {
				return fail("endpoints and api_key_env belong to mode register")
			}
			if p.Replicas < 0 || p.Replicas > MaxLocalInferenceReplicas {
				return fail("replicas must be from 1 to %d", MaxLocalInferenceReplicas)
			}
			if p.Slots < 0 || p.Slots > 256 {
				return fail("slots must be from 1 to 256")
			}
			if p.ContextTokens != 0 && (p.ContextTokens < 256 || p.ContextTokens > 1<<20) {
				return fail("context_tokens must be from 256 to 1048576")
			}
			if p.ContextTokens != 0 && p.Backend == "mlx" {
				return fail("context_tokens does not apply to the mlx backend: its server takes the model's own window")
			}
			if p.PortBase < 1024 || p.PortBase+p.ReplicaCount()-1 > 65535 {
				return fail("port_base must be from 1024 to 65535 with room for every replica")
			}
			if !localAbsPath(p.Weights) || !l.WeightsAdmitted(p.Weights) {
				return fail("weights must be a clean absolute path inside one of local_inference.model_dirs")
			}
			if p.Backend == "llama_cpp" && !strings.HasSuffix(p.Weights, ".gguf") {
				return fail("weights of a llama_cpp pool must be a .gguf file")
			}
			if p.Backend == "vllm" {
				if !slices.Contains(l.ContainerImages, p.Image) {
					return fail("image must be one of local_inference.container_images")
				}
			} else if p.Image != "" {
				return fail("image applies to the vllm backend only")
			}
			if p.GPUMode() != "off" && !p.GPU.ShareDevice {
				have := len(p.GPU.Devices)
				if p.GPUMode() == "metal" {
					have = 1
				}
				if have > 0 && p.ReplicaCount() > have {
					return fail("%d replicas need %d devices and gpu lists %d; one replica per GPU or MIG slice is the rule, and gpu.share_device: true accepts more with a warning", p.ReplicaCount(), p.ReplicaCount(), have)
				}
			}
			if p.GPUMode() == "nvidia" && len(p.GPU.Devices) == 0 {
				if l.Runtimes.NvidiaSMI == "" {
					return fail("gpu.mode nvidia needs gpu.devices, or local_inference.runtimes.nvidia_smi to discover them")
				}
				// Discovery hands every device of the host to one pool.
				if discovering != "" {
					return fail("pool %q already discovers the host's devices; name gpu.devices in each pool to split them", discovering)
				}
				discovering = p.ID
			} else if p.GPUMode() == "nvidia" {
				naming = p.ID
			}
			if p.GPU.MemoryFraction != 0 && p.GPU.ShareDevice {
				// Replicas on one device must fit in it together.
				per := p.ReplicaCount()
				if n := len(p.GPU.Devices); n > 0 {
					per = (p.ReplicaCount() + n - 1) / n
				}
				if float64(per)*p.GPU.MemoryFraction > 0.95 {
					return fail("gpu.memory_fraction %.2f for %d replicas on one device asks for more than the device has; leave it unset to divide the default", p.GPU.MemoryFraction, per)
				}
			}
			if len(p.ExtraArgs) > 32 {
				return fail("extra_args takes at most 32 arguments")
			}
			for _, a := range p.ExtraArgs {
				if a == "" || len(a) > 256 || strings.IndexFunc(a, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
					return fail("extra_args entries must be 1 to 256 printable characters")
				}
				name, _, _ := strings.Cut(a, "=")
				if slices.Contains(localOwnedArgs, name) {
					return fail("extra_args may not set %s: the gateway owns the model, the address, the credential and never downloads weights", name)
				}
			}
			for n := 1; n <= p.ReplicaCount(); n++ {
				port := p.PortBase + n - 1
				if other, taken := ports[port]; taken {
					return fail("port %d is already used by pool %q", port, other)
				}
				ports[port] = p.ID
			}
		} else {
			if len(p.Endpoints) == 0 || len(p.Endpoints) > MaxLocalInferenceReplicas {
				return fail("mode register needs 1 to %d endpoints", MaxLocalInferenceReplicas)
			}
			if p.Weights != "" || p.Replicas != 0 || p.Slots != 0 || p.ContextTokens != 0 || p.PortBase != 0 || p.Image != "" || len(p.ExtraArgs) > 0 || len(p.GPU.Devices) > 0 || p.GPU.MemoryFraction != 0 {
				return fail("weights, replicas, slots, context_tokens, port_base, image, extra_args, gpu.devices and gpu.memory_fraction belong to mode supervise; a registered replica names its device in endpoints[].device")
			}
			if p.APIKeyEnv != "" && !localEnvName.MatchString(p.APIKeyEnv) {
				return fail("api_key_env must be an environment variable name")
			}
			for _, e := range p.Endpoints {
				u, err := url.Parse(e.URL)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(e.URL) > 512 {
					return fail("endpoints url %q must be an http or https base URL without credentials, query or fragment", e.URL)
				}
				if other, taken := urls[e.URL]; taken {
					return fail("endpoint %q is already registered by pool %q", e.URL, other)
				}
				urls[e.URL] = p.ID
				if e.Device != "" && !localDevice.MatchString(e.Device) {
					return fail("endpoints device %q is not a device label", e.Device)
				}
			}
		}
		total += p.ReplicaCount()
	}
	if discovering != "" && naming != "" {
		return fmt.Errorf("local_inference pool %q discovers the host's devices while pool %q names its own; name gpu.devices in every pool to split a host", discovering, naming)
	}
	if total > MaxLocalInferenceTotal {
		return fmt.Errorf("local_inference pools declare %d replicas; at most %d", total, MaxLocalInferenceTotal)
	}
	return nil
}

// ExpandLocalInference derives, from the pools, one provider connection
// per replica and the generated aliases. It is idempotent: what an earlier
// call derived is dropped first. The derivation does not depend on the
// local_inference flag, so that turning the flag off never invalidates a
// model that names a replica; with the flag off no replica is ready and
// the generated aliases are disabled.
//
// strict (the YAML at boot) refuses a declared provider whose ID a replica
// needs; otherwise (a control candidate) the replica replaces a stored
// override of that ID, so that a stale console row cannot stop a refresh.
func (c *Config) ExpandLocalInference(strict bool) error {
	c.Providers = slices.DeleteFunc(c.Providers, func(p Provider) bool { return p.Source == LocalInferenceSource })
	c.Models = slices.DeleteFunc(c.Models, func(m Model) bool { return m.Source == LocalInferenceSource })
	for _, pool := range c.LocalInference.Pools {
		// Bounded here too: the list is expanded before it is validated.
		if pool.Disabled || pool.ReplicaCount() > MaxLocalInferenceReplicas {
			continue
		}
		var targets []Target
		for n := 1; n <= pool.ReplicaCount(); n++ {
			p := Provider{ID: pool.ReplicaID(n), Protocol: "openai", BaseURL: pool.ReplicaBaseURL(n), MetricsPath: pool.MetricsPath(), Source: LocalInferenceSource}
			if pool.APIKeyEnv != "" {
				p.APIKeyEnv = pool.APIKeyEnv
			} else {
				p.Auth = &ProviderAuth{Type: "none"}
			}
			replaced := false
			for i := range c.Providers {
				if c.Providers[i].ID != p.ID {
					continue
				}
				if strict {
					return fmt.Errorf("provider %q collides with replica %d of local_inference pool %q", p.ID, n, pool.ID)
				}
				c.Providers[i], replaced = p, true
			}
			if !replaced {
				c.Providers = append(c.Providers, p)
			}
			targets = append(targets, Target{Provider: p.ID, Model: pool.UpstreamModel()})
		}
		if pool.Alias == "" || slices.ContainsFunc(c.Models, func(m Model) bool { return m.ID == pool.Alias }) {
			continue
		}
		m := Model{ID: pool.Alias, Targets: targets, Source: LocalInferenceSource, Disabled: !c.Features["local_inference"]}
		if len(targets) > 1 && pool.AliasStrategy() != "ordered" {
			m.RoutingStrategy = pool.AliasStrategy()
		}
		c.Models = append(c.Models, m)
	}
	return nil
}

// BootBound reports what a pool written through the admin API may not
// decide: anything that reaches a command line unchecked (extra_args) or
// sends a secret of the gateway's environment (api_key_env) is taken in
// the YAML alone. The API may only repeat it, unchanged, for a pool the
// YAML declares with the same executable, weights, image and endpoints:
// otherwise the YAML's arguments would reach another program, or its key
// another host.
func (l LocalInferenceConfig) BootBound(pool LocalInferencePool) error {
	if len(pool.ExtraArgs) == 0 && pool.APIKeyEnv == "" {
		return nil
	}
	for _, declared := range l.Pools {
		if declared.ID != pool.ID {
			continue
		}
		same := declared.Backend == pool.Backend && declared.ModeName() == pool.ModeName() && declared.Weights == pool.Weights && declared.Image == pool.Image &&
			slices.Equal(declared.ExtraArgs, pool.ExtraArgs) && declared.APIKeyEnv == pool.APIKeyEnv && slices.EqualFunc(declared.Endpoints, pool.Endpoints, func(a, b LocalInferenceEndpoint) bool { return a.URL == b.URL })
		if same {
			return nil
		}
	}
	return fmt.Errorf("local_inference pool %q: extra_args and api_key_env are set in the gateway YAML only; the API keeps them only for a pool the YAML declares with the same backend, mode, weights, image and endpoints", pool.ID)
}
