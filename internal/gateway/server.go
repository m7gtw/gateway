package gateway

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/m7gtw/gateway/internal/clickhousestore"
	"github.com/m7gtw/gateway/web"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/api"
	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/identityrepo"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/localinference"
	"github.com/m7gtw/gateway/internal/quotarepo"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

type Server struct {
	// moduleState is what the Enterprise modules that keep state per
	// gateway hold here, by module name (moduleStateOf).
	moduleState sync.Map
	// contentFold remembers that this process folded the evaluation
	// capture policies (content_capture_evaluation.go).
	contentFold contentFoldState
	// usageRetry writes later the usage events whose first write failed.
	usageRetry *usageRetrier
	// slowSteps rate-limits the report of slow database steps (watchStep).
	slowSteps      slowStepLog
	usageRetryOnce sync.Once
	// ceilings is the snapshot of the stored request ceilings.
	ceilings ceilingCache
	// recordedOrganizationsPlaced: migration 270's page sweep is finished,
	// and recordedOrganizationIndexes: the index sweep's indexes are valid,
	// so the retention worker stops asking.
	recordedOrganizationsPlaced, recordedOrganizationIndexes atomic.Bool
	// voiceCache keeps provider voice lists for a few minutes
	// (speech_voices).
	voiceCache speechVoiceCache
	// stages counts inference requests per stage (stage_denominators).
	stages stageCounters
	// otlpSlots holds one place per OTLP upload being stored
	// (otlp_ingest.max_concurrent_uploads).
	otlpInflight atomic.Int64
	// controlRefreshOK is the time of this replica's last successful control
	// refresh (unix nanoseconds, 0 before the first); controlRefreshFailures
	// counts failed refreshes (control_snapshot_metrics).
	controlRefreshOK       atomic.Int64
	controlRefreshFailures atomic.Int64
	// controlSync is the cross-replica sync's state (control_sync.go).
	controlSync         controlSync
	modelListingChanged chan struct{} // latest effective configuration needs an advisory listing check
	// attributionAdopted records that this process already considered
	// adopting its YAML attribution base.
	attributionAdopted atomic.Bool
	// billingOriginOverride replaces the fixed official origin of a cost
	// connector source in tests only; never configured.
	billingOriginOverride map[string]string
	// smtpRootCAs replaces the system roots for invitation SMTP in tests;
	// nil in production.
	smtpRootCAs         *x509.CertPool
	providerCredentials providerCredentialPools
	sourceIP            *sourceIPPolicy
	// requestEvents writes the per-request audit event; nil when
	// logging.request_events is off. Set once by main before serving.
	requestEvents *RequestEventWriter
	// logQueue is the asynchronous log writer (logging.write_mode
	// async); nil in sync mode and in tests. Set once by main before serving.
	logQueue *telemetry.LogQueue
	// bearerFailures limits failed admin Bearer attempts per client.
	bearerFailures bearerFailures
	// hubSkills caches the anonymous public skill listing.
	hubSkills publicHubSkillCache
	// callers counts key and team concurrency slots.
	callers callerConcurrency
	// loginLockouts locks client addresses out of console token sign-in
	// after repeated failures.
	loginLockouts loginLockouts
	// setupDone caches that the setup token is spent: the state never
	// goes back, so once read from the database it is not read again.
	setupDone atomic.Bool
	// monitorSample replaces the crypto/rand draw of monitor guardrail
	// sampling in tests; nil in production.
	monitorSample func(percent int) bool
	// askBusy counts Ask AI questions in flight per console actor,
	// so one session cannot run unbounded concurrent tool loops.
	askBusyMu           sync.Mutex
	askBusy             map[string]int
	samlBootReady       bool                   // guarded by controlMu
	nativeMFABootReady  bool                   // guarded by controlMu
	bootSettingsDesired *config.HTTPBootPolicy // guarded by controlMu; never applied by refresh
	bootSettingsOwned   bool                   // trusted startup adoption only
	costOverrideIgnored atomic.Value
	// self is the root handler, so vector stores can embed through the same
	// pipeline (auth, quotas, ledger) as a client call.
	self         atomic.Value
	cloudAuth    upstreamAuth
	runsMu       sync.Mutex
	contentCache contentPolicyCache
	// contentRedaction counts what the redaction of stored content did.
	contentRedaction contentRedactionCounters
	runs             map[string]context.CancelFunc
	bg               backgroundWork // batches, runs and capture writes (background_work.go)
	networkInitErr   error
	networkBoot      networkBootObservation
	latency          *latencyRouter
	adaptive         eehooks.AdaptiveRouter
	affinity         *affinityRouter
	// trajectory holds the session state and the series of auto routing.
	trajectory *trajectoryRouter
	// canary holds the canary split, rollback and shadow state.
	canary *canaryRouter
	// routingSecretState keys routing pin and bucket IDs.
	routingSecretState routingSecret
	// agentSecretState keys the agent manifest digests.
	agentSecretState routingSecret
	// routingState shares passive routing state across replicas.
	routingState *sharedRoutingState
	// providerMetrics holds the last scrape of each self-hosted provider's
	// own metrics (provider_metrics_scrape).
	providerMetrics *telemetry.ProviderMetrics
	// local is the local inference supervisor (local_inference); nil
	// until StartLocalInference. localWarned keeps each pool warning to one
	// log line.
	local       atomic.Pointer[localinference.Supervisor]
	localWarned sync.Map
	// localApply serialises applying a configuration to the supervisor;
	// localApplied is the snapshot last applied; localIgnored is why a
	// stored pool list is set aside ("" when none is).
	localApply   sync.Mutex
	localApplied atomic.Pointer[config.Config]
	localIgnored atomic.Value
	// localTick, when set before StartLocalInference, replaces every
	// pool's probe interval (tests).
	localTick  time.Duration
	jwtAuth    *jwtAuthenticator
	exactCache atomic.Pointer[exactResponseCache]
	cacheApply cacheApplyState
	draining   atomic.Bool
	unready    atomic.Bool
	routing    *routingManager
	admission  *destinationAdmission
	breakers   *circuitBreakers
	config     atomic.Pointer[config.Config]
	base       *config.Config
	// baseView is base for the Enterprise modules' workers, which read it
	// from their own goroutines (serverHost.Base); setBase keeps the two equal.
	baseView atomic.Pointer[config.Config]
	// artifactsLoaded is when this process loaded the public-link policy of
	// its YAML artifacts block (serverHost.ArtifactsPolicyLoaded): at start,
	// then at each change of base that changes that policy.
	artifactsLoaded atomic.Pointer[artifactsPolicyLoad]
	// databaseBounds are the database step bounds (admissionContext,
	// adminStoreContext, backgroundStoreContext), captured at boot like every
	// storage.database setting; databaseBoundsDesired is the stored console
	// override the next restart adopts (guarded by controlMu);
	// databaseBoundsIgnored says a stored override did not validate and is
	// left out (guarded by controlMu).
	databaseBounds        databaseBounds
	databaseBoundsDesired *config.DatabaseStepBounds
	databaseBoundsIgnored bool
	controlMu             sync.Mutex
	featureOverrides      map[string]bool // guarded by controlMu
	store                 *store.Store
	opsAlerts             *operationalMonitor // Operational alert state
	alertRules            *alertRuleEngine    // Realtime rules and match queue
	// The evaluation series, what they remember of each
	// evaluator, the cached pending count and the monitor scheduler.
	evaluations *telemetry.EvaluationMetrics
	monitors    *monitorEngine
	// observed throttles the reports of observe-only rate policies.
	observed         observeReports
	opsStoreOverride opsStore // tests only; nil uses store
	control          controlrepo.Repository
	identity         identityrepo.Repository
	quota            quotarepo.Repository
	identityKeys     *unknownKeyCache
	keyReader        KeyReader
	managedKeys      *managedKeyCache
	// providerErrorFieldNames is security.provider_errors.credential_field_names,
	// normalized at boot: the scrubber redacts a JSON string under a key
	// containing one of them in every provider error answer.
	providerErrorFieldNames []string
	providerErrorNames      *nameMatcher
	usageReader             UsageReader
	// textSearches keeps the answers of recent text searches,
	// so the reads of one question search and audit once.
	textSearches textSearchCache
	usageWriter  usagerepo.Repository
	version      atomic.Int64
	// configPrints are the fingerprints of the newest configurations
	// (trace_explorer).
	configPrints     configPrintCache
	log              *slog.Logger
	loggingLevel     *slog.LevelVar // guarded by controlMu; owned handler only
	client           *http.Client
	clientHTTP1      *http.Client
	providerNetworks atomic.Pointer[providerNetworkBundle]
	// followsStored is set, under controlMu, once a stored configuration
	// has been published: moving-alias differences before it are this
	// replica's first answer, not changes.
	followsStored   bool
	catalogMu       sync.Mutex
	catalogFetchMu  sync.Map // cache key -> chan struct{}; cancellation-aware refresh admission
	catalogCache    map[string]catalogSnapshot
	catalogClient   *http.Client
	fx              fxState
	registryCache   map[string]registrySourceSnapshot // guarded by catalogMu
	historyCache    *registryHistorySnapshot          // guarded by catalogMu; one source page only
	benchmarksCache *registryBenchmarksSnapshot       // guarded by catalogMu
	rankingsCache   *modelRankingsSnapshot            // guarded by catalogMu
	// discoveryFailures holds the last failed connection listing per provider.
	discoveryFailures sync.Map
	// Semantic auto-route indexes, by model configuration.
	autoRouteIndexes sync.Map
	// tuningVectors are the vectors a tuning suggest run embedded, kept so
	// the replay that follows calls no provider (auto_route_tuning).
	tuningVectors tuningVectors
	// tuningReads admits one tuning read of content records at a time per
	// organization: a *sync.Mutex by organization ID ("" for the sessions
	// that belong to none), as many entries as organizations.
	tuningReads sync.Map
	// toolSearchVectors caches MCP tool search vectors per team.
	toolSearchVectors toolVectorCache
	// semanticMem is the chat cache of an in-process test server built
	// without a store; nil in the binary, which always has PostgreSQL.
	semanticMem storeLessSemanticCache
	// imageFetcherHook lets tests point image downloads at a local
	// TLS server; nil in production.
	imageFetcherHook func(*imageFetcher)
	// finishedUsageHook lets tests read a request's usage state once the
	// root handler has recorded it; nil in production.
	finishedUsageHook func(*usageState)
	// semanticWrites bounds the chat cache writes in flight (PostgreSQL or
	// the shared Redis backend).
	semanticWrites semanticWriter
	// semanticOutage aggregates the warnings of an unavailable shared chat
	// cache backend.
	semanticOutage  semanticOutageLog
	autoRouteBuilds sync.Map
	autoRouteCount  atomic.Int64
	// classifierBreakers skip a failing complexity classifier for a while
	//, one per auto alias and classifier alias.
	classifierBreakers     sync.Map
	classifierBreakerCount atomic.Int64
	// Routing strategies.
	routePriceCache routePriceCache
	busy            busyCounter
	// A2A agent cards, cached per agent.
	agentCards agentCards
	// Emergency stop.
	panic            panicSwitch
	inference        *inferenceGate
	streams          *streamGate
	limits           config.AdmissionLimits
	admissionInitErr error
	realtimeState    realtimeRegistry
	heavyLimit       chan struct{}
	// largeBodies bounds the artifact_publish messages past 72 KiB read at
	// once (artifacts.max_concurrent_large_publishes).
	largeBodies largeBodyGate
	logs        *logSinks
	queues      queueRuntime
	// analyticsStore is the optional ClickHouse read store, built
	// once from the boot block; nil when not configured or not opened.
	analyticsStore *clickhousestore.Store
	// engineReadSchema is set once the analytics store span engine's
	// tables were brought to this release's columns for a read (the
	// writer does it on its first batch, which may come later).
	engineReadSchema  atomic.Bool
	analyticsStoreErr string
	// readStoreFailedAt is when a ClickHouse read last failed (UnixNano).
	readStoreFailedAt atomic.Int64
	ext               extensionRuntime
	alertEvents       alertEventWriters
	durableLeases     durableLeases
	mcpHealth         sync.Map // server ID -> mcpHealthResult; per-process, never persisted
	// mcpInflight maps ingress session + JSON-RPC ID to the cancel function
	// of a tools/call in flight in this process.
	mcpInflight sync.Map
	// exchangeVerifiers caches token-exchange JWT verifiers by server,
	// issuer and JWKS.
	exchangeVerifiers sync.Map
	// mcpClientTokens caches the client-credentials bearer of each MCP
	// server and mcpAWSSources its AWS credential source; mcpClock
	// and mcpAWSEnv are test seams, zero in production.
	mcpClientTokens sync.Map
	mcpAWSSources   sync.Map
	mcpClock        func() time.Time
	mcpAWSEnv       cloudauth.Env
	loginBodyLimit  chan struct{}
	metrics         *telemetry.Metrics
	tracer          *telemetry.Tracer
	// spans is the span store writer, set before serving when a
	// database is configured; nil otherwise.
	spans *spanWriter
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	wrote       bool
	writeFailed bool
	// firstWrite is when the first response body byte reached the client
	// writer; for streams this is the time to first token event.
	firstWrite time.Time
	// holdBody, asked when the status is written, says whether database
	// writes will run after the handler. net/http finishes a response (its
	// length, or the last chunk) only when the root handler returns, which
	// is after those writes; a held body is instead completed, with a
	// Content-Length, by completeHeld before they run.
	holdBody func() bool
	holding  bool
	held     []byte
	// errorCode is the gateway problem code the client received, for the
	// request event; empty for a provider's own error or a success.
	errorCode string
	// tap copies the body the client receives when this request may be
	// content-captured; nil otherwise.
	tap *contentTap
	// passEventStream sends a 200 SSE status on at once instead of holding
	// it, so SSE keepalive comments can reach the client before the
	// first event. A stream is never held past its first flush anyway.
	passEventStream bool
	// bodyCost holds a successful JSON answer until the handler has
	// returned, so its known cost can be written into the body.
	bodyCost bool
}

