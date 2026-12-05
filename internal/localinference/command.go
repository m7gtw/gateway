// Package localinference supervises the replicas of self-hosted model
// servers (local_inference): it health-checks every replica and, for
// supervised pools, starts, stops and restarts the processes.
//
// Trust boundary: the executable of each backend is an
// absolute path fixed in the gateway YAML at boot; every argument is built
// here from validated, typed pool fields; nothing goes through a shell; the
// weights are a path inside the boot-admitted model directories, checked
// again after links are resolved; nothing is downloaded.
package localinference

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
)

// Device is a GPU or a MIG slice a replica is bound to.
type Device struct {
	// ID is what the runtime is given: a GPU or MIG UUID, or a GPU index.
	ID string `json:"id"`
	// Kind is gpu, mig or metal.
	Kind string `json:"kind"`
	// Profile is the MIG profile, such as 1g.5gb, when it is known.
	Profile string `json:"profile,omitempty"`
	// sharers is how many replicas of the pool were given this device.
	sharers int
}

// launch is everything needed to start one replica.
type launch struct {
	path string
	args []string
	env  []string
	// stop, when set, is run to end the replica instead of signalling the
	// process (a container is stopped through its runtime).
	stop []string
	// before, when set, is run and waited for before the start (removing
	// a container left under the same name).
	before []string
}

// ContainerName is the name of the container of one vllm replica.
func ContainerName(replicaID string) string { return "gateway-local-" + replicaID }

