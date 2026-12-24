package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// A realtime session after the upgrade: two loops relay the two directions
// message by message, and a supervisor watches the session ceiling, the
// drain, the lease and the end of either side.

const (
	realtimeDefaultLeaseTTL = 30 * time.Second
	realtimeDefaultPoll     = 250 * time.Millisecond
	// realtimeDefaultGrace is how long a session that must close (ceiling,
	// drain) waits for a response in flight to finish, so its usage is
	// known instead of indeterminate. No new response is admitted meanwhile.
	realtimeDefaultGrace = 5 * time.Second
	// realtimeCloseWait bounds the close frames written to each side.
	realtimeCloseWait = time.Second
)

// realtimeRegistry is the realtime state of one Server: the sessions alive
// on this replica, and the session timings (tests shorten them).
type realtimeRegistry struct {
	active   atomic.Int64
	leaseTTL time.Duration
	poll     time.Duration
	grace    time.Duration
	// capWait bounds how long client events wait for the provider's
	// session.created under a request ceiling.
	capWait time.Duration
	// storeLess counts sessions per key for an in-process test server built
	// without a store; nil in the binary, which always has PostgreSQL.
	storeLess storeLessRealtimeLeases
}

// storeLessRealtimeLeases is the per-process session limit of an in-process
// server without a store. Only tests provide one (realtime_leases_test.go sets
// newStoreLessRealtimeLeases); production leases live in PostgreSQL.
type storeLessRealtimeLeases interface {
	acquire(keyID string, limit int) (release func(), ok bool)
}

var newStoreLessRealtimeLeases func() storeLessRealtimeLeases

func (r *realtimeRegistry) lease() time.Duration {
	if r.leaseTTL > 0 {
		return r.leaseTTL
	}
	return realtimeDefaultLeaseTTL
}

func (r *realtimeRegistry) pollInterval() time.Duration {
	if r.poll > 0 {
		return r.poll
	}
	return realtimeDefaultPoll
}

func (r *realtimeRegistry) ceilingWait() time.Duration {
	if r.capWait > 0 {
		return r.capWait
	}
	return realtimeCeilingWait
}

func (r *realtimeRegistry) graceWindow() time.Duration {
	if r.grace > 0 {
		return r.grace
	}
	return realtimeDefaultGrace
}

