package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/localinference"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Local inference (local_inference). Pools of self-hosted model
// server replicas: each replica is a provider connection the configuration
// derives (config.ExpandLocalInference), so the router, the circuit
// breaker, the admission limits, the request log and the model server
// metrics scrape treat it like any other destination. What this
// file adds is the replica's own state: a replica receives traffic only
// while its health check passes, and a supervised one is started, stopped
// and restarted by the gateway.
//
// Scope: process. Each gateway process probes, and supervises, on its own;
// the state is memory, never stored. Pools are operator resources with no
// key, principal, team or organization in them, so they are global; which
// organizations may call an alias over a pool follows the usual model
// grants.
//
// Trust boundary: the threat model's local inference section.

// errReplicaNotReady refuses a target whose replica is not ready (still
// loading, unhealthy, stopped, restarting or blocked) before any send.
var errReplicaNotReady = errors.New("local inference replica is not ready")

// localInferenceBoot is the effective block the supervisor runs: the pool
// list of the current configuration with the boot settings of the YAML,
// which no override can change.
func (s *Server) localInferenceBoot(c *config.Config) config.LocalInferenceConfig {
	boot := s.base.LocalInference
	boot.Pools = c.LocalInference.Pools
	boot.Source = c.LocalInference.Source
	return boot
}

