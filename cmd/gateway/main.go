package main

import (
	// The Enterprise Edition, linked into the one binary.
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	_ "github.com/m7gtw/gateway/ee/adaptiverouting"
	_ "github.com/m7gtw/gateway/ee/agentevals"
	_ "github.com/m7gtw/gateway/ee/agentsimulation"
	_ "github.com/m7gtw/gateway/ee/aliasevaluators"
	_ "github.com/m7gtw/gateway/ee/artifacts"
	_ "github.com/m7gtw/gateway/ee/attribution"
	_ "github.com/m7gtw/gateway/ee/auditchain"
	_ "github.com/m7gtw/gateway/ee/auditexplorer"
	_ "github.com/m7gtw/gateway/ee/auditretention"
	_ "github.com/m7gtw/gateway/ee/cachesharing"
	_ "github.com/m7gtw/gateway/ee/contentredaction"
	_ "github.com/m7gtw/gateway/ee/customroles"
	_ "github.com/m7gtw/gateway/ee/evalcomments"
	_ "github.com/m7gtw/gateway/ee/evals"
	_ "github.com/m7gtw/gateway/ee/evaluationmetrics"
	_ "github.com/m7gtw/gateway/ee/externalauthz"
	_ "github.com/m7gtw/gateway/ee/guardrailpolicies"
	_ "github.com/m7gtw/gateway/ee/keyrotation"
	_ "github.com/m7gtw/gateway/ee/latencymonitors"
	_ "github.com/m7gtw/gateway/ee/mcpaudit"
	_ "github.com/m7gtw/gateway/ee/organizations"
	_ "github.com/m7gtw/gateway/ee/orgmodelaliases"
	_ "github.com/m7gtw/gateway/ee/promptcompression"
	_ "github.com/m7gtw/gateway/ee/promptdelegations"
	_ "github.com/m7gtw/gateway/ee/promptlabels"
	_ "github.com/m7gtw/gateway/ee/promptscoped"
	_ "github.com/m7gtw/gateway/ee/regressionsuites"
	_ "github.com/m7gtw/gateway/ee/requestreplay"
	_ "github.com/m7gtw/gateway/ee/reviewcalibration"
	_ "github.com/m7gtw/gateway/ee/routeexperiments"
	_ "github.com/m7gtw/gateway/ee/scim"
	_ "github.com/m7gtw/gateway/ee/secretmanager"
	_ "github.com/m7gtw/gateway/ee/sso"
	_ "github.com/m7gtw/gateway/ee/teamconsole"
	_ "github.com/m7gtw/gateway/ee/topicsapi"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	bundledconfig "github.com/m7gtw/gateway/config"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/netlisten"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/web"
)

// main only turns run's result into the exit status: os.Exit skips deferred
// calls, so every flush and close happens inside run before it returns.
func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func bundledProfileYAML() ([]byte, error) {
	return config.BundledProfileYAML(bundledconfig.YAML())
}

func loadStartupConfig(getenv func(string) string) (*config.Config, error) {
	if path := getenv("GATEWAY_CONFIG"); path != "" {
		return config.Load(path)
	}
	raw, err := bundledProfileYAML()
	if err != nil {
		return nil, err
	}
	return config.LoadRaw(raw)
}

// startup collects what the process started, so a failure at any later
// step undoes it in reverse order (flushing the OTLP log exporter last, so
// the failure itself is exported) before the process exits non-zero.
type startup struct {
	stderr io.Writer
	log    *slog.Logger
	mu     sync.Mutex
	undo   []func()
}

// started registers a cleanup; it runs once, on failure or at exit.
func (s *startup) started(cleanup func()) {
	var once sync.Once
	s.mu.Lock()
	s.undo = append(s.undo, func() { once.Do(cleanup) })
	s.mu.Unlock()
}

// close runs the registered cleanups, newest first.
func (s *startup) close() {
	s.mu.Lock()
	undo := s.undo
	s.undo = nil
	s.mu.Unlock()
	for i := len(undo) - 1; i >= 0; i-- {
		undo[i]()
	}
}

// fail reports why the process cannot continue and returns the exit status.
// Before the logger exists the message goes to stderr; after, it is a
// structured log line (stdout and OTLP), flushed by close.
func (s *startup) fail(what string, err error) int {
	if s.log != nil {
		s.log.Error("startup_failed", "stage", what, "error", err)
	} else {
		fmt.Fprintf(s.stderr, "%s: %v\n", what, err)
	}
	s.close()
	return 1
}