// heldBodyLimit bounds the memory a held response may use. A larger body,
// or any flush (a stream), is passed through as before.
const heldBodyLimit = 64 << 10

func (w *statusWriter) WriteHeader(status int) {
	if w.wrote {
		return
	}
	w.status, w.wrote = status, true
	// 1xx, 204 and 304 carry no body to complete.
	if status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified && !(w.passEventStream && status == http.StatusOK && eventStream(w.Header())) && w.holdBody != nil {
		// A JSON answer that may carry the cost in its body is not
		// a stream: only bodyCostHeader may vouch for its member.
		candidate := w.bodyCost && bodyCostCandidate(status, w.Header())
		if candidate {
			w.Header().Del(streamCostHeader)
		}
		if candidate || w.holdBody() {
			w.holding = true
			return
		}
	}
	// gateway:problem-logged the calling failure boundary owns the cause before this transparent writer
	w.ResponseWriter.WriteHeader(status)
}
func (w *statusWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.firstWrite.IsZero() && len(p) > 0 {
		w.firstWrite = time.Now()
	}
	if w.tap != nil {
		w.tap.response(w.Header(), p)
	}
	if w.holding {
		if len(w.held)+len(p) <= heldBodyLimit {
			w.held = append(w.held, p...)
			return len(p), nil
		}
		w.release()
	}
	n, err := w.ResponseWriter.Write(p)
	if err != nil || n != len(p) {
		w.writeFailed = true
	}
	return n, err
}

// release sends the held status and bytes and stops holding.
func (w *statusWriter) release() {
	w.holding = false
	// gateway:problem-logged the calling failure boundary owns the cause before this transparent writer
	w.ResponseWriter.WriteHeader(w.status)
	if len(w.held) > 0 {
		if n, err := w.ResponseWriter.Write(w.held); err != nil || n != len(w.held) { // #nosec G705 -- replays the bytes the handler already wrote, with their own Content-Type
			w.writeFailed = true
		}
	}
	w.held = nil
}

// completeHeld sends a held response whole, with its length, and flushes it,
// so the client has the complete answer before the deferred writes run.
func (w *statusWriter) completeHeld() {
	if !w.holding {
		return
	}
	if w.Header().Get("Content-Length") == "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(w.held)))
	}
	w.release()
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.writeFailed = true
	}
}

