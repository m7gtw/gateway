package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"github.com/m7gtw/gateway/internal/usagerepo"
)

// Log destinations. Each destination has its own bounded queue
// and goroutine: a slow or failing one never delays a request or another
// destination. A batch is sent when it is full or when flush_seconds pass,
// is retried twice, and is then dropped and counted; nothing is written to
// disk. A cloud credential that cannot be obtained is transient instead: the
// sink keeps the records (up to logHeldMax) and retries with backoff.
// Records are the request metadata the gateway stores for analytics, never
// prompt or answer.

const logQueueSize = 10000

// Variables so tests can shrink them.
var (
	// logHeldMax bounds the records a sink keeps across flushes while its
	// cloud credential is unavailable; beyond it the oldest are dropped.
	logHeldMax = logQueueSize
	// logRetryBase is the pause before the second attempt of a batch (twice
	// that before the third).
	logRetryBase = time.Second
	// logBackoffMax caps the wait between flushes that keep failing to get a
	// credential.
	logBackoffMax = 5 * time.Minute
)

// The cloud credential sources are variables so tests can stand in.
var (
	logAWSCredentials = func(credential, region, profile string) cloudauth.AWSSource {
		return cloudauth.NewAWS(credential, region, profile, cloudauth.Env{})
	}
	logGoogleTokens = func() cloudauth.TokenSource {
		return cloudauth.NewGoogle("https://www.googleapis.com/auth/devstorage.read_write", cloudauth.Env{})
	}
	logAzureTokens = func(credential string) cloudauth.TokenSource {
		return cloudauth.NewAzure(credential, "https://storage.azure.com/.default", cloudauth.Env{})
	}
)

type logSink struct {
	ctx     context.Context
	cancel  context.CancelFunc
	tracer  *atomic.Pointer[telemetry.Tracer]
	cfg     config.LogDestination
	queue   chan []byte
	flushes chan chan error
	client  *http.Client
	aws     cloudauth.AWSSource
	tokens  cloudauth.TokenSource
	stop    chan struct{}
	done    chan struct{}
	closing sync.Once
	// gate is held for writing while the sink is retired, so no record can
	// enter the queue after the worker drained it for the last time.
	gate    sync.RWMutex
	retired bool

	queued, sent, batches, dropped, failed atomic.Int64
	// spill hands a batch that exhausted its retries to the durable
	// log_delivery queue; nil or false keeps the old drop.
	spill func(destination string, batch [][]byte) bool
	// durable counts records handed to the queue; redelivered counts those
	// the queue delivered later.
	durable, redelivered   atomic.Int64
	mu                     sync.Mutex
	lastError              string
	lastErrorAt, lastFlush time.Time
	lastObject             string
}

// logSinkKey tells, without marshalling, that a configuration may declare
// other destinations: snapshots are immutable and every reload copies the
// slice, so the same backing array means the same declarations.
type logSinkKey struct {
	managed bool
	on      bool
	first   *config.LogDestination
	n       int
}

func logKey(c *config.Config) logSinkKey {
	k := logSinkKey{managed: c.Features["log_destination_management"], on: c.Features["log_destinations"], n: len(c.LogDestinations)}
	if k.n > 0 {
		k.first = &c.LogDestinations[0]
	}
	return k
}

// logSinkSet is one published generation of sinks; it is never mutated.
type logSinkSet struct {
	key         logSinkKey
	fingerprint string
	sinks       map[string]*logSink
	order       []string
}

type logSinks struct {
	tracer                       atomic.Pointer[telemetry.Tracer]
	droppedDuringReconfiguration atomic.Int64
	// live returns the server's newest configuration. Sinks follow it, not
	// the snapshot a request carries: a request that started before a reload
	// and finishes after it must not swap the sinks back to the older
	// destinations (they would flap on every such request).
	live    func() *config.Config
	current atomic.Pointer[logSinkSet]
	// mu serializes replacements only; the request path takes it only when
	// the configuration changed.
	mu sync.Mutex
	// retired are replaced sinks still sending their last batch; shutdown
	// waits for them.
	retired []*logSink
	// spill is set once before any sink exists.
	spill func(destination string, batch [][]byte) bool
}