// WaitRealtimeSessions waits, bounded by ctx, for the realtime sessions of
// this replica to close after a drain began. http.Server.Shutdown does not
// wait for hijacked connections, so without this the process could exit
// (closing the database) before the sessions settle their responses.
func (s *Server) WaitRealtimeSessions(ctx context.Context) {
	for s.realtimeState.active.Load() > 0 {
		select {
		case <-ctx.Done():
			s.log.WarnContext(ctx, "realtime_sessions_not_drained", "sessions", s.realtimeState.active.Load())
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// rtEnd is why a session ended; status is the status recorded for its
// responses left in flight.
type rtEnd struct {
	reason  string
	status  int
	fail    bool   // fail closed: the client gets an error event and 1011
	message string // the error event's message
}

type rtSession struct {
	s         *Server
	r         *http.Request // the upgrade; its context carries the IDs
	cfg       *config.Config
	key       *config.Key
	usage     *usageState
	id        string
	quotaBase store.QuotaAdmission
	ceiling   time.Duration
	started   time.Time

	clientConn   net.Conn
	upstream     io.ReadWriteCloser
	fromClient   *wsReader
	fromProvider *wsReader
	toClient     *wsWriter
	toProvider   *wsWriter

	stopOnce sync.Once
	// clientClosing: the client sent a close frame, so the provider's close
	// that follows is the client's doing.
	clientClosing atomic.Bool

	mu         sync.Mutex
	enforced   bool // a per-response limit applies: an unreadable stream closes the session
	closing    bool
	closeEnd   rtEnd
	graceUntil time.Time
	end        *rtEnd
	// meteringBroken: the provider side is no longer parsed (only when no
	// limit applied at the time); responses are no longer observed.
	meteringBroken bool
	seq            int
	pending        []*rtResponse          // admitted on response.create, not yet created
	active         map[string]*rtResponse // created, not yet done, by response ID
	// Accounting parameters: the last response's usage, the cumulative
	// new-input estimate, and the session's output and audio settings.
	prevInput, prevOutput int64
	newInput, doneMark    int64
	estimatedTextInput    int64
	maxOutput             *int64
	audioBytesPerSecond   int64
	responses             int
	inputTotal            int64
	outputTotal           int64

	// Request ceilings (realtime_ceilings.go): capped is the
	// caller's output or effort ceiling, nil when none applies; capReady
	// closes once the session the provider opened is configured; done
	// closes when the session stops. capBeta, capConfirmed and clientLimit
	// are under mu.
	capped       *requestCeiling
	capFill      int
	capOnce      sync.Once
	capReady     chan struct{}
	done         chan struct{}
	capBeta      bool
	capConfirmed bool
	clientLimit  int
}

func (rs *rtSession) isEnforced() bool {
	if rs.capped != nil {
		// A session under a request ceiling is capped event by event; what
		// the gateway cannot read it cannot cap.
		return true
	}
	rs.mu.Lock()
	enforced := rs.enforced
	rs.mu.Unlock()
	if enforced {
		return true
	}
	// A newly activated model window also protects unreadable/automatic WS
	// events in a session opened before that policy was published.
	if rs.s == nil || rs.key == nil || rs.usage == nil {
		return false
	}
	if c := rs.s.config.Load(); c != nil && len(modelRatePolicies(c, rs.key, rs.usage.model)) > 0 {
		rs.setEnforced()
		return true
	}
	return false
}

// busy reports a response of the session admitted or running: a
// response.create then goes to the provider without a second admission.
func (rs *rtSession) busy() bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return len(rs.pending)+len(rs.active) > 0 && !rs.meteringBroken
}

func (rs *rtSession) inflight() int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	n := len(rs.pending)
	for _, r := range rs.active {
		if !r.refused {
			n++
		}
	}
	return n
}

// run relays the session until it ends, then settles what is in flight.
func (rs *rtSession) run() {
	ends := make(chan rtEnd, 2)
	go rs.loop(ends, "client", rs.clientLoop)
	go rs.loop(ends, "provider", rs.providerLoop)
	reg := &rs.s.realtimeState
	ticker := time.NewTicker(reg.pollInterval())
	defer ticker.Stop()
	ceiling := time.NewTimer(rs.ceiling)
	defer ceiling.Stop()
	heartbeat := time.NewTicker(reg.lease() / 3)
	defer heartbeat.Stop()
	var graceUntil time.Time
	var first rtEnd
	// The emergency stop cancels every request in flight. The upgrade's own
	// context also ends when net/http sees the client's connection go, which
	// is the client leaving, not a stop.
	stopped, gone := rs.s.panicContext().Done(), rs.r.Context().Done()
wait:
	for {
		select {
		case first = <-ends:
			break wait
		case <-stopped:
			stopped, gone = nil, nil
			rs.stop(rtEnd{reason: "stopped", status: 503}, 1001, "Gateway stopped the session")
		case <-gone:
			gone = nil
			if rs.s.panicContext().Err() != nil {
				stopped = nil
				rs.stop(rtEnd{reason: "stopped", status: 503}, 1001, "Gateway stopped the session")
			} else {
				rs.stop(rtEnd{reason: "client_closed", status: corekit.StatusClientClosedRequest}, 1001, "")
			}
		case <-ceiling.C:
			graceUntil = rs.beginClosing(rtEnd{reason: "session_ceiling", status: 504})
		case <-ticker.C:
			if rs.s.draining.Load() {
				graceUntil = rs.beginClosing(rtEnd{reason: "draining", status: 503})
			}
			rs.mu.Lock()
			closing, end := rs.closing, rs.closeEnd
			rs.mu.Unlock()
			if closing && (rs.inflight() == 0 || time.Now().After(graceUntil)) {
				message := "Session reached its maximum duration"
				if end.reason == "draining" {
					message = "Gateway is draining; reconnect"
				}
				rs.stop(end, 1001, message)
			}
		case <-heartbeat.C:
			rs.renewLease()
		}
	}
	if first.reason == "provider_closed" && rs.clientClosing.Load() {
		// The provider closed because the client asked it to.
		first = rtEnd{reason: "client_closed", status: corekit.StatusClientClosedRequest}
	}
	if first.fail {
		rs.stop(first, 1011, first.message)
	} else {
		rs.stop(first, 1001, "")
	}
	<-ends
	rs.mu.Lock()
	end := *rs.end
	rs.mu.Unlock()
	rs.finishInflight(end)
}

// loop runs one direction and reports how it ended; a panic ends the
// session instead of the process.
func (rs *rtSession) loop(ends chan<- rtEnd, side string, f func() rtEnd) {
	defer func() {
		if p := recover(); p != nil {
			rs.s.log.ErrorContext(rs.r.Context(), "panic in request", "realtime_session_id", rs.id, "side", side, "error", fmt.Sprint(p), "stack", corekit.PanicStack())
			ends <- rtEnd{reason: "internal_error", status: 500, fail: true, message: "Gateway error; the session was closed"}
		}
	}()
	ends <- f()
}

// beginClosing stops admitting responses and gives those in flight a
// grace window to finish. The first reason wins.
func (rs *rtSession) beginClosing(end rtEnd) time.Time {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if !rs.closing {
		rs.closing, rs.closeEnd = true, end
		rs.graceUntil = time.Now().Add(rs.s.realtimeState.graceWindow())
	}
	return rs.graceUntil
}

// stop ends the session once: an error event when it fails closed, a close
// frame to each side (bounded in time), then both connections close, which
// ends both loops.
func (rs *rtSession) stop(end rtEnd, code uint16, message string) {
	rs.stopOnce.Do(func() {
		if rs.done != nil {
			close(rs.done)
		}
		rs.mu.Lock()
		if rs.end == nil {
			rs.end = &end
		}
		rs.mu.Unlock()
		if end.reason == "provider_closed" && message == "" {
			code, message = 1011, "Provider closed the connection"
		}
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			if end.fail {
				rs.clientError(&rtRefusal{code: "session_unmetered", message: message, server: true}, "")
			}
			_ = rs.toClient.inject(wsOpClose, wsClosePayload(code, message))
			_ = rs.toProvider.inject(wsOpClose, wsClosePayload(1001, ""))
		}()
		select {
		case <-sent:
		// timeout-policy:outbound the close frames written to the client and to the provider
		case <-time.After(realtimeCloseWait):
		}
		_ = rs.clientConn.Close()
		_ = rs.upstream.Close()
		rs.s.log.InfoContext(rs.r.Context(), "realtime_session_closing", "realtime_session_id", rs.id, "reason", end.reason, "close_code", code)
	})
}

