package localinference

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// The test binary doubles as every runtime the supervisor starts: a model
// server (llama.cpp-style arguments, or `serve` for the Ollama style), a
// container runtime (run, rm, stop) and nvidia-smi (-L). Nothing real is
// executed and no network beyond loopback is used.
func TestMain(m *testing.M) {
	if code, fake := fakeRuntime(os.Args[1:]); fake {
		// A fake backend is this test binary run again, with the supervisor's
		// trimmed environment. Built with -cover and no GOCOVERDIR, it would
		// print a coverage warning at exit that then reads as the replica's
		// last output line (found by the first CI run).
		if os.Getenv("GOCOVERDIR") == "" {
			_ = os.Setenv("GOCOVERDIR", os.TempDir())
		}
		os.Exit(code)
	}
	os.Exit(m.Run())
}

func fakeRuntime(args []string) (int, bool) {
	if len(args) == 0 {
		return 0, false
	}
	tmp := os.Getenv("TMPDIR")
	value := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
			if strings.HasPrefix(a, name+"=") {
				return strings.TrimPrefix(a, name+"=")
			}
		}
		return ""
	}
	switch {
	case len(args) == 1 && args[0] == "-L":
		out, err := os.ReadFile(filepath.Join(tmp, "nvidia-smi.txt"))
		if err != nil {
			return 9, true
		}
		fmt.Print(string(out))
		return 0, true
	case args[0] == "rm":
		return 0, true
	case args[0] == "stop":
		raw, err := os.ReadFile(filepath.Join(tmp, args[len(args)-1]+".pid"))
		if err == nil {
			if pid, err := strconv.Atoi(string(raw)); err == nil {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
		return 0, true
	case args[0] == "run":
		name := value("--name")
		_ = os.WriteFile(filepath.Join(tmp, name+".pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
		_ = os.WriteFile(filepath.Join(tmp, name+".args"), []byte(strings.Join(args, "\n")), 0o600)
		port := strings.Split(value("-p"), ":")[1]
		return fakeServe(args, port), true
	case args[0] == "serve":
		_, port, _ := net.SplitHostPort(os.Getenv("OLLAMA_HOST"))
		_ = os.WriteFile(filepath.Join(tmp, "ollama-"+port+".env"), []byte(strings.Join(os.Environ(), "\n")), 0o600)
		return fakeServe(args, port), true
	case value("--port") != "":
		_ = os.WriteFile(filepath.Join(tmp, "server-"+value("--port")+".args"), []byte(strings.Join(args, "\n")+"\nCUDA_VISIBLE_DEVICES="+os.Getenv("CUDA_VISIBLE_DEVICES")), 0o600)
		return fakeServe(args, value("--port")), true
	}
	return 0, false
}

func fakeServe(args []string, port string) int {
	if slices.Contains(args, "--fake-crash") {
		fmt.Fprintln(os.Stderr, "loading model")
		fmt.Fprintln(os.Stderr, "fake: CUDA out of memory")
		return 3
	}
	hang := ""
	for _, a := range args {
		if strings.HasPrefix(a, "--fake-hang-file=") {
			hang = strings.TrimPrefix(a, "--fake-hang-file=")
		}
	}
	healthy := func(w http.ResponseWriter, _ *http.Request) {
		if slices.Contains(args, "--fake-unready") {
			w.WriteHeader(503)
			return
		}
		if hang != "" {
			if _, err := os.Stat(hang); err == nil {
				w.WriteHeader(503)
				return
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", healthy)
	mux.HandleFunc("/api/version", healthy)
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"data":[]}`)) })
	listener, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake: cannot listen")
		return 4
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	go func() { _ = http.Serve(listener, mux) }()
	<-stop
	return 0
}

type httpProber struct{}

func (httpProber) Probe(ctx context.Context, _ string, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

type harness struct {
	t      *testing.T
	sup    *Supervisor
	boot   config.LocalInferenceConfig
	tmp    string
	mu     sync.Mutex
	events []Event
}

var allFlags = map[string]bool{"local_inference": true, "local_inference_gpu": true, "local_inference_metal": true, "local_inference_nvidia": true, "local_inference_mig": true}

func freePort(t *testing.T, n int) int {
	t.Helper()
	for range 50 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		base := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		ok := base+n < 65535
		for i := 1; ok && i < n; i++ {
			probe, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(base+i))
			if err != nil {
				ok = false
				break
			}
			_ = probe.Close()
		}
		if ok {
			return base
		}
	}
	t.Fatal("no free port range")
	return 0
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	models := filepath.Join(tmp, "models")
	if err := os.MkdirAll(filepath.Join(models, "qwen"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(models, "qwen.gguf"), []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, tmp: tmp}
	h.boot = config.LocalInferenceConfig{Supervise: true, ModelDirs: []string{models}, ContainerImages: []string{"registry.test/vllm:1"}, Runtimes: config.LocalInferenceRuntimes{LlamaCpp: self, MLX: self, Ollama: self, Container: self, NvidiaSMI: self}}
	ctx, cancel := context.WithCancel(context.Background())
	h.sup = New(ctx, Options{Prober: httpProber{}, Tick: 20 * time.Millisecond, OnEvent: func(e Event) {
		h.mu.Lock()
		h.events = append(h.events, e)
		h.mu.Unlock()
	}})
	t.Cleanup(func() {
		cancel()
		h.sup.Close()
	})
	return h
}

func (h *harness) weights(name string) string { return filepath.Join(h.boot.ModelDirs[0], name) }

func (h *harness) apply(flags map[string]bool, pools ...config.LocalInferencePool) {
	h.t.Helper()
	h.boot.Pools = pools
	if err := h.boot.ValidatePools(pools); err != nil {
		h.t.Fatalf("pools invalid: %v", err)
	}
	h.sup.Apply(h.boot, flags)
}

func (h *harness) status(id string) ReplicaStatus {
	for _, st := range h.sup.Status() {
		if st.ID == id {
			return st
		}
	}
	return ReplicaStatus{}
}

func (h *harness) wait(id string, what string, ok func(ReplicaStatus) bool) ReplicaStatus {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if st := h.status(id); ok(st) {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("replica %s never reached %s; last status %+v", id, what, h.status(id))
	return ReplicaStatus{}
}

func (h *harness) waitState(id, state string) ReplicaStatus {
	h.t.Helper()
	return h.wait(id, state, func(st ReplicaStatus) bool { return st.State == state })
}

func (h *harness) sawEvent(name, reason string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.ContainsFunc(h.events, func(e Event) bool { return e.Name == name && e.Reason == reason })
}

func (h *harness) file(name string) string {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.tmp, name))
	if err != nil {
		h.t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

func llamaPool(h *harness, id string, replicas int) config.LocalInferencePool {
	return config.LocalInferencePool{ID: id, Backend: "llama_cpp", Mode: "supervise", Model: "qwen05", Weights: h.weights("qwen.gguf"), Replicas: replicas, Slots: 2, ContextTokens: 2048, PortBase: freePort(h.t, replicas)}
}

// CPU-only serving works with every GPU flag off: the server is started
// with no layers offloaded, becomes ready, and is routable only then.
func TestSupervisedCPUReplicasBecomeReadyWithEveryGPUFlagOff(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "cpu", 2)
	h.apply(map[string]bool{"local_inference": true}, pool)
	for _, id := range []string{"cpu-r1", "cpu-r2"} {
		st := h.waitState(id, StateReady)
		if st.GPU || st.Device != nil || st.PID == 0 || st.ReadyAt == nil {
			t.Fatalf("%s: %+v", id, st)
		}
		if !h.sup.Ready(id) {
			t.Fatalf("%s is ready and not routable", id)
		}
	}
	args := h.file("server-" + strconv.Itoa(pool.PortBase) + ".args")
	for _, want := range []string{"-ngl\n0", "--parallel\n2", "-c\n4096", "--alias\nqwen05", "--host\n127.0.0.1", "--metrics", "-m\n" + pool.Weights} {
		if !strings.Contains(args, want) {
			t.Fatalf("arguments miss %q:\n%s", want, args)
		}
	}
	if h.sup.Ready("cpu-r3") {
		t.Fatal("an unknown replica is routable")
	}
}

// Each GPU capability has its own flag: a Metal pool stays blocked, with
// the missing flag named, until GPU use and the Metal backend are both on.
func TestGPUFlagsGateAMetalPool(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "metal", 1)
	pool.GPU.Mode = "metal"
	h.apply(map[string]bool{"local_inference": true}, pool)
	h.wait("metal-r1", "blocked on gpu", func(st ReplicaStatus) bool {
		return st.State == StateBlocked && st.Reason == "flag_off:local_inference_gpu"
	})
	h.apply(map[string]bool{"local_inference": true, "local_inference_gpu": true}, pool)
	h.wait("metal-r1", "blocked on metal", func(st ReplicaStatus) bool {
		return st.State == StateBlocked && st.Reason == "flag_off:local_inference_metal"
	})
	if st := h.status("metal-r1"); st.PID != 0 {
		t.Fatalf("a blocked replica has a process: %+v", st)
	}
	h.apply(map[string]bool{"local_inference": true, "local_inference_gpu": true, "local_inference_metal": true}, pool)
	st := h.waitState("metal-r1", StateReady)
	if !st.GPU || st.Device == nil || st.Device.Kind != "metal" {
		t.Fatalf("metal replica: %+v", st)
	}
	if args := h.file("server-" + strconv.Itoa(pool.PortBase) + ".args"); !strings.Contains(args, "-ngl\n99") {
		t.Fatalf("metal replica not offloaded:\n%s", args)
	}
	// Turning the main flag off ends the process.
	h.apply(map[string]bool{}, pool)
	st = h.wait("metal-r1", "blocked on the main flag", func(st ReplicaStatus) bool {
		return st.State == StateBlocked && st.Reason == "flag_off:local_inference"
	})
	if st.PID != 0 || h.sup.Ready("metal-r1") {
		t.Fatalf("flag off left a process or a routable replica: %+v", st)
	}
}

// A replica that dies is restarted with backoff, counted and explained.
func TestDeadReplicaIsRestartedWithBackoff(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "live", 1)
	h.apply(allFlags, pool)
	first := h.waitState("live-r1", StateReady)
	if err := syscall.Kill(first.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	st := h.wait("live-r1", "ready again", func(st ReplicaStatus) bool {
		return st.State == StateReady && st.PID != 0 && st.PID != first.PID
	})
	if st.Restarts != 1 || st.RestartsLastHour != 1 || st.LastExit != "signal: killed" {
		t.Fatalf("restart not recorded: %+v", st)
	}
	if !h.sawEvent("replica_backoff", "exited") {
		t.Fatalf("no backoff event: %+v", h.events)
	}
}

// A replica that cannot start is retried up to the hourly limit and then
// left failed, with its exit and last output line, until an operator
// starts it again.
func TestCrashingReplicaFailsAfterTheRestartLimitAndExplainsItself(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "crash", 1)
	pool.ExtraArgs = []string{"--fake-crash"}
	pool.Restart.MaxPerHour = 2
	h.apply(allFlags, pool)
	st := h.waitState("crash-r1", StateFailed)
	if st.Reason != "restart_limit" || st.Restarts != 2 || st.LastExit != "exit status 3" || st.LastOutput != "fake: CUDA out of memory" {
		t.Fatalf("failed replica does not explain itself: %+v", st)
	}
	if h.sup.Ready("crash-r1") {
		t.Fatal("a failed replica is routable")
	}
	time.Sleep(200 * time.Millisecond)
	if again := h.status("crash-r1"); again.Restarts != 2 || again.State != StateFailed {
		t.Fatalf("a failed replica kept restarting: %+v", again)
	}
	if err := h.sup.Start("crash-r1"); err != nil {
		t.Fatal(err)
	}
	h.wait("crash-r1", "a new attempt", func(st ReplicaStatus) bool { return st.Restarts > 2 })
}

// A replica that listens but never gets healthy receives no traffic and
// is restarted when its ready timeout runs out.
func TestReplicaStillLoadingIsNotRoutableAndTimesOut(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "slow", 1)
	pool.ExtraArgs = []string{"--fake-unready"}
	h.apply(allFlags, pool)
	h.waitState("slow-r1", StateStarting)
	if h.sup.Ready("slow-r1") {
		t.Fatal("a loading replica is routable")
	}
	h.wait("slow-r1", "a ready timeout", func(ReplicaStatus) bool { return h.sawEvent("replica_backoff", "ready_timeout") })
}

// A ready replica that stops answering leaves routing after
// unhealthy_after failed probes and is then ended and restarted.
func TestUnresponsiveReplicaLeavesRoutingAndIsRestarted(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "hang", 1)
	marker := filepath.Join(h.tmp, "hang")
	pool.ExtraArgs = []string{"--fake-hang-file=" + marker}
	h.apply(allFlags, pool)
	h.waitState("hang-r1", StateReady)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.waitState("hang-r1", StateUnhealthy)
	if h.sup.Ready("hang-r1") {
		t.Fatal("an unhealthy replica is routable")
	}
	h.wait("hang-r1", "an unresponsive restart", func(ReplicaStatus) bool { return h.sawEvent("replica_backoff", "unresponsive") })
}

// Stop waits for the request in flight, ends the process and keeps it
// down; start brings it back; restart replaces the process.
func TestOperatorStopDrainsAndStartAndRestartWork(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "ops", 1)
	h.apply(allFlags, pool)
	first := h.waitState("ops-r1", StateReady)
	release := h.sup.Acquire("ops-r1")
	if err := h.sup.Stop("ops-r1"); err != nil {
		t.Fatal(err)
	}
	h.waitState("ops-r1", StateStopping)
	if h.sup.Ready("ops-r1") {
		t.Fatal("a stopping replica is routable")
	}
	time.Sleep(100 * time.Millisecond)
	if st := h.status("ops-r1"); st.State != StateStopping || st.InFlight != 1 {
		t.Fatalf("stop did not wait for the request in flight: %+v", st)
	}
	release()
	st := h.waitState("ops-r1", StateStopped)
	if st.Reason != "operator_stop" || st.PID != 0 || st.Desired != "stopped" {
		t.Fatalf("stopped replica: %+v", st)
	}
	if err := syscall.Kill(first.PID, 0); err == nil {
		t.Fatal("the stopped replica's process is still alive")
	}
	time.Sleep(150 * time.Millisecond)
	if st := h.status("ops-r1"); st.State != StateStopped || st.Restarts != 0 {
		t.Fatalf("a stopped replica came back on its own: %+v", st)
	}
	if err := h.sup.Start("ops-r1"); err != nil {
		t.Fatal(err)
	}
	second := h.waitState("ops-r1", StateReady)
	if err := h.sup.Restart("ops-r1"); err != nil {
		t.Fatal(err)
	}
	third := h.wait("ops-r1", "a new process", func(st ReplicaStatus) bool {
		return st.State == StateReady && st.PID != 0 && st.PID != second.PID
	})
	if third.Restarts != 0 {
		t.Fatalf("an operator restart counted as a failure: %+v", third)
	}
	if err := h.sup.Stop("nope-r1"); err != ErrUnknownReplica {
		t.Fatalf("unknown replica: %v", err)
	}
}

// The NVIDIA path against a fake container runtime: one vLLM replica per
// MIG slice, discovered with nvidia-smi, each bound by its UUID and given
// a memory fraction with headroom (0.70 of a small slice).
func TestVLLMReplicasBindOneMIGSliceEachWithHeadroom(t *testing.T) {
	h := newHarness(t)
	smi := "GPU 0: NVIDIA A100-SXM4-40GB (UUID: GPU-aaaa)\n  MIG 1g.5gb      Device  0: (UUID: MIG-1111)\n  MIG 1g.5gb      Device  1: (UUID: MIG-2222)\n"
	if err := os.WriteFile(filepath.Join(h.tmp, "nvidia-smi.txt"), []byte(smi), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := config.LocalInferencePool{ID: "mig", Backend: "vllm", Mode: "supervise", Model: "qwen05", Weights: h.weights("qwen"), Replicas: 3, Slots: 8, ContextTokens: 4096, PortBase: freePort(t, 3), Image: "registry.test/vllm:1", GPU: config.LocalInferenceGPU{Mode: "nvidia"}}
	// Without the MIG flag a discovered slice is not bound.
	h.apply(map[string]bool{"local_inference": true, "local_inference_gpu": true, "local_inference_nvidia": true}, pool)
	h.wait("mig-r1", "blocked on the MIG flag", func(st ReplicaStatus) bool {
		return st.State == StateBlocked && st.Reason == "flag_off:local_inference_mig"
	})
	h.apply(allFlags, pool)
	for n, uuid := range []string{"MIG-1111", "MIG-2222"} {
		id := "mig-r" + strconv.Itoa(n+1)
		st := h.waitState(id, StateReady)
		if st.Device == nil || st.Device.ID != uuid || st.Device.Kind != "mig" || st.Device.Profile != "1g.5gb" || st.MemoryFraction != 0.70 || st.Container != "gateway-local-"+id {
			t.Fatalf("%s: %+v device %+v", id, st, st.Device)
		}
		args := h.file("gateway-local-" + id + ".args")
		for _, want := range []string{"--gpus\ndevice=" + uuid, "--gpu-memory-utilization\n0.70", "-p\n127.0.0.1:" + strconv.Itoa(pool.PortBase+n) + ":8000", "-v\n" + pool.Weights + ":/models/qwen:ro", "registry.test/vllm:1\n--model\n/models/qwen\n--served-model-name\nqwen05", "--max-model-len\n4096", "--max-num-seqs\n8", "HF_HUB_OFFLINE=1"} {
			if !strings.Contains(args, want) {
				t.Fatalf("%s arguments miss %q:\n%s", id, want, args)
			}
		}
	}
	// Two slices, three replicas, no share_device: the third has no device.
	st := h.wait("mig-r3", "no device", func(st ReplicaStatus) bool { return st.State == StateBlocked && st.Reason == "no_device" })
	if st.PID != 0 {
		t.Fatalf("a replica without a device was started: %+v", st)
	}
	// Stopping a container goes through the runtime.
	if err := h.sup.Stop("mig-r1"); err != nil {
		t.Fatal(err)
	}
	h.waitState("mig-r1", StateStopped)
}

// Several replicas on one GPU without MIG: accepted, each takes its share
// of the memory, and the pool carries the warning.
func TestSharedDeviceDividesMemoryAndWarns(t *testing.T) {
	h := newHarness(t)
	pool := config.LocalInferencePool{ID: "shared", Backend: "vllm", Mode: "supervise", Model: "qwen05", Weights: h.weights("qwen"), Replicas: 2, PortBase: freePort(t, 2), Image: "registry.test/vllm:1", GPU: config.LocalInferenceGPU{Mode: "nvidia", Devices: []string{"GPU-aaaa"}, ShareDevice: true}}
	if w := pool.Warnings(); len(w) != 1 || !strings.Contains(w[0], "One replica per GPU or MIG slice is the norm") {
		t.Fatalf("warnings: %v", w)
	}
	if pool.AliasStrategy() != "ordered" {
		t.Fatalf("a shared device defaults to %s", pool.AliasStrategy())
	}
	h.apply(allFlags, pool)
	for _, id := range []string{"shared-r1", "shared-r2"} {
		st := h.waitState(id, StateReady)
		if st.Device == nil || st.Device.ID != "GPU-aaaa" || st.MemoryFraction != 0.425 {
			t.Fatalf("%s: %+v device %+v", id, st, st.Device)
		}
	}
	if args := h.file("gateway-local-shared-r2.args"); !strings.Contains(args, "--gpu-memory-utilization\n0.42") && !strings.Contains(args, "--gpu-memory-utilization\n0.43") {
		t.Fatalf("shared replica fraction:\n%s", args)
	}
}

// CPU-only vLLM: no --gpus and no memory fraction reach the runtime.
func TestVLLMWithoutGPUPassesNoGPUArguments(t *testing.T) {
	h := newHarness(t)
	pool := config.LocalInferencePool{ID: "cpuv", Backend: "vllm", Mode: "supervise", Model: "qwen05", Weights: h.weights("qwen"), PortBase: freePort(t, 1), Image: "registry.test/vllm:1"}
	h.apply(map[string]bool{"local_inference": true}, pool)
	h.waitState("cpuv-r1", StateReady)
	if args := h.file("gateway-local-cpuv-r1.args"); strings.Contains(args, "--gpus") || strings.Contains(args, "--gpu-memory-utilization") {
		t.Fatalf("CPU-only replica got GPU arguments:\n%s", args)
	}
}

// The Ollama style: configured through the environment, bound to
// loopback, its GPU libraries disabled with gpu.mode off; and the
// gateway's own environment never reaches a replica.
func TestOllamaStyleServerGetsItsEnvironmentAndNoGatewaySecrets(t *testing.T) {
	h := newHarness(t)
	t.Setenv("GATEWAY_ADMIN_TOKEN", "must-not-leak")
	pool := config.LocalInferencePool{ID: "oll", Backend: "ollama", Mode: "supervise", Model: "qwen05", Weights: h.weights("qwen"), Slots: 2, ContextTokens: 4096, PortBase: freePort(t, 1)}
	h.apply(map[string]bool{"local_inference": true}, pool)
	h.waitState("oll-r1", StateReady)
	env := h.file("ollama-" + strconv.Itoa(pool.PortBase) + ".env")
	for _, want := range []string{"OLLAMA_HOST=127.0.0.1:" + strconv.Itoa(pool.PortBase), "OLLAMA_MODELS=" + pool.Weights, "OLLAMA_NUM_PARALLEL=2", "OLLAMA_CONTEXT_LENGTH=4096", "OLLAMA_LLM_LIBRARY=cpu", "LLAMA_ARG_N_GPU_LAYERS=0", "OLLAMA_NO_CLOUD=1"} {
		if !strings.Contains(env, want) {
			t.Fatalf("environment misses %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "GATEWAY_ADMIN_TOKEN") {
		t.Fatal("the gateway's environment leaked into a replica")
	}
}

// Registered replicas are only probed: ready when healthy, unhealthy when
// not, never started, and stop takes one out of routing.
func TestRegisteredReplicasAreProbedAndNeverStarted(t *testing.T) {
	h := newHarness(t)
	mux := http.NewServeMux()
	healthy := true
	var mu sync.Mutex
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !healthy {
			w.WriteHeader(503)
		}
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	dead := freePort(t, 1)
	pool := config.LocalInferencePool{ID: "reg", Backend: "vllm", Model: "qwen05", Endpoints: []config.LocalInferenceEndpoint{{URL: "http://" + listener.Addr().String() + "/v1", Device: "MIG-1111"}, {URL: "http://127.0.0.1:" + strconv.Itoa(dead) + "/v1"}}}
	h.boot.Supervise = false
	h.apply(map[string]bool{"local_inference": true}, pool)
	st := h.waitState("reg-r1", StateReady)
	if st.PID != 0 || st.Mode != "register" {
		t.Fatalf("registered replica: %+v", st)
	}
	h.waitState("reg-r2", StateUnhealthy)
	if err := h.sup.Restart("reg-r1"); err != ErrNotSupervised {
		t.Fatalf("restart of a registered replica: %v", err)
	}
	mu.Lock()
	healthy = false
	mu.Unlock()
	h.waitState("reg-r1", StateUnhealthy)
	mu.Lock()
	healthy = true
	mu.Unlock()
	h.waitState("reg-r1", StateReady)
	if err := h.sup.Stop("reg-r1"); err != nil {
		t.Fatal(err)
	}
	h.waitState("reg-r1", StateStopped)
	if err := h.sup.Start("reg-r1"); err != nil {
		t.Fatal(err)
	}
	h.waitState("reg-r1", StateReady)
}

// A port something else already holds is reported, never fought over.
func TestPortInUseBlocksTheReplica(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "port", 1)
	listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(pool.PortBase))
	if err != nil {
		t.Fatal(err)
	}
	h.apply(allFlags, pool)
	h.wait("port-r1", "port in use", func(st ReplicaStatus) bool { return st.State == StateBlocked && st.Reason == "port_in_use" })
	_ = listener.Close()
	h.waitState("port-r1", StateReady)
}

// Weights that resolve outside the admitted directories are never passed
// to a model server, even though the declared path is inside one.
func TestWeightsLinkOutsideModelDirsIsRefused(t *testing.T) {
	h := newHarness(t)
	outside := filepath.Join(h.tmp, "outside.gguf")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, h.weights("link.gguf")); err != nil {
		t.Fatal(err)
	}
	pool := llamaPool(h, "link", 1)
	pool.Weights = h.weights("link.gguf")
	h.apply(allFlags, pool)
	st := h.wait("link-r1", "weights refused", func(st ReplicaStatus) bool { return st.State == StateBlocked && st.Reason == "weights_unavailable" })
	if st.PID != 0 {
		t.Fatalf("a replica with refused weights was started: %+v", st)
	}
}

// Removing a pool ends its processes; closing the supervisor ends all.
func TestRemovedPoolAndCloseEndTheProcesses(t *testing.T) {
	h := newHarness(t)
	a, b := llamaPool(h, "a", 1), llamaPool(h, "b", 1)
	h.apply(allFlags, a, b)
	pa, pb := h.waitState("a-r1", StateReady).PID, h.waitState("b-r1", StateReady).PID
	h.apply(allFlags, b)
	gone := func(pid int) bool {
		for range 300 {
			if syscall.Kill(pid, 0) != nil {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	if !gone(pa) {
		t.Fatal("the removed pool's process is still alive")
	}
	if len(h.sup.Status()) != 1 {
		t.Fatalf("status still lists the removed pool: %+v", h.sup.Status())
	}
	h.sup.Close()
	if !gone(pb) {
		t.Fatal("closing the supervisor left a process alive")
	}
}

func TestParseDevicesAndMemoryFraction(t *testing.T) {
	out := "GPU 0: NVIDIA A100 (UUID: GPU-a)\n  MIG 3g.20gb     Device  0: (UUID: MIG-x)\n  MIG 3g.20gb     Device  1: (UUID: MIG-y)\nGPU 1: NVIDIA L4 (UUID: GPU-b)\n"
	got := ParseDevices(out)
	want := []Device{{ID: "MIG-x", Kind: "mig", Profile: "3g.20gb"}, {ID: "MIG-y", Kind: "mig", Profile: "3g.20gb"}, {ID: "GPU-b", Kind: "gpu"}}
	if !slices.Equal(got, want) {
		t.Fatalf("devices: %+v", got)
	}
	pool := config.LocalInferencePool{}
	for _, c := range []struct {
		d    Device
		want float64
	}{{Device{Kind: "gpu"}, 0.85}, {Device{Kind: "mig", Profile: "3g.20gb"}, 0.85}, {Device{Kind: "mig", Profile: "1g.5gb"}, 0.70}, {Device{Kind: "mig"}, 0.70}, {Device{Kind: "mig", Profile: "1g.5gb+me"}, 0.70}} {
		if got := MemoryFraction(pool, c.d); got != c.want {
			t.Fatalf("fraction of %+v = %v, want %v", c.d, got, c.want)
		}
	}
	pool.GPU.MemoryFraction = 0.5
	if MemoryFraction(pool, Device{Kind: "mig"}) != 0.5 {
		t.Fatal("an explicit fraction is not kept")
	}
}

// The MLX style: offline, bound to loopback, and the gateway addresses it
// by the one model name the server answers for its own weights.
func TestMLXStyleServerIsOfflineAndAddressedByItsDefaultModel(t *testing.T) {
	h := newHarness(t)
	pool := config.LocalInferencePool{ID: "mlx", Backend: "mlx", Mode: "supervise", Model: "qwen05", Weights: h.weights("qwen"), Slots: 2, PortBase: freePort(t, 1), GPU: config.LocalInferenceGPU{Mode: "metal"}}
	if pool.UpstreamModel() != "default_model" {
		t.Fatalf("mlx upstream model: %s", pool.UpstreamModel())
	}
	h.apply(allFlags, pool)
	h.waitState("mlx-r1", StateReady)
	args := h.file("server-" + strconv.Itoa(pool.PortBase) + ".args")
	for _, want := range []string{"--model\n" + pool.Weights, "--host\n127.0.0.1", "--decode-concurrency\n2"} {
		if !strings.Contains(args, want) {
			t.Fatalf("arguments miss %q:\n%s", want, args)
		}
	}
	l, err := buildLaunch(h.boot, pool, 1, true, Device{ID: "metal", Kind: "metal"})
	if err != nil || !slices.Contains(l.env, "HF_HUB_OFFLINE=1") {
		t.Fatalf("mlx launch is not offline: %v %v", l.env, err)
	}
}

// A change that does not touch how a replica is started (its alias, its
// health or restart settings) keeps the process; a change that does
// replaces it after its requests in flight, and an operator's stop
// carries over to the replacement.
func TestPoolEditKeepsTheProcessUnlessTheLaunchChanges(t *testing.T) {
	h := newHarness(t)
	pool := llamaPool(h, "edit", 1)
	h.apply(allFlags, pool)
	first := h.waitState("edit-r1", StateReady)
	pool.Alias, pool.Health.UnhealthyAfter, pool.Restart.MaxPerHour = "renamed", 5, 9
	h.apply(allFlags, pool)
	time.Sleep(150 * time.Millisecond)
	if st := h.status("edit-r1"); st.State != StateReady || st.PID != first.PID {
		t.Fatalf("a setting that is not part of the launch replaced the process: %+v", st)
	}
	release := h.sup.Acquire("edit-r1")
	pool.Slots = 4
	h.apply(allFlags, pool)
	time.Sleep(150 * time.Millisecond)
	if err := syscall.Kill(first.PID, 0); err != nil {
		t.Fatal("the replaced replica was ended with a request in flight")
	}
	release()
	second := h.wait("edit-r1", "the replacement", func(st ReplicaStatus) bool {
		return st.State == StateReady && st.PID != 0 && st.PID != first.PID
	})
	if args := h.file("server-" + strconv.Itoa(pool.PortBase) + ".args"); !strings.Contains(args, "--parallel\n4") {
		t.Fatalf("the replacement was not started with the new setting:\n%s", args)
	}
	if err := h.sup.Stop("edit-r1"); err != nil {
		t.Fatal(err)
	}
	h.waitState("edit-r1", StateStopped)
	pool.Slots = 2
	h.apply(allFlags, pool)
	time.Sleep(200 * time.Millisecond)
	if st := h.status("edit-r1"); st.State != StateStopped && st.State != StateBlocked || st.Desired != "stopped" || st.PID != 0 {
		t.Fatalf("an operator's stop did not carry over to the replacement (was pid %d): %+v", second.PID, st)
	}
}

// A failed device discovery is remembered like an answer: blocked replicas
// do not run nvidia-smi every second.
func TestFailedDiscoveryIsNotRetriedEveryTick(t *testing.T) {
	h := newHarness(t)
	counter := filepath.Join(h.tmp, "smi-calls")
	script := filepath.Join(h.tmp, "fake-smi")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho x >> "+counter+"\nexit 9\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.boot.Runtimes.NvidiaSMI = script
	pool := config.LocalInferencePool{ID: "disc", Backend: "vllm", Mode: "supervise", Model: "qwen05", Weights: h.weights("qwen"), Replicas: 2, PortBase: freePort(t, 2), Image: "registry.test/vllm:1", GPU: config.LocalInferenceGPU{Mode: "nvidia"}}
	h.apply(allFlags, pool)
	h.wait("disc-r1", "discovery failed", func(st ReplicaStatus) bool { return st.State == StateBlocked && st.Reason == "device_discovery_failed" })
	time.Sleep(300 * time.Millisecond)
	raw, _ := os.ReadFile(counter)
	if calls := strings.Count(string(raw), "x"); calls != 1 {
		t.Fatalf("nvidia-smi ran %d times in a few ticks", calls)
	}
}
