package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/store"
)

// The relay without quota: frames go through whole and intact, fragments
// and interleaved control frames included; what the gateway cannot read
// stops metering but not the session, as before metering existed.

func TestRealtimeRelaysFragmentedMessagesAndInterleavedPings(t *testing.T) {
	provider := newRTProvider(t)
	_, addr := rtTestServer(t, provider)
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	msg := []byte(`{"type":"response.create","event_id":"frag"}`)
	client.sendRaw(append(append(wsFrame(false, wsOpText, msg[:10], true), wsFrame(true, wsOpPing, []byte("p1"), true)...), append(wsFrame(false, wsOpContinuation, msg[10:30], true), wsFrame(true, wsOpContinuation, msg[30:], true)...)...))
	if ping := upstream.next(); ping["_opcode"] != int(wsOpPing) || ping["_payload"] != "p1" {
		t.Fatal(ping)
	}
	if e := upstream.expect("response.create"); e["event_id"] != "frag" {
		t.Fatal(e)
	}
	done, _ := json.Marshal(rtDone("r1", "completed", rtUsageBlock(1, 2, 0, 3, 4)))
	upstream.sendRaw(append(append(wsFrame(false, wsOpText, done[:15]), wsFrame(true, wsOpPong, []byte("p2"))...), wsFrame(true, wsOpContinuation, done[15:])...))
	if pong := client.next(); pong["_opcode"] != int(wsOpPong) {
		t.Fatal(pong)
	}
	client.expect("response.done")
	client.sendRaw(wsFrame(true, wsOpBinary, []byte{1, 2, 3}, true))
	if b := upstream.next(); b["_opcode"] != int(wsOpBinary) || b["_payload"] != "\x01\x02\x03" {
		t.Fatal(b)
	}
	// A close from the client reaches the provider, whose close comes back.
	client.sendRaw(wsEncode(wsOpClose, wsClosePayload(1000, "bye"), true))
	if c := upstream.next(); c["_code"] != 1000 {
		t.Fatal(c)
	}
	upstream.sendRaw(wsEncode(wsOpClose, wsClosePayload(1000, ""), false))
	if c := client.next(); c["_code"] != 1000 {
		t.Fatal(c)
	}
}

// Without a limit, unreadable frames switch the direction to an untouched
// byte relay: the peer receives exactly what was sent, and the session goes
// on.
func TestRealtimeUnreadableStreamWithoutQuotaPassesThrough(t *testing.T) {
	compressed := wsFrame(true, wsOpText, []byte(`{"type":"x"}`), true)
	compressed[0] |= 0x40
	t.Run("client frame outside the profile", func(t *testing.T) {
		provider := newRTProvider(t)
		logs := &lockedBuffer{}
		_, addr := rtTestServer(t, provider, func(s *Server) { s.log = slog.New(slog.NewJSONHandler(logs, nil)) })
		client, upstream, _ := rtConnect(t, addr, provider)
		client.sendRaw(compressed)
		upstream.ended()
		if !errors.Is(upstream.err, errWSProtocol) {
			t.Fatal("the frame did not reach the provider intact", upstream.err)
		}
		if !strings.Contains(logs.text(), "realtime_metering_stopped") {
			t.Fatal("metering stop not logged")
		}
	})
	t.Run("oversize client message", func(t *testing.T) {
		provider := newRTProvider(t)
		_, addr := rtTestServer(t, provider)
		client, upstream, _ := rtConnect(t, addr, provider)
		big := bytes.Repeat([]byte("a"), realtimeMaxMessage+1)
		client.sendRaw(wsEncode(wsOpText, big, true))
		if e := upstream.next(); e["_text"] != string(big) {
			t.Fatal("oversize message not relayed intact")
		}
		client.send(map[string]any{"type": "input_audio_buffer.commit"})
		upstream.expect("input_audio_buffer.commit")
	})
	t.Run("malformed JSON both ways", func(t *testing.T) {
		provider := newRTProvider(t)
		_, addr := rtTestServer(t, provider)
		client, upstream, _ := rtConnect(t, addr, provider)
		client.sendRaw(wsEncode(wsOpText, []byte(`{"type":`), true))
		if e := upstream.next(); e["_text"] != `{"type":` {
			t.Fatal(e)
		}
		upstream.sendRaw(wsEncode(wsOpText, []byte(`not json`), false))
		if e := client.next(); e["_text"] != "not json" {
			t.Fatal(e)
		}
		upstream.send(rtCreated("r1"))
		client.expect("response.created")
	})
}

// Draining closes an idle session at once with 1001, and the drain wait
// returns when it is gone.
func TestRealtimeDrainClosesIdleSession(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	client, upstream, _ := rtConnect(t, addr, provider)
	s.BeginDrain()
	if c := client.next(); c["_code"] != 1001 {
		t.Fatal(c)
	}
	if c := upstream.next(); c["_code"] != 1001 {
		t.Fatal(c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), rtWait)
	defer cancel()
	s.WaitRealtimeSessions(ctx)
	if s.realtimeState.active.Load() != 0 {
		t.Fatal("session still active")
	}
	// A bounded wait gives up instead of hanging.
	s.realtimeState.active.Add(1)
	short, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	s.WaitRealtimeSessions(short)
	s.realtimeState.active.Add(-1)
}