// finishInflight settles what the session leaves in flight. A response the
// provider started has an unknown outcome: its reservation stays held and
// its receipt becomes indeterminate, as for an HTTP request cut mid-answer.
func (rs *rtSession) finishInflight(end rtEnd) {
	rs.mu.Lock()
	left := append([]*rtResponse{}, rs.pending...)
	for _, r := range rs.active {
		left = append(left, r)
	}
	rs.pending, rs.active = nil, map[string]*rtResponse{}
	responses, in, out := rs.responses, rs.inputTotal, rs.outputTotal
	rs.mu.Unlock()
	for _, r := range left {
		status := end.status
		if r.refused {
			status = r.refusedStatus
		}
		rs.settle(r, rtOutcome{status: status, released: !r.sent, reason: end.reason})
	}
	rs.s.log.InfoContext(rs.r.Context(), "realtime_session_ended", "realtime_session_id", rs.id, "reason", end.reason, "duration_ms", time.Since(rs.started).Milliseconds(), "responses", responses, "input_tokens", in, "output_tokens", out, "indeterminate", len(left))
}

// clientLoop relays client messages to the provider.
func (rs *rtSession) clientLoop() rtEnd {
	for {
		m, err := rs.fromClient.next()
		if err != nil {
			if errors.Is(err, errWSProtocol) || errors.Is(err, errWSTooLarge) {
				return rs.unreadable("client", err)
			}
			return rtEnd{reason: "client_closed", status: corekit.StatusClientClosedRequest}
		}
		if m.opcode == wsOpClose {
			rs.clientClosing.Store(true)
			err = rs.toProvider.close(m.raw)
		} else if m.control() || (m.opcode == wsOpBinary && rs.capped == nil) {
			err = rs.toProvider.write(m.raw)
		} else {
			err = rs.onClientMessage(m)
		}
		if err != nil {
			return rtEnd{reason: "provider_closed", status: 502}
		}
	}
}