// FlushError is what http.ResponseController calls: a flush (a stream)
// ends holding and passes through.
func (w *statusWriter) FlushError() error {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.holding {
		w.release()
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// statusOrOK is the status the client gets: 200 when none was written.
func (w *statusWriter) statusOrOK() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func New(c *config.Config, log *slog.Logger) *Server {
	limits, err := c.Network.Admission(0, c.Features["stream_admission"])
	if err == nil {
		err = captureRotationKeyrings(c)
	}
	return newServer(c, log, limits, err)
}

// AdmissionLimits returns the immutable applied boot snapshot.
func (s *Server) AdmissionLimits() config.AdmissionLimits { return s.limits }

// NewWithMemoryLimit resolves one boot snapshot before any listener starts.
func NewWithMemoryLimit(c *config.Config, log *slog.Logger, memoryLimit int64) (*Server, error) {
	if err := captureRotationKeyrings(c); err != nil {
		return nil, err
	}
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil {
		return nil, e
	}
	if e = validateEnterpriseCatalog(catalog); e != nil {
		return nil, e
	}
	limits, err := c.Network.Admission(memoryLimit, c.Features["stream_admission"])
	if err != nil {
		return nil, err
	}
	return newServer(c, log, limits, nil), nil
}

func newServer(c *config.Config, log *slog.Logger, limits config.AdmissionLimits, admissionErr error) *Server {
	// timeout-policy:outbound catalogClient fetches the public model and pricing catalogs, one GET each; network.* configures the provider clients, not these fetches
	s := &Server{latency: newLatencyRouter(), adaptive: newAdaptiveRouter(), affinity: newAffinityRouter(), canary: newCanaryRouter(), routingState: newSharedRoutingState(), providerMetrics: telemetry.NewProviderMetrics(), routing: newRoutingManager(), admission: newDestinationAdmission(), breakers: newCircuitBreakers(), base: c, log: telemetry.WithContextLogger(log), client: &http.Client{Transport: &http.Transport{MaxIdleConns: 100, MaxIdleConnsPerHost: 20, ResponseHeaderTimeout: c.Network.HeaderTimeout()}}, catalogCache: map[string]catalogSnapshot{}, catalogClient: &http.Client{Timeout: 5 * time.Second}, inference: newInferenceGate(c.Network.InflightLimit(), limits.BufferedRequestBytes, c.Network.AdmissionWait()), heavyLimit: make(chan struct{}, 4), logs: &logSinks{}, loginBodyLimit: make(chan struct{}, 4), metrics: telemetry.NewMetrics(), opsAlerts: newOperationalMonitor(), alertRules: newAlertRuleEngine(), evaluations: telemetry.NewEvaluationMetrics(), monitors: newMonitorEngine()}
	s.modelListingChanged = make(chan struct{}, 1)
	s.baseView.Store(c)
	s.noteArtifactsPolicy(c)
	if id := c.Telemetry.ProcessInstanceID(); id != "" {
		// The identity the boot drew for this process, which the
		// exported resource's service.instance.id names too, so a
		// replica's status pages and its signals agree.
		s.breakers.instanceID = id
	}
	s.databaseBounds.set(c.Storage.Database)
	s.providerErrorFieldNames = c.Security.ProviderErrorPolicy().FieldNames()
	s.providerErrorNames = newNameMatcher(s.providerErrorFieldNames)
	s.affinity.publish = s.queuePin
	s.trajectory = newTrajectoryRouter(s.queuePin)
	s.sourceIP = newSourceIPPolicy(c)
	s.panic.init()
	s.limits, s.admissionInitErr = limits, admissionErr
	if admissionErr != nil {
		s.inference = newInferenceGate(0, 0, 0)
	}
	s.streams = newStreamGate(limits.RelayStreams, limits.RelayBufferBytes)
	s.metrics.SetAdmission(s.inference.snapshot)
	s.metrics.SetCircuitBreakers(s.breakerSamples)
	s.metrics.SetExactCacheBackend(s.exactCacheBackendInUse)
	if limits.Enabled {
		s.metrics.SetStreamAdmission(s.streams.snapshot)
	}
	s.exactCache.Store(newConfiguredExactResponseCache(c))
	if newStoreLessSemanticCache != nil {
		s.semanticMem = newStoreLessSemanticCache()
	}
	if newStoreLessRealtimeLeases != nil {
		s.realtimeState.storeLess = newStoreLessRealtimeLeases()
	}
	var normalFacts, forcedFacts config.NetworkApplied
	var normalIdentity, forcedIdentity [32]byte
	s.client, normalFacts, normalIdentity, s.networkInitErr = constructUpstreamClientCaptured(c.Network, false)
	if s.client == nil {
		s.client = &http.Client{Transport: failedNetworkTransport{}}
	}
	var forcedErr error
	s.clientHTTP1, forcedFacts, forcedIdentity, forcedErr = constructUpstreamClientCaptured(c.Network, true)
	if s.clientHTTP1 == nil {
		s.clientHTTP1 = &http.Client{Transport: failedNetworkTransport{}}
	}
	if s.networkInitErr == nil && forcedErr == nil && admissionErr == nil && normalFacts == forcedFacts {
		normalFacts.RequestTimeout, normalFacts.InflightWait = c.Network.TotalTimeout(), s.inference.wait
		s.networkBoot = networkBootObservation{normalIdentity: normalIdentity, forcedIdentity: forcedIdentity, known: true, values: normalFacts, normal: s.client.Transport.(*http.Transport), forced: s.clientHTTP1.Transport.(*http.Transport)}
	}
	c.CaptureProviderNetworkGrants()
	if err := c.CaptureProxyPools(); err != nil {
		s.networkInitErr = errors.Join(s.networkInitErr, err)
	}
	if err := c.CaptureProviderNetworks(); err != nil {
		s.networkInitErr = errors.Join(s.networkInitErr, err)
	}
	providerBundle, providerNetworkErr := newProviderNetworkBundle(c)
	s.providerNetworks.Store(providerBundle)
	s.networkInitErr = errors.Join(s.networkInitErr, providerNetworkErr)
	s.jwtAuth = newJWTAuthenticator(c)
	s.suspendUnlicensedEnterprise(c)
	s.config.Store(c)
	s.noteFollowResolutions(nil, c, 0, true)
	// Log sinks follow the newest configuration, never a request's snapshot.
	s.managedKeys = newManagedKeyCache(keyLookupSlots(c.Storage.Database.MaxConns))
	s.applyManagedKeyCache(c, 0)
	s.logs.live = s.config.Load
	s.logs.spill = s.spillLogBatch
	s.openAnalyticsStore(c)
	return s
}

func (s *Server) SetStore(db *store.Store, version int64) {
	s.managedKeys.resetAuthority()
	s.store = db
	s.keyReader = nil
	if db != nil {
		s.keyReader = newUnknownKeyCache(db, keyLookupSlots(s.config.Load().Storage.Database.MaxConns))
	}
	s.usageReader = db
	// The span writer exists before any request or in-process worker can
	// read it (StartSpanStore only starts it): no unsynchronized swap later.
	if db != nil && s.spans == nil {
		s.spans = newSpanWriter(s, s.newSpanSink(db), s.base.Spans.Writer())
	}
	if db != nil {
		db.SetSpanEngineAnalyticsStore(s.base.Spans.AnalyticsStoreEngine())
	}
	if s.base.Spans.EngineDerived() {
		// A derived setting is logged once, at startup (AGENTS.md).
		s.log.Info("span_engine_derived", "engine", s.base.Spans.Writer().Engine, "reason", "analytics_store configured and spans.engine unset")
	}
	s.version.Store(version)
	s.applyManagedKeyCache(s.config.Load(), version)
}

type configContextKey struct{}
type usageContextKey struct{}

type usageState struct {
	valuationFeeds          map[string]pricingFeed
	projectID, keyCreatedBy string
	// shed marks a request the gateway refused because it is overloaded,
	// before anything was reserved or sent: no inference slot in time, no
	// durable receipt because the database did not answer, or the usage
	// backlog. Its usage record skips the synchronous write (shedUsage).
	shed bool
	// externalAuthorization is what the external authorization service
	// decided for the request (externalAllowed, externalDenied or
	// externalUnavailable), zero when it was not asked;
	// externalAuthorizationMS how long the decision took. Both sit in the
	// padding after shed: a field anywhere else grows this struct, which
	// every request allocates, into the next size class (256 bytes more
	// per request with the feature off).
	externalAuthorization   uint8
	externalAuthorizationMS uint32
	// subscription names the profile of the person's own provider plan
	// that paid for the request (subscription_passthrough); empty for
	// every other request. It is valued as covered, outside dollar budgets.
	subscription string
	// planUsage is the plan usage the provider reported in its answer's
	// headers, as name=value pairs (relaySubscriptionResponse); recorded on
	// the request span beside subscription.
	planUsage string
	// codeAssistMethod is the Code Assist method a call to the
	// /code-assist/ route named (code_assist.go), refused calls included;
	// its request log line carries it, so a 404 names what agy asked for.
	codeAssistMethod string
	// promptLeak is the request's system prompts, kept for the
	// system_prompt_leak detector of its output guardrails
	// (system_prompt_leak_check); nil otherwise.
	promptLeak *config.PromptLeakReference
	// compaction marks a POST /v1/responses/compact call, and
	// compactedItems is the number of input items it sent to be compacted
	// (1 for a string input); the request span carries both
	// (compactionSpanAttributes).
	compaction     bool
	compactedItems int
	// ceiling is the request's effective request ceiling, resolved
	// once at admission and applied again to every attempt.
	ceiling         *requestCeiling
	ceilingResolved bool
	// providerBatch marks the replay of a provider batch line's result:
	// its answer is priced at the batch tier.
	providerBatch bool
	// teamPolicyRev is the revision of the team policy in force for the
	// request (trace_explorer with team_policy_enforcement).
	teamPolicyRev string
	// sent is set when a provider send starts (stage denominators);
	// quotaProven when its reservation settles from a proven measurement.
	sent        atomic.Bool
	quotaProven bool
	modelRates  modelRateAdmissionState
	// rateWouldLimit names the observe-mode rate policies this request
	// went past: admitted, counted, and recorded on
	// the request span. Written on the request goroutine only.
	rateWouldLimit []string
	timeoutKind    string
	// caller is the authenticated key, for checks that call the gateway
	// on its behalf (moderation guardrails).
	caller *config.Key
	// countedKey is the key the request was counted for in the RPM
	// counters (countRequest), or settled for without counting (a pass
	// exempt from RPM): a second admission of the same request, and the
	// calls made inside it with the same key, do not count it again.
	countedKey string
	// streamSettle is the settle-on-disconnect setting that applied to
	// this stream, set once by the first stream attempt.
	streamSettle *config.StreamSettleDecision
	// toolModels are the models the request's provider tools name,
	// as admission resolved them: the valuation prices each one's usage.
	toolModels   []toolModelRef
	quota        *quotaRequest
	tags         map[string]string
	tagsCaptured bool
	// tagScopeModel names the alias whose usage tag defaults apply when the
	// request records no model of its own.
	tagScopeModel string
	// tagSources is the layer of each captured tag, with
	// usage_tag_provenance.
	tagSources map[string]string
	// attribution is the governed attribution group captured once;
	// attributionCaptured is set even when the flag is off.
	attribution         config.Attribution
	attributionCaptured bool
	// customer is the resolved customer identity; customerCaptured
	// is set once resolution ran, also when the request names none.
	customer         store.CustomerIdentity
	customerCaptured bool
	// allowanceFallback answers a request refused by an exhausted
	// per-model customer allowance through its fallback alias;
	// set only by the native Chat Completions ingress.
	allowanceFallback func(target string) bool
	// budgetFallback is the budget tier that chose the alias serving this
	// request, nil when none did.
	budgetFallback *budgetFallbackFacts
	durable        *durableReceipt
	// chargeReservation is the quota reservation linked to the durable
	// receipt at admission; pendingCharge is its settlement,
	// decided by finishQuota and committed with the receipt's
	// finalization.
	chargeReservation string
	pendingCharge     *store.ChargeSettlement
	valuation         *valuationAttempt
	// chargeLines are the earlier provider sends of the request, one line
	// each (attempt_charge_lines).
	chargeLines     []store.ChargeLine
	chargeLinesFull bool
	// meter carries what a translating adapter proved from the provider's
	// own answer, for the quota settlement and the valuation.
	meter                                              *providerMeter
	internalEventID                                    string
	principal, keyID, team, operation, model, provider string
	ownerKind, ownerID                                 string
	endUser, sessionID                                 string
	// feedbackKey is the caller's X-Gateway-Feedback-Key.
	feedbackKey string
	// promptID and promptRevision name the registry prompt a required
	// system prompt came from: a fact of the request the query
	// language reads from its span, never the prompt's text.
	promptID       string
	promptRevision int
	// tracked is the prompt revision the request named itself
	// (prompt_tracking): a render token or the client's declaration.
	tracked                   *trackedPrompt
	attempts                  int
	inputTokens, outputTokens *int64
	// mediaUnits counts what a media answer is priced by.
	mediaUnits *string
	// Savings: an answer served by the gateway cache, the tokens
	// it avoided, the provider's prompt-cache reads and the routed alias.
	cacheKind                   string
	avoidedInput, avoidedOutput *int64
	// savings is the chat answer cache's work for cache_hit_savings: the
	// answer waiting to be stored once its usage is valued, and the hit that
	// served the request. Nil without the flag; one pointer, because this
	// struct is allocated on every request and sits just under a size class.
	savings                      *cacheSavingState
	cachedInput                  *int64
	autoRoute, autoRouteBaseline string
	// routeFacts explains the auto-routing decision.
	routeFacts *autoRouteFacts
	// adminAuth is how an admin API call authenticated: cookie or bearer.
	// Logged on the request line; audit rows correlate by request ID.
	adminAuth string
	// mfaStateUnavailable records that a session could not be admitted
	// because native MFA state was unreadable: answer 503, not a
	// misleading 401 that would send the console to its sign-in page.
	mfaStateUnavailable error
	// sessionStorageUnavailable records that a console session lookup
	// (named user, federated session, customer credential) failed because
	// the database did not answer: 503 storage_unavailable, never 401.
	sessionStorageUnavailable error
	// requestedModel is the alias the client sent when it named a model
	// alias; model then holds the canonical model that served it.
	requestedModel string
	// Request event metadata. stream is whether the client asked
	// for a streamed answer; sends counts provider sends noted before they
	// go out, targetSwitches how many of them moved to another target, and
	// sentProvider/sentModel name the latest one. reasoningTokens and
	// cacheWriteTokens are what the provider reported, nil when it did not.
	// organization is the team's organization when its ceiling was read.
	stream                  bool
	sends, targetSwitches   int
	sentProvider, sentModel string
	reasoningTokens         *int64
	cacheWriteTokens        *int64
	organization            string
	guardrails              []requestEventGuardrail
	// contentTap is the request's content capture tap, when it has one;
	// captureID and captureState name the record it stored and what it may
	// be used for (content_capture_evaluation).
	contentTap              *contentTap
	captureID, captureState string
	// answer is the writer the request's answer leaves through; reversible
	// masking restores the answer there (guardrail_reversible.go).
	answer *statusWriter
	// structure is the shape of the conversation, without its text
	// (span_structural_items); nil unless the flag is on.
	structure  *spanStructure
	parameters parameterReport
	// wireAPI is the OpenAI API of the latest send: chat_completions
	// or responses on an openai target, empty on any other.
	wireAPI string
	unsent  sendNote
	// streamCut is how a started answer ended early (provider, client,
	// gateway), for the request event's result; empty when it ended well.
	streamCut string
	// providerCut feeds a provider cut back to the attempt that answered:
	// its circuit breaker and the provider error counter. It is
	// armed by the attempt whose answer is relayed and runs at most once.
	// providerDone is its counterpart for an answer relayed whole.
	providerCut, providerDone func()
	// firstChoiceNoted says this request's first provider send was counted
	// for routing status (noteFirstChoice).
	firstChoiceNoted bool
	// internalOrigin marks a call the gateway makes to itself with the
	// client's credential (vector store embeddings), for the event only.
	internalOrigin bool
	// serviceTier is the service tier the provider reported serving the
	// answer in, for the usage event.
	serviceTier string
	// geminiHeader is the tier a JSON Gemini answer named in its response
	// header, the fallback for a usage that names none.
	geminiHeader geminiHeaderTier
	// genai is the identity and finish reasons the answer reported;
	// answerTranslated marks an answer the gateway rewrote into another
	// protocol, whose body names the alias rather than the provider's model.
	genai genAIResponse
	// skipGenAI marks a request whose answer identity nothing reads: no
	// trace exporter, no request events, agent sessions off. The
	// zero value observes, as every request did before.
	skipGenAI bool
	// tools are the tool counts of query_tool_fields.
	tools            toolFacts
	answerTranslated bool
	// ingressTranslated marks a Messages, Responses or generateContent
	// request served through the canonical chat path: its answer is always
	// rebuilt, whatever the attempt's own protocol.
	ingressTranslated bool
	// The well-known provider name and server of the latest attempt.
	genaiProvider, serverAddress string
	serverPort                   int
	// storedResponseCall marks a stored-response lifecycle call (read,
	// delete, cancel, input items): no model call, no GenAI attributes.
	storedResponseCall bool
	// Client-asserted agent labels (agent_sessions) and the MCP
	// tool grant the request executed.
	agentID, turnID, parentSessionID string
	// agentRun is what agent recognition read of the request
	// (agent_recognition); nil when no rule named its client.
	agentRun *agentRun
	// agentManifest and agentVersion: the agent's instructions, tools and
	// declared version (agent_insights).
	agentManifest *agentManifest
	agentVersion  string
	// pendingToolStep is an MCP tool execution's agent step, written by the
	// root handler after the response.
	pendingToolStep *store.AgentStep
	// concurrencyRelease gives back the key and team concurrency slots the
	// request took in callerFor; nil when it took none.
	concurrencyRelease func()
	// fallbackServed marks an answer relayed from a semantic fallback's
	// inner call, which records its own metrics.
	fallbackServed bool
	// spans collects the request's gateway steps for the span store;
	// nil, and every hook a nil check, with span_store off.
	spans *spanRecorder
	// identity is the resolved identity hierarchy the root span points at,
	// so log records and exported spans carry it (syncIdentity fills it).
	identity telemetry.Identity
	// genParams are the generation parameters the client sent, read only
	// when a recorder or an attempt span exporter keeps them.
	genParams *telemetry.RequestParams
}

// syncIdentity publishes the authenticated identity to the request's spans
// and log records; called where authentication resolves the key, on the
// request goroutine before any helper goroutine starts (the tracer copies
// the identity when a span is recorded; log records read it afterwards).
func (u *usageState) syncIdentity() {
	u.identity = telemetry.Identity{KeyID: u.keyID, Principal: u.principal, Team: u.team, Organization: u.organization, ProjectID: u.projectID, KeyCreatedBy: u.keyCreatedBy, OwnerKind: u.ownerKind, OwnerID: u.ownerID}
}

// logIdentity is the request's identity hierarchy for a log line that
// names it itself (the busiest step lines), so the context handler adds
// nothing and the record is not copied.
func logIdentity(r *http.Request) telemetry.Identity {
	if u := usageFor(r); u != nil {
		return u.identity
	}
	return telemetry.Identity{}
}

func identityAttrs(id telemetry.Identity) [4]slog.Attr {
	return [4]slog.Attr{slog.String(telemetry.LogKeyID, id.KeyID), slog.String(telemetry.LogPrincipal, id.Principal), slog.String(telemetry.LogTeam, id.Team), slog.String(telemetry.LogOrganization, id.Organization)}
}

func usageFor(r *http.Request) *usageState {
	u, _ := r.Context().Value(usageContextKey{}).(*usageState)
	return u
}

func (s *Server) current(r *http.Request) *config.Config {
	if c, ok := r.Context().Value(configContextKey{}).(*config.Config); ok {
		return c
	}
	return s.config.Load()
}

func (s *Server) SetTelemetry(logs *telemetry.Exporter, traces *telemetry.Tracer) {
	s.tracer = traces
	s.logs.tracer.Store(traces)
	s.metrics.SetExporters(logs, traces)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /health/ready", func(w http.ResponseWriter, _ *http.Request) {
		if s.unready.Load() || s.draining.Load() {
			// gateway:problem-policy readiness intentionally refuses traffic while shutdown is draining
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Readiness never depends on the database or on the configuration's
		// age: a replica that cannot hear from the database refuses its data
		// plane itself (503 stale_config, control_sync.go), so during a
		// shared outage the load balancer keeps answering with the gateway's
		// 503 and Retry-After instead of connection errors, and the replica
		// serves again as soon as its sync recovers.
		w.WriteHeader(http.StatusOK)
	})
	// The documentation site lives at /docs/ and the Swagger UI of the
	// contract at /docs/swagger/.
	mux.HandleFunc("GET /docs/swagger/{$}", func(w http.ResponseWriter, r *http.Request) {
		if !s.current(r).Features["ui"] || !s.current(r).FeatureOn("docs_site") {
			problem(w, 404, "feature_disabled", "UI is disabled")
			return
		}
		web.DocsHandler().ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /docs/", s.docsSite)
	// Without these, the mux would redirect /docs and /docs/swagger to their
	// slash form; the site has no redirects, so they answer the mux's usual 404.
	mux.Handle("GET /docs", http.NotFoundHandler())
	mux.Handle("GET /docs/swagger", http.NotFoundHandler())
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		if !s.current(r).Features["ui"] {
			problem(w, 404, "feature_disabled", "UI is disabled")
			return
		}
		w.Header().Set("Content-Type", "image/x-icon")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(web.Favicon)
	})
	// llms.txt also lives at the root, where llmstxt.org expects it.
	mux.HandleFunc("GET /llms.txt", s.docsSiteFile("llms.txt"))
	mux.HandleFunc("GET /llms-full.txt", s.docsSiteFile("llms-full.txt"))
	mux.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		_, _ = w.Write(api.OpenAPI)
	})
	s.registerQuotaVideoRoutes(mux)
	mux.HandleFunc("GET /v1/models", s.models)
	s.publicPromptRoutes(mux)
	mux.HandleFunc("GET /v1/models/{id...}", s.model)
	mux.HandleFunc("GET /v1/realtime", s.realtime)
	mux.HandleFunc("POST /v1/realtime/client_secrets", s.realtimeClientSecret)
	mux.HandleFunc("GET /v1/model/info", s.modelInfo)
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	s.agentTranscriptRoutes(mux)
	s.publicTraceRoutes(mux)
	s.registerPublicReviewRoutes(mux)
	mux.HandleFunc("/v1/passthrough/{alias}", s.passthrough)
	mux.HandleFunc("/v1/passthrough/{alias}/{suffix...}", s.passthrough)
	mux.HandleFunc("POST /v1beta/models/", s.geminiContent)
	mux.HandleFunc("GET /v1/mcp/servers", s.mcpServers)
	mux.HandleFunc("GET /v1/mcp/servers/{id}/tools", s.mcpTools)
	mux.HandleFunc("POST /v1/mcp/servers/{id}/tools/call", s.mcpCallTool)
	mux.HandleFunc("POST /v1/mcp/tools/search", s.mcpToolSearch)
	s.mcpCodeRoutes(mux)
	s.mcpIngressRoutes(mux)
	mux.HandleFunc("GET /v1/assets", s.assetDiscovery)
	s.vectorStoreRoutes(mux)
	// A client ends a session's idle wait (session_explorer).
	mux.HandleFunc("POST /v1/sessions/{id}/close", s.closeSession)
	s.evalRoutes(mux)
	s.alertRuleRoutes(mux)
	s.monitorRoutes(mux)
	s.requestCeilingRoutes(mux)
	s.evalLiveRoutes(mux)
	s.evaluatorRoutes(mux)
	s.reviewRoutes(mux)
	s.contentCaptureRoutes(mux)
	s.batchRoutes(mux)
	s.fineTuningRoutes(mux)
	s.responseRoutes(mux)
	s.interactionRoutes(mux)
	s.conversationRoutes(mux)
	s.containerRoutes(mux)
	s.subscriptionRoutes(mux)
	s.codeAssistRoutes(mux)
	mux.HandleFunc("POST /v1/messages/count_tokens", s.tokenCount("messages", "anthropic", "/messages/count_tokens"))
	mux.HandleFunc("POST /v1/responses/input_tokens", s.tokenCount("responses", "openai", "/responses/input_tokens"))
	for _, op := range operations {
		path := map[string]string{"messages": "/v1/messages", "responses": "/v1/responses", "embeddings": "/v1/embeddings", "images": "/v1/images/generations", "image_edits": "/v1/images/edits", "audio_speech": "/v1/audio/speech", "audio_transcriptions": "/v1/audio/transcriptions", "video": "/v1/videos/generations", "rerank": "/v1/rerank", "decisions": "/v1/decisions", "systemone": "/v1/systemone", "gemini_decisions": "/v1beta/decisions", "interactions": "/v1beta/interactions", "moderations": "/v1/moderations", "ocr": "/v1/ocr"}[op.capability]
		if op.compact {
			path = "/v1/responses/compact"
		}
		mux.HandleFunc("POST "+path, s.operation(op))
		if op.capability == "interactions" {
			// The provider documents the stable version at /v1 too; both
			// reach the same upstream route.
			mux.HandleFunc("POST /v1/interactions", s.operation(op))
		}
	}
	mux.HandleFunc("GET /v1/audio/voices", s.speechVoices)
	mux.HandleFunc("GET /metrics", s.serveMetrics)
	s.adminRoutes(mux)
	s.invitationEmailRoutes(mux)
	for _, route := range eehooks.SCIMRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	// The artifact viewer (artifacts): pages served outside the console's
	// bundle, each in a sandboxed frame.
	for _, route := range eehooks.ArtifactViewRoutes {
		mux.HandleFunc(route.Pattern, route.Handler(serverHost{s}))
	}
	var root http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /api/v1 is the canonical control-plane contract. Keep the original
		// routes as compatibility aliases while existing clients migrate.
		canonicalAdmin := strings.HasPrefix(r.URL.Path, "/api/v1/admin/")
		if canonicalAdmin {
			r = r.Clone(r.Context())
			escaped := r.URL.EscapedPath()
			r.URL.Path = "/api/admin/" + strings.TrimPrefix(r.URL.Path, "/api/v1/admin/")
			r.URL.RawPath = ""
			// Keep escaped identity segments intact when removing the canonical
			// prefix; an encoded slash belongs to its ID, not to the route.
			if strings.HasPrefix(escaped, "/api/v1/admin/") {
				r.URL.RawPath = "/api/admin/" + strings.TrimPrefix(escaped, "/api/v1/admin/")
			}
		}
		started := time.Now()
		id := requestID(r.Header.Get("X-Request-Id"))
		incomingTraceparent := r.Header.Get("traceparent")
		span := telemetry.NewRoot(incomingTraceparent)
		span.RequestID = id
		usage := &usageState{}
		span.Identity = &usage.identity
		// A traceparent that does not parse is ignored: the request starts
		// its own trace, and its span and log line say so.
		traceparentIgnored := incomingTraceparent != "" && span.ParentID == ""
		r = r.WithContext(telemetry.ContextWithSpan(r.Context(), span))
		// The configuration and provider-network snapshot, the empty
		// feature-admission markers and the usage state go into one context
		// node (requestRoot) attached below.
		cfg, network := s.providerNetworkSnapshot()
		r = s.withRequestSourceIP(r)
		r = withForwardedClientHeaders(r, cfg)
		usage.internalOrigin, _ = r.Context().Value(internalOriginKey{}).(bool)
		usage.providerBatch = providerBatchReplay(r)
		if cfg.Features["span_store"] && s.spans != nil && !providerBatchQuiet(r) {
			// In caller_trace link mode the gateway mints its own trace id
			// and keeps the caller's apart.
			if next := s.startSpans(r, cfg, usage, span); next.TraceID != span.TraceID {
				span = next
				r = r.WithContext(telemetry.ContextWithSpan(r.Context(), span))
			}
			usage.spans.traceparentIgnored = traceparentIgnored
		}
		r = r.WithContext(&requestRoot{Context: r.Context(), config: cfg, network: network, usage: usage})
		// Every request's usage event has a stable internal ID before its
		// first write, so a retried write never records it twice.
		usage.internalEventID = corekit.RandomHex(16)
		// The answer's GenAI identity and finish reasons have three
		// readers: the server span (a trace exporter), the request event and
		// the agent session step. With none of them, a buffered answer is not
		// decoded for them; usage accounting reads its own members.
		usage.skipGenAI = !s.genAIConsumed(s.current(r))
		usage.tools.count = s.current(r).Features[queryToolFieldsFlag]
		// Stage denominators: one atomic add per stage reached.
		countStages := s.current(r).Features["stage_denominators"] && stageCountedRequest(r) && !isInternalCall(r) && !usage.internalOrigin
		if countStages {
			s.stages.add(stageReceived)
		}
		var persisted, valued bool
		// SSE keepalive comments go on the client's connection, under
		// every other writer. An in-process call answers into a recorder,
		// which no load balancer can cut.
		var keepalive *sseKeepalive
		client := w
		if interval := s.current(r).Network.ClientKeepalive(); interval > 0 && keepaliveFor(s.current(r), r.URL.Path) && !isInternalCall(r) && !usage.internalOrigin {
			keepalive = newSSEKeepalive(w, r.Context(), interval)
			client = keepalive
		}
		rec := &statusWriter{ResponseWriter: client, passEventStream: keepalive != nil}
		usage.answer = rec
		// The cost header of a POST inference answer; a WebSocket
		// upgrade has no trailer.
		costTrailer := r.Method == http.MethodPost && r.Header.Get("Upgrade") == "" && declareCostTrailer(s.current(r), r, rec.Header())
		if costTrailer {
			declareStreamCost(s.current(r), r, rec.Header())
			rec.bodyCost = bodyCostWanted(s.current(r), r)
		}
		// Content capture copies bodies only on the captured routes,
		// with the operator flag on and some team policy active; whether
		// this request is captured is decided once its key is known.
		var tap *contentTap
		if r.Method == http.MethodPost && contentCaptureRoute(r.URL.Path) && s.current(r).Features["content_capture"] && !isInternalCall(r) && r.Body != nil {
			if tap = s.newContentTap(r, usage); tap != nil {
				r.Body = tapBody{ReadCloser: r.Body, tap: tap}
				rec.tap = tap
			}
		}
		// Hold the body only when the deferred function below will write to
		// the database; every other response keeps net/http's own framing.
		rec.holdBody = func() bool {
			return r.Method != http.MethodHead && ((s.quotaRepository() != nil && usage.quota != nil) || (s.usageRepository() != nil && usage.keyID != "" && usage.operation != "" && s.current(r).Features["usage_analytics"]) || s.toolStepExpected(r, usage))
		}
		// Baseline headers on every answer, API and pages alike (found by the
		// pentest's ZAP scan): no MIME sniffing, no cross-origin embedding of
		// responses, an isolated browsing context and no powerful browser
		// features the console never uses. Pages add their own CSP.
		// With the request and trace IDs, these are six values on every
		// answer: they share one backing array, each capped at one element
		// so an append elsewhere copies instead of writing into the next
		// one. The keys are already canonical, as Header.Set would write.
		values := []string{"nosniff", "same-origin", "same-origin", "camera=(), microphone=(), geolocation=(), payment=(), usb=()", id, span.Traceparent()}
		h := rec.Header()
		h["X-Content-Type-Options"] = values[0:1:1]
		h["Cross-Origin-Resource-Policy"] = values[1:2:2]
		h["Cross-Origin-Opener-Policy"] = values[2:3:3]
		h["Permissions-Policy"] = values[3:4:4]
		h["X-Request-Id"] = values[4:5:5]
		h["Traceparent"] = values[5:6:6]
		// The mux records the matched pattern on the request it serves,
		// which guardPanic replaces with a copy; read the route from that
		// copy, or every log, metric and span reads "unmatched".
		served := r
		s.metrics.StartRequest()
		// Request metadata only: no prompt, authorization header, or upstream secret.
		defer func() {
			// The handler has returned: no more provider work is done for
			// the request (a stream has ended or been abandoned; a held body
			// only remains to be sent), so its concurrency slots go back
			// before the settlement and usage writes below.
			usage.releaseConcurrency()
			usage.settleProviderAnswer()
			// Release even when finalization fails or recording cannot run.
			if usage.durable != nil {
				defer usage.durable.releaseLease()
			}
			// The known cost goes with a held answer as a header, or
			// after a streamed one as its trailer.
			// A simulation's own calls get it too: its spend ceiling
			// counts each answer before the request log is written.
			if costTrailer || isInternalCall(r) && simulationSpendOf(r.Context()) != nil {
				finishCost(s.current(r), rec, usage)
			}
			// The client gets the whole held answer before the database
			// writes below (quota settlement, usage) run; they still run.
			rec.completeHeld()
			if restored := rec.finishRestore(); restored != nil {
				// Counts only, never a placeholder or a value.
				s.log.InfoContext(r.Context(), "guardrail_placeholders_restored", "request_id", id, "placeholders", restored.vault.size(), "restored", restored.vault.restored, "unrecognized", restored.vault.unrecognized)
			}
			if rec.writeFailed {
				markDurableClientFailure(r)
			}
			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			s.finishQuota(r, status)
			route := served.Pattern
			if canonicalAdmin {
				route = strings.Replace(route, "/api/admin/", "/api/v1/admin/", 1)
			}
			if route == "" {
				route = "unmatched"
			}
			s.metrics.EndRequest(r.Method, route, status, time.Since(started))
			// retryUsage writes the usage event later when its first
			// write failed (usage_retry.go); keepUsage keeps the request
			// if the database refuses the record for good.
			var retryUsage func(context.Context) error
			var keepUsage func(context.Context, error) error
			var firstErr error
			// A provider batch line being staged was not sent: its
			// usage event is the one its replay records.
			if usage.keyID != "" && usage.operation != "" && !providerBatchQuiet(r) {
				usage.adoptMeterTier()
				usage.settleControlTokens()
				finished := time.Now()
				event := store.UsageEvent{At: started, RequestID: id, TraceID: span.TraceID, Principal: usage.principal, KeyID: usage.keyID, Team: usage.team, Organization: usage.organization, ProjectID: usage.projectID, KeyCreatedBy: usage.keyCreatedBy, Operation: usage.operation, Model: usage.model, Provider: usage.provider, Status: status, DurationMS: time.Since(started).Milliseconds(), InputTokens: usage.inputTokens, OutputTokens: usage.outputTokens, Tags: config.CloneUsageTags(usage.tags), TagSources: config.CloneUsageTags(usage.tagSources), OwnerKind: usage.ownerKind, OwnerID: usage.ownerID, EndUser: usage.endUser, SessionID: usage.sessionID, FeedbackKey: usage.feedbackKey, Attempts: attemptCount(s.current(r), usage), TTFBMS: ttfb(s.current(r), rec, started), CacheKind: usage.cacheKind, AvoidedInputTokens: usage.avoidedInput, AvoidedOutputTokens: usage.avoidedOutput, CachedInputTokens: usage.cachedInput, AutoRoute: usage.autoRoute, AutoRouteBaseline: usage.autoRouteBaseline, MediaUnits: usage.mediaUnits, ImageTokens: usage.valuationImageTokens(), TimeoutKind: usage.timeoutKind, RequestedModel: usage.requestedModel, ServiceTier: usage.serviceTier, ErrorCode: outcomeErrorCode(rec, usage), GuardrailBlocked: blockingGuardrail(usage), StreamSettle: usage.streamSettleRecord()}
				if providerBatchReplay(r) && config.StandardServiceTier(event.ServiceTier) {
					// The provider's batch API served it.
					event.ServiceTier = config.BatchServiceTier
				}
				if usage.savings != nil {
					// By value and only when there is work: taking the event's
					// address here would move it to the heap on every request.
					event.CacheSaving = s.settleCacheSavings(s.current(r), event, usage, status)
				}
				applyAttribution(&event, usage)
				applyOriginLinks(&event, s.current(r), r, usage)
				s.applyAutoRoute(&event, s.current(r), usage)
				s.recordInferenceMetrics(s.current(r), rec, usage, usageEventView{provider: event.Provider, model: event.Model, status: status, errorCode: event.ErrorCode, input: event.InputTokens, output: event.OutputTokens, cached: event.CachedInputTokens}, started)
				// Log destinations need no database.
				s.logs.offer(s.current(r), event, usage, span)
				if s.usageRepository() != nil && s.current(r).Features["usage_analytics"] {
					writeCfg := s.current(r)
					var err error
					// A request refused for overload before any provider
					// call carries no charge, and its record is not written
					// here: that would ask the database for one more write
					// per refused request exactly when it is the saturated
					// resource, in competition with the receipts of the
					// requests still being served (shedUsage). The realtime
					// alert rules still see it now, as recordUsage shows it
					// to them: memory only.
					deferred := shedUsage(status, usage)
					if deferred {
						s.observeAlertUsage(&event)
						err = errUsageDeferred
					} else {
						ctx, cancel := s.usageWriteContext(context.Background())
						cancel = s.watchStep(ctx, "usage_write", cancel)
						// With the span store on, the store reports the row it
						// wrote, so the spans need no read-back.
						if usage.spans != nil {
							ctx = usage.spans.observeLedger(ctx)
						}
						err = s.recordUsage(ctx, event, usage, writeCfg)
						cancel()
					}
					if err != nil && !errors.Is(err, errNoStorage) {
						// The answer was served: its usage is written later
						// rather than lost. Every write path is keyed
						// on the internal ID, so a first write that did
						// commit makes the retry a no-op. A record the
						// database refused for good is kept as an
						// accounting-only row (keepRefusedUsage).
						// The request's own writes that follow a recorded
						// usage row run once, after the retry records it,
						// within the retry's bound. The realtime alert rules
						// saw the request once, above (writeUsage).
						// Queued below, once a single charge that did not
						// commit has settled on its own.
						retryStatus := status
						later := r.WithContext(context.WithoutCancel(r.Context()))
						retryUsage = func(ctx context.Context) error {
							// The retried write has the first write's bound
							// and class, within the attempt's.
							wctx, wcancel := s.usageWriteContext(ctx)
							err := s.writeUsage(wctx, event, usage, writeCfg)
							wcancel()
							if err != nil {
								return err
							}
							s.recordClientSource(ctx, later, writeCfg, event)
							s.recordAgentStep(ctx, later, writeCfg, event, usage, span)
							s.recordAgentRun(ctx, later, writeCfg, event, usage, retryStatus)
							return nil
						}
						keepUsage, firstErr = s.keepRefusedUsage(event, usage, writeCfg), err
					}
					// A deferred record carries no charge: its spans have
					// no ledger row to read back (ledgerNone, the state
					// they start in), now or after the deferred write.
					if usage.spans != nil && !deferred {
						usage.spans.ledgerDone(err)
						if err == nil && unvaluedOperation(usage.operation) {
							// Not valued: nothing to read back.
							usage.spans.ledgerState = ledgerNone
						}
					}
					if deferred {
						// Not a failed write: none was tried.
					} else if err != nil {
						s.metrics.UsageWriteFailure()
						s.log.ErrorContext(r.Context(), "usage_record_failed", "request_id", id, "error", err)
					} else {
						persisted = true
						valued = s.current(r).Features["usage_valuation"] && usage.valuation != nil && usage.valuation.reason == "" && usage.valuation.rate != nil
						// A separate, short-lived table; the usage
						// event above never carries the address. The tool
						// steps are counted here, before the spans are
						// sealed; the rows are written off the handler.
						postCfg, postStatus := s.current(r), status
						s.countAgentRunTools(r, postCfg, event, usage, postStatus)
						if postCfg.Features["client_source_metadata"] || postCfg.Features["agent_sessions"] || usage.agentRun != nil {
							// Logged with a context that outlives the handler.
							later := r.WithContext(context.WithoutCancel(r.Context()))
							s.afterResponse(func(ctx context.Context) {
								s.recordClientSource(ctx, later, postCfg, event)
								s.recordAgentStep(ctx, later, postCfg, event, usage, span)
								s.recordAgentRun(ctx, later, postCfg, event, usage, postStatus)
							})
						}
					}
				}
				s.offerRequestEvent(r, s.current(r), usage, rec, event, span, r.Method, route, finished)
			}
			// A decided single charge whose usage event was not recorded
			// (skipped, or its single transaction failed) settles in its
			// own transactions, as without the flag, so a reservation is
			// never left open by a failed or skipped write.
			if charge := usage.pendingCharge; charge != nil {
				usage.pendingCharge = nil
				s.settleQuotaSeparately(r, *charge)
			}
			if retryUsage != nil {
				s.usageRetries().addUsage(id, usage.carriesCharge(), retryUsage, keepUsage, firstErr)
			}
			if countStages {
				s.countStages(usage, stageOutcome{status: status, persisted: persisted, valued: valued, settled: usage.quotaProven})
			}
			if usage.pendingToolStep != nil {
				step, later := *usage.pendingToolStep, r.WithContext(context.WithoutCancel(r.Context()))
				s.afterResponse(func(ctx context.Context) { s.writeAgentStep(ctx, later, step) })
			}
			if tap != nil {
				s.finishContentCapture(r, usage, tap, status, id, started)
			}
			if usage.spans != nil {
				s.sealSpans(r, usage, span, started, r.Method, route, status, rec)
			}
			if s.finishedUsageHook != nil {
				s.finishedUsageHook(usage)
			}
			if r.URL.Path == "/health/live" || r.URL.Path == "/health/ready" || r.URL.Path == "/metrics" {
				return
			}
			var timeoutAttr, adminAuthAttr slog.Attr
			if usage.timeoutKind != "" {
				timeoutAttr = slog.String("timeout_kind", usage.timeoutKind)
			}
			if usage.adminAuth != "" {
				adminAuthAttr = slog.String("admin_auth", usage.adminAuth)
			}
			var clientIPAttr slog.Attr
			clientIP := s.loggedClientIP(r)
			if clientIP != "" {
				clientIPAttr = slog.String("client_ip", clientIP)
			}
			// Only a request through a model alias carries the name the
			// client sent; every other request line is unchanged.
			var requestedAttr, traceparentAttr slog.Attr
			if usage.requestedModel != "" {
				requestedAttr = slog.String("requested_model", usage.requestedModel)
			}
			if traceparentIgnored {
				traceparentAttr = slog.String("traceparent", "ignored_malformed")
			}
			var codeAssistAttr slog.Attr
			if usage.codeAssistMethod != "" {
				codeAssistAttr = slog.String("code_assist_method", usage.codeAssistMethod)
			}
			s.log.LogAttrs(r.Context(), slog.LevelInfo, "request", slog.String("request_id", id), slog.String("correlation_id", id), slog.String("trace_id", span.TraceID), slog.String("span_id", span.SpanID), slog.String("method", r.Method), slog.String("route", route), slog.Int("status", status), slog.Int64("duration_ms", time.Since(started).Milliseconds()), slog.String("principal", usage.principal), slog.String("key_id", usage.keyID), slog.String("team", usage.team), slog.String("operation", usage.operation), slog.String("model", usage.model), slog.String("organization_id", usage.organization), requestedAttr, timeoutAttr, adminAuthAttr, clientIPAttr, traceparentAttr, codeAssistAttr)
			// Without a trace exporter the span has no reader.
			if s.tracer != nil {
				var firstChunk *float64
				if !rec.firstWrite.IsZero() {
					seconds := rec.firstWrite.Sub(started).Seconds()
					firstChunk = &seconds
				}
				s.tracer.Record(telemetry.Span{Context: span, Name: serverSpanName(r.Method, route), Kind: 2, Started: started, Ended: time.Now(), StatusCode: status, ExpectedStatus: outcomeErrorCode(rec, usage) == cacheOnlyMissCode, StreamCut: usage.streamCut, RequestID: id, TimeoutKind: usage.timeoutKind, ClientAddress: clientIP, GenAI: s.serverGenAI(s.current(r), usage, status, firstChunk), Links: usage.callerLinks(), Attributes: serverSpanAttributes(usage)})
			}
		}()
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			markDurableIncomplete(r)
			// A held body never reached the client: drop it, so neither the
			// partial answer nor a Content-Length for it goes out.
			unsent := !rec.wrote || rec.holding
			if rec.holding {
				if rec.tap != nil {
					rec.tap.resetResponse()
				}
				rec.holding, rec.held, rec.wrote = false, nil, false
				rec.errorCode = ""
				rec.Header().Del("Content-Length")
			}
			// An answer already under way ends without its end; an
			// abort also drops a held answer the client never got whole.
			if !unsent || p == http.ErrAbortHandler {
				if clientCanceled(r.Context()) {
					noteStreamCut(r, "client")
				} else {
					noteStreamCut(r, "gateway")
				}
			}
			// An in-process call (batches, evals, embeddings for vector
			// stores) answers into a recorder: there is no connection to
			// abort, and a panic re-raised there would reach a caller that
			// does not expect one, maybe a background goroutine.
			_, inProcess := w.(*httptest.ResponseRecorder)
			// http.ErrAbortHandler is net/http's deliberate abort (a proxied
			// stream whose peer went away), not a defect: no panic log, and
			// the panic continues so the server drops the connection.
			if p == http.ErrAbortHandler {
				if !inProcess {
					panic(p)
				}
				return
			}
			s.log.ErrorContext(r.Context(), "panic in request", "request_id", id, "correlation_id", id, "trace_id", span.TraceID, "span_id", span.SpanID, "error", fmt.Sprint(p), "stack", corekit.PanicStack())
			if unsent {
				// gateway:problem-logged the root panic recovery already records the panic cause and stack
				problem(rec, 500, "internal_error", "Internal error")
				return
			}
			// The status, and maybe part of the body, are already out. Ending
			// the response normally would hand the client a truncated answer
			// as if it were complete; aborting the connection makes the
			// failure visible to it (a reset, or an unterminated chunked body).
			rec.status = http.StatusInternalServerError
			if !inProcess {
				panic(http.ErrAbortHandler)
			}
		}()
		if !s.admitRequestSourceIP(rec, r) {
			return
		}
		// CORS on the inference API: a preflight is answered here,
		// before authentication; other answers get their CORS headers now.
		if !isInternalCall(r) && applyCORS(s.current(r), rec, r) {
			return
		}
		// An internal call belongs to an operation already admitted (a
		// request, or a batch or run item dispatched before the drain): it
		// finishes like that operation, instead of failing it. Background
		// workers stop dispatching new items themselves when draining.
		if s.draining.Load() && !isInternalCall(r) && r.URL.Path != "/health/live" && r.URL.Path != "/health/ready" && r.URL.Path != "/metrics" {
			// gateway:problem-policy shutdown drain policy intentionally refuses new requests
			problem(rec, 503, "draining", "Gateway is draining; retry another replica")
			return
		}
		// Registered last, so it runs first: when the handler returns or
		// panics, no comment follows the answer while the request is
		// recorded above.
		if keepalive != nil {
			defer keepalive.stop()
		}
		guarded, release, ok := s.guardPanic(rec, r)
		if !ok {
			return
		}
		defer release()
		served = guarded
		if !passthroughRequestPathSafe(guarded) {
			problem(rec, 400, "invalid_passthrough_path", "Passthrough path must be canonical")
			return
		}
		mux.ServeHTTP(rec, guarded)
	})
	s.self.Store(root)
	return root
}

