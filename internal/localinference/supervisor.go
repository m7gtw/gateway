package localinference

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/m7gtw/gateway/internal/config"
)

// Replica states. Only ready replicas receive traffic.
const (
	StateStopped   = "stopped"   // an operator stopped it
	StateBlocked   = "blocked"   // it may not or cannot start; Reason says why
	StateStarting  = "starting"  // started, not yet answering its health check
	StateReady     = "ready"     // answering; routable
	StateUnhealthy = "unhealthy" // stopped answering; not routable
	StateBackoff   = "backoff"   // ended; waiting to be restarted
	StateFailed    = "failed"    // restarted too often; waits for an operator
	StateStopping  = "stopping"  // draining and ending
)

var (
	ErrUnknownReplica = errors.New("unknown replica")
	ErrNotSupervised  = errors.New("replica is registered, not supervised")
)

// Prober makes the health calls. The gateway supplies one that goes
// through the replica's provider connection (network profile, credential).
type Prober interface {
	// Probe GETs url for the replica and returns the HTTP status.
	Probe(ctx context.Context, replicaID, url string) (int, error)
}

// Event is one supervision event: a replica changed state.
type Event struct {
	Name     string
	Pool     string
	Replica  string
	Backend  string
	Mode     string
	Device   string
	State    string
	Reason   string
	Detail   string
	PID      int
	Restarts int
}