// providerLoop relays provider messages to the client.
func (rs *rtSession) providerLoop() rtEnd {
	for {
		m, err := rs.fromProvider.next()
		if err != nil {
			if errors.Is(err, errWSProtocol) || errors.Is(err, errWSTooLarge) {
				return rs.unreadable("provider", err)
			}
			return rtEnd{reason: "provider_closed", status: 502}
		}
		rs.mu.Lock()
		broken := rs.meteringBroken
		rs.mu.Unlock()
		if m.opcode == wsOpClose {
			if rs.toClient.close(m.raw) != nil {
				return rtEnd{reason: "client_closed", status: corekit.StatusClientClosedRequest}
			}
			continue
		}
		if m.opcode != wsOpText || broken {
			if rs.toClient.write(m.raw) != nil {
				return rtEnd{reason: "client_closed", status: corekit.StatusClientClosedRequest}
			}
			continue
		}
		if end := rs.onProviderMessage(m); end != nil {
			return *end
		}
	}
}

// unreadable handles a direction the reader cannot follow. With a limit in
// force the session closes (1011): it could no longer be metered. Without
// one the direction is relayed untouched from here on, as before metering
// existed, and the provider side stops being metered.
func (rs *rtSession) unreadable(side string, err error) rtEnd {
	cause := "unreadable frames"
	if errors.Is(err, errWSTooLarge) {
		cause = "message above the size limit"
	}
	status := 400
	if side == "provider" {
		status = 502
	}
	if rs.isEnforced() {
		rs.s.log.WarnContext(rs.r.Context(), "realtime_metering_failed", "realtime_session_id", rs.id, "side", side, "reason", cause, "error", err)
		return rtEnd{reason: side + "_protocol", status: status, fail: true, message: "The gateway could not read the " + side + "'s frames (" + cause + "); the session was closed to keep it metered"}
	}
	rs.s.log.WarnContext(rs.r.Context(), "realtime_metering_stopped", "realtime_session_id", rs.id, "side", side, "provider", rs.usage.provider, "reason", cause)
	from, to, gone := rs.fromClient, rs.toProvider, rtEnd{reason: "client_closed", status: corekit.StatusClientClosedRequest}
	other := rtEnd{reason: "provider_closed", status: 502}
	if side == "provider" {
		rs.mu.Lock()
		rs.meteringBroken = true
		rs.mu.Unlock()
		from, to = rs.fromProvider, rs.toClient
		gone, other = other, gone
	}
	if to.write(from.unforwarded()) != nil {
		return other
	}
	if to.copyFrom(from.r) {
		return other
	}
	return gone
}

type rtClientEvent struct {
	Type     string          `json:"type"`
	EventID  string          `json:"event_id"`
	Audio    string          `json:"audio"`
	Item     json.RawMessage `json:"item"`
	Session  json.RawMessage `json:"session"`
	Response json.RawMessage `json:"response"`
}

// onClientMessage reads one client text message and forwards it, or drops
// it with an error event to the client.
func (rs *rtSession) onClientMessage(m wsMessage) error {
	rs.awaitCeiling()
	var e rtClientEvent
	if json.Unmarshal(m.payload, &e) != nil {
		if rs.isEnforced() {
			// The provider would refuse it anyway; what the gateway cannot
			// read it does not let through while a limit applies.
			rs.clientError(&rtRefusal{code: "invalid_event", message: "The gateway could not read this event as JSON; it was not sent"}, "")
			return nil
		}
		return rs.toProvider.write(m.raw)
	}
	if rs.capped != nil && (e.Type == "session.update" || e.Type == "response.create") {
		if payload, member := rs.capClientEvent(m.payload, e.Type); payload != nil {
			// The capped event replaces the client's, masked as a client
			// frame is.
			m.payload, m.raw = payload, wsEncode(wsOpText, payload, true)
			if e.Type == "session.update" {
				e.Session = member
			} else {
				e.Response = member
			}
		}
	}
	switch e.Type {
	case "session.update":
		rs.applySession(e.Session, false)
		rs.addText(len(e.Session))
		rs.addValuationText(e.Session)
	case "input_audio_buffer.append":
		rs.addAudio(len(e.Audio))
	case "conversation.item.create":
		rs.addItem(e.Item)
	case "response.create":
		return rs.onResponseCreate(m, e)
	}
	return rs.toProvider.write(m.raw)
}