// newSpillingLogSink sets spill before the worker starts, so it is never
// written while the worker reads it.
func newSpillingLogSink(d config.LogDestination, spill func(string, [][]byte) bool, tracers ...*atomic.Pointer[telemetry.Tracer]) *logSink {
	ctx, cancel := context.WithCancel(context.Background())
	s := &logSink{ctx: ctx, cancel: cancel, cfg: d, spill: spill, queue: make(chan []byte, logQueueSize), flushes: make(chan chan error), stop: make(chan struct{}), done: make(chan struct{}),
		// timeout-policy:outbound one upload to the log destination
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if len(tracers) > 0 {
		s.tracer = tracers[0]
	}
	switch d.Type {
	case "s3":
		s.aws = logAWSCredentials(d.Credential, d.Region, d.Profile)
	case "gcs":
		s.tokens = logGoogleTokens()
	case "azure_blob":
		s.tokens = logAzureTokens(d.Credential)
	}
	go s.run()
	return s
}

func (m *logSinks) latest(snapshot *config.Config) *config.Config {
	if m.live != nil {
		if c := m.live(); c != nil {
			return c
		}
	}
	return snapshot
}

func logFingerprint(c *config.Config) string {
	if !c.Features["log_destinations"] {
		return ""
	}
	raw, _ := json.Marshal(c.LogDestinations)
	return string(raw)
}

// sinksFor returns the sinks of the newest configuration, swapping them when
// the declared destinations changed; replaced sinks flush what they hold
// before stopping. The common case is one atomic load: the destinations are
// marshalled only when the configuration changed, and outside the lock.
func (m *logSinks) sinksFor(snapshot *config.Config) *logSinkSet {
	return m.selectSinks(snapshot, false)
}

// Under opt-in management, offers never wait for replacement or retirement.
// Legacy YAML-only delivery keeps its existing serialization/flush contract.
func (m *logSinks) selectSinks(snapshot *config.Config, nonblocking bool) *logSinkSet {
	for {
		c := m.latest(snapshot)
		managed := c.Features["log_destination_management"]
		noWait := nonblocking && managed
		key := logKey(c)
		if set := m.current.Load(); set != nil && set.key == key {
			return set
		}
		fp := logFingerprint(c)
		if noWait {
			if !m.mu.TryLock() {
				return nil
			}
		} else {
			m.mu.Lock()
		}
		if m.latest(snapshot) != c || logKey(c) != key {
			// A newer configuration was published while marshalling: apply
			// that one instead, so an older one never replaces it.
			m.mu.Unlock()
			if noWait {
				return nil
			}
			continue
		}
		set := m.current.Load()
		if managed && (set == nil || set.fingerprint != fp || !set.key.managed) {
			// Keep only one retiring generation. Before retiring this current set,
			// older workers are cancelled/reaped; offers never wait for that work.
			waiting := false
			for _, retired := range m.retired {
				select {
				case <-retired.done:
				default:
					retired.abort()
					waiting = true
				}
			}
			if noWait && waiting {
				m.mu.Unlock()
				return nil
			}
			for _, retired := range m.retired {
				<-retired.done
			}
			m.retired = nil
			if m.latest(snapshot) != c {
				m.mu.Unlock()
				if noWait {
					return nil
				}
				continue
			}
		}
		switch {
		case set != nil && set.key == key:
			// Another caller applied it meanwhile.
		case set != nil && set.fingerprint == fp:
			// A reload that left the destinations alone keeps the running
			// sinks and their counters.
			next := *set
			next.key = key
			set = &next
			m.current.Store(set)
		default:
			old := set
			set = &logSinkSet{key: key, fingerprint: fp, sinks: map[string]*logSink{}}
			if fp != "" {
				for _, d := range c.LogDestinations {
					set.sinks[d.ID] = newSpillingLogSink(d, m.spill, &m.tracer)
					set.order = append(set.order, d.ID)
				}
			}
			// Publish before retiring: a record an old sink refuses is handed
			// to the new generation.
			m.current.Store(set)
			kept := m.retired[:0]
			for _, s := range m.retired {
				select {
				case <-s.done:
				default:
					kept = append(kept, s)
				}
			}
			m.retired = kept
			if old != nil {
				for _, s := range old.sinks {
					s.retire()
					m.retired = append(m.retired, s)
				}
			}
		}
		m.mu.Unlock()
		return set
	}
}

// offer queues e's record for every destination. u is the request's usage
// state, nil when there is none: the record's ledger fields come from it,
// worked out only when a destination is declared.
func (m *logSinks) offer(c *config.Config, e store.UsageEvent, u *usageState, parents ...telemetry.SpanContext) {
	set := m.selectSinks(c, true)
	if set == nil {
		m.droppedDuringReconfiguration.Add(1)
		return
	}
	if len(set.order) == 0 {
		return
	}
	record, err := json.Marshal(logRecord(e, requestLedger(c, u, e.Status), parents...))
	if err != nil {
		return
	}
	for _, id := range set.order {
		m.enqueueTo(set, id, record, c)
	}
}

// enqueueTo hands a record to destination id. When a reload retired that
// sink in between, the record goes to its replacement, or nowhere if the
// destination was removed: it is never left in a queue nobody drains.
func (m *logSinks) enqueueTo(set *logSinkSet, id string, record []byte, snapshot *config.Config) {
	for {
		sink := set.sinks[id]
		if sink == nil {
			return
		}
		queued, open := sink.enqueue(record)
		if open {
			if !queued {
				// A full queue drops rather than blocks the request.
				sink.dropped.Add(1)
			}
			return
		}
		set = m.selectSinks(snapshot, true)
		if set == nil {
			m.droppedDuringReconfiguration.Add(1)
			return
		}
	}
}

// enqueue offers a record without blocking; open is false once the sink is
// retired.
func (s *logSink) enqueue(record []byte) (queued, open bool) {
	s.gate.RLock()
	defer s.gate.RUnlock()
	if s.retired {
		return false, false
	}
	select {
	case s.queue <- record:
		s.queued.Add(1)
		return true, true
	default:
		return false, true
	}
}

// flush sends what the current sinks hold and waits for replaced sinks to
// send their last batch, both bounded by ctx.
func (m *logSinks) flush(ctx context.Context) {
	m.mu.Lock()
	set := m.current.Load()
	retired := append([]*logSink(nil), m.retired...)
	m.mu.Unlock()
	var wg sync.WaitGroup
	if set != nil {
		for _, sink := range set.sinks {
			wg.Add(1)
			go func() { defer wg.Done(); _ = sink.flushNow(ctx) }()
		}
	}
	for _, sink := range retired {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-sink.done:
			case <-ctx.Done():
			}
		}()
	}
	wg.Wait()
}