// Without PostgreSQL the per-key session limit still holds on the replica.
func TestRealtimeSessionLimitWithoutDatabase(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Realtime.KeySessionLimits = map[string]int{"test": 1} })
	client, _, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	if status, header := rtDial(t, addr); !strings.Contains(status, "429") || header.Get("Retry-After") == "" {
		t.Fatal(status)
	}
	client.conn.Close()
	rtSessionsDone(t, s)
	rtEventually(t, "slot freed", func() bool {
		leases := s.realtimeState.storeLess.(*processLeases)
		leases.mu.Lock()
		defer leases.mu.Unlock()
		return len(leases.count) == 0
	})
	if client, _, status = rtConnect(t, addr, provider); client == nil {
		t.Fatal(status)
	}
}

// The emergency stop closes a session at once (1001), without waiting for
// the response in flight.
func TestRealtimeEmergencyStopClosesSession(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	s.realtimeState.grace = time.Minute
	client, upstream, _ := rtConnect(t, addr, provider)
	upstream.send(rtCreated("r1"))
	client.expect("response.created")
	s.applyPanic(store.PanicState{Engaged: true, Reason: "test"})
	defer s.applyPanic(store.PanicState{})
	if c := client.next(); c["_code"] != 1001 || !strings.Contains(c["_reason"].(string), "stopped") {
		t.Fatal(c)
	}
	rtSessionsDone(t, s)
}

// The session ceiling, without a database: a response in flight gets the
// grace window, then the session closes with 1001.
func TestRealtimeSessionCeilingWithoutDatabase(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Realtime.MaxSession = "200ms" })
	s.realtimeState.grace = 50 * time.Millisecond
	client, upstream, _ := rtConnect(t, addr, provider)
	upstream.send(rtCreated("r1")) // in flight: closes after the grace
	client.expect("response.created")
	if c := client.next(); c["_code"] != 1001 {
		t.Fatal(c)
	}
	rtSessionsDone(t, s)
}

// A session the provider closes passes the provider's own close code
// and reason to the client, whatever the code (an application code in the
// 4000 range, a policy violation), and no second close frame follows when
// the provider then drops the connection.
func TestRealtimeProviderCloseCodeReachesTheClient(t *testing.T) {
	for _, tc := range []struct {
		code   uint16
		reason string
	}{{4000, "session expired"}, {1008, "policy violation"}, {1011, ""}} {
		provider := newRTProvider(t)
		_, addr := rtTestServer(t, provider)
		client, upstream, status := rtConnect(t, addr, provider)
		if client == nil {
			t.Fatal(status)
		}
		upstream.sendRaw(wsEncode(wsOpClose, wsClosePayload(tc.code, tc.reason), false))
		if c := client.next(); c["_code"] != int(tc.code) || c["_reason"] != tc.reason {
			t.Fatalf("close %d %q reached the client as %v", tc.code, tc.reason, c)
		}
		// The gateway answers the provider's close and the session ends.
		upstream.conn.Close()
		client.ended()
		select {
		case m := <-client.got:
			t.Fatalf("a second frame after the provider's close: %v %q", m.opcode, m.payload)
		default:
		}
	}
}

// rtWriterFunc is a client connection that runs a check on every write.
type rtWriterFunc func([]byte) (int, error)

func (f rtWriterFunc) Write(p []byte) (int, error) { return f(p) }

// The response ends before the client reads its response.done: a client
// that answers response.done at once with the next response.create must
// find the session idle, so that request is admitted (or refused by a
// limit) before it reaches the provider. Relayed first, the done event
// raced the session's bookkeeping, and the next response.create was
// forwarded unadmitted as a second request while one was in flight.
func TestRealtimeResponseEndsBeforeTheClientReadsItsDone(t *testing.T) {
	s := fixture(t, "http://localhost:12345/v1")
	c := s.config.Load()
	rs := &rtSession{s: s, r: httptest.NewRequest(http.MethodGet, "/v1/realtime?model=public", nil), cfg: c, key: &c.Keys[0],
		usage:  &usageState{keyID: c.Keys[0].ID, model: "public", operation: "realtime"},
		active: map[string]*rtResponse{"r1": {id: "r1", started: time.Now(), internalID: "r1-internal", sent: true}}}
	var writes, busy int
	rs.toClient = &wsWriter{w: rtWriterFunc(func(p []byte) (int, error) {
		writes++
		if rs.busy() {
			busy++
		}
		return len(p), nil
	})}
	payload, err := json.Marshal(rtDone("r1", "completed", rtUsageBlock(1, 0, 0, 1, 0)))
	if err != nil {
		t.Fatal(err)
	}
	if end := rs.onProviderMessage(wsMessage{opcode: wsOpText, payload: payload, raw: wsEncode(wsOpText, payload, false)}); end != nil {
		t.Fatal(end)
	}
	if writes == 0 || busy != 0 {
		t.Fatalf("response.done relayed in %d writes, %d of them while the response was still in flight", writes, busy)
	}
}