// onResponseCreate admits a response before the client's request reaches
// the provider. A refused request is dropped, the client gets an error
// event, and the session stays open.
func (rs *rtSession) onResponseCreate(m wsMessage, e rtClientEvent) error {
	// Each response is new inference: while charged usage records of
	// earlier requests wait for the database, it is refused like a new
	// request (refuseForUsageBacklog), and the session stays open.
	if rs.s.usageBacklogFull() {
		rs.clientError(&rtRefusal{code: "storage_unavailable", message: "Usage records of earlier requests are waiting for the database; the response was not sent", server: true}, e.EventID)
		return nil
	}
	var fields rtSessionFields
	_ = json.Unmarshal(e.Response, &fields)
	override, set := fields.outputLimit()
	rs.addText(len(e.Response))
	rs.addValuationText(e.Response)
	if rs.busy() {
		if refusal := rs.featurePlanRefusal(rs.r.Context(), rs.s.config.Load()); refusal != nil {
			rs.clientError(refusal, e.EventID)
			return nil
		}
		// The provider runs one response at a time and answers a second
		// response.create with an error; reserving would hold budget for a
		// response that never starts. If the provider does start one,
		// response.created admits it then, so it is never unmetered.
		return rs.toProvider.write(m.raw)
	}
	resp, refusal := rs.admit(override, set, e.EventID)
	if refusal != nil {
		rs.clientError(refusal, e.EventID)
		return nil
	}
	resp.sent = true
	rs.mu.Lock()
	rs.pending = append(rs.pending, resp)
	rs.mu.Unlock()
	// A failed write leaves the response pending: it may have reached the
	// provider, so at the end of the session it is held, not released.
	return rs.toProvider.write(m.raw)
}

type rtServerEvent struct {
	Type       string          `json:"type"`
	ResponseID string          `json:"response_id"`
	Delta      string          `json:"delta"`
	Session    json.RawMessage `json:"session"`
	Response   *struct {
		ID     string          `json:"id"`
		Status string          `json:"status"`
		Usage  json.RawMessage `json:"usage"`
	} `json:"response"`
	Error *struct {
		EventID string `json:"event_id"`
	} `json:"error"`
}

// onProviderMessage reads one provider text message, forwards it, and
// accounts for it.
func (rs *rtSession) onProviderMessage(m wsMessage) *rtEnd {
	clientGone := &rtEnd{reason: "client_closed", status: corekit.StatusClientClosedRequest}
	var e rtServerEvent
	if json.Unmarshal(m.payload, &e) != nil {
		if rs.isEnforced() {
			rs.s.log.WarnContext(rs.r.Context(), "realtime_metering_failed", "realtime_session_id", rs.id, "side", "provider", "reason", "malformed event")
			return &rtEnd{reason: "provider_protocol", status: 502, fail: true, message: "The provider sent an event the gateway could not read; the session was closed to keep it metered"}
		}
		rs.mu.Lock()
		rs.meteringBroken = true
		rs.mu.Unlock()
		rs.s.log.WarnContext(rs.r.Context(), "realtime_metering_stopped", "realtime_session_id", rs.id, "side", "provider", "provider", rs.usage.provider, "reason", "malformed event")
		if rs.toClient.write(m.raw) != nil {
			return clientGone
		}
		return nil
	}
	id := ""
	if e.Response != nil {
		id = e.Response.ID
	}
	frame := m.raw
	switch e.Type {
	case "response.output_text.delta", "response.text.delta", "response.output_audio_transcript.delta", "response.audio_transcript.delta":
		rs.mu.Lock()
		if resp := rs.active[e.ResponseID]; resp != nil && resp.valuation != nil {
			text := &resp.valuation.outputText
			*text = append(*text, e.Delta[:min(len(e.Delta), valuationTextLimit-len(*text))]...)
		}
		rs.mu.Unlock()
	case "session.created", "session.updated":
		if e.Type == "session.created" {
			rs.configureSession(e.Session)
			frame = rs.correlatedProviderFrame(m.payload)
		}
		rs.applySession(e.Session, true)
	case "response.created":
		refusal := rs.onResponseCreated(id)
		if rs.toClient.write(m.raw) != nil {
			return clientGone
		}
		if refusal != nil {
			// The provider started this response on its own (server VAD,
			// or a request the gateway let through while another was in
			// flight): cancel it and tell the client why.
			payload, _ := json.Marshal(map[string]string{"type": "response.cancel", "event_id": "evt_gw_" + corekit.RandomHex(8), "response_id": id})
			_ = rs.toProvider.text(payload)
			rs.clientError(refusal, "")
		}
		return nil
	case "response.done":
		// The response leaves the session before the client reads its
		// response.done: a client that answers it at once with the next
		// response.create must find the session idle, so that request is
		// admitted (or refused) before it reaches the provider, not
		// forwarded unadmitted as a second request while one is in flight.
		// The settlement's database steps come after the relay.
		settle := rs.onResponseDone(id, e)
		gone := rs.toClient.write(rs.correlatedProviderFrame(m.payload)) != nil
		settle()
		if gone {
			return clientGone
		}
		return nil
	case "error":
		if e.Error != nil {
			rs.onProviderError(e.Error.EventID)
		}
	}
	if rs.toClient.write(frame) != nil {
		return clientGone
	}
	return nil
}