// logRecord is the analytics event plus what identifies its source.
// ledgerFields is what a request's record carries beside its usage event: the
// cost the usage ledger values the request at, its input and output parts
// when they add up to it, the source of the price, and the token split the
// valuation proved. A field that is not known is left out, never sent as
// zero: a destination that reprices from tokens must not see a cost of 0
// for a request that was not priced.
type ledgerFields struct {
	CostUSD       string   `json:"cost_usd,omitempty"`
	InputCostUSD  string   `json:"input_cost_usd,omitempty"`
	OutputCostUSD string   `json:"output_cost_usd,omitempty"`
	PriceSource   string   `json:"price_source,omitempty"`
	CostState     string   `json:"cost_state,omitempty"`
	CostBasis     []string `json:"cost_basis,omitempty"`
	// PromptTokens is the whole prompt, prompt-cache reads and writes
	// included; CacheReadTokens and CacheWriteTokens (five-minute and
	// one-hour writes) are the parts of it priced apart. All three come
	// from the valuation's measured split, so they are present together.
	PromptTokens     *int64 `json:"prompt_tokens,omitempty"`
	CacheReadTokens  *int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64 `json:"cache_write_tokens,omitempty"`
	// ReasoningTokens is the provider's reasoning count, as it reported
	// it: inside the output tokens on some dialects, beside them on others.
	ReasoningTokens *int64 `json:"reasoning_tokens,omitempty"`
}

// requestLedger uses the same amount and estimate basis as the request ledger.
func requestLedger(c *config.Config, u *usageState, status int) ledgerFields {
	if u == nil {
		return ledgerFields{}
	}
	l := ledgerFields{ReasoningTokens: u.reasoningTokens}
	rate, _, tokens := u.valuationInputs()
	if tokens != nil {
		prompt, read, write := tokens.Input, tokens.CacheRead, tokens.CacheWrite+tokens.CacheWrite1h
		l.PromptTokens, l.CacheReadTokens, l.CacheWriteTokens = &prompt, &read, &write
	}
	v, ok := valuationFor(c, u, status, true)
	if !ok {
		return l
	}
	if l.CostUSD, ok = costAmount(v); !ok {
		return l
	}
	if v.State == usagerepo.ValuationEstimated {
		l.CostState = v.State
		l.CostBasis = v.Basis[:min(len(v.Basis), requestEventListLimit)]
		rate = v.Rate
	}
	l.PriceSource = metricPriceSource(rate)
	if v.InputAmountUSD != nil && v.OutputAmountUSD != nil {
		in, okIn := new(big.Rat).SetString(*v.InputAmountUSD)
		out, okOut := new(big.Rat).SetString(*v.OutputAmountUSD)
		total, okTotal := new(big.Rat).SetString(*v.AmountUSD)
		// Parts that do not add up to the total (a tool model's cost, a
		// discount) are left out rather than shown beside it.
		if okIn && okOut && okTotal && new(big.Rat).Add(in, out).Cmp(total) == 0 {
			l.InputCostUSD, l.OutputCostUSD = trimAmount(*v.InputAmountUSD), trimAmount(*v.OutputAmountUSD)
		}
	}
	return l
}

func logRecord(e store.UsageEvent, ledger ledgerFields, parents ...telemetry.SpanContext) map[string]any {
	raw, _ := json.Marshal(e)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	extra, _ := json.Marshal(ledger)
	_ = json.Unmarshal(extra, &out)
	if len(parents) > 0 {
		p := parents[0]
		if _, _, _, ok := telemetry.ParseTraceparent(p.Traceparent()); ok {
			out["trace_id"], out["span_id"], out["trace_flags"] = p.TraceID, p.SpanID, p.Flags
		}
	}
	out["source"] = "m7gtw"
	out["type"] = "request"
	return out
}