// resolveWeights returns the weights path with links resolved, refusing
// one that leaves the admitted model directories.
func resolveWeights(boot config.LocalInferenceConfig, weights string) (string, error) {
	resolved, err := filepath.EvalSymlinks(weights)
	if err != nil {
		return "", fmt.Errorf("weights not found")
	}
	for _, dir := range boot.ModelDirs {
		root, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		if resolved == root || strings.HasPrefix(resolved, root+string(filepath.Separator)) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("weights resolve outside local_inference.model_dirs")
}

// MemoryFraction is the share of its device one vllm replica may take.
// It leaves headroom: a restart failed at 0.85 of a 5 GB MIG slice and
// held at 0.70, so a small slice (or one of unknown size) gets 0.70 and
// a whole GPU or a slice of 10 GB or more gets 0.85. Replicas sharing a
// device divide it.
func MemoryFraction(pool config.LocalInferencePool, d Device) float64 {
	if pool.GPU.MemoryFraction != 0 {
		return pool.GPU.MemoryFraction
	}
	f := 0.85
	if d.Kind == "mig" && migGigabytes(d.Profile) < 10 {
		f = 0.70
	}
	if d.sharers > 1 {
		f /= float64(d.sharers)
	}
	return f
}

// migGigabytes reads the memory of a MIG profile name (1g.5gb, 3g.20gb);
// zero when it cannot.
func migGigabytes(profile string) int {
	_, mem, ok := strings.Cut(profile, ".")
	if !ok {
		return 0
	}
	mem = strings.TrimSuffix(strings.SplitN(mem, "+", 2)[0], "gb")
	n, err := strconv.Atoi(mem)
	if err != nil {
		return 0
	}
	return n
}

// baseEnv is the environment every replica starts from: nothing of the
// gateway's own (its secrets live in its environment), only what a
// program needs to run.
func baseEnv() []string {
	var env []string
	for _, name := range []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "USER", "DOCKER_HOST", "DOCKER_CONTEXT", "XDG_RUNTIME_DIR", "SystemRoot"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// buildLaunch turns one replica of a supervised pool into a command.
// gpu is false when the GPU flags keep the pool on the CPU; device is the
// zero Device then, and for backends that are not bound to one.
func buildLaunch(boot config.LocalInferenceConfig, pool config.LocalInferencePool, n int, gpu bool, device Device) (launch, error) {
	weights, err := resolveWeights(boot, pool.Weights)
	if err != nil {
		return launch{}, err
	}
	port := strconv.Itoa(pool.PortBase + n - 1)
	l := launch{path: boot.RuntimePath(pool.Backend), env: baseEnv()}
	if l.path == "" {
		return launch{}, fmt.Errorf("no runtime admitted for backend %s", pool.Backend)
	}
	switch pool.Backend {
	case "llama_cpp":
		layers := "0"
		if gpu {
			layers = "99"
		}
		l.args = []string{"-m", weights, "--host", config.LocalInferenceHost, "--port", port, "--alias", pool.Model, "-ngl", layers}
		if pool.Slots > 0 {
			l.args = append(l.args, "--parallel", strconv.Itoa(pool.Slots))
		}
		if pool.ContextTokens > 0 {
			// llama.cpp divides its context among the slots; the pool's
			// figure is the window of one request.
			l.args = append(l.args, "-c", strconv.Itoa(pool.ContextTokens*max(pool.Slots, 1)))
		}
		if pool.MetricsPath() != "" {
			l.args = append(l.args, "--metrics")
		}
		if gpu && device.Kind != "metal" && device.ID != "" {
			l.env = append(l.env, "CUDA_VISIBLE_DEVICES="+device.ID)
		}
	case "mlx":
		// Offline: the server would otherwise fetch a model a request
		// names. The gateway never downloads weights.
		l.args = []string{"--model", weights, "--host", config.LocalInferenceHost, "--port", port}
		if pool.Slots > 0 {
			l.args = append(l.args, "--decode-concurrency", strconv.Itoa(pool.Slots), "--prompt-concurrency", strconv.Itoa(pool.Slots))
		}
		l.env = append(l.env, "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1")
	case "ollama":
		l.args = []string{"serve"}
		// The model store is the operator's: nothing is pruned from it and
		// nothing is fetched into it (the gateway never asks for a pull,
		// and the cloud models are off).
		l.env = append(l.env, "OLLAMA_HOST="+config.LocalInferenceHost+":"+port, "OLLAMA_MODELS="+weights, "OLLAMA_NOPRUNE=1", "OLLAMA_NO_CLOUD=1")
		if pool.Slots > 0 {
			l.env = append(l.env, "OLLAMA_NUM_PARALLEL="+strconv.Itoa(pool.Slots))
		}
		if pool.ContextTokens > 0 {
			l.env = append(l.env, "OLLAMA_CONTEXT_LENGTH="+strconv.Itoa(pool.ContextTokens))
		}
		if !gpu {
			// LLAMA_ARG_N_GPU_LAYERS is what keeps the runner on the CPU
			// (measured on 0.40.18 on Apple Silicon: `ollama ps` reads
			// 100% CPU with it and 100% GPU with OLLAMA_LLM_LIBRARY=cpu
			// alone); the other two cover older versions and NVIDIA hosts.
			l.env = append(l.env, "LLAMA_ARG_N_GPU_LAYERS=0", "OLLAMA_LLM_LIBRARY=cpu", "CUDA_VISIBLE_DEVICES=-1")
		} else if device.Kind != "metal" && device.ID != "" {
			l.env = append(l.env, "CUDA_VISIBLE_DEVICES="+device.ID)
		}
	case "vllm":
		name := ContainerName(pool.ReplicaID(n))
		inside := "/models/" + filepath.Base(weights)
		l.before = []string{"rm", "-f", name}
		l.stop = []string{"stop", "-t", strconv.Itoa(int(pool.StopGraceDuration().Seconds())), name}
		l.args = []string{"run", "--rm", "--name", name, "--ipc=host", "-p", config.LocalInferenceHost + ":" + port + ":8000", "-v", weights + ":" + inside + ":ro", "-e", "HF_HUB_OFFLINE=1"}
		if gpu && device.ID != "" {
			l.args = append(l.args, "--gpus", "device="+device.ID)
		}
		l.args = append(l.args, pool.Image, "--model", inside, "--served-model-name", pool.Model, "--host", "0.0.0.0", "--port", "8000")
		if gpu {
			l.args = append(l.args, "--gpu-memory-utilization", strconv.FormatFloat(MemoryFraction(pool, device), 'f', 2, 64))
		}
		if pool.ContextTokens > 0 {
			l.args = append(l.args, "--max-model-len", strconv.Itoa(pool.ContextTokens))
		}
		if pool.Slots > 0 {
			l.args = append(l.args, "--max-num-seqs", strconv.Itoa(pool.Slots))
		}
	default:
		return launch{}, fmt.Errorf("unknown backend %s", pool.Backend)
	}
	l.args = append(l.args, pool.ExtraArgs...)
	return l, nil
}

// ParseDevices reads the output of `nvidia-smi -L`. A card in MIG mode
// lists its slices under it; those are the devices then, never the card.
func ParseDevices(out string) []Device {
	var devices []Device
	parent := -1
	for _, line := range strings.Split(out, "\n") {
		uuid := ""
		if i := strings.Index(line, "(UUID: "); i >= 0 {
			uuid = strings.TrimSuffix(strings.TrimSpace(line[i+7:]), ")")
		}
		fields := strings.Fields(line)
		if uuid == "" || len(fields) < 2 || len(uuid) > 96 {
			continue
		}
		switch {
		case fields[0] == "GPU" && !strings.HasPrefix(line, " ") && strings.HasPrefix(uuid, "GPU-"):
			devices = append(devices, Device{ID: uuid, Kind: "gpu"})
			parent = len(devices) - 1
		case fields[0] == "MIG" && strings.HasPrefix(uuid, "MIG-"):
			if parent >= 0 {
				// The first slice replaces its card in the list.
				devices = devices[:parent]
				parent = -1
			}
			devices = append(devices, Device{ID: uuid, Kind: "mig", Profile: fields[1]})
		}
	}
	return devices
}