// StartLocalInference runs the supervisor until ctx ends, then stops every
// replica it started. It follows the published configuration: a new
// snapshot is applied within a second, and at once after an admin write.
func (s *Server) StartLocalInference(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	// Replicas outlive ctx by their stop grace: the supervisor has its own
	// context and Close ends them in order.
	sup := localinference.New(context.WithoutCancel(ctx), localinference.Options{Prober: localProber{s}, OnEvent: s.localInferenceEvent, Tick: s.localTick})
	s.local.Store(sup)
	go func() {
		defer corekit.RecoverWorker(s.log, "StartLocalInference")
		defer close(done)
		defer sup.Close()
		every := time.Second
		if s.localTick > 0 {
			every = s.localTick
		}
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			if s.config.Load() != s.localApplied.Load() {
				s.applyLocalInference()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// applyLocalInference hands the newest published configuration to the
// supervisor. It is serialised and reads the snapshot itself, so that the
// worker's tick and an admin write cannot apply an older one after a newer.
func (s *Server) applyLocalInference() *config.Config {
	s.localApply.Lock()
	defer s.localApply.Unlock()
	c := s.config.Load()
	sup := s.local.Load()
	if sup == nil {
		return c
	}
	if ignored, _ := s.localIgnored.Load().(string); ignored != "" {
		if _, seen := s.localWarned.LoadOrStore("ignored\x00"+ignored, true); !seen {
			s.log.Warn("local_inference_override_ignored", "error", ignored)
		}
	}
	defer func() { s.localApplied.Store(c) }()
	boot := s.localInferenceBoot(c)
	sup.Apply(boot, c.Features)
	if !c.Features["local_inference"] {
		return c
	}
	// A warning is logged when the pool list it belongs to is first applied.
	for _, pool := range boot.Pools {
		for _, warning := range pool.Warnings() {
			key := pool.ID + "\x00" + warning
			if _, seen := s.localWarned.LoadOrStore(key, true); !seen {
				s.log.Warn("local_inference_pool_warning", "pool", pool.ID, "backend", pool.Backend, "warning", warning)
			}
		}
	}
	return c
}

// localInferenceEvent writes one supervision event as a structured log
// line; with otlp_logs on it reaches the collector like every other line.
// Nothing a model server wrote is logged: only fixed names, the exit
// status and identifiers the operator configured.
func (s *Server) localInferenceEvent(e localinference.Event) {
	attrs := []any{"event", e.Name, "pool", e.Pool, "replica", e.Replica, "backend", e.Backend, "mode", e.Mode, "state", e.State, "restarts_total", e.Restarts}
	if e.Reason != "" {
		attrs = append(attrs, "reason", e.Reason)
	}
	if e.Device != "" {
		attrs = append(attrs, "device", e.Device)
	}
	if e.PID != 0 {
		attrs = append(attrs, "pid", e.PID)
	}
	if e.Detail != "" && (e.State == localinference.StateBackoff || e.State == localinference.StateFailed) {
		attrs = append(attrs, "last_exit", e.Detail)
	}
	switch e.State {
	case localinference.StateFailed, localinference.StateBackoff, localinference.StateUnhealthy:
		s.log.Warn("local_inference_replica", attrs...)
	default:
		s.log.Info("local_inference_replica", attrs...)
	}
}

// localProber makes the supervisor's health calls through the replica's
// own provider connection: its network profile and, for a registered
// replica that asks for one, its bearer key. The call goes to the origin
// the operator configured, never follows a redirect, and its body is
// discarded unread.
type localProber struct{ s *Server }

func (p localProber) Probe(ctx context.Context, replicaID, target string) (int, error) {
	s := p.s
	c := s.config.Load()
	provider := s.providerByID(c, replicaID)
	if provider == nil || provider.Source != config.LocalInferenceSource {
		return 0, errors.New("replica has no connection")
	}
	if !strings.HasPrefix(target, strings.TrimSuffix(provider.BaseURL, "/")) && !strings.HasPrefix(target, replicaOrigin(provider.BaseURL)+"/") {
		return 0, errors.New("probe leaves the replica's origin")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil) // #nosec G704 -- the operator's replica origin plus a validated path
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	if provider.APIKeyEnv != "" {
		if secret := config.Secret(provider.APIKeyEnv); secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	}
	selected, release, err := s.providerNetworkClient(ctx, provider)
	if err != nil {
		return 0, err
	}
	defer release()
	client := *selected
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req) // #nosec G704 -- configured replica origin
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

func replicaOrigin(base string) string {
	i := strings.Index(base, "://")
	if i < 0 {
		return base
	}
	if j := strings.Index(base[i+3:], "/"); j >= 0 {
		return base[:i+3+j]
	}
	return base
}

// localReplica reports whether the provider is a derived replica and, if
// so, whether it may receive traffic now.
func (s *Server) localReplica(c *config.Config, p *config.Provider) (replica, ready bool) {
	if p == nil || p.Source != config.LocalInferenceSource {
		return false, false
	}
	sup := s.local.Load()
	return true, c.Features["local_inference"] && sup != nil && sup.Ready(p.ID)
}

// localReplicaAcquire counts a request in flight on a replica, so that a
// stop can wait for it.
func (s *Server) localReplicaAcquire(p *config.Provider) func() {
	if p == nil || p.Source != config.LocalInferenceSource {
		return func() {}
	}
	if sup := s.local.Load(); sup != nil {
		return sup.Acquire(p.ID)
	}
	return func() {}
}

// writeLocalInferenceMetrics adds the replica series while the flag is on.
// Labels are operator-configured identifiers only.
func (s *Server) writeLocalInferenceMetrics(w io.Writer, c *config.Config) {
	sup := s.local.Load()
	if sup == nil || !c.Features["local_inference"] {
		return
	}
	statuses := sup.Status()
	if len(statuses) == 0 {
		return
	}
	label := func(st localinference.ReplicaStatus) string {
		// Pool and replica IDs are lowercase letters, digits and hyphens
		// by validation: nothing to escape.
		return `pool="` + st.Pool + `",replica="` + st.ID + `",backend="` + st.Backend + `"`
	}
	var b strings.Builder
	b.WriteString("# HELP gateway_local_inference_replica_ready Whether the local inference replica passes its health check and receives traffic.\n# TYPE gateway_local_inference_replica_ready gauge\n")
	for _, st := range statuses {
		ready := "0"
		if st.State == localinference.StateReady {
			ready = "1"
		}
		b.WriteString("gateway_local_inference_replica_ready{" + label(st) + "} " + ready + "\n")
	}
	b.WriteString("# HELP gateway_local_inference_replica_state The state of the local inference replica: 1 on the state it is in.\n# TYPE gateway_local_inference_replica_state gauge\n")
	for _, st := range statuses {
		b.WriteString("gateway_local_inference_replica_state{" + label(st) + `,state="` + st.State + `"} 1` + "\n")
	}
	b.WriteString("# HELP gateway_local_inference_replica_in_flight Requests this gateway process has in flight on the replica.\n# TYPE gateway_local_inference_replica_in_flight gauge\n")
	for _, st := range statuses {
		b.WriteString("gateway_local_inference_replica_in_flight{" + label(st) + "} " + strconv.FormatInt(st.InFlight, 10) + "\n")
	}
	b.WriteString("# HELP gateway_local_inference_replica_restarts_total Times the gateway restarted the replica after it ended or stopped answering.\n# TYPE gateway_local_inference_replica_restarts_total counter\n")
	for _, st := range statuses {
		b.WriteString("gateway_local_inference_replica_restarts_total{" + label(st) + "} " + strconv.Itoa(st.Restarts) + "\n")
	}
	_, _ = io.WriteString(w, b.String())
}

// localInferenceSummary is the part of GET /config the console needs to
// show or hide the screen and its controls.
func (s *Server) localInferenceSummary(c *config.Config) map[string]any {
	flags := map[string]bool{}
	for _, f := range config.LocalInferenceFlags {
		flags[f] = c.Features[f]
	}
	return map[string]any{"enabled": c.Features["local_inference"], "flags": flags, "pools": len(c.LocalInference.Pools), "supervise": s.base.LocalInference.Supervise}
}

type localPoolView struct {
	config.LocalInferencePool
	EffectiveMode     string             `json:"effective_mode"`
	EffectiveStrategy string             `json:"effective_routing_strategy"`
	RequiredFlags     []string           `json:"required_flags"`
	MissingFlags      []string           `json:"missing_flags"`
	Warnings          []string           `json:"warnings"`
	ReplicaStatus     []localReplicaView `json:"replica_status"`
	Settings          map[string]any     `json:"effective"`
	MetricsPath       string             `json:"metrics_path,omitempty"`
	AliasState        string             `json:"alias_state,omitempty"`
}

type localReplicaView struct {
	localinference.ReplicaStatus
	// Circuit is closed or open: the passive circuit of this replica.
	Circuit string `json:"circuit,omitempty"`
	// Load is the replica's own view, from its scraped metrics, when the
	// model server metrics scrape has them.
	Load *localReplicaLoad `json:"load,omitempty"`
	// Scrape is the model server metrics scrape of this replica.
	Scrape *telemetry.ProviderMetricsStatus `json:"metrics_scrape,omitempty"`
}

type localReplicaLoad struct {
	Running float64 `json:"requests_running"`
	Waiting float64 `json:"requests_waiting"`
}

// localReplicaLoadOf reads the replica's running and waiting requests from
// its last scrape: llama.cpp and vLLM name them differently.
func (s *Server) localReplicaLoadOf(c *config.Config, id string) *localReplicaLoad {
	if s.providerMetrics == nil || !c.Features["provider_metrics_scrape"] {
		return nil
	}
	var load localReplicaLoad
	found := false
	for _, pair := range [][2]string{{"llamacpp:requests_processing", "llamacpp:requests_deferred"}, {"vllm:num_requests_running", "vllm:num_requests_waiting"}} {
		running, okRunning := s.providerMetrics.Value(id, pair[0])
		waiting, okWaiting := s.providerMetrics.Value(id, pair[1])
		if okRunning || okWaiting {
			load.Running, load.Waiting, found = running, waiting, true
		}
	}
	if !found {
		return nil
	}
	return &load
}

func (s *Server) localInferenceView(c *config.Config, version int64) map[string]any {
	boot := s.localInferenceBoot(c)
	statuses := map[string]localinference.ReplicaStatus{}
	if sup := s.local.Load(); sup != nil {
		for _, st := range sup.Status() {
			statuses[st.ID] = st
		}
	}
	open := map[string]bool{}
	for _, sample := range s.breakerSamples() {
		if sample.State != "closed" && sample.Destinations > 0 {
			open[sample.Provider] = true
		}
	}
	pools := make([]localPoolView, 0, len(boot.Pools))
	for _, pool := range config.CloneLocalInferencePools(boot.Pools) {
		view := localPoolView{LocalInferencePool: pool, EffectiveMode: pool.ModeName(), EffectiveStrategy: pool.AliasStrategy(), RequiredFlags: append([]string{"local_inference"}, pool.GPUFlags()...), MissingFlags: []string{}, Warnings: pool.Warnings(), ReplicaStatus: []localReplicaView{}, MetricsPath: pool.MetricsPath()}
		if view.Warnings == nil {
			view.Warnings = []string{}
		}
		for _, f := range view.RequiredFlags {
			if !c.Features[f] {
				view.MissingFlags = append(view.MissingFlags, f)
			}
		}
		view.Settings = map[string]any{"health_path": pool.HealthPath(), "health_interval": pool.HealthInterval().String(), "ready_timeout": pool.ReadyTimeout().String(), "unhealthy_after": pool.UnhealthyAfter(), "restart_backoff": pool.RestartBackoff().String(), "restart_max_per_hour": pool.RestartsPerHour(), "stop_grace": pool.StopGraceDuration().String(), "replicas": pool.ReplicaCount()}
		if pool.Alias != "" {
			view.AliasState = "generated"
			for _, m := range c.Models {
				if m.ID == pool.Alias && m.Source != config.LocalInferenceSource {
					view.AliasState = "declared_elsewhere"
				}
			}
		}
		if !pool.Disabled {
			for n := 1; n <= pool.ReplicaCount(); n++ {
				id := pool.ReplicaID(n)
				st, ok := statuses[id]
				if !ok {
					st = localinference.ReplicaStatus{ID: id, Pool: pool.ID, Number: n, Backend: pool.Backend, Mode: pool.ModeName(), BaseURL: pool.ReplicaBaseURL(n), State: localinference.StateBlocked, Reason: "pending", Desired: "running"}
				}
				st.BaseURL = sanitizedURL(st.BaseURL)
				if !pool.Supervised() && pool.Endpoints[n-1].Device != "" {
					st.Device = &localinference.Device{ID: pool.Endpoints[n-1].Device, Kind: "gpu"}
					if config.LocalInferenceMIGDevice(st.Device.ID) {
						st.Device.Kind = "mig"
					}
				}
				replica := localReplicaView{ReplicaStatus: st, Circuit: "closed", Load: s.localReplicaLoadOf(c, id), Scrape: s.providerMetricsStatus(c, id)}
				if open[id] {
					replica.Circuit = "open"
				}
				view.ReplicaStatus = append(view.ReplicaStatus, replica)
			}
		}
		pools = append(pools, view)
	}
	flags := map[string]bool{}
	for _, f := range config.LocalInferenceFlags {
		flags[f] = c.Features[f]
	}
	source := "yaml"
	if c.LocalInference.Source == "console" {
		source = "console"
	} else if len(s.base.LocalInference.Pools) == 0 {
		source = "default"
	}
	runtimes := map[string]bool{"llama_cpp": boot.Runtimes.LlamaCpp != "", "mlx": boot.Runtimes.MLX != "", "ollama": boot.Runtimes.Ollama != "", "container": boot.Runtimes.Container != "", "nvidia_smi": boot.Runtimes.NvidiaSMI != ""}
	ignored, _ := s.localIgnored.Load().(string)
	return map[string]any{
		"override_ignored": ignored,
		"version":          version, "enabled": c.Features["local_inference"], "flags": flags, "source": source, "declared": len(s.base.LocalInference.Pools) > 0,
		"routing_strategies": c.Features["routing_strategies"], "metrics_scrape": c.Features["provider_metrics_scrape"],
		"boot":   map[string]any{"supervise": boot.Supervise, "runtimes": runtimes, "model_dirs": append([]string{}, boot.ModelDirs...), "container_images": append([]string{}, boot.ContainerImages...), "source": "yaml", "restart_required": true},
		"limits": map[string]any{"max_pools": config.MaxLocalInferencePools, "max_replicas_per_pool": config.MaxLocalInferenceReplicas, "max_replicas": config.MaxLocalInferenceTotal},
		"scope":  "process", "pools": pools,
	}
}

func (s *Server) localInferenceReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["local_inference"] {
		problem(w, 404, "feature_disabled", "Local inference is disabled")
		return false
	}
	return true
}

// localInferenceFileOwned refuses a change of the pool list while the
// YAML is the source of truth and declares pools: a stored
// list would be set aside on the next refresh.
func (s *Server) localInferenceFileOwned(w http.ResponseWriter) bool {
	if !s.base.SourceOfTruthFile() || len(s.base.LocalInference.Pools) == 0 {
		return false
	}
	problem(w, 409, "source_of_truth_file", "The YAML is the source of truth for local_inference.pools (gitops.source_of_truth: file); change the file and reload")
	return true
}

// storedLocalInference returns the stored pool list to apply, or nil with
// the reason it is set aside. A list that the boot settings no longer
// admit (supervise turned off, a runtime or an image removed, arguments
// or a key variable the YAML no longer declares) must not stop a refresh,
// and must not run: the YAML's pools stay in force and the view says why.
func (s *Server) storedLocalInference(stored *[]config.LocalInferencePool) ([]config.LocalInferencePool, string) {
	if stored == nil {
		return nil, ""
	}
	if s.base.SourceOfTruthFile() && len(s.base.LocalInference.Pools) > 0 {
		return nil, "the YAML is the source of truth for local_inference.pools"
	}
	pools := config.CloneLocalInferencePools(*stored)
	if pools == nil {
		pools = []config.LocalInferencePool{}
	}
	for _, p := range pools {
		if err := s.base.LocalInference.BootBound(p); err != nil {
			return nil, err.Error()
		}
	}
	if err := s.base.LocalInference.ValidatePools(pools); err != nil {
		return nil, err.Error()
	}
	return pools, ""
}

func (s *Server) adminLocalInference(w http.ResponseWriter, r *http.Request) {
	if !s.localInferenceReady(w, r, false) {
		return
	}
	s.controlMu.Lock()
	c, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteJSON(w, 200, s.localInferenceView(c, version))
}

var localInferenceFields = map[string]map[string]bool{"version": nil, "pools": nil}

func (s *Server) putLocalInference(w http.ResponseWriter, r *http.Request) {
	if !s.localInferenceReady(w, r, true) || s.localInferenceFileOwned(w) {
		return
	}
	var input struct {
		Version *int64                       `json:"version"`
		Pools   *[]config.LocalInferencePool `json:"pools"`
	}
	if !decodeCanonicalLimit(w, r, &input, localInferenceFields, 256<<10) {
		return
	}
	if input.Version == nil || input.Pools == nil {
		problem(w, 400, "invalid_request", "version and pools are required")
		return
	}
	pools := config.CloneLocalInferencePools(*input.Pools)
	if pools == nil {
		pools = []config.LocalInferencePool{}
	}
	for _, p := range pools {
		// Extra arguments reach a command line and api_key_env sends a
		// variable of the gateway's environment to the pool's endpoints:
		// both are operator decisions taken in the YAML only.
		if err := s.base.LocalInference.BootBound(p); err != nil {
			problem(w, 422, "invalid_local_inference", err.Error())
			return
		}
	}
	if err := s.base.LocalInference.ValidatePools(pools); err != nil {
		problem(w, 422, "invalid_local_inference", err.Error())
		return
	}
	s.saveLocalInference(w, r, &pools, *input.Version)
}

func (s *Server) deleteLocalInference(w http.ResponseWriter, r *http.Request) {
	if !s.localInferenceReady(w, r, true) || s.localInferenceFileOwned(w) {
		return
	}
	var input struct {
		Version *int64 `json:"version"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"version": nil}) {
		return
	}
	if input.Version == nil {
		problem(w, 400, "invalid_version", "Version is required")
		return
	}
	s.saveLocalInference(w, r, nil, *input.Version)
}

func (s *Server) saveLocalInference(w http.ResponseWriter, r *http.Request, pools *[]config.LocalInferencePool, expected int64) {
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	s.controlMu.Lock()
	current, version := s.config.Load(), s.version.Load()
	s.controlMu.Unlock()
	if expected != version {
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	}
	// The whole candidate is validated before anything is stored: a pool
	// list that would break a model, or collide with a connection, is
	// refused here and never reaches a refresh.
	candidate, err := cloneConfig(current)
	if err != nil {
		s.fail(w, r, 500, "internal_error", "Cannot copy configuration", err)
		return
	}
	if pools != nil {
		candidate.LocalInference.Pools = config.CloneLocalInferencePools(*pools)
	} else {
		candidate.LocalInference.Pools = config.CloneLocalInferencePools(s.base.LocalInference.Pools)
	}
	for _, pool := range candidate.LocalInference.Pools {
		for n := 1; !pool.Disabled && n <= pool.ReplicaCount(); n++ {
			if p := s.providerByID(current, pool.ReplicaID(n)); p != nil && p.Source != config.LocalInferenceSource {
				problem(w, 422, "invalid_local_inference", fmt.Sprintf("local_inference pool %q: replica %d would take the ID of provider connection %q", pool.ID, n, p.ID))
				return
			}
		}
	}
	if err = candidate.ExpandLocalInference(false); err == nil {
		err = candidate.ValidateCandidate()
	}
	if err != nil {
		problem(w, 422, "invalid_local_inference", err.Error())
		return
	}
	version, err = s.store.SetLocalInference(ctx, pools, expected, requestIDOf(r))
	switch {
	case errors.Is(err, store.ErrConflict):
		problem(w, 409, "version_conflict", "Configuration changed; reload before saving")
		return
	case errors.Is(err, store.ErrLocalInferenceNotFound):
		problem(w, 404, "local_inference_override_not_found", "No local inference override to remove")
		return
	case err != nil:
		s.fail(w, r, 503, "storage_unavailable", "Local inference pools could not be saved", err)
		return
	}
	if err = s.RefreshControl(ctx); err != nil {
		s.fail(w, r, 503, "configuration_unavailable", "Configuration refresh failed", err)
		return
	}
	corekit.WriteJSON(w, 200, s.localInferenceView(s.applyLocalInference(), version))
}

// localReplicaAction starts, stops or restarts one replica on the gateway
// process that answers. The action is the operator's wish for this
// process; it is not stored and a gateway restart forgets it.
func (s *Server) localReplicaAction(w http.ResponseWriter, r *http.Request) {
	if !s.localInferenceReady(w, r, true) {
		return
	}
	var input struct{}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{}) {
		return
	}
	c := s.current(r)
	poolID, action := r.PathValue("id"), r.PathValue("action")
	number, err := strconv.Atoi(r.PathValue("replica"))
	var pool *config.LocalInferencePool
	for i := range c.LocalInference.Pools {
		if c.LocalInference.Pools[i].ID == poolID && !c.LocalInference.Pools[i].Disabled {
			pool = &c.LocalInference.Pools[i]
		}
	}
	sup := s.local.Load()
	if err != nil || pool == nil || number < 1 || number > pool.ReplicaCount() || sup == nil {
		problem(w, 404, "replica_not_found", "No such local inference replica")
		return
	}
	id := pool.ReplicaID(number)
	switch action {
	case "start":
		err = sup.Start(id)
	case "stop":
		err = sup.Stop(id)
	case "restart":
		err = sup.Restart(id)
	default:
		problem(w, 404, "replica_action_unknown", "The action is start, stop or restart")
		return
	}
	switch {
	case errors.Is(err, localinference.ErrNotSupervised):
		problem(w, 409, "replica_not_supervised", "A registered replica is not started by the gateway: restart it where it runs; stop and start take it out of and back into routing")
		return
	case err != nil:
		problem(w, 404, "replica_not_found", "No such local inference replica")
		return
	}
	if session, ok := s.readSession(r); ok {
		s.log.InfoContext(r.Context(), "local_inference_replica_action", "action", action, "pool", poolID, "replica", id, "actor", session.UserID, "role", session.Role)
	}
	corekit.WriteJSON(w, 202, map[string]any{"pool": poolID, "replica": id, "action": action, "scope": "process"})
}