// retire closes intake and asks the worker to flush and exit, without
// waiting.
func (s *logSink) retire() {
	s.gate.Lock()
	s.retired = true
	s.gate.Unlock()
	s.closing.Do(func() { close(s.stop) })
}

func (s *logSink) abort() {
	s.retire()
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *logSink) run() {
	defer corekit.RecoverWorker(nil, "logSink.run")
	defer close(s.done)
	defer s.cancel()
	ticker := time.NewTicker(time.Duration(s.cfg.Flush()) * time.Second)
	defer ticker.Stop()
	batch := make([][]byte, 0, s.cfg.Batch())
	var retryAt time.Time
	var backoff time.Duration
	take := func(r []byte) {
		s.queued.Add(-1)
		batch = append(batch, r)
		if over := len(batch) - logHeldMax; over > 0 {
			// Records held for a credential that has not come back: the
			// oldest go first, so memory stays bounded.
			s.dropped.Add(int64(over))
			batch = append(batch[:0], batch[over:]...)
		}
	}
	drain := func() {
		for len(s.queue) > 0 {
			take(<-s.queue)
		}
	}
	flush := func(force bool) error {
		if len(batch) == 0 || !force && time.Now().Before(retryAt) {
			return nil
		}
		var first error
		for len(batch) > 0 {
			n := min(len(batch), s.cfg.Batch())
			err := s.deliver(batch[:n])
			if errors.Is(err, errLogCredential) {
				// Keep these records and wait longer each time.
				backoff = min(max(2*backoff, time.Duration(s.cfg.Flush())*time.Second), logBackoffMax)
				retryAt = time.Now().Add(backoff)
				return err
			}
			batch = append(batch[:0], batch[n:]...)
			if first == nil {
				first = err
			}
		}
		backoff, retryAt = 0, time.Time{}
		return first
	}
	for {
		select {
		case r := <-s.queue:
			take(r)
			if len(batch) >= s.cfg.Batch() {
				_ = flush(false)
			}
		case <-ticker.C:
			_ = flush(false)
		case reply := <-s.flushes:
			drain()
			reply <- flush(true)
		case <-s.stop:
			drain()
			if flush(true) != nil {
				// What a missing credential held back is lost now, and counted.
				s.dropped.Add(int64(len(batch)))
			}
			return
		}
	}
}

// flushNow sends what is queued and waits, for the console's test action
// and for shutdown.
func (s *logSink) flushNow(ctx context.Context) error {
	reply := make(chan error, 1)
	select {
	case s.flushes <- reply:
	case <-s.done:
		return errLogSinkStopped
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *logSink) deliver(batch [][]byte) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if s.ctx.Err() != nil {
			err = s.ctx.Err()
			break
		}
		if attempt > 0 {
			timer := time.NewTimer(time.Duration(attempt) * logRetryBase)
			select {
			case <-timer.C:
			case <-s.ctx.Done():
				timer.Stop()
				err = s.ctx.Err()
				break
			}
			if s.ctx.Err() != nil {
				break
			}
		}
		// timeout-policy:outbound one batch delivered to the log destination
		ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
		var object string
		object, err = s.send(ctx, batch)
		cancel()
		if err == nil {
			s.sent.Add(int64(len(batch)))
			s.batches.Add(1)
			s.mu.Lock()
			// A later success answers the earlier failure.
			s.lastFlush, s.lastObject, s.lastError = time.Now().UTC(), object, ""
			s.mu.Unlock()
			return nil
		}
		if errors.Is(err, errLogDenied) || errors.Is(err, errLogRejected) {
			break // a credential or a payload the service refuses will not pass on retry
		}
	}
	s.failed.Add(1)
	switch {
	case errors.Is(err, errLogCredential):
		// A missing cloud credential is transient: run keeps that batch.
	case !errors.Is(err, errLogDenied) && !errors.Is(err, errLogRejected) && s.spill != nil && s.spill(s.cfg.ID, batch):
		// A batch that may pass later waits in the durable queue instead.
		s.durable.Add(int64(len(batch)))
	default:
		s.dropped.Add(int64(len(batch)))
	}
	s.mu.Lock()
	s.lastError, s.lastErrorAt = logErrorClass(err), time.Now().UTC()
	s.mu.Unlock()
	return err
}

var (
	errLogDenied      = errors.New("the destination refused the credential")
	errLogRejected    = errors.New("the destination rejected the batch")
	errLogCredential  = errors.New("the cloud credential for the destination is unavailable")
	errLogSinkStopped = errors.New("the log destination was replaced or stopped")
)