// correlatedProviderFrame adds the same IDs used by the upgrade and by
// rtSession.event. The caller has already decoded a JSON object with a type.
func (rs *rtSession) correlatedProviderFrame(payload []byte) []byte {
	const requestField = "gateway_request_id"
	const traceField = "gateway_trace_id"
	const requestMember = `,"` + requestField + `":`
	const traceMember = `,"` + traceField + `":`
	end := len(bytes.TrimRight(payload, " \t\r\n")) - 1
	span := telemetry.FromContext(rs.r.Context())
	out := make([]byte, 0, len(payload)+len(requestMember)+len(traceMember)+len(span.RequestID)+len(span.TraceID)+4)
	// These top-level names belong to the gateway. Scan for collisions only
	// if the payload can contain them, including JSON-escaped member names.
	if bytes.Contains(payload, []byte(`"gateway_`)) || bytes.IndexByte(payload, '\\') >= 0 {
		start := skipJSONSpace(payload, 0) + 1
		out = append(out, payload[:start]...)
		for _, member := range jsonObjectMembers(payload) {
			if member.name == requestField || member.name == traceField {
				continue
			}
			if len(out) > start {
				out = append(out, ',')
			}
			out = append(out, payload[member.start:member.end]...)
		}
	} else {
		out = append(out, payload[:end]...)
	}
	out = append(out, requestMember...)
	out = appendJSONString(out, span.RequestID)
	out = append(out, traceMember...)
	out = appendJSONString(out, span.TraceID)
	out = append(out, payload[end:]...)
	return wsEncode(wsOpText, out, false)
}

// onResponseCreated binds a started response to the admission that asked
// for it, or admits it now when nothing did.
func (rs *rtSession) onResponseCreated(id string) *rtRefusal {
	rs.mu.Lock()
	if _, seen := rs.active[id]; seen {
		rs.mu.Unlock()
		return nil
	}
	if len(rs.pending) > 0 {
		resp := rs.pending[0]
		rs.pending = rs.pending[1:]
		resp.id = id
		rs.active[id] = resp
		rs.mu.Unlock()
		return nil
	}
	rs.mu.Unlock()
	resp, refusal := rs.admit(nil, false, "")
	if refusal != nil {
		status := 429
		if refusal.server {
			status = 503
		} else if refusal.code == "quota_profile_unsupported" || refusal.code == quotaRequestExceedsLimit {
			status = 422
		}
		resp = &rtResponse{started: time.Now(), internalID: corekit.RandomHex(16), refused: true, refusedStatus: status}
	}
	resp.id, resp.sent = id, true
	rs.mu.Lock()
	if resp.refused {
		rs.seq++
		resp.seq = rs.seq
	}
	rs.active[id] = resp
	rs.mu.Unlock()
	return refusal
}