// ReplicaStatus is what the admin API shows of one replica. It is the
// state of the answering gateway process: nothing here is stored.
type ReplicaStatus struct {
	ID               string     `json:"id"`
	Pool             string     `json:"pool"`
	Number           int        `json:"number"`
	Backend          string     `json:"backend"`
	Mode             string     `json:"mode"`
	BaseURL          string     `json:"base_url"`
	State            string     `json:"state"`
	Reason           string     `json:"reason,omitempty"`
	Desired          string     `json:"desired"`
	GPU              bool       `json:"gpu"`
	Device           *Device    `json:"device,omitempty"`
	MemoryFraction   float64    `json:"memory_fraction,omitempty"`
	PID              int        `json:"pid,omitempty"`
	Container        string     `json:"container,omitempty"`
	InFlight         int64      `json:"in_flight"`
	Restarts         int        `json:"restarts_total"`
	RestartsLastHour int        `json:"restarts_last_hour"`
	LastExit         string     `json:"last_exit,omitempty"`
	LastOutput       string     `json:"last_output,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	ReadyAt          *time.Time `json:"ready_at,omitempty"`
	LastProbeAt      *time.Time `json:"last_probe_at,omitempty"`
	NextStartAt      *time.Time `json:"next_start_at,omitempty"`
}

// Options configure a Supervisor.
type Options struct {
	Prober  Prober
	OnEvent func(Event)
	// Tick, when set, replaces every pool's probe interval (tests).
	Tick time.Duration
}

// Supervisor owns the replicas of one gateway process.
type Supervisor struct {
	opts Options

	mu       sync.Mutex
	boot     config.LocalInferenceConfig
	flags    map[string]bool
	replicas map[string]*replica
	parent   context.Context
	closed   bool
	wg       sync.WaitGroup

	discoverMu  sync.Mutex
	discovered  []Device
	discoverAt  time.Time
	discoverErr error
}

type replica struct {
	sup    *Supervisor
	id     string
	number int
	hash   string
	cancel context.CancelFunc
	wake   chan struct{}
	done   chan struct{}

	inflight atomic.Int64
	// drain makes the replica wait for its requests in flight when it is
	// ended because its pool was changed or removed.
	drain atomic.Bool
	// cur is the pool as the replica's own goroutine last read it; only
	// that goroutine touches it.
	cur config.LocalInferencePool

	// Guarded by sup.mu.
	pool         config.LocalInferencePool
	state        string
	reason       string
	desired      string
	restartAsked bool
	gpu          bool
	device       *Device
	fraction     float64
	proc         *process
	attempt      int
	restarts     int
	restartTimes []time.Time
	failures     int
	everReady    bool
	lastExit     string
	lastOutput   string
	startedAt    time.Time
	readyAt      time.Time
	lastProbeAt  time.Time
	nextStart    time.Time
}

type process struct {
	cmd  *exec.Cmd
	path string
	stop []string
	out  *tail
	done chan struct{}
	err  error
}

// tail keeps the end of a replica's output, to explain why it ended.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

const tailBytes = 4096

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailBytes {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-tailBytes:]...)
	}
	return len(p), nil
}

// lastLine is the last non-empty line, without control characters and cut
// to a length that fits a status row.
func (t *tail) lastLine() string {
	t.mu.Lock()
	text := string(t.buf)
	t.mu.Unlock()
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == unicode.ReplacementChar {
				return -1
			}
			return r
		}, lines[i]))
		if line == "" {
			continue
		}
		if len(line) > 300 {
			line = strings.ToValidUTF8(line[:300], "")
		}
		return line
	}
	return ""
}

// New returns a supervisor that runs nothing until Apply.
func New(parent context.Context, opts Options) *Supervisor {
	return &Supervisor{opts: opts, parent: parent, replicas: map[string]*replica{}, flags: map[string]bool{}}
}

// launchHash covers what a replica is started with, or where it is: a
// change there replaces the replica. Everything else about its pool (the
// alias, the routing strategy, the health and restart settings) is applied
// in place, without touching the process.
func launchHash(boot config.LocalInferenceConfig, pool config.LocalInferencePool, n int) string {
	boot.Pools = nil
	launch := []any{boot, pool.ID, pool.Backend, pool.ModeName(), pool.Model, pool.Weights, pool.ReplicaCount(), pool.Slots, pool.ContextTokens, pool.PortBase, pool.Image, pool.GPU, pool.APIKeyEnv, pool.ExtraArgs, pool.MetricsPath(), pool.StopGrace, n}
	if !pool.Supervised() {
		launch = append(launch, pool.Endpoints[n-1].URL)
	}
	raw, _ := json.Marshal(launch)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Apply reconciles the running replicas with the configuration: new ones
// start, removed ones stop, and one whose pool changed is replaced. A
// replica whose pool did not change keeps its process and its state.
func (s *Supervisor) Apply(boot config.LocalInferenceConfig, flags map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.boot = boot
	s.flags = map[string]bool{}
	for _, f := range config.LocalInferenceFlags {
		s.flags[f] = flags[f]
	}
	want := map[string]bool{}
	for _, pool := range boot.Pools {
		if pool.Disabled {
			continue
		}
		for n := 1; n <= pool.ReplicaCount(); n++ {
			id, hash := pool.ReplicaID(n), launchHash(boot, pool, n)
			want[id] = true
			desired := "running"
			if r := s.replicas[id]; r != nil {
				if r.hash == hash {
					r.pool = pool
					r.poke()
					continue
				}
				// Replaced: the old replica finishes its requests first,
				// and an operator's stop carries over.
				desired = r.desired
				r.drain.Store(true)
				r.cancel()
			}
			ctx, cancel := context.WithCancel(s.parent)
			r := &replica{sup: s, id: id, number: n, hash: hash, pool: pool, cur: pool, cancel: cancel, wake: make(chan struct{}, 1), done: make(chan struct{}), state: StateBlocked, reason: "pending", desired: desired}
			previous := s.replicas[id]
			s.replicas[id] = r
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				if previous != nil {
					// The replaced replica frees its port first.
					<-previous.done
				}
				r.run(ctx)
			}()
		}
	}
	for id, r := range s.replicas {
		if !want[id] {
			r.drain.Store(true)
			r.cancel()
			delete(s.replicas, id)
		}
	}
}

// Close stops every replica and waits for them.
func (s *Supervisor) Close() {
	s.mu.Lock()
	s.closed = true
	for _, r := range s.replicas {
		r.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// Ready reports whether the replica may receive traffic.
func (s *Supervisor) Ready(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.replicas[id]
	return r != nil && r.state == StateReady
}

// Acquire counts a request in flight on the replica; the returned
// function ends it. A stop waits for the count to reach zero.
func (s *Supervisor) Acquire(id string) func() {
	s.mu.Lock()
	r := s.replicas[id]
	s.mu.Unlock()
	if r == nil {
		return func() {}
	}
	r.inflight.Add(1)
	var once sync.Once
	return func() { once.Do(func() { r.inflight.Add(-1) }) }
}

// Start, Stop and Restart are the operator's actions.
func (s *Supervisor) Start(id string) error   { return s.action(id, "start") }
func (s *Supervisor) Stop(id string) error    { return s.action(id, "stop") }
func (s *Supervisor) Restart(id string) error { return s.action(id, "restart") }

func (s *Supervisor) action(id, action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.replicas[id]
	if r == nil {
		return ErrUnknownReplica
	}
	switch action {
	case "stop":
		r.desired = "stopped"
	case "restart":
		if !r.pool.Supervised() {
			return ErrNotSupervised
		}
		r.desired, r.restartAsked = "running", true
		r.clearFailureLocked()
	default:
		r.desired = "running"
		r.clearFailureLocked()
	}
	r.poke()
	return nil
}

func (r *replica) clearFailureLocked() {
	r.attempt, r.restartTimes, r.nextStart = 0, nil, time.Time{}
	if r.state == StateFailed || r.state == StateBackoff {
		r.state, r.reason = StateBlocked, "pending"
	}
}

func (r *replica) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Status lists every replica, by pool order and number.
func (s *Supervisor) Status() []ReplicaStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := make([]ReplicaStatus, 0, len(s.replicas))
	for _, pool := range s.boot.Pools {
		for n := 1; n <= pool.ReplicaCount(); n++ {
			r := s.replicas[pool.ReplicaID(n)]
			if r == nil {
				continue
			}
			st := ReplicaStatus{ID: r.id, Pool: r.pool.ID, Number: r.number, Backend: r.pool.Backend, Mode: r.pool.ModeName(), BaseURL: r.pool.ReplicaBaseURL(r.number), State: r.state, Reason: r.reason, Desired: r.desired, GPU: r.gpu, Device: r.device, MemoryFraction: r.fraction, InFlight: r.inflight.Load(), Restarts: r.restarts, LastExit: r.lastExit, LastOutput: r.lastOutput}
			if r.proc != nil && r.proc.cmd.Process != nil {
				st.PID = r.proc.cmd.Process.Pid
			}
			if r.pool.Supervised() && r.pool.Backend == "vllm" {
				st.Container = ContainerName(r.id)
			}
			for _, at := range r.restartTimes {
				if now.Sub(at) < time.Hour {
					st.RestartsLastHour++
				}
			}
			st.StartedAt, st.ReadyAt, st.LastProbeAt, st.NextStartAt = timePtr(r.startedAt), timePtr(r.readyAt), timePtr(r.lastProbeAt), timePtr(r.nextStart)
			out = append(out, st)
		}
	}
	return out
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// set records a state and emits an event when it changed. Requires sup.mu.
func (r *replica) setLocked(state, reason string) {
	if r.state == state && r.reason == reason {
		return
	}
	r.state, r.reason = state, reason
	if r.sup.opts.OnEvent == nil {
		return
	}
	e := Event{Name: "replica_" + state, Pool: r.pool.ID, Replica: r.id, Backend: r.pool.Backend, Mode: r.pool.ModeName(), State: state, Reason: reason, Detail: r.lastExit, Restarts: r.restarts}
	if r.device != nil {
		e.Device = r.device.ID
	}
	if r.proc != nil && r.proc.cmd.Process != nil {
		e.PID = r.proc.cmd.Process.Pid
	}
	// Outside the lock: the receiver logs, and must not be able to block
	// or re-enter the supervisor.
	go r.sup.opts.OnEvent(e)
}

func (r *replica) set(state, reason string) {
	r.sup.mu.Lock()
	r.setLocked(state, reason)
	r.sup.mu.Unlock()
}

func (r *replica) interval() time.Duration {
	if r.sup.opts.Tick > 0 {
		return r.sup.opts.Tick
	}
	return r.cur.HealthInterval()
}

func (r *replica) run(ctx context.Context) {
	defer close(r.done)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			r.end(r.drain.Load())
			r.set(StateStopped, "shutting_down")
			return
		case <-timer.C:
		case <-r.wake:
		}
		next := r.step(ctx)
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(next)
	}
}

// blockedReason is why the replica may not run now, or empty.
func (r *replica) blockedReason(flags map[string]bool, boot config.LocalInferenceConfig) string {
	if !flags["local_inference"] {
		return "flag_off:local_inference"
	}
	for _, f := range r.cur.GPUFlags() {
		if !flags[f] {
			return "flag_off:" + f
		}
	}
	if r.cur.Supervised() && !boot.Supervise {
		return "supervise_disabled"
	}
	return ""
}

// step advances the replica once and returns how long to wait.
func (r *replica) step(ctx context.Context) time.Duration {
	s := r.sup
	s.mu.Lock()
	flags, boot, desired, restart := s.flags, s.boot, r.desired, r.restartAsked
	r.restartAsked = false
	r.cur = r.pool
	proc := r.proc
	s.mu.Unlock()
	interval := r.interval()

	if reason := r.blockedReason(flags, boot); reason != "" {
		r.end(false)
		r.set(StateBlocked, reason)
		return interval
	}
	if desired == "stopped" {
		if proc != nil {
			r.set(StateStopping, "operator_stop")
			r.end(true)
		}
		r.set(StateStopped, "operator_stop")
		return interval
	}
	if !r.cur.Supervised() {
		r.probe(ctx, false)
		return interval
	}
	if proc != nil && restart {
		r.set(StateStopping, "operator_restart")
		r.end(true)
		proc = nil
	}
	if proc != nil {
		select {
		case <-proc.done:
			r.exited(proc)
			return r.untilNextStart(interval)
		default:
		}
		return r.probe(ctx, true)
	}
	s.mu.Lock()
	state, wait := r.state, time.Until(r.nextStart)
	s.mu.Unlock()
	if state == StateFailed {
		return interval
	}
	if wait > 0 {
		return min(wait, interval)
	}
	r.start(ctx, flags, boot)
	return min(interval, time.Second)
}

func (r *replica) untilNextStart(interval time.Duration) time.Duration {
	r.sup.mu.Lock()
	defer r.sup.mu.Unlock()
	if r.state == StateFailed {
		return interval
	}
	return max(min(time.Until(r.nextStart), interval), 10*time.Millisecond)
}

// devices lists what the pool's replicas may be bound to.
func (r *replica) devices(ctx context.Context, boot config.LocalInferenceConfig) ([]Device, error) {
	switch r.cur.GPUMode() {
	case "metal":
		return []Device{{ID: "metal", Kind: "metal"}}, nil
	case "nvidia":
		if len(r.cur.GPU.Devices) > 0 {
			out := make([]Device, len(r.cur.GPU.Devices))
			for i, id := range r.cur.GPU.Devices {
				out[i] = Device{ID: id, Kind: "gpu"}
				if config.LocalInferenceMIGDevice(id) {
					out[i].Kind = "mig"
				}
			}
			return out, nil
		}
		return r.sup.discover(ctx, boot.Runtimes.NvidiaSMI)
	}
	return nil, nil
}

// discover asks nvidia-smi for the GPUs and MIG slices, at most once every
// 30 seconds.
func (s *Supervisor) discover(ctx context.Context, path string) ([]Device, error) {
	s.discoverMu.Lock()
	defer s.discoverMu.Unlock()
	// A failure is remembered as long as an answer: every blocked replica
	// asks again each second otherwise.
	if !s.discoverAt.IsZero() && time.Since(s.discoverAt) < 30*time.Second {
		return s.discovered, s.discoverErr
	}
	if path == "" {
		return nil, errors.New("no nvidia_smi runtime")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-L") // #nosec G204 -- boot-admitted absolute path, fixed argument
	cmd.Env = baseEnv()
	out, err := cmd.Output()
	s.discoverAt, s.discoverErr, s.discovered = time.Now(), err, nil
	if err == nil {
		s.discovered = ParseDevices(string(out))
	}
	return s.discovered, err
}

// start launches the replica's process, or records why it cannot.
func (r *replica) start(ctx context.Context, flags map[string]bool, boot config.LocalInferenceConfig) {
	s := r.sup
	gpu := r.cur.GPUMode() != "off"
	var device *Device
	if gpu {
		devices, err := r.devices(ctx, boot)
		if err != nil {
			r.set(StateBlocked, "device_discovery_failed")
			return
		}
		index := r.number - 1
		if len(devices) == 0 || index >= len(devices) && !r.cur.GPU.ShareDevice {
			r.set(StateBlocked, "no_device")
			return
		}
		d := devices[index%len(devices)]
		d.sharers = 1
		if r.cur.GPU.ShareDevice {
			d.sharers = 0
			for n := 1; n <= r.cur.ReplicaCount(); n++ {
				if (n-1)%len(devices) == index%len(devices) {
					d.sharers++
				}
			}
		}
		if d.Kind == "mig" && !flags["local_inference_mig"] {
			r.set(StateBlocked, "flag_off:local_inference_mig")
			return
		}
		device = &d
	}
	var bound Device
	if device != nil {
		bound = *device
	}
	l, err := buildLaunch(boot, r.cur, r.number, gpu, bound)
	if err != nil {
		r.set(StateBlocked, "weights_unavailable")
		return
	}
	if len(l.before) > 0 {
		beforeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		before := exec.CommandContext(beforeCtx, l.path, l.before...) // #nosec G204 -- boot-admitted runtime, arguments built from validated fields
		before.Env = l.env
		_ = before.Run()
		cancel()
	}
	port := r.cur.PortBase + r.number - 1
	if conn, err := net.DialTimeout("tcp", net.JoinHostPort(config.LocalInferenceHost, strconv.Itoa(port)), 300*time.Millisecond); err == nil {
		_ = conn.Close()
		// Something the gateway did not start already listens there: a
		// replica left by an earlier gateway process, or another program.
		r.set(StateBlocked, "port_in_use")
		return
	}
	cmd := exec.Command(l.path, l.args...) // #nosec G204 -- boot-admitted runtime, arguments built from validated fields
	cmd.Env, cmd.Dir = l.env, os.TempDir()
	out := &tail{}
	cmd.Stdout, cmd.Stderr = out, out
	// A helper that outlives the server and holds its output open must
	// not keep the exit from being noticed.
	cmd.WaitDelay = 2 * time.Second
	ownGroup(cmd)
	p := &process{cmd: cmd, path: l.path, stop: l.stop, out: out, done: make(chan struct{})}
	now := time.Now()
	if err := cmd.Start(); err != nil {
		s.mu.Lock()
		r.gpu, r.device, r.lastExit, r.lastOutput = gpu, device, "start failed", ""
		s.mu.Unlock()
		r.scheduleRestart("start_failed")
		return
	}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
		r.poke()
	}()
	s.mu.Lock()
	r.proc, r.gpu, r.device, r.startedAt, r.readyAt, r.failures, r.everReady = p, gpu, device, now, time.Time{}, 0, false
	r.fraction = 0
	if gpu && r.cur.Backend == "vllm" {
		r.fraction = MemoryFraction(r.cur, bound)
	}
	r.setLocked(StateStarting, "")
	s.mu.Unlock()
}

// exited records a process that ended on its own and plans its restart.
func (r *replica) exited(p *process) {
	exit := "exited"
	var exitErr *exec.ExitError
	if errors.As(p.err, &exitErr) {
		exit = exitErr.String()
	} else if p.err == nil {
		exit = "exit status 0"
	}
	// The server is gone; whatever it started in its process group (a
	// model runner, a worker) goes with it, so that its memory and its
	// port are free for the restart.
	kill(p.cmd)
	r.sup.mu.Lock()
	r.proc, r.lastExit, r.lastOutput = nil, exit, p.out.lastLine()
	r.sup.mu.Unlock()
	r.scheduleRestart("exited")
}

// scheduleRestart plans the next start with a doubling backoff, or gives
// up when the replica was restarted too often in the last hour.
func (r *replica) scheduleRestart(reason string) {
	s := r.sup
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	r.restartTimes = slices.DeleteFunc(r.restartTimes, func(at time.Time) bool { return now.Sub(at) >= time.Hour })
	if len(r.restartTimes) >= r.pool.RestartsPerHour() {
		r.nextStart = time.Time{}
		r.setLocked(StateFailed, "restart_limit")
		return
	}
	delay := r.pool.RestartBackoff() << min(r.attempt, 10)
	if s.opts.Tick > 0 {
		delay = s.opts.Tick << min(r.attempt, 10)
	}
	delay = min(delay, time.Minute)
	r.attempt++
	r.restarts++
	r.restartTimes = append(r.restartTimes, now)
	r.nextStart = now.Add(delay)
	r.setLocked(StateBackoff, reason)
}

// end stops the replica's process, if any. drain waits first for the
// requests in flight, up to the pool's stop grace.
func (r *replica) end(drain bool) {
	s := r.sup
	s.mu.Lock()
	p := r.proc
	r.proc = nil
	s.mu.Unlock()
	if p == nil {
		return
	}
	grace := r.cur.StopGraceDuration()
	if s.opts.Tick > 0 {
		grace = 40 * s.opts.Tick
	}
	if drain {
		deadline := time.Now().Add(grace)
		for r.inflight.Load() > 0 && time.Now().Before(deadline) {
			select {
			case <-p.done:
				deadline = time.Time{}
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	exited := false
	select {
	case <-p.done:
		exited = true
	default:
	}
	if exited {
		// Nothing to signal: only what it left in its group.
		kill(p.cmd)
	} else if len(p.stop) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), grace+10*time.Second)
		stop := exec.CommandContext(ctx, p.path, p.stop...) // #nosec G204 -- boot-admitted runtime, arguments built from validated fields
		stop.Env = p.cmd.Env
		_ = stop.Run()
		cancel()
	} else {
		terminate(p.cmd)
	}
	select {
	case <-p.done:
	case <-time.After(grace):
		kill(p.cmd)
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
		}
	}
	s.mu.Lock()
	r.lastExit, r.lastOutput, r.failures = "stopped by the gateway", p.out.lastLine(), 0
	s.mu.Unlock()
}

// probe checks the replica's health and its model list, and moves it
// between starting, ready and unhealthy. A supervised replica that does
// not get ready in time, or stays unresponsive, is ended and restarted.
func (r *replica) probe(ctx context.Context, supervised bool) time.Duration {
	s := r.sup
	interval := r.interval()
	ok, reason := false, "probe_failed"
	if s.opts.Prober != nil {
		base := r.cur.ReplicaBaseURL(r.number)
		probeCtx, cancel := context.WithTimeout(ctx, min(2*time.Second, max(interval, 250*time.Millisecond)))
		status, err := s.opts.Prober.Probe(probeCtx, r.id, origin(base)+r.cur.HealthPath())
		if err == nil && status == 200 {
			status, err = s.opts.Prober.Probe(probeCtx, r.id, strings.TrimSuffix(base, "/")+"/models")
		}
		cancel()
		ok = err == nil && status == 200
		if err == nil && status != 200 {
			reason = "probe_status"
		}
	}
	if ctx.Err() != nil {
		return interval
	}
	now := time.Now()
	s.mu.Lock()
	r.lastProbeAt = now
	if ok {
		r.failures, r.attempt, r.everReady = 0, 0, true
		if r.state != StateReady {
			r.readyAt = now
		}
		r.setLocked(StateReady, "")
		s.mu.Unlock()
		return interval
	}
	r.failures++
	failures, ever, started := r.failures, r.everReady, r.startedAt
	switch {
	case !supervised:
		if r.state != StateReady || failures >= r.cur.UnhealthyAfter() {
			r.setLocked(StateUnhealthy, reason)
		}
	case ever && failures >= r.cur.UnhealthyAfter():
		r.setLocked(StateUnhealthy, reason)
	}
	s.mu.Unlock()
	if !supervised {
		return interval
	}
	readyTimeout := r.cur.ReadyTimeout()
	if s.opts.Tick > 0 {
		readyTimeout = 200 * s.opts.Tick
	}
	switch {
	case !ever && now.Sub(started) > readyTimeout:
		r.end(false)
		s.mu.Lock()
		r.lastExit = "ended by the gateway: not ready in time"
		s.mu.Unlock()
		r.scheduleRestart("ready_timeout")
	case ever && failures >= 2*r.cur.UnhealthyAfter():
		r.end(false)
		s.mu.Lock()
		r.lastExit = "ended by the gateway: stopped answering"
		s.mu.Unlock()
		r.scheduleRestart("unresponsive")
	case !ever:
		return min(interval, time.Second)
	}
	return interval
}

// origin is the scheme, host and port of a base URL.
func origin(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	return u.Scheme + "://" + u.Host
}