func logErrorClass(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, errLogCredential):
		// Checked first: the cause it wraps may be a network error.
		return "credential_unavailable"
	case errors.Is(err, errLogDenied):
		return "denied"
	case errors.Is(err, errLogRejected):
		return "rejected"
	case errors.As(err, &netErr) && netErr.Timeout(), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &netErr):
		return "unreachable"
	}
	return "failed"
}

func objectName(prefix string) string {
	now := time.Now().UTC()
	var b [6]byte
	_, _ = rand.Read(b[:])
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix + now.Format("2006/01/02/15/") + now.Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:]) + ".jsonl"
}

func jsonl(batch [][]byte) []byte {
	return append(bytes.Join(batch, []byte("\n")), '\n')
}

func (s *logSink) do(req *http.Request) error {
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == 207:
		// Multi-status is a partial answer, as Langfuse's ingestion API gives
		// when it refuses events: counting it as sent hid every loss.
		return errLogRejected
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if otlpRejected(body) {
			return errLogRejected
		}
		return nil
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return errLogDenied
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408 && resp.StatusCode != 429:
		return errLogRejected
	}
	return fmt.Errorf("destination status %d", resp.StatusCode)
}

func (s *logSink) send(ctx context.Context, batch [][]byte) (object string, err error) {
	span := logBatchSpan(batch, s.cfg.ID)
	ctx = telemetry.ContextWithSpan(ctx, span)
	started := time.Now()
	defer func() {
		if s.tracer != nil {
			status := 200
			if err != nil {
				status = 502
			}
			s.tracer.Load().Record(telemetry.Span{Context: span, Name: "log_destination." + s.cfg.Type, Kind: 3, Started: started, Ended: time.Now(), StatusCode: status, RequestID: span.RequestID})
		}
	}()
	d := s.cfg
	switch d.Type {
	case "s3":
		name := objectName(d.Prefix)
		base := d.Endpoint
		if base == "" {
			base = "https://" + d.Bucket + ".s3." + d.Region + ".amazonaws.com"
		} else {
			base = strings.TrimSuffix(base, "/") + "/" + d.Bucket // path style, for S3-compatible stores
		}
		body := jsonl(batch)
		req, err := newLogRequest(ctx, "PUT", base+"/"+(&url.URL{Path: name}).EscapedPath(), bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		creds, err := s.aws.Credentials(ctx)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errLogCredential, err)
		}
		req.Header.Set("Content-Type", "application/x-ndjson")
		cloudauth.SignS3(req, body, creds, d.Region, time.Now())
		return "s3://" + d.Bucket + "/" + name, s.do(req)
	case "gcs":
		name := objectName(d.Prefix)
		base := d.Endpoint
		if base == "" {
			base = "https://storage.googleapis.com"
		}
		token, err := s.tokens.Token(ctx)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errLogCredential, err)
		}
		q := url.Values{"uploadType": {"media"}, "name": {name}}
		req, err := newLogRequest(ctx, "POST", strings.TrimSuffix(base, "/")+"/upload/storage/v1/b/"+url.PathEscape(d.Bucket)+"/o?"+q.Encode(), bytes.NewReader(jsonl(batch)))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/x-ndjson")
		return "gs://" + d.Bucket + "/" + name, s.do(req)
	case "azure_blob":
		name := objectName(d.Prefix)
		token, err := s.tokens.Token(ctx)
		if err != nil {
			return "", fmt.Errorf("%w: %w", errLogCredential, err)
		}
		req, err := newLogRequest(ctx, "PUT", strings.TrimSuffix(d.AccountURL, "/")+"/"+url.PathEscape(d.Container)+"/"+(&url.URL{Path: name}).EscapedPath(), bytes.NewReader(jsonl(batch)))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("x-ms-version", "2023-11-03")
		req.Header.Set("x-ms-blob-type", "BlockBlob")
		req.Header.Set("Content-Type", "application/x-ndjson")
		return strings.TrimSuffix(logURLTarget(d.AccountURL), "/") + "/" + d.Container + "/" + name, s.do(req)
	case "langfuse":
		body, err := langfuseSpans(batch)
		if err != nil {
			return "", err
		}
		req, err := newLogRequest(ctx, "POST", strings.TrimSuffix(d.Endpoint, "/")+"/api/public/otel/v1/traces", bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(config.Secret(d.PublicKeyEnv)+":"+config.Secret(d.SecretKeyEnv))))
		return fmt.Sprintf("%d Langfuse traces", len(batch)), s.do(req)
	case "datadog":
		endpoint := d.Endpoint
		if endpoint == "" {
			site := d.Site
			if site == "" {
				site = "datadoghq.com"
			}
			endpoint = "https://http-intake.logs." + site
		}
		service := d.Service
		if service == "" {
			service = "m7gtw"
		}
		items := make([]map[string]any, 0, len(batch))
		for _, r := range batch {
			var rec map[string]any
			_ = json.Unmarshal(r, &rec)
			rec["ddsource"], rec["service"], rec["message"] = "m7gtw", service, string(r)
			items = append(items, rec)
		}
		body, _ := json.Marshal(items)
		req, err := newLogRequest(ctx, "POST", strings.TrimSuffix(endpoint, "/")+"/api/v2/logs", bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("DD-API-KEY", config.Secret(d.APIKeyEnv))
		return fmt.Sprintf("%d Datadog logs", len(batch)), s.do(req)
	case "http":
		req, err := newLogRequest(ctx, "POST", d.Endpoint, bytes.NewReader(jsonl(batch)))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/x-ndjson")
		if d.AuthHeaderEnv != "" {
			req.Header.Set("Authorization", config.Secret(d.AuthHeaderEnv))
		}
		return fmt.Sprintf("%d records", len(batch)), s.do(req)
	}
	return "", errLogRejected
}