var safeRequestID = lazyregexp.New(`^[A-Za-z0-9._:-]{1,128}$`)

func requestID(incoming string) string {
	if safeRequestID.MatchString(incoming) {
		return incoming
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func problem(w http.ResponseWriter, status int, code, detail string) {
	noteProblemCode(w, code)
	w.Header().Set("Content-Type", "application/json")
	// gateway:problem-logged the calling failure boundary owns the cause before this transparent writer
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": detail}})
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	// A client signed in to its own plan names the gateway key in
	// X-Gateway-Key here too; its own credential is not needed and dropped.
	var admitted bool
	if r, admitted = s.withSubscriptionCredential(w, r, "models"); !admitted {
		return
	}
	k := s.callerFor(w, r, "route:models")
	if k == nil {
		return
	}
	c := s.current(r)
	listed := s.listedModels(r, c, k)
	// A client signed in to its own plan whose provider serves its model
	// list (the Codex profile): the plan's catalog, for the key's
	// aliases on that plan.
	if s.relayPlanCatalog(w, r, c, k, listed) {
		return
	}
	// The coding-agent client's own catalog shape, only when the
	// operator enabled it and the request carries that client's version.
	if c.FeatureOn("codex_model_catalog") && codexCatalogRequest(r) {
		writeCodexModels(w, r, c, k, listed)
		return
	}
	data := make([]map[string]any, 0, len(listed))
	for _, m := range listed {
		data = append(data, modelObject(m.id))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

// listedModel is one name GET /v1/models shows: the alias ID and the model
// that serves it (the canonical model of an alias_of entry, or the wildcard
// alias a discovered name belongs to).
type listedModel struct {
	id    string
	model config.Model
}

// listedModels is the key's view of the catalog, in declaration order: the
// aliases the key may use with an active capability, then the names
// discovered behind wildcard aliases. Every listing shape is built from it.
func (s *Server) listedModels(r *http.Request, c *config.Config, k *config.Key) []listedModel {
	out := declaredModels(r, c, k)
	listed := map[string]bool{}
	for _, m := range out {
		listed[m.id] = true
	}
	for _, model := range c.Models {
		if !c.FeatureOn("wildcard_aliases") || model.Disabled || !config.IsWildcardAlias(model.ID) || (!modelHasActiveCapability(c, model) || !modelPlanVisible(r, c, &model)) {
			continue
		}
		for _, item := range s.wildcardListing(r.Context(), c, k, model) {
			id := item.ID
			if !listed[id] {
				out = append(out, listedModel{id: id, model: model})
				listed[id] = true
			}
		}
	}
	return out
}

// declaredModels is the first part of the key's catalog: the declared
// aliases it may use with an active capability, without contacting any
// provider. Asset discovery lists exactly these.
func declaredModels(r *http.Request, c *config.Config, k *config.Key) []listedModel {
	out := []listedModel{}
	for _, declared := range c.Models {
		// A model alias is listed under its own name with its
		// canonical model's capabilities, when the key may use that name.
		model, ok := c.ServedModel(declared)
		if ok && !model.Disabled && allowed(k, model.ID) && modelHasActiveCapability(c, model) && modelPlanVisible(r, c, &model) && (c.FeatureOn("wildcard_aliases") || !config.IsWildcardAlias(model.ID)) {
			out = append(out, listedModel{id: model.ID, model: model})
		}
	}
	return out
}

// modelObject is the OpenAI Model shape; created and owned_by are required
// by typed clients even though an alias has no creation date of its own.
func modelObject(id string) map[string]any {
	return map[string]any{"id": id, "object": "model", "created": 0, "owned_by": "m7gtw"}
}

// model answers GET /v1/models/{id} (client.models.retrieve) with the same
// visibility as the listing: an alias the key may use, active, or a
// wildcard alias that resolves it. Anything else is 404, never 403, so
// aliases outside the key cannot be probed.
func (s *Server) model(w http.ResponseWriter, r *http.Request) {
	k := s.callerFor(w, r, "route:models")
	if k == nil {
		return
	}
	id := r.PathValue("id")
	c := s.current(r)
	if model, _ := c.ResolveModel(id); model != nil && !model.Disabled && allowed(k, id) && modelHasActiveCapability(c, *model) && modelPlanVisible(r, c, model) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(modelObject(id))
		return
	}
	problem(w, 404, "model_not_found", "The model does not exist or this key cannot use it")
}

func modelHasActiveCapability(c *config.Config, model config.Model) bool {
	capabilities := model.Capabilities
	if len(capabilities) == 0 {
		capabilities = []string{"chat"}
	}
	for _, capability := range capabilities {
		if config.InferenceEnabled(c.Features, capability) {
			return true
		}
	}
	return false
}

func (s *Server) mcpServers(w http.ResponseWriter, r *http.Request) {
	if !s.current(r).Features["mcp_registry"] {
		problem(w, 404, "feature_disabled", "MCP registry is disabled")
		return
	}
	k := s.callerFor(w, r, "mcp:read")
	if k == nil {
		return
	}
	visible, err := s.visibleMCPServers(r, k)
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "MCP registry storage unavailable", err)
		return
	}
	data := make([]config.MCPServer, 0, len(visible))
	for _, v := range visible {
		data = append(data, v.MCPServer)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// visibleServer is one server a key may see, with the console kind and the
// approved snapshot of a managed server.
type visibleServer struct {
	config.MCPServer
	Kind     string
	Snapshot int64
	managed  bool
}

// visibleMCPServers is the listing of GET /v1/mcp/servers: enabled registry
// entries whose scopes admit the key, then active console servers an
// approval grants to it, so their existence does not leak to other teams.
func (s *Server) visibleMCPServers(r *http.Request, k *config.Key) ([]visibleServer, error) {
	data := make([]visibleServer, 0)
	for _, server := range s.current(r).MCP {
		if server.Disabled {
			continue
		}
		permitted := true
		for _, scope := range server.Scopes {
			if !mcpScopeAllowed(s.current(r), k, server.ID, scope) {
				permitted = false
				break
			}
		}
		if permitted {
			server.URL = sanitizedURL(server.URL)
			if server.Scopes == nil {
				server.Scopes = []string{}
			}
			data = append(data, visibleServer{MCPServer: server, Kind: "mcp"})
		}
	}
	// Approved console servers are listed only to keys an approval grants,
	// so their existence does not leak to other teams.
	if s.current(r).Features["mcp_connect"] && s.store != nil {
		ctx, cancel := s.admissionStepContext(r.Context(), "mcp_managed_servers", 2*time.Second)
		managed, err := s.store.ListMCPManaged(ctx)
		cancel()
		if err != nil {
			return nil, err
		}
		for _, m := range managed {
			if m.Status != "active" || m.Kind == "openapi" && !s.current(r).Features["mcp_openapi_tools"] {
				continue
			}
			for _, grant := range managedTrust(m).Tools {
				if mcpToolAllowed(grant, k) {
					var snapshot int64
					if m.ApprovedSnapshot != nil {
						snapshot = *m.ApprovedSnapshot
					}
					data = append(data, visibleServer{MCPServer: config.MCPServer{ID: m.ID, Name: m.Name, Transport: "streamable_http", URL: sanitizedURL(m.EndpointURL), Scopes: []string{}, Source: "console"}, Kind: m.Kind, Snapshot: snapshot, managed: true})
					break
				}
			}
		}
	}
	return data, nil
}

// ttfb reports time to first byte only under request_timing and only when a
// body byte was written; otherwise it stays unknown rather than zero.
func ttfb(c *config.Config, rec *statusWriter, started time.Time) *int64 {
	if !c.Features["request_timing"] || rec.firstWrite.IsZero() {
		return nil
	}
	ms := rec.firstWrite.Sub(started).Milliseconds()
	return &ms
}

// docsSite serves an operator-provided build of the documentation site from
// docs_site.dir. The site is published apart from the gateway, so
// without a directory there are no /docs/ pages here.
func (s *Server) docsSite(w http.ResponseWriter, r *http.Request) {
	c := s.current(r)
	if !c.Features["ui"] || !c.FeatureOn("docs_site") {
		problem(w, 404, "feature_disabled", "UI is disabled")
		return
	}
	if c.DocsSite.Dir == "" {
		problem(w, 404, "docs_site_not_served", "The documentation site is published separately; set docs_site.dir to serve a build here")
		return
	}
	web.DocsSiteHandler(c.DocsSite.Dir).ServeHTTP(w, r)
}

// docsSiteFile serves one file of the documentation site at another path.
// The site's links are absolute under /docs/, so the page works from there.
func (s *Server) docsSiteFile(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target := r.Clone(r.Context())
		target.URL.Path = "/docs/" + name
		s.docsSite(w, target)
	}
}

// serverSpanName is "{method} {route path}". Mux patterns may already start
// with a method ("GET /v1/models", also matched by HEAD); naming them again
// gave "GET GET /v1/models", so the pattern's own method is replaced.
func serverSpanName(method, route string) string {
	if prefix, path, ok := strings.Cut(route, " "); ok && strings.HasPrefix(path, "/") && prefix == strings.ToUpper(prefix) {
		return method + " " + path
	}
	return method + " " + route
}

// setBase replaces the boot configuration and its view for the workers.
func (s *Server) setBase(c *config.Config) {
	s.base = c
	s.baseView.Store(c)
	s.noteArtifactsPolicy(c)
}

// artifactsPolicyLoad is a public-link policy of the YAML artifacts block
// (config.ArtifactsPolicy.LinkPolicyID) and when this process loaded it.
type artifactsPolicyLoad struct {
	id string
	at time.Time
}

// noteArtifactsPolicy records when the YAML base c brings a public-link
// policy this process did not run: a policy loaded after another was
// deployed is a deploy that goes back to it, and becomes the newest
// (store.ReportArtifactLinkPolicy). A base that keeps the policy keeps the
// time it was loaded, so another change of the boot settings is not taken
// for one.
func (s *Server) noteArtifactsPolicy(c *config.Config) {
	id := c.Artifacts.Base().LinkPolicyID()
	if loaded := s.artifactsLoaded.Load(); loaded != nil && loaded.id == id {
		return
	}
	s.artifactsLoaded.Store(&artifactsPolicyLoad{id: id, at: time.Now()})
}