// processStarted is taken as the package initializes, before main runs.
var processStarted = time.Now()

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if refuseArguments(args, stderr) {
		return 2
	}
	if len(args) > 0 && args[0] == "version" {
		return printVersion(stdout, stderr)
	}
	if len(args) > 0 && args[0] == "edition" {
		raw, err := config.EditionManifestJSON()
		if err != nil {
			fmt.Fprintln(stderr, "invalid compiled edition manifest")
			return 1
		}
		if _, err := stdout.Write(raw); err != nil {
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "keygen" {
		return keygen(stdout, stderr)
	}
	// Before any subcommand that reads the environment, and so before any
	// secret-manager CLI it may start. Refused arguments, version,
	// edition and keygen above read no environment and start no process.
	lifelineFD := takeParentLifeline(getenv)
	if len(args) > 0 && args[0] == "healthcheck" {
		return healthcheck(getenv, stderr)
	}
	if len(args) > 0 && args[0] == "antigravity" {
		return antigravity(args, getenv, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "topics" {
		return topicsCLI(args, getenv, os.Stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "native-mfa-reset" {
		return nativeMFAReset(args[2], getenv, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "source-of-truth" {
		return sourceOfTruth(args, getenv, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "import-identities" {
		return importIdentities(args, getenv, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "reencrypt" {
		return reencrypt(args[1] == "--apply", getenv, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "content-rewrap" {
		return contentRewrap(args[1] == "--apply", len(args) == 3, getenv, stdout)
	}
	if len(args) > 0 && args[0] == "audit-verify" {
		return auditVerify(args[1:], getenv, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "migrate" {
		return migrate(len(args) == 2, getenv, stdout, stderr)
	}
	st := &startup{stderr: stderr}
	defer st.close()
	c, err := loadStartupConfig(getenv)
	if err != nil {
		// A credential the secret manager could not deliver looks "missing";
		// name the manager and why, so the operator fixes the right thing.
		if diagnosis := config.SecretManagerDiagnosis(); diagnosis != "" {
			err = fmt.Errorf("%w; %s", err, diagnosis)
		}
		return st.fail("invalid configuration", err)
	}
	httpOptions, err := loadHTTPOptions(getenv, c.Server)
	if err != nil {
		return st.fail("invalid HTTP configuration", err)
	}
	c.Server = httpOptions.server
	// The platform's PORT, before the probe target is derived from listen.
	c.Server, c.Listen, err = c.Server.CaptureListen(c.Listen, getenv)
	if err != nil {
		return st.fail("invalid listen configuration", err)
	}
	c.Server, err = c.Server.CaptureHealthcheck(c.Listen, getenv)
	if err != nil {
		return st.fail("invalid probe configuration", err)
	}
	lifecycle, err := loadLifecycleOptions(getenv, c.Lifecycle)
	if err != nil {
		return st.fail("invalid lifecycle configuration", err)
	}
	c.Lifecycle = lifecycle.lifecycle
	c.Storage.Database, err = c.Storage.Database.CaptureAutoMigrate(getenv)
	if err != nil {
		return st.fail("invalid storage configuration", err)
	}
	c.Storage.Database, err = c.Storage.Database.CaptureMigrationTimeout(getenv)
	if err != nil {
		return st.fail("invalid storage configuration", err)
	}
	// Checked by validate too, like the other environment values; watched
	// from the moment the signal handling below starts.
	lifeline, err := openParentLifeline(lifelineFD)
	if err != nil {
		return st.fail("invalid parent lifeline", err)
	}
	if len(args) > 0 && args[0] == "validate" {
		if lifeline != nil {
			_ = lifeline.Close()
		}
		fmt.Fprintln(stdout, "configuration valid")
		return 0
	}
	if c.Features["ui"] {
		if _, err := web.ContentSecurityPolicy(); err != nil {
			return st.fail("invalid console bundle", err)
		}
		// The compressed copies of the console page are made once, here,
		// not per request: gzip now, Brotli in the background.
		if c.FeatureOn("console_compression") {
			if err := web.Precompress(); err != nil {
				return st.fail("invalid console bundle", err)
			}
		}
	}
	c.CaptureOTLPExports(getenv)
	// The resource identity of every exported signal, read once:
	// service.instance.id, service.version and deployment.environment.name.
	c.Telemetry = c.Telemetry.CaptureResource(version, getenv)
	resource := c.Telemetry.Resource()
	telemetry.SetResource(telemetry.Resource{Version: resource.ServiceVersion, Environment: resource.DeploymentEnvironment, InstanceID: resource.ServiceInstanceID, PodName: resource.K8sPodName, Namespace: resource.K8sNamespaceName})
	telemetry.SetConsoleURL(resource.ConsoleURL)
	level := slog.LevelInfo
	if c.Logging.EffectiveLevel() == "warn" {
		level = slog.LevelWarn
	}
	if c.Logging.EffectiveLevel() == "error" {
		level = slog.LevelError
	}
	levelControl := new(slog.LevelVar)
	levelControl.Set(level)
	// With request events on, the log and the events share stdout
	// through one serialized writer, so their lines never interleave.
	logOut := stdout
	var eventOut *telemetry.SyncWriter
	if c.Logging.RequestEventsMode() == config.RequestEventsStdout {
		eventOut = telemetry.NewSyncWriter(stdout)
		logOut = eventOut
	}
	// logging.write_mode async: the main logger's records are encoded
	// and written by one worker behind a bounded queue, in order and with
	// backpressure; the worker batches whole lines. Records the caller must
	// write itself (non-scalar values, Error and above) and the diagnostics
	// below write directly, so the stream is serialized for both. sync keeps
	// the encoding and write on the goroutine that logs, as before.
	async := c.Logging.LogWriteMode() == config.LogWriteAsync
	if async && eventOut == nil {
		logOut = telemetry.NewSyncWriter(stdout)
	}
	handlerOptions := &slog.HandlerOptions{Level: levelControl}
	direct := slog.NewJSONHandler(logOut, handlerOptions)
	var handler slog.Handler = direct
	// Shutdown/export diagnostics use the same JSON format and stream without
	// feeding the log exporter's failure back into its own queue; they are
	// written directly, also in async mode.
	diagnosticLog := slog.New(telemetry.NewContextHandler(direct))
	var logQueue *telemetry.LogQueue
	var queued slog.Handler
	if async {
		batch := telemetry.NewLineBatchWriter(logOut)
		queued = slog.NewJSONHandler(batch, handlerOptions)
		logQueue = telemetry.NewLogQueue(batch)
	}
	var exporter *telemetry.Exporter
	if c.Features["otlp_logs"] {
		endpoint, endpointErr := c.Telemetry.LogsEndpoint()
		if endpointErr != nil {
			return st.fail("invalid telemetry configuration", endpointErr)
		}
		protocol, protocolErr := c.Telemetry.Protocol()
		if protocolErr != nil {
			return st.fail("invalid telemetry configuration", protocolErr)
		}
		var h *telemetry.Handler
		h, exporter, err = telemetry.NewHandler(handler, endpoint, protocol, diagnosticLog)
		if err != nil {
			return st.fail("invalid telemetry configuration", err)
		}
		handler = h
		if queued != nil {
			// The same exporter for queued and direct records.
			queued = h.WithBase(queued)
		}
		st.started(func() {
			ctx, cancel := context.WithTimeout(context.Background(), logsFlushWindow)
			defer cancel()
			if err := exporter.Shutdown(ctx); err != nil {
				diagnosticLog.Error("telemetry_shutdown_failed", "signal", "logs", "error", err)
			}
		})
	}
	if logQueue != nil {
		handler = logQueue.Handler(queued, handler)
		// Registered after the log exporter, so it runs before it: every
		// queued record reaches stdout and the export queue first. A record
		// logged later is written directly, after the queued ones.
		st.started(func() {
			ctx, cancel := context.WithTimeout(context.Background(), logQueueWindow)
			defer cancel()
			if pending := logQueue.Close(ctx); pending > 0 {
				// stdout is stuck: say so where it can still be read.
				fmt.Fprintf(stderr, "log queue not flushed: %d records still queued after %s\n", pending, logQueueWindow)
			}
		})
	}
	// Every record logged with a request context carries its request,
	// trace and span IDs. The default logger is the same one, so code that
	// logs through slog's package functions, and the standard log package
	// (which SetDefault redirects), reach the same JSON stream and export.
	log := slog.New(telemetry.NewContextHandler(handler))
	slog.SetDefault(log)
	st.log = log
	c.Logging, err = c.Logging.CaptureLevel(strings.ToLower(level.String()))
	if err != nil {
		return st.fail("invalid logging configuration", err)
	}
	// GC and admission share one immutable observation, even if the container's
	// limit changes while booting. A rollout captures a new sizing snapshot.
	memory := captureMemory(cgroupMemoryLimit)
	pacing, err := chooseGCPacing(getenv, memory.lookup, c.Runtime)
	if err != nil {
		return st.fail("invalid runtime configuration", err)
	}
	pacing.apply()
	observedGC, observedMemory, err := observeRuntime()
	if err != nil {
		return st.fail("runtime observation failed", err)
	}
	// Once, whoever chose the values: what the runtime runs with and where
	// each came from (environment > YAML > default or derived).
	log.LogAttrs(context.Background(), slog.LevelInfo, "gc_pacing", gcPacingAttrs(observedGC, observedMemory, pacing)...)
	c.Runtime, err = c.Runtime.WithApplied(observedGC, observedMemory, pacing.gcSource, pacing.memorySource)
	if err != nil {
		return st.fail("runtime observation failed", err)
	}
	gw, err := gateway.NewWithMemoryLimit(c, log, memory.limit)
	if err != nil {
		return st.fail("invalid admission configuration", err)
	}
	gw.SetLoggingLevelController(levelControl)
	gw.SetLogQueue(logQueue)
	var requestEvents *gateway.RequestEventWriter
	if eventOut != nil {
		requestEvents = gateway.NewRequestEventWriter(eventOut, log)
		gw.SetRequestEvents(requestEvents)
		st.started(func() {
			ctx, cancel := context.WithTimeout(context.Background(), requestEventsWindow)
			defer cancel()
			requestEvents.Close(ctx)
		})
		log.Info("request_events_enabled", "destination", c.Logging.RequestEventsMode(), "source", c.Logging.RequestEventsSource(), "schema_version", gateway.RequestEventSchemaVersion)
	}
	adoptHTTP := func() error {
		selectedHTTP, err := gw.AdoptBootSettings()
		if err != nil {
			return err
		}
		selectedLimits, known := selectedHTTP.AppliedHTTP()
		if !known {
			return fmt.Errorf("owned HTTP settings unavailable")
		}
		httpOptions = structHTTPOptions(selectedLimits, selectedHTTP)
		return nil
	}
	limits := gw.AdmissionLimits()
	log.Info("admission_limits", "stream_admission_enabled", limits.Enabled, "memory_limit_bytes", limits.MemoryLimit,
		"max_buffered_request_mib", limits.BufferedRequestBytes>>20, "body_source", limits.BufferedRequestSource)
	if limits.Enabled {
		log.Info("relay_admission_limits", "max_relay_streams", limits.RelayStreams, "max_relay_buffer_mib", limits.RelayBufferBytes>>20,
			"admission_memory_percent", limits.MemoryPercent, "stream_reservation_kib", limits.StreamReservationBytes>>10,
			"relay_count_source", limits.RelayStreamsSource, "relay_buffer_source", limits.RelayBufferSource,
			"memory_percent_source", limits.MemoryPercentSource, "reservation_source", limits.StreamReservationSource)
		if limits.OverShare {
			log.Warn("admission_memory_share_exceeded", "explicit_limits", true)
		}
		if limits.OverPoolHeadroom {
			log.Warn("relay_admission_exceeds_pool_headroom", "explicit_relay_count", true)
		}
	}
	cacheStartupCtx, stopCacheStartup := context.WithTimeout(context.Background(), 3*time.Second)
	cacheStartupErr := gw.ValidateCacheBackend(cacheStartupCtx)
	stopCacheStartup()
	if cacheStartupErr != nil {
		return st.fail("cache startup validation failed", cacheStartupErr)
	}
	// A shared backend without distributed_exact_cache bypasses every
	// exact-cache lookup (no fallback to memory) and no answer says so;
	// gateway_exact_cache_lookups_total counts it as distributed_disabled.
	if c.Features["exact_cache"] && c.CacheBackend.Kind() != "memory" && !c.Features["distributed_exact_cache"] {
		log.Warn("exact_cache_bypassed", "reason", "distributed_disabled")
	}
	if err := gw.ValidateNetwork(); err != nil {
		return st.fail("invalid network configuration", err)
	}
	ceiling, known := gw.TransportConnectionCeiling()
	if !known {
		return st.fail("invalid network configuration", fmt.Errorf("upstream connection ceiling unavailable"))
	}
	c.Network, err = c.Network.CapturePoolCeiling(ceiling)
	if err != nil {
		return st.fail("invalid network configuration", err)
	}
	networkApplied, known := gw.NetworkSettingsObservation()
	if !known {
		return st.fail("invalid network configuration", fmt.Errorf("network startup settings unavailable"))
	}
	c.Network, err = c.Network.CaptureSettings(networkApplied)
	if err != nil {
		return st.fail("invalid network configuration", err)
	}
	// PostgreSQL is mandatory: every deployment keeps its state there,
	// so a missing database stops the boot here instead of surfacing as 503s.
	if config.Secret(c.Storage.DatabaseURLEnv) == "" {
		return st.fail("PostgreSQL is required", fmt.Errorf("set %s (storage.database_url_env), or %s_FILE with secret_files, to the database URL", c.Storage.DatabaseURLEnv, c.Storage.DatabaseURLEnv))
	}
	syncCtx, stopSync := context.WithCancel(context.Background())
	defer stopSync()
	storageOptions := c.Storage.Database.Normalized()
	ctx, cancel := context.WithTimeout(context.Background(), storageOptions.Duration(storageOptions.StartupTimeout)+storageOptions.Duration(storageOptions.MigrationTimeout))
	database, err := store.OpenConfigured(ctx, config.Secret(c.Storage.DatabaseURLEnv), c.Storage)
	cancel()
	var behind *store.SchemaBehindError
	if errors.As(err, &behind) {
		return st.fail("database schema out of date", err)
	}
	var ahead *store.SchemaAheadError
	if errors.As(err, &ahead) {
		return st.fail("database schema newer than this binary", err)
	}
	if err != nil {
		return st.fail("database unavailable", err)
	}
	st.started(database.Close)
	logDatabaseBoot(st.log, database.Boot())
	maximum, minimum, known := database.PoolConnectionLimits()
	if !known {
		return st.fail("invalid postgres pool configuration", fmt.Errorf("postgres pool bounds unavailable"))
	}
	c.Storage.Database, err = c.Storage.Database.CapturePoolLimits(maximum, minimum)
	if err != nil {
		return st.fail("invalid postgres pool configuration", err)
	}
	postgresApplied, known := database.PoolSettingsObservation()
	if !known {
		return st.fail("invalid postgres pool configuration", fmt.Errorf("postgres startup settings unavailable"))
	}
	c.Storage.Database, err = c.Storage.Database.CaptureSettings(postgresApplied)
	if err != nil {
		return st.fail("invalid postgres pool configuration", err)
	}
	// After a failover every new connection waits connect_timeout on
	// the dead first host; when that does not fit the request bound, the
	// requests needing one fail until the pool refills in the background.
	// The host count and durations only, never the URL.
	if w, risky := c.Storage.Database.FailoverTimeoutRisk(); risky {
		st.log.Warn("database_failover_timeouts", "hosts", w.Hosts, "connect_timeout", w.ConnectTimeout, "acquire_timeout", w.AcquireTimeout, "admission_timeout", w.AdmissionTimeout, "request_bound", w.RequestBound, "remedy", "set storage.database.connect_timeout below the request bound, for example 1s")
	}
	// The declared-configuration steps, the first configuration read and the
	// OIDC epoch record share one startup_timeout. A slow database, or one
	// that restarts or drops the connection meanwhile, is retried with
	// backoff until it ends: the replica is not ready (no listener) and does
	// not crash-loop. At the end of the budget, or on a definite answer, the
	// process still exits non-zero: the gateway does not serve without its
	// database.
	boot := newBootBudget(storageOptions.Duration(storageOptions.StartupTimeout), log)
	for _, step := range []bootStep{
		{"content key check failed", func(ctx context.Context) error { return gateway.CheckContentKeyRetirement(ctx, database, c) }},
		{"oidc session epoch check failed", func(ctx context.Context) error { return gateway.CheckOIDCSessionEpoch(ctx, database, c) }},
		{"team sync failed", func(ctx context.Context) error { return database.EnsureDeclaredTeams(ctx, c.Keys) }},
		{"organization sync failed", func(ctx context.Context) error { return database.EnsureDeclaredOrganizations(ctx, c.Organizations) }},
		{"project sync failed", func(ctx context.Context) error {
			return database.EnsureDeclaredProjects(ctx, c.Projects, c.Keys, c.Quotas.Policies)
		}},
		{"vector store sync failed", func(ctx context.Context) error {
			if !c.Features["vector_stores"] {
				return nil
			}
			return database.EnsureDeclaredVectorStores(ctx, c.VectorStores.Stores)
		}},
		{"prompt delegation base sync failed", func(ctx context.Context) error { return database.EnsurePromptDelegationBase(ctx, c.PromptDelegations) }},
		{"custom role base sync failed", func(ctx context.Context) error { return database.EnsureCustomRoleBase(ctx, c.CustomRoles) }},
		{"workload sync failed", func(ctx context.Context) error { return database.EnsureDeclaredWorkloads(ctx, c) }},
		{"console administrator missing", func(ctx context.Context) error { return gateway.CheckConsoleAdministrator(ctx, database, c, log) }},
	} {
		if err := boot.run(step); err != nil {
			return st.fail(step.what, err)
		}
	}
	gw.SetStore(database, 0)
	if err = boot.run(bootStep{"invalid persisted configuration", gw.RefreshControl}); err != nil {
		what := "invalid persisted configuration"
		if store.StartupRetryable(err) {
			// Not a verdict on the stored configuration.
			what = "configuration read failed"
		}
		return st.fail(what, err)
	}
	if err = adoptHTTP(); err != nil {
		return st.fail("invalid persisted HTTP settings", err)
	}
	syncDone := make(chan struct{})
	go func() {
		defer close(syncDone)
		// A sync still running at shutdown finishes before the database closes.
		defer gw.WaitControlSync()
		ticker := time.NewTicker(gateway.ControlSyncInterval)
		defer ticker.Stop()
		pruneTicker := time.NewTicker(time.Hour)
		defer pruneTicker.Stop()
		for {
			select {
			case <-syncCtx.Done():
				return
			case <-pruneTicker.C:
				ctx, cancel := context.WithTimeout(syncCtx, 10*time.Second)
				if err := database.PruneRPM(ctx); err != nil && ctx.Err() == nil {
					log.Error("rate_counter_prune_failed", "error", err)
				}
				cancel()
				ctx, cancel = context.WithTimeout(syncCtx, 30*time.Second)
				// A backlog larger than one run continues on the next tick.
				if _, err := database.PruneQuotaCounters(ctx); err != nil && ctx.Err() == nil {
					log.Error("quota_counter_prune_failed", "error", err)
				}
				cancel()
			case <-ticker.C:
				// Bounded below the interval; on failure the replica keeps
				// its last configuration, and logs and exposes its age.
				gw.SyncControl(syncCtx)
			}
		}
	}()
	modelListingDone := gw.StartModelListingChecks(syncCtx)
	valuationDone := gw.StartValuationRefresh(syncCtx)
	durableDone := gw.StartDurableUsageRecovery(syncCtx)
	// Budgets back on count what was served while they were off.
	quotaOffDone := gw.ReconcileQuotaOffPeriods(syncCtx)
	retentionDone := gw.StartMetadataRetention(syncCtx)
	alertsDone := gw.StartAlertDispatcher(syncCtx)
	rollupsDone := gw.StartRollups(syncCtx)
	healthChecksDone := gw.StartActiveHealthChecks(syncCtx)
	keyLifecycleDone := gw.StartKeyLifecycle(syncCtx)
	invitationExpiryDone := gw.StartInvitationExpiry(syncCtx)
	fxRatesDone := gw.StartFXRates(syncCtx)
	backgroundResponsesDone := gw.StartBackgroundResponses(syncCtx)
	stageCountsDone := gw.StartStageCounts(syncCtx)
	routingStateDone := gw.StartRoutingState(syncCtx)
	mcpScheduledDone := gw.StartMCPScheduledHealth(syncCtx)
	alertRulesDone := gw.StartAlertRules(syncCtx)
	monitorsDone := gw.StartMonitors(syncCtx)
	routeExperimentsDone := gw.StartRouteExperiments(syncCtx)
	providerMetricsDone := gw.StartProviderMetrics(syncCtx)
	localInferenceDone := gw.StartLocalInference(syncCtx)
	promptEventsDone := gw.StartPromptEvents(syncCtx)
	// Registered after the database, so it runs before the database closes:
	// the workers stop before their store goes away.
	stopBackground := func() {
		stopSync()
		<-modelListingDone
		<-valuationDone
		<-durableDone
		<-quotaOffDone
		<-retentionDone
		<-alertsDone
		<-rollupsDone
		<-healthChecksDone
		<-keyLifecycleDone
		<-invitationExpiryDone
		<-fxRatesDone
		<-backgroundResponsesDone
		<-stageCountsDone
		<-routingStateDone
		<-mcpScheduledDone
		<-alertRulesDone
		<-monitorsDone
		<-routeExperimentsDone
		<-providerMetricsDone
		<-localInferenceDone
		<-promptEventsDone
		<-syncDone
	}
	st.started(stopBackground)
	var tracer *telemetry.Tracer
	if c.Features["otlp_traces"] {
		endpoint, endpointErr := c.Telemetry.TracesEndpoint()
		if endpointErr != nil {
			return st.fail("invalid telemetry configuration", endpointErr)
		}
		protocol, protocolErr := c.Telemetry.Protocol()
		if protocolErr != nil {
			return st.fail("invalid telemetry configuration", protocolErr)
		}
		tracer, err = telemetry.NewTracer(endpoint, protocol, diagnosticLog)
		if err != nil {
			return st.fail("invalid telemetry configuration", err)
		}
		st.started(func() {
			ctx, cancel := context.WithTimeout(context.Background(), tracesFlushWindow)
			defer cancel()
			if err := tracer.Shutdown(ctx); err != nil {
				diagnosticLog.Error("telemetry_shutdown_failed", "signal", "traces", "error", err)
			}
		})
	}
	gw.SetTelemetry(exporter, tracer)
	// Registered after the database, so its final snapshot (which pings the
	// database and reads budget remainders) runs before the database closes.
	if c.Features["otlp_metrics"] {
		endpoint, endpointErr := c.Telemetry.MetricsEndpoint()
		if endpointErr != nil {
			return st.fail("invalid telemetry configuration", endpointErr)
		}
		protocol, protocolErr := c.Telemetry.Protocol()
		if protocolErr != nil {
			return st.fail("invalid telemetry configuration", protocolErr)
		}
		interval, timeout, timingErr := c.Telemetry.MetricsTiming()
		if timingErr != nil {
			return st.fail("invalid telemetry configuration", timingErr)
		}
		metricsExporter, metricsErr := telemetry.NewMetricsExporter(endpoint, protocol, interval, timeout, gw.CollectMetrics, log)
		if metricsErr != nil {
			return st.fail("invalid telemetry configuration", metricsErr)
		}
		gw.SetMetricsExporter(metricsExporter)
		st.started(func() {
			// Capped so the final snapshot fits the documented cleanup
			// allowance of the shutdown grace period.
			ctx, cancel := context.WithTimeout(context.Background(), min(timeout, metricsFlushWindow))
			defer cancel()
			if err := metricsExporter.Shutdown(ctx); err != nil {
				diagnosticLog.Error("telemetry_shutdown_failed", "signal", "metrics", "error", err)
			}
		})
	}
	summary := c.Telemetry.Summary(c.Features["otlp_logs"], c.Features["otlp_traces"], c.Features["otlp_metrics"])
	attrs := []slog.Attr{slog.Bool("logs_enabled", summary.Logs.Enabled), slog.Bool("logs_configured", summary.Logs.Configured), slog.Bool("traces_enabled", summary.Traces.Enabled), slog.Bool("traces_configured", summary.Traces.Configured), slog.Bool("metrics_enabled", summary.Metrics.Enabled), slog.Bool("metrics_configured", summary.Metrics.Configured)}
	if summary.Logs.Source != nil {
		attrs = append(attrs, slog.String("logs_source", *summary.Logs.Source))
	}
	if summary.Traces.Source != nil {
		attrs = append(attrs, slog.String("traces_source", *summary.Traces.Source))
	}
	if summary.Metrics.Source != nil {
		attrs = append(attrs, slog.String("metrics_source", *summary.Metrics.Source))
	}
	log.LogAttrs(context.Background(), slog.LevelInfo, "telemetry_boot", attrs...)

	log.LogAttrs(context.Background(), slog.LevelInfo, "config_applied", slog.Any("settings", httpOptions.logSettings()), slog.Any("healthcheck_target", c.Server.HealthcheckSummary()), slog.Any("lifecycle_settings", c.Lifecycle.Settings()), slog.Any("runtime_settings", c.Runtime.Summary()), slog.Any("pool_settings", c.PoolSettings()), slog.Any("network_settings", c.Network.Settings()), slog.Any("database_settings", c.Storage.Database.Settings()), slog.Any("logging_settings", c.Logging.Settings()))
	// The OIDC session epoch is recorded after every other boot step, just before the server is built,
	// so a failed boot never advances it.
	if err = boot.run(bootStep{"oidc session epoch check failed", func(ctx context.Context) error { return gateway.RecordOIDCSessionEpoch(ctx, database, c, log) }}); err != nil {
		return st.fail("oidc session epoch check failed", err)
	}
	server := newHTTPServer(c.Listen, gw.Handler(), httpOptions, log)
	// Evaluation runs left queued or running resume once the handler exists:
	// they call it in-process.
	// The span writer starts before the workers that call the handler
	// in-process, so their requests are recorded too.
	spanStoreDone := gw.StartSpanStore(syncCtx)
	gw.ResumeEvalRuns(syncCtx)
	gw.ResumeBatches(syncCtx)
	evalWorkerDone := gw.StartEvalWorker(syncCtx)
	queuesDone := gw.StartDurableQueues(syncCtx)
	copyDone := gw.StartAnalyticsCopy(syncCtx)
	st.started(func() { stopSync(); <-evalWorkerDone; <-queuesDone; <-copyDone; <-spanStoreDone })
	stop := listenForStops(lifeline, log)
	shutdownDone := make(chan error, 1)
	listenDone := make(chan struct{})
	go func() {
		if first, stopped := awaitFirstStop(stop, listenDone, log, diagnosticLog, os.Exit); stopped {
			log.Info("gateway draining", "signal", first.String(), "delay", lifecycle.DrainDelay, "shutdown_timeout", lifecycle.ShutdownTimeout)
			// Batch and run items dispatched before the drain share the
			// deadline of the requests admitted before it; what is still in
			// flight then is cancelled and stays resumable.
			deadline := time.Now().Add(lifecycle.DrainDelay + lifecycle.ShutdownTimeout)
			err := drainHTTPServer(server, gw.WithdrawReadiness, gw.BeginDrain, lifecycle)
			// Shutdown does not wait for hijacked connections: realtime
			// sessions close themselves on the drain and settle their
			// responses, before the database closes below.
			sessionsCtx, sessionsCancel := context.WithDeadline(context.Background(), deadline)
			gw.WaitRealtimeSessions(sessionsCtx)
			sessionsCancel()
			bgCtx, bgCancel := context.WithDeadline(context.Background(), deadline)
			gw.StopBackgroundWork(bgCtx)
			bgCancel()
			shutdownDone <- err
		} else {
			shutdownDone <- nil
		}
	}()
	// Boot builds and discards several MB (configuration decode and checks,
	// the console bundle's validation, migrations). Collecting once here sets
	// the collector's first heap goal from what the server actually keeps,
	// not from boot garbage multiplied by gc_percent, and returns the freed
	// pages to the OS instead of carrying them as resident memory.
	// One collection of a small heap, before the listener: a few ms of boot.
	releaseBootMemory()
	// startup_ms runs from process start to the listener, the moment readiness can answer.
	log.Info("gateway starting", "listen", c.Listen, "listen_source", *c.Server.ListenSummary().Source, "startup_ms", time.Since(processStarted).Milliseconds())
	requirements := gw.FeatureRequirements()
	for _, id := range slices.Sorted(maps.Keys(requirements)) {
		log.Warn("feature_needs_configuration", "feature", id, "detail", requirements[id].Detail)
	}
	for _, id := range c.ProvidersMissingCredential() {
		log.Warn("provider_credential_missing", "provider", id, "detail", "the variable its api_key_env names is empty: requests to this provider are refused until it is set")
	}
	for _, id := range c.KeysMissingCredential() {
		log.Warn("key_credential_missing", "key", id, "detail", "the variable its sha256_env names is empty: this declared key authenticates nothing until it is set; create client keys in the console")
	}
	// A data-integrity flag away from its safe value is announced.
	for _, w := range config.IntegrityWarnings(c) {
		log.Warn("feature_integrity_risk", "detail", w)
	}
	// netlisten asks Windows for a real accept queue of the captured
	// server.listen_backlog; elsewhere it is net.Listen and the kernel
	// limit applies. A listener that fails to open goes the same way as before.
	address := server.Addr
	if address == "" {
		address = ":http"
	}
	var ln net.Listener
	if ln, err = netlisten.Listen(address, httpOptions.ListenBacklog); err == nil {
		err = server.Serve(ln)
	}
	close(listenDone)
	if shutdownErr := <-shutdownDone; shutdownErr != nil {
		log.Warn("gateway forced shutdown", "error", shutdownErr)
	}
	{
		// Chat cache writes started by the last responses finish before
		// the cache clients close (a Redis write would otherwise fail on a
		// closed client) and before the deferred database Close; each
		// is bounded to five seconds.
		ctx, cancel := context.WithTimeout(context.Background(), cacheWritesWindow)
		if err := gw.WaitSemanticCacheWrites(ctx); err != nil {
			log.Warn("semantic_cache_writes_abandoned", "error", err)
		}
		cancel()
	}
	gw.CloseIdleConnections()
	stopSync()
	<-evalWorkerDone
	<-queuesDone
	<-copyDone
	{
		// Spans of the last requests, in-process workers' included, are
		// written before the database closes; what the window cannot write
		// is dropped and counted.
		ctx, cancel := context.WithTimeout(context.Background(), spanStoreWindow)
		// Usage events still being retried are written first.
		if err := gw.FlushUsageRetries(ctx); err != nil {
			log.Warn("usage_retry_flush_abandoned", "error", err)
		}
		if err := gw.FlushSpanStore(ctx); err != nil {
			log.Warn("span_store_flush_abandoned", "error", err)
		}
		cancel()
	}
	<-spanStoreDone
	stopBackground()
	exitCode := 0
	if err != nil && err != http.ErrServerClosed {
		// A listener that never served (address in use, permission) still
		// goes through the flushes below; only the exit status differs.
		log.Error("server failed", "error", err)
		exitCode = 1
	}
	{
		ctx, cancel := context.WithTimeout(context.Background(), logDestinationsWindow)
		gw.FlushLogDestinations(ctx)
		cancel()
	}
	if requestEvents != nil {
		// What the queue still holds reaches stdout before the process
		// exits; the request that produced it already finished.
		ctx, cancel := context.WithTimeout(context.Background(), requestEventsWindow)
		requestEvents.Close(ctx)
		cancel()
	}
	// The deferred close shuts the tracer, closes the database and flushes
	// the OTLP log exporter, in that order.
	return exitCode
}

func keygen(stdout, stderr io.Writer) int {
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	secret := "gw_" + hex.EncodeToString(bytes[:])
	hash := sha256.Sum256([]byte(secret))
	fmt.Fprintln(stdout, "token:", secret)
	fmt.Fprintln(stdout, "sha256:", strings.ToLower(hex.EncodeToString(hash[:])))
	return 0
}