// logBatchSpan attaches a batch to its first available captured parent span.
// Every record keeps its own origin IDs, including earlier legacy records.
func logBatchSpan(batch [][]byte, id string) telemetry.SpanContext {
	var firstID string
	var selected telemetry.SpanContext
	for _, raw := range batch {
		var record struct {
			RequestID string `json:"request_id"`
			TraceID   string `json:"trace_id"`
			SpanID    string `json:"span_id"`
			Flags     string `json:"trace_flags"`
		}
		if json.Unmarshal(raw, &record) != nil {
			continue
		}
		if firstID == "" {
			firstID = record.RequestID
		}
		parent := telemetry.SpanContext{TraceID: record.TraceID, SpanID: record.SpanID, Flags: record.Flags, RequestID: record.RequestID}
		if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); ok {
			selected = parent.Child()
			selected.RequestID = record.RequestID
			break
		}
	}
	if selected.TraceID == "" {
		selected = telemetry.NewRoot("")
		selected.RequestID = firstID
	}
	if selected.RequestID == "" || len(selected.RequestID) > 256 || strings.ContainsAny(selected.RequestID, "\r\n") {
		selected.RequestID = "logbatch" + corekit.RandomHex(12)
	}
	selected.RequestID += ".logs." + id
	return selected
}
func newLogRequest(ctx context.Context, method, target string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	span := telemetry.FromContext(ctx)
	req.Header.Set("X-Request-Id", span.RequestID)
	req.Header.Set("traceparent", span.Traceparent())
	return req, nil
}