// onResponseDone ends a finished response and returns its settlement with
// the provider's usage; cancelled, failed and incomplete responses carry
// usage too.
func (rs *rtSession) onResponseDone(id string, e rtServerEvent) (settle func()) {
	rs.mu.Lock()
	resp, ok := rs.active[id]
	delete(rs.active, id)
	var rate *config.QuotaRate
	if ok && resp.reservation != nil {
		rate = resp.reservation.Rate
	}
	var usage *rtUsage
	valid, providerStatus := false, ""
	if e.Response != nil {
		usage, valid = parseRealtimeUsage(e.Response.Usage, rate)
		providerStatus = e.Response.Status
	}
	if valid {
		rs.prevInput, rs.prevOutput = usage.input, usage.output
		rs.responses++
		rs.inputTotal += usage.input
		rs.outputTotal += usage.output
		if ok && resp.mark > rs.doneMark {
			rs.doneMark = resp.mark
		}
	}
	rs.mu.Unlock()
	if !ok {
		// Every response.created is tracked, so this is a response the
		// gateway never saw start: record its usage, nothing to settle.
		if !valid {
			return func() {}
		}
		resp = &rtResponse{id: id, started: time.Now(), internalID: corekit.RandomHex(16), sent: true, refused: true, refusedStatus: responseStatus(providerStatus)}
	}
	status := responseStatus(providerStatus)
	if resp.refused {
		status = resp.refusedStatus
	}
	if !valid {
		usage = nil
	}
	return func() { rs.settle(resp, rtOutcome{status: status, usage: usage, ended: true, reason: "response_done"}) }
}

// onProviderError releases an admitted response the provider refused
// before starting it. The provider names the client event that caused an
// error only when the client set event_id; without it the admission stays
// pending and is used by the next response the provider starts.
func (rs *rtSession) onProviderError(eventID string) {
	if eventID == "" {
		return
	}
	rs.mu.Lock()
	var found *rtResponse
	for i, r := range rs.pending {
		if r.eventID == eventID {
			found = r
			rs.pending = append(rs.pending[:i:i], rs.pending[i+1:]...)
			break
		}
	}
	rs.mu.Unlock()
	if found != nil {
		rs.settle(found, rtOutcome{status: 400, ended: true, released: true, reason: "provider_refused"})
	}
}

// clientError sends the client an error event in the provider's format.
func (rs *rtSession) clientError(r *rtRefusal, clientEventID string) {
	kind := "invalid_request_error"
	if r.server {
		kind = "server_error"
	}
	body := map[string]any{"type": kind, "code": r.code, "message": r.message, "param": nil, "event_id": nil}
	if clientEventID != "" {
		body["event_id"] = clientEventID
	}
	if r.retryAfter > 0 {
		body["retry_after"] = r.retryAfter
	}
	payload, _ := json.Marshal(map[string]any{"type": "error", "event_id": "evt_gw_" + corekit.RandomHex(8), "error": body})
	_ = rs.toClient.text(payload)
	rs.s.log.InfoContext(rs.r.Context(), "realtime_response_refused", "realtime_session_id", rs.id, "code", r.code)
}

// renewLease keeps this session's slot; a lease pruned while the database
// was unreachable is taken back without the limit check.
func (rs *rtSession) renewLease() {
	if rs.s.store == nil {
		return
	}
	ttl := rs.s.realtimeState.lease()
	// timeout-policy:fixed the renewal runs in the session loop and is capped short on purpose (realtimeLeaseWriteTimeout); a missed renewal is retried at the next one
	ctx, cancel := context.WithTimeout(context.Background(), realtimeLeaseWriteTimeout)
	defer cancel()
	ok, err := rs.s.store.RenewRealtimeLease(ctx, rs.id, ttl)
	if err == nil && !ok {
		err = rs.s.store.RestoreRealtimeLease(ctx, rs.id, rs.usage.keyID, rs.s.breakers.instanceID, ttl)
	}
	if err != nil {
		rs.s.log.WarnContext(rs.r.Context(), "realtime_lease_renew_failed", "realtime_session_id", rs.id, "error", err)
	}
}
