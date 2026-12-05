package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

type lifecycleOptions struct {
	DrainDelay, ShutdownTimeout time.Duration
	lifecycle                   config.LifecycleConfig
}

func loadLifecycleOptions(getenv func(string) string, raw config.LifecycleConfig) (lifecycleOptions, error) {
	captured, err := raw.Capture(getenv)
	if err != nil {
		return lifecycleOptions{}, err
	}
	limits, _ := captured.Applied()
	return lifecycleOptions{DrainDelay: limits.DrainDelay, ShutdownTimeout: limits.ShutdownTimeout, lifecycle: captured}, nil
}

// The caller must wait for this function before closing databases or telemetry.
//
// Readiness is withdrawn first and requests keep being served for the drain
// delay, while load balancers stop sending here; only then does admission stop
// (503 draining) and the listener close. Refusing during the delay turned the
// propagation lag into client errors: 9 of 1,100 requests in a GKE rollout
// with a 10 s delay.
func drainHTTPServer(server *http.Server, withdrawReadiness, beginDrain func(), options lifecycleOptions) error {
	// A keep-alive client keeps sending on the connection it already holds,
	// so after a load balancer stops opening new connections to this replica
	// that client's requests would still arrive here and be refused as
	// draining for the whole drain delay (measured on GKE: every
	// request of the client for 10 s). From now on every HTTP/1 response
	// carries Connection: close, so the client's next request opens a new
	// connection and reaches a ready replica. Idle connections are NOT closed
	// here: closing one while its client is writing a request resets that
	// request (1 in about 1, 700 per rollout on GKE); a request on it is
	// served and closes it instead. Shutdown closes the ones still idle after
	// the delay. Set before readiness is withdrawn, so no response outlives
	// the delay on a reusable connection.
	if closer, ok := server.Handler.(*drainCloser); ok {
		closer.closing.Store(true)
	} else {
		server.SetKeepAlivesEnabled(false)
	}
	withdrawReadiness()
	if options.DrainDelay > 0 {
		timer := time.NewTimer(options.DrainDelay)
		<-timer.C
	}
	beginDrain()
	ctx, cancel := context.WithTimeout(context.Background(), options.ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		_ = server.Close()
		return err
	}
	return nil
}

// drainCloser marks every HTTP/1 response Connection: close once the drain
// has begun, without closing idle connections under a client that may be
// writing to them (HTTP/2 ends with Shutdown's GOAWAY instead).
type drainCloser struct {
	next    http.Handler
	closing atomic.Bool
}

func (d *drainCloser) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if d.closing.Load() && r.ProtoMajor < 2 {
		w.Header().Set("Connection", "close")
	}
	d.next.ServeHTTP(w, r)
}

// repeatedSignalWindow is how long after the first stop signal another one is
// taken as the same stop delivered twice, and ignored, instead of a request to
// end the drain at once. A supervisor that signals a whole cgroup or process
// group (systemd's default KillMode=control-group, `kill -- -PGID`) reaches
// the gateway and a wrapper around it together, and the wrapper (the NPX
// launcher, npm exec) forwards its copy within milliseconds; a person who
// presses Ctrl+C again to force the stop does it after reading the drain
// line, well over a second later. One second leaves a loaded host's
// forwarding room and stays below a deliberate second press. It describes how
// signals arrive, not an operator policy, so it is not a setting.
const repeatedSignalWindow = time.Second

// listenForStops starts listening for the stops that drain the gateway:
// SIGINT, SIGTERM and, when the launcher passed one, the end of the parent
// lifeline. Buffered so a burst of duplicate deliveries reaches
// watchStopSignals and is logged instead of being dropped by the runtime.
func listenForStops(lifeline *os.File, log *slog.Logger) chan os.Signal {
	stops := make(chan os.Signal, 4)
	signal.Notify(stops, syscall.SIGINT, syscall.SIGTERM)
	if lifeline != nil {
		go watchParentLifeline(lifeline, stops, log)
	}
	return stops
}

// awaitFirstStop waits for the first stop, or for done when the listener
// ended without one. After a stop the gateway keeps listening for the rest of
// the process (watchStopSignals): the same stop delivered twice (a group or
// cgroup signal plus a wrapper's forward) must not end the drain, and a
// deliberate second one later must; signal.Stop at this point used to
// hand the second signal to its default action, ending the drain at once.
// Without a stop, a signal from here on ends the process with its default
// action, as before.
func awaitFirstStop(stops chan os.Signal, done <-chan struct{}, log, forced *slog.Logger, exit func(int)) (os.Signal, bool) {
	select {
	case first := <-stops:
		go watchStopSignals(stops, first, time.Now(), time.Now, log, forced, exit)
		return first, true
	case <-done:
		signal.Stop(stops)
		return nil, false
	}
}

// watchStopSignals runs from the first stop signal, received at first, for
// the rest of the process: a signal within repeatedSignalWindow of the first
// is ignored, a later one ends the process at once with 128 + its number (130
// for SIGINT, 143 for SIGTERM), the status the signal's default action gave
// before. The window counts from the first signal, so a stream of duplicates
// never extends it. The forced line goes to a logger that writes directly:
// exit skips the deferred flushes of a queued one. A closed parent lifeline
// is a first stop only: once the drain runs it changes nothing, since a
// launcher killed during the drain is no request to cut it short. When the
// lifeline started the drain (firstStop), nobody asked for it, so the first
// signal after it (a cleanup SIGTERM, say) counts as the first deliberate
// stop: it is ignored and starts the window, and only a later one forces the
// exit.
func watchStopSignals(signals <-chan os.Signal, firstStop os.Signal, first time.Time, now func() time.Time, log, forced *slog.Logger, exit func(int)) {
	_, deliberate := firstStop.(parentLifelineClosed)
	deliberate = !deliberate
	for received := range signals {
		if _, lifeline := received.(parentLifelineClosed); lifeline {
			log.Info("gateway parent lifeline closed while draining, ignored")
			continue
		}
		if !deliberate {
			deliberate, first = true, now()
			log.Info("gateway stop signal while draining after the parent lifeline closed, ignored", "signal", received.String(), "window", repeatedSignalWindow)
			continue
		}
		since := now().Sub(first)
		if since < repeatedSignalWindow {
			log.Info("gateway stop signal repeated, ignored", "signal", received.String(), "since_first_ms", since.Milliseconds(), "window", repeatedSignalWindow)
			continue
		}
		forced.Warn("gateway forced exit", "signal", received.String(), "since_first_ms", since.Milliseconds())
		exit(forcedExitCode(received))
		return
	}
}

// forcedExitCode is the status a shell reports for a process a signal ended:
// 128 + the signal number.
func forcedExitCode(received os.Signal) int {
	if number, ok := received.(syscall.Signal); ok {
		return 128 + int(number)
	}
	return 1
}