// otlpRejected reports an OTLP answer whose partial success refused spans:
// the request succeeds, but those records were not kept.
func otlpRejected(body []byte) bool {
	var doc struct {
		PartialSuccess struct {
			RejectedSpans json.RawMessage `json:"rejectedSpans"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return false
	}
	n := strings.Trim(string(doc.PartialSuccess.RejectedSpans), `"`)
	return n != "" && n != "0"
}

// langfuseSpans maps each request to one generation span over OTLP/HTTP
// JSON, the path Langfuse v3 and v4 accept (v4 refuses traces on the legacy
// ingestion API). The trace ID derives from the request ID, so a retried
// batch lands on the same trace; usage, user, session, tags and errors use
// Langfuse's OpenTelemetry attributes.
func langfuseSpans(batch [][]byte) ([]byte, error) {
	str := func(k, v string) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
	}
	num := func(k string, v int64) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"intValue": strconv.FormatInt(v, 10)}}
	}
	spans := []map[string]any{}
	for _, raw := range batch {
		var e struct {
			store.UsageEvent
			ledgerFields
			SpanID string `json:"span_id"`
			Flags  string `json:"trace_flags"`
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		traceID := sha256.Sum256([]byte("trace:" + e.RequestID))
		originTrace := hex.EncodeToString(traceID[:16])
		if telemetry.ValidTraceID(e.TraceID) {
			originTrace = e.TraceID
		}
		spanID := sha256.Sum256([]byte("span:" + e.RequestID))
		user := e.EndUser
		if user == "" {
			user = e.Principal
		}
		attrs := []map[string]any{
			str("langfuse.trace.name", e.Operation),
			str("langfuse.observation.type", "generation"),
			str("langfuse.observation.model.name", e.Model),
			str("gen_ai.request.model", e.Model),
			str("gen_ai.system", e.Provider),
			str("langfuse.user.id", user),
			str("langfuse.trace.metadata.request_id", e.RequestID),
			str("langfuse.trace.metadata.key_id", e.KeyID),
			str("langfuse.trace.metadata.team", e.Team),
			str("langfuse.trace.metadata.provider", e.Provider),
			num("langfuse.trace.metadata.status", int64(e.Status)),
		}
		if e.SessionID != "" {
			attrs = append(attrs, str("langfuse.session.id", e.SessionID))
		}
		if e.InputTokens != nil {
			attrs = append(attrs, num("gen_ai.usage.input_tokens", int64(*e.InputTokens)))
		}
		if e.OutputTokens != nil {
			attrs = append(attrs, num("gen_ai.usage.output_tokens", int64(*e.OutputTokens)))
		}
		if usage := langfuseUsage(e.UsageEvent, e.ledgerFields); usage != "" {
			attrs = append(attrs, str("langfuse.observation.usage_details", usage))
		}
		if e.CostUSD != "" {
			cost := map[string]json.Number{"total": json.Number(e.CostUSD)}
			if e.InputCostUSD != "" && e.OutputCostUSD != "" {
				cost["input"], cost["output"] = json.Number(e.InputCostUSD), json.Number(e.OutputCostUSD)
			}
			raw, err := json.Marshal(cost)
			if err != nil {
				return nil, err
			}
			attrs = append(attrs, str("langfuse.observation.cost_details", string(raw)))
			if e.PriceSource != "" {
				attrs = append(attrs, str("langfuse.observation.metadata.price_source", e.PriceSource))
			}
			if e.CostState != "" {
				attrs = append(attrs, str("langfuse.observation.metadata.cost_state", e.CostState),
					str("langfuse.observation.metadata.cost_basis", strings.Join(e.CostBasis, "\n")))
			}
		}
		if len(e.Tags) > 0 {
			tags := []map[string]any{}
			keys := make([]string, 0, len(e.Tags))
			for k := range e.Tags {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				tags = append(tags, map[string]any{"stringValue": k + ":" + e.Tags[k]})
			}
			attrs = append(attrs, map[string]any{"key": "langfuse.trace.tags", "value": map[string]any{"arrayValue": map[string]any{"values": tags}}})
		}
		status := map[string]any{"code": 1}
		if e.Status >= 400 {
			msg := fmt.Sprintf("HTTP %d", e.Status)
			attrs = append(attrs, str("langfuse.observation.level", "ERROR"), str("langfuse.observation.status_message", msg))
			status = map[string]any{"code": 2, "message": msg}
		}
		start := e.At.UnixNano()
		item := map[string]any{
			"traceId":           originTrace,
			"spanId":            hex.EncodeToString(spanID[:8]),
			"name":              e.Model,
			"kind":              3,
			"startTimeUnixNano": strconv.FormatInt(start, 10),
			"endTimeUnixNano":   strconv.FormatInt(start+int64(e.DurationMS)*int64(time.Millisecond), 10),
			"attributes":        attrs,
			"status":            status,
		}
		parent := telemetry.SpanContext{TraceID: e.TraceID, SpanID: e.SpanID, Flags: e.Flags}
		if _, _, _, ok := telemetry.ParseTraceparent(parent.Traceparent()); ok {
			item["parentSpanId"] = e.SpanID
		}
		spans = append(spans, item)
	}
	return json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": logDestinationResource(func(k, v string) any { return str(k, v) })},
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "m7gtw"}, "spans": spans}},
	}}})
}

// langfuseUsage is a generation's langfuse.observation.usage_details: a
// flat JSON object of fixed keys, each token in one bucket (Langfuse stores
// flat usage as given and adds the buckets into a total). With the
// measured split, input is the prompt without its cache reads and writes,
// which go to cache_read_input_tokens and cache_creation_input_tokens;
// without it, input is the provider's own count and no cache key is sent.
// reasoning_tokens is informational, since some dialects count it inside
// output: total is set so that it is never added twice. Empty when no
// token count is known.
func langfuseUsage(e store.UsageEvent, l ledgerFields) string {
	usage := map[string]int64{}
	switch {
	case l.PromptTokens != nil && l.CacheReadTokens != nil && l.CacheWriteTokens != nil:
		usage["input"] = max(*l.PromptTokens-*l.CacheReadTokens-*l.CacheWriteTokens, 0)
		usage["cache_read_input_tokens"], usage["cache_creation_input_tokens"] = *l.CacheReadTokens, *l.CacheWriteTokens
	case e.InputTokens != nil:
		usage["input"] = *e.InputTokens
	}
	if e.OutputTokens != nil {
		usage["output"] = *e.OutputTokens
	}
	if len(usage) == 0 {
		return ""
	}
	var total int64
	for _, n := range usage {
		total += n
	}
	usage["total"] = total
	if l.ReasoningTokens != nil {
		usage["reasoning_tokens"] = *l.ReasoningTokens
	}
	raw, _ := json.Marshal(usage)
	return string(raw)
}

type logDestinationStatus struct {
	ID          string     `json:"id"`
	Type        string     `json:"type"`
	Target      string     `json:"target"`
	Queued      int64      `json:"queued"`
	Sent        int64      `json:"sent"`
	Batches     int64      `json:"batches"`
	Dropped     int64      `json:"dropped"`
	Failed      int64      `json:"failed_batches"`
	LastFlush   *time.Time `json:"last_flush_at,omitempty"`
	LastObject  string     `json:"last_object,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	// DurablyQueued and Redelivered count records of failed batches handed
	// to the durable log_delivery queue and later delivered by it.
	DurablyQueued int64 `json:"durably_queued"`
	Redelivered   int64 `json:"redelivered"`
	FlushEvery    int   `json:"flush_seconds"`
	MaxBatch      int   `json:"max_batch"`
}

func logURLTarget(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	// Keep RawPath/escaped delimiters intact while dropping every credential
	// and query/fragment component from the display projection only.
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

// target names where records go, without credentials.
func logTarget(d config.LogDestination) string {
	switch d.Type {
	case "s3":
		return "s3://" + d.Bucket + "/" + d.Prefix
	case "gcs":
		return "gs://" + d.Bucket + "/" + d.Prefix
	case "azure_blob":
		if base := logURLTarget(d.AccountURL); base != "" {
			return strings.TrimSuffix(base, "/") + "/" + d.Container + "/" + d.Prefix
		}
		return ""
	case "datadog":
		if d.Site == "" {
			return "datadoghq.com"
		}
		return d.Site
	}
	return logURLTarget(d.Endpoint)
}

func (m *logSinks) status(c *config.Config) []logDestinationStatus {
	set := m.sinksFor(c)
	out := []logDestinationStatus{}
	for _, id := range set.order {
		s := set.sinks[id]
		if s == nil {
			continue
		}
		st := logDestinationStatus{ID: id, Type: s.cfg.Type, Target: logTarget(s.cfg), Queued: s.queued.Load(), Sent: s.sent.Load(), Batches: s.batches.Load(), Dropped: s.dropped.Load(), Failed: s.failed.Load(), DurablyQueued: s.durable.Load(), Redelivered: s.redelivered.Load(), FlushEvery: s.cfg.Flush(), MaxBatch: s.cfg.Batch()}
		s.mu.Lock()
		if !s.lastFlush.IsZero() {
			t := s.lastFlush
			st.LastFlush, st.LastObject = &t, s.lastObject
		}
		if s.lastError != "" {
			t := s.lastErrorAt
			st.LastError, st.LastErrorAt = s.lastError, &t
		}
		s.mu.Unlock()
		out = append(out, st)
	}
	return out
}

func (s *Server) logDestinationsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["log_destinations"] {
		problem(w, 404, "feature_disabled", "Log destinations are disabled")
		return false
	}
	return true
}

func (s *Server) listLogDestinations(w http.ResponseWriter, r *http.Request) {
	if !s.logDestinationsReady(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteJSON(w, 200, map[string]any{"data": s.logs.status(s.current(r)), "dropped_during_reconfiguration": s.logs.droppedDuringReconfiguration.Load(), "record": "request metadata only: no prompt, answer or credential"})
}

// testLogDestination queues one synthetic record and flushes it now, so an
// operator sees the object or the error at once.
func (s *Server) testLogDestination(w http.ResponseWriter, r *http.Request) {
	if !s.logDestinationsReady(w, r, true) {
		return
	}
	c := s.current(r)
	in, out := int64(1), int64(1)
	session, _ := s.readSession(r)
	record, _ := json.Marshal(logRecord(store.UsageEvent{At: time.Now().UTC(), RequestID: requestIDOf(r) + ".logtest", TraceID: telemetry.FromContext(r.Context()).TraceID, Principal: "console-log-test:" + corekit.ConsoleActor(session), KeyID: "console-log-test", Operation: "log_destination_test", Model: "none", Provider: "none", Status: 200, InputTokens: &in, OutputTokens: &out}, ledgerFields{}, telemetry.FromContext(r.Context())))
	var sink *logSink
	for {
		sink = s.logs.sinksFor(c).sinks[r.PathValue("id")]
		if sink == nil {
			problem(w, 404, "not_found", "Log destination not found")
			return
		}
		queued, open := sink.enqueue(record)
		if !open {
			continue // a reload replaced it just now: test the new sink
		}
		if !queued {
			// gateway:problem-policy bounded destination test queue intentionally refuses work
			problem(w, 503, "queue_full", "The destination queue is full")
			return
		}
		break
	}
	// timeout-policy:outbound the test flush to the destination, retries included
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	err := sink.flushNow(ctx)
	st := s.logs.status(c)
	var mine logDestinationStatus
	for _, x := range st {
		if x.ID == sink.cfg.ID {
			mine = x
		}
	}
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		corekit.WriteJSON(w, 502, map[string]any{"ok": false, "error": logErrorClass(err), "destination": mine})
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"ok": true, "destination": mine})
}

// logDestinationResource is the gateway's resource identity (service.name,
// service.version, deployment.environment.name) as OTLP attributes.
func logDestinationResource(str func(string, string) any) []any {
	pairs := telemetry.ResourcePairs()
	out := make([]any, len(pairs))
	for i, p := range pairs {
		out[i] = str(p[0], p[1])
	}
	return out
}
