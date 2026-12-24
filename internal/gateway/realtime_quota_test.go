package gateway

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// Per-response realtime accounting against PostgreSQL: reservations,
// settlement, durable receipts and usage events.

// rtSameMinute waits out the end of a minute, so a test that compares two
// admissions in one TPM or RPM window does not straddle two windows.
func rtSameMinute() {
	if sec := time.Now().UTC().Second(); sec >= 50 {
		time.Sleep(time.Duration(61-sec) * time.Second)
	}
}

func rtBudget(usd string) config.QuotaPolicy {
	return config.QuotaPolicy{ID: "rt_budget", Subject: "key", SubjectID: "test", BudgetUSD: usd, BudgetPeriod: "day"}
}

// A key under a budget gets a session (no blanket 422); each response is
// reserved before it reaches the provider and settled with the provider's
// usage, priced per category; when the budget has no room for the next
// response, that response.create is dropped, the client gets an error
// event and the session stays open. The session row carries no tokens, so
// nothing is counted twice.
func TestRealtimeBudgetPerResponsePostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	_, db := rtQuota(t, s, []string{"budget_limits", "durable_usage"}, rtBudget("0.4"))
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal("budget key refused:", status)
	}
	upstream.send(map[string]any{
		"type": "session.created", "event_id": "provider-session", "gateway_request_id": "upstream-id",
		"session": map[string]any{"max_response_output_tokens": "inf", "input_audio_format": "pcm16"},
	})
	session := client.expect("session.created")
	if session["event_id"] != "provider-session" || session["session"].(map[string]any)["input_audio_format"] != "pcm16" {
		t.Fatalf("provider session fields changed: %v", session)
	}
	client.send(map[string]any{"type": "response.create", "event_id": "c1"})
	upstream.expect("response.create")
	upstream.send(rtCreated("r1"))
	upstream.send(rtDone("r1", "completed", rtUsageBlock(30, 70, 40, 20, 60)))
	client.expect("response.created")
	turn := client.expect("response.done")
	if turn["response"].(map[string]any)["id"] != "r1" {
		t.Fatalf("provider response ID changed: %v", turn)
	}
	rtEventually(t, "settlement", func() bool {
		return rtText(t, db, `SELECT state FROM gateway_quota_reservations`) == "settled"
	})
	// 4096 input at the audio price ($32/M) and 4096 output at the audio
	// price ($64/M) were reserved; 30×$4 + 70×$32 + 20×$16 + 60×$64 per
	// million were charged.
	if got := rtInt(t, db, `SELECT reserved_units FROM gateway_quota_reservations`); got != 393_216_000_000 {
		t.Fatalf("reserved %d", got)
	}
	if in, out, units := rtInt(t, db, `SELECT input_tokens FROM gateway_quota_reservations`), rtInt(t, db, `SELECT output_tokens FROM gateway_quota_reservations`), rtInt(t, db, `SELECT actual_units FROM gateway_quota_reservations`); in != 100 || out != 80 || units != 6_520_000_000 {
		t.Fatalf("settled in=%d out=%d units=%d", in, out, units)
	}
	if used := rtInt(t, db, `SELECT used FROM gateway_quota_counters WHERE dimension='day'`); used != 6_520_000_000 {
		t.Fatalf("budget used %d", used)
	}
	// The next estimate is the conversation billed again (100+80) plus the
	// overhead, at the audio prices: it no longer fits in $0.40.
	client.send(map[string]any{"type": "response.create", "event_id": "c2"})
	e := client.expect("error")
	detail := e["error"].(map[string]any)
	if detail["code"] != "budget_exceeded" || detail["event_id"] != "c2" || detail["type"] != "invalid_request_error" || detail["retry_after"] == nil {
		t.Fatalf("error event %v", e)
	}
	upstream.quiet(150 * time.Millisecond)
	client.send(map[string]any{"type": "input_audio_buffer.append", "audio": "AAAA"})
	upstream.expect("input_audio_buffer.append")
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations`); n != 1 {
		t.Fatalf("refused response reserved: %d", n)
	}
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_durable_usage WHERE operation='realtime' AND state='completed'`); n != 1 {
		t.Fatalf("completed receipts %d", n)
	}
	client.conn.Close()
	rtSessionsDone(t, s)
	rtEventually(t, "session row", func() bool {
		return rtInt(t, db, `SELECT count(*) FROM gateway_usage_events WHERE operation='realtime'`) == 2
	})
	if sum := rtInt(t, db, `SELECT sum(input_tokens) FROM gateway_usage_events WHERE operation='realtime'`); sum != 100 {
		t.Fatalf("input counted %d times over", sum)
	}
	if cached := rtInt(t, db, `SELECT cached_input_tokens FROM gateway_usage_events WHERE status=200`); cached != 40 {
		t.Fatalf("cached %d", cached)
	}
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_usage_events WHERE status=101 AND input_tokens IS NULL AND output_tokens IS NULL`); n != 1 {
		t.Fatal("session row carries tokens")
	}
	if n := rtInt(t, db, `SELECT count(DISTINCT request_id) FROM gateway_usage_events`); n != 1 {
		t.Fatal("responses not linked to the session's request ID")
	}
	for _, record := range []struct {
		event  map[string]any
		status int
	}{{session, 101}, {turn, 200}} {
		requestID, _ := record.event["gateway_request_id"].(string)
		traceID, _ := record.event["gateway_trace_id"].(string)
		if requestID == "" || traceID == "" {
			t.Fatalf("%v lacks gateway correlation IDs: %v", record.event["type"], record.event)
		}
		if n := rtInt(t, db, `SELECT count(*) FROM gateway_usage_events
WHERE operation='realtime' AND status=$1 AND request_id=$2 AND trace_id=$3`, record.status, requestID, traceID); n != 1 {
			t.Fatalf("%v IDs (%s, %s) match %d usage rows, want 1", record.event["type"], requestID, traceID, n)
		}
	}
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_durable_usage
WHERE operation='realtime' AND state='completed' AND request_id=$1 AND trace_id=$2`, turn["gateway_request_id"], turn["gateway_trace_id"]); n != 1 {
		t.Fatalf("response.done matches %d completed durable receipts, want 1", n)
	}
}

// A response the provider starts on its own (server VAD) over budget is
// cancelled upstream and the client is told why; its usage is recorded.
// Its reservation alone is larger than the whole budget, so the refusal is
// the final quota_request_exceeds_limit, recorded as 422.
func TestRealtimeAutomaticResponseOverBudgetIsCancelledPostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	_, db := rtQuota(t, s, []string{"budget_limits"}, rtBudget("0.000001"))
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	upstream.send(rtCreated("r9"))
	client.expect("response.created")
	if e := client.expect("error"); e["error"].(map[string]any)["code"] != "quota_request_exceeds_limit" || e["error"].(map[string]any)["retry_after"] != nil {
		t.Fatal(e)
	}
	if c := upstream.expect("response.cancel"); c["response_id"] != "r9" {
		t.Fatal(c)
	}
	upstream.send(rtDone("r9", "cancelled", rtUsageBlock(5, 0, 0, 0, 0)))
	client.expect("response.done")
	rtEventually(t, "usage of the cancelled response", func() bool {
		return rtInt(t, db, `SELECT count(*) FROM gateway_usage_events WHERE status=422 AND input_tokens=5`) == 1
	})
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations`); n != 0 {
		t.Fatal("refused response reserved")
	}
}

// Cancelled and failed responses carry usage and settle with it.
func TestRealtimeCancelledAndFailedResponsesSettlePostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	_, db := rtQuota(t, s, []string{"budget_limits", "durable_usage"}, rtBudget("10"))
	client, upstream, _ := rtConnect(t, addr, provider)
	for i, tc := range []struct {
		status string
		usage  map[string]any
		code   int
	}{{"cancelled", rtUsageBlock(10, 0, 0, 3, 0), 499}, {"failed", rtUsageBlock(10, 5, 0, 0, 0), 502}, {"incomplete", rtUsageBlock(1, 0, 0, 2, 0), 200}} {
		id := "r" + string(rune('1'+i))
		client.send(map[string]any{"type": "response.create"})
		upstream.expect("response.create")
		upstream.send(rtCreated(id))
		upstream.send(rtDone(id, tc.status, tc.usage))
		client.expect("response.created")
		client.expect("response.done")
		rtEventually(t, tc.status, func() bool {
			return rtInt(t, db, `SELECT count(*) FROM gateway_usage_events WHERE status=$1 AND input_tokens IS NOT NULL`, tc.code) == 1
		})
	}
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations WHERE state='settled'`); n != 3 {
		t.Fatalf("settled %d", n)
	}
	if n := rtInt(t, db, `SELECT sum(input_tokens+output_tokens) FROM gateway_quota_reservations`); n != 13+15+3 {
		t.Fatalf("settled tokens %d", n)
	}
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_durable_usage WHERE state='completed'`); n != 3 {
		t.Fatalf("receipts %d", n)
	}
}

// A response.done whose usage cannot be validated does not settle: the
// reservation is held and the receipt is indeterminate. A response.done
// without a response object is relayed and changes nothing.
func TestRealtimeInvalidUsageHoldsReservationPostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	_, db := rtQuota(t, s, []string{"budget_limits", "durable_usage"}, rtBudget("10"))
	client, upstream, _ := rtConnect(t, addr, provider)
	client.send(map[string]any{"type": "response.create"})
	upstream.expect("response.create")
	upstream.send(rtCreated("r1"))
	bad := rtUsageBlock(1, 1, 0, 1, 1)
	bad["total_tokens"] = 99
	upstream.send(rtDone("r1", "completed", bad))
	upstream.send(map[string]any{"type": "response.done"})
	client.expect("response.created")
	client.expect("response.done")
	client.expect("response.done")
	rtEventually(t, "held reservation", func() bool {
		return rtText(t, db, `SELECT state FROM gateway_quota_reservations`) == "unknown"
	})
	rtEventually(t, "indeterminate receipt and correlated estimate", func() bool {
		return rtInt(t, db, `SELECT count(*) FROM gateway_durable_usage d
JOIN gateway_usage_events e ON e.internal_event_id=d.internal_event_id AND e.request_id=d.request_id AND e.trace_id=d.trace_id
JOIN gateway_usage_valuations v ON v.usage_id=e.id
WHERE d.state='indeterminate' AND v.state='estimated' AND v.amount_usd>0
  AND array_to_string(v.basis,' ') LIKE '%durable_outcome_indeterminate%'`) == 1
	})
	client.send(map[string]any{"type": "input_audio_buffer.clear"})
	upstream.expect("input_audio_buffer.clear")
}

// A session that ends with a response in flight leaves it indeterminate:
// the reservation stays held (not released, not zeroed) and the receipt is
// indeterminate, whichever side ended it.
func TestRealtimeSessionEndMidResponseHoldsReservationPostgres(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		end    func(client, upstream *rtPeer)
	}{
		{"client disconnect", 499, func(client, _ *rtPeer) { client.conn.Close() }},
		{"provider close", 502, func(client, upstream *rtPeer) {
			upstream.conn.Close()
			if c := client.next(); c["_code"] != 1011 {
				t.Fatalf("client close %v", c)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := newRTProvider(t)
			s, addr := rtTestServer(t, provider)
			_, db := rtQuota(t, s, []string{"budget_limits", "durable_usage"}, rtBudget("10"))
			client, upstream, _ := rtConnect(t, addr, provider)
			client.send(map[string]any{"type": "response.create"})
			upstream.expect("response.create")
			upstream.send(rtCreated("r1"))
			client.expect("response.created")
			tc.end(client, upstream)
			rtSessionsDone(t, s)
			if state := rtText(t, db, `SELECT state FROM gateway_quota_reservations`); state != "unknown" {
				t.Fatalf("reservation %s", state)
			}
			if held, reserved := rtInt(t, db, `SELECT used FROM gateway_quota_counters WHERE dimension='day'`), rtInt(t, db, `SELECT reserved_units FROM gateway_quota_reservations`); held != reserved || held <= 0 {
				t.Fatalf("held %d reserved %d", held, reserved)
			}
			if state := rtText(t, db, `SELECT state FROM gateway_durable_usage WHERE operation='realtime'`); state != "indeterminate" {
				t.Fatalf("receipt %s", state)
			}
			if n := rtInt(t, db, `SELECT count(*) FROM gateway_usage_events WHERE status=$1 AND input_tokens IS NULL`, tc.status); n != 1 {
				t.Fatalf("usage row with status %d: %d (%s)", tc.status, n, rtText(t, db, `SELECT string_agg(status::text, ',') FROM gateway_usage_events`))
			}
		})
	}
}

// The session ceiling closes with 1001; a response still running after the
// grace window is indeterminate, one that ends inside it settles.
//
// The ceiling and the grace window are 2 s each: with 300 ms the
// admission of response.create (several database steps and the durable
// receipt) outlasted the ceiling on a loaded test database, and the session
// closed before the response reached the provider.
func TestRealtimeSessionCeilingPostgres(t *testing.T) {
	const ceiling, grace = 2 * time.Second, 2 * time.Second
	for _, finish := range []bool{false, true} {
		provider := newRTProvider(t)
		s, addr := rtTestServer(t, provider)
		s.realtimeState.grace = grace
		_, db := rtQuota(t, s, []string{"budget_limits", "durable_usage"}, rtBudget("10"))
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Realtime.MaxSession = ceiling.String() })
		started := time.Now()
		client, upstream, _ := rtConnect(t, addr, provider)
		client.send(map[string]any{"type": "response.create"})
		upstream.expect("response.create")
		upstream.send(rtCreated("r1"))
		client.expect("response.created")
		if finish {
			// Inside the grace window: past the ceiling, before its end.
			time.Sleep(time.Until(started.Add(ceiling + grace/2)))
			upstream.send(rtDone("r1", "completed", rtUsageBlock(1, 1, 0, 1, 1)))
			client.expect("response.done")
		}
		c := client.next()
		if c["_code"] != 1001 || !strings.Contains(c["_reason"].(string), "maximum duration") {
			t.Fatalf("close %v", c)
		}
		if c := upstream.next(); c["_code"] != 1001 {
			t.Fatalf("provider close %v", c)
		}
		rtSessionsDone(t, s)
		want, receipt := "unknown", "indeterminate"
		if finish {
			want, receipt = "settled", "completed"
		}
		if state := rtText(t, db, `SELECT state FROM gateway_quota_reservations`); state != want {
			t.Fatalf("finish=%v reservation %s", finish, state)
		}
		if state := rtText(t, db, `SELECT state FROM gateway_durable_usage`); state != receipt {
			t.Fatalf("finish=%v receipt %s", finish, state)
		}
		if !finish && rtInt(t, db, `SELECT count(*) FROM gateway_usage_events WHERE status=504`) != 1 {
			t.Fatal("ceiling status not recorded")
		}
	}
}

// Draining closes sessions with 1001 after the response in flight ends,
// and WaitRealtimeSessions returns once they settled.
func TestRealtimeDrainLetsResponseFinishPostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	s.realtimeState.grace = 3 * time.Second
	_, db := rtQuota(t, s, []string{"budget_limits"}, rtBudget("10"))
	client, upstream, _ := rtConnect(t, addr, provider)
	client.send(map[string]any{"type": "response.create"})
	upstream.expect("response.create")
	upstream.send(rtCreated("r1"))
	client.expect("response.created")
	s.BeginDrain()
	time.Sleep(100 * time.Millisecond)
	if s.realtimeState.active.Load() != 1 {
		t.Fatal("session closed before its response ended")
	}
	upstream.send(rtDone("r1", "completed", rtUsageBlock(1, 0, 0, 1, 0)))
	client.expect("response.done")
	if c := client.next(); c["_code"] != 1001 || !strings.Contains(c["_reason"].(string), "draining") {
		t.Fatal(c)
	}
	ctx, cancel := context.WithTimeout(context.Background(), rtWait)
	defer cancel()
	s.WaitRealtimeSessions(ctx)
	if ctx.Err() != nil || s.realtimeState.active.Load() != 0 {
		t.Fatal("sessions not drained")
	}
	if state := rtText(t, db, `SELECT state FROM gateway_quota_reservations`); state != "settled" {
		t.Fatal(state)
	}
	if status, _ := rtDial(t, addr); !strings.Contains(status, "503") {
		t.Fatal("new session admitted while draining", status)
	}
}

// RPM counts the upgrade once and each admitted response once.
func TestRealtimeRPMPerResponsePostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	db, _ := isolatedPostgresStore(t)
	rtSameMinute()
	s.SetStore(db, 0)
	c := s.config.Load()
	c.Features["rate_limits"] = true
	c.RatePolicies = []config.RatePolicy{{ID: "rt_rpm", Subject: "key", SubjectID: "test", RPM: 2}}
	client, upstream, status := rtConnect(t, addr, provider)
	if client == nil {
		t.Fatal(status)
	}
	client.send(map[string]any{"type": "response.create"})
	upstream.expect("response.create")
	upstream.send(rtCreated("r1"))
	upstream.send(rtDone("r1", "completed", rtUsageBlock(1, 0, 0, 1, 0)))
	client.expect("response.created")
	client.expect("response.done")
	client.send(map[string]any{"type": "response.create", "event_id": "c2"})
	e := client.expect("error")["error"].(map[string]any)
	if e["code"] != "rate_limit_exceeded" || e["retry_after"] == nil {
		t.Fatal(e)
	}
	upstream.quiet(100 * time.Millisecond)
	// An automatic response is counted too: over the limit it is cancelled.
	upstream.send(rtCreated("r2"))
	client.expect("response.created")
	client.expect("error")
	upstream.expect("response.cancel")
}

// TPM reserves each response's estimate in the minute window and settles
// it to the reported tokens.
func TestRealtimeTPMWindowPostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	_, db := rtQuota(t, s, []string{"tpm_limits"}, config.QuotaPolicy{ID: "rt_tpm", Subject: "key", SubjectID: "test", TPM: 8500})
	rtSameMinute()
	client, upstream, _ := rtConnect(t, addr, provider)
	client.send(map[string]any{"type": "response.create"})
	upstream.expect("response.create")
	if used := rtInt(t, db, `SELECT used FROM gateway_quota_counters WHERE dimension='tokens'`); used != 8192 {
		t.Fatalf("reserved %d tokens", used)
	}
	upstream.send(rtCreated("r1"))
	upstream.send(rtDone("r1", "completed", rtUsageBlock(30, 70, 0, 20, 60)))
	client.expect("response.created")
	client.expect("response.done")
	rtEventually(t, "settlement", func() bool {
		return rtInt(t, db, `SELECT used FROM gateway_quota_counters WHERE dimension='tokens'`) == 180
	})
	// 180 + (180 + 4096) + 4096 > 8500, while the reservation alone
	// (8372) fits the whole limit: the window is full, retry later.
	client.send(map[string]any{"type": "response.create"})
	if e := client.expect("error")["error"].(map[string]any); e["code"] != "tpm_exceeded" || e["retry_after"].(float64) < 1 {
		t.Fatal(e)
	}
	upstream.quiet(100 * time.Millisecond)
}

// A response whose reservation alone (8192 tokens) is larger than the whole
// limit can never be admitted: the error event is
// quota_request_exceeds_limit with no retry_after, naming the realtime
// fields to lower, and nothing is sent.
func TestRealtimeResponseOverTheWholeLimitPostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	_, db := rtQuota(t, s, []string{"tpm_limits"}, config.QuotaPolicy{ID: "rt_small", Subject: "key", SubjectID: "test", TPM: 5000})
	client, upstream, _ := rtConnect(t, addr, provider)
	client.send(map[string]any{"type": "response.create", "event_id": "c1"})
	e := client.expect("error")["error"].(map[string]any)
	message, _ := e["message"].(string)
	if e["code"] != "quota_request_exceeds_limit" || e["retry_after"] != nil || e["type"] != "invalid_request_error" || !strings.Contains(message, "rt_small") || !strings.Contains(message, "8192 tokens") || !strings.Contains(message, "max_response_output_tokens") || strings.Contains(message, "max_tokens") {
		t.Fatal(e)
	}
	upstream.quiet(100 * time.Millisecond)
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations`); n != 0 {
		t.Fatalf("reservations %d", n)
	}
}

// A second response.create while one is in flight is forwarded without a
// second reservation; the provider's error for it changes nothing. A
// pending admission the provider refuses by event_id is released, and a
// response the provider starts anyway is admitted when it is created.
func TestRealtimeSecondResponseCreateWhileInFlightPostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	_, db := rtQuota(t, s, []string{"budget_limits", "durable_usage"}, rtBudget("10"))
	client, upstream, _ := rtConnect(t, addr, provider)
	client.send(map[string]any{"type": "response.create", "event_id": "c1"})
	upstream.expect("response.create")
	client.send(map[string]any{"type": "response.create", "event_id": "c2"})
	upstream.expect("response.create")
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations`); n != 1 {
		t.Fatalf("double reservation: %d", n)
	}
	upstream.send(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "code": "conversation_already_has_active_response", "event_id": "c2"}})
	client.expect("error")
	upstream.send(rtCreated("r1"))
	upstream.send(rtDone("r1", "completed", rtUsageBlock(1, 0, 0, 1, 0)))
	client.expect("response.created")
	client.expect("response.done")
	rtEventually(t, "settlement", func() bool {
		return rtText(t, db, `SELECT state FROM gateway_quota_reservations`) == "settled"
	})
	// Refused by the provider before it started: released.
	client.send(map[string]any{"type": "response.create", "event_id": "c3"})
	upstream.expect("response.create")
	upstream.send(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "code": "invalid_value", "event_id": "c3"}})
	client.expect("error")
	rtEventually(t, "release", func() bool {
		return rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations WHERE state='released'`) == 1
	})
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_durable_usage d
JOIN gateway_usage_events e ON e.internal_event_id=d.internal_event_id AND e.request_id=d.request_id AND e.trace_id=d.trace_id
JOIN gateway_usage_valuations v ON v.usage_id=e.id
WHERE d.state='completed' AND e.status=400 AND e.input_tokens IS NULL AND e.output_tokens IS NULL
  AND v.state='known' AND v.reason='provider_error_not_billed' AND v.amount_usd=0`); n != 1 {
		t.Fatalf("provider refusal lost its correlated zero valuation: %d rows", n)
	}
	// Two responses at once (the provider allows it): the second is
	// admitted when created.
	client.send(map[string]any{"type": "response.create", "event_id": "c4"})
	upstream.expect("response.create")
	upstream.send(rtCreated("r4"))
	client.expect("response.created")
	upstream.send(rtCreated("r5"))
	client.expect("response.created")
	if n := rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations`); n != 4 {
		t.Fatalf("reservations %d", n)
	}
	upstream.send(rtDone("r5", "completed", rtUsageBlock(2, 0, 0, 2, 0)))
	upstream.send(rtDone("r4", "completed", rtUsageBlock(3, 0, 0, 3, 0)))
	client.expect("response.done")
	client.expect("response.done")
	rtEventually(t, "both settled", func() bool {
		return rtInt(t, db, `SELECT count(*) FROM gateway_quota_reservations WHERE state='settled'`) == 3
	})
}

// With a limit in force, what the gateway cannot read never passes
// unmetered: an unreadable client event is dropped with an error; an
// unreadable provider event, a frame outside the profile or a message
// above the size limit closes the session (1011) after an error event,
// and the response in flight is held.
func TestRealtimeUnreadableStreamFailsClosedUnderQuotaPostgres(t *testing.T) {
	compressed := wsFrame(true, wsOpText, []byte(`{"type":"response.create"}`), true)
	compressed[0] |= 0x40
	oversize := wsEncode(wsOpText, bytes.Repeat([]byte("a"), realtimeMaxMessage+1), true)
	for name, breakIt := range map[string]func(client, upstream *rtPeer){
		"compressed client frame": func(client, _ *rtPeer) { client.sendRaw(compressed) },
		"oversize client message": func(client, _ *rtPeer) { go client.w.write(oversize) }, // the gateway hangs up mid-write
		"malformed provider JSON": func(_, upstream *rtPeer) { upstream.sendRaw(wsEncode(wsOpText, []byte(`{"type":`), false)) },
		"masked provider frame":   func(_, upstream *rtPeer) { upstream.sendRaw(wsFrame(true, wsOpText, []byte(`{}`), true)) },
	} {
		t.Run(name, func(t *testing.T) {
			provider := newRTProvider(t)
			s, addr := rtTestServer(t, provider)
			_, db := rtQuota(t, s, []string{"budget_limits", "durable_usage"}, rtBudget("10"))
			client, upstream, _ := rtConnect(t, addr, provider)
			client.sendRaw(wsEncode(wsOpText, []byte(`{"type":"response.create",`), true))
			if e := client.expect("error")["error"].(map[string]any); e["code"] != "invalid_event" {
				t.Fatal(e)
			}
			client.send(map[string]any{"type": "response.create"})
			upstream.expect("response.create")
			upstream.send(rtCreated("r1"))
			client.expect("response.created")
			breakIt(client, upstream)
			if e := client.expect("error")["error"].(map[string]any); e["code"] != "session_unmetered" {
				t.Fatal(e)
			}
			if c := client.next(); c["_code"] != 1011 {
				t.Fatal(c)
			}
			rtSessionsDone(t, s)
			if state := rtText(t, db, `SELECT state FROM gateway_quota_reservations`); state != "unknown" {
				t.Fatal(state)
			}
			if state := rtText(t, db, `SELECT state FROM gateway_durable_usage`); state != "indeterminate" {
				t.Fatal(state)
			}
		})
	}
}

// Per-key session limit across two replicas sharing PostgreSQL: the lease
// is renewed while the session lives, freed when it ends, and a dead
// replica's lease stops counting once it expires.
func TestRealtimeSessionLimitAcrossReplicasPostgres(t *testing.T) {
	provider := newRTProvider(t)
	a, addrA := rtTestServer(t, provider)
	b, addrB := rtTestServer(t, provider)
	dbA, url := isolatedPostgresStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dbB, err := openTestStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dbB.Close)
	a.SetStore(dbA, 0)
	b.SetStore(dbB, 0)
	for _, s := range []*Server{a, b} {
		editLiveConfig(s, func(cfg *liveConfig) { cfg.Realtime.MaxSessionsPerKey = 1 })
		// 1.5 s, renewed every 500 ms: a 300 ms lease expired whenever one
		// renewal waited on a loaded database (the fast gate runs the
		// package in parallel parts), and the second session got in.
		s.realtimeState.leaseTTL = 1500 * time.Millisecond
	}
	client, _, status := rtConnect(t, addrA, provider)
	if client == nil {
		t.Fatal(status)
	}
	time.Sleep(3500 * time.Millisecond) // over twice the TTL: only renewals keep it
	status, header := rtDial(t, addrB)
	if !strings.Contains(status, "429") || header.Get("Retry-After") == "" {
		t.Fatal("second session over the key's limit", status)
	}
	client.conn.Close()
	rtSessionsDone(t, a)
	if client, _, status = rtConnect(t, addrB, provider); client == nil {
		t.Fatal("slot not freed", status)
	}
	// Active before the 101 reaches the client, so waiting for the sessions
	// to end also waits for the lease (once raced on a slow runner).
	if n := b.realtimeState.active.Load(); n != 1 {
		t.Fatalf("an upgraded session counts %d active sessions, want 1", n)
	}
	client.conn.Close()
	rtSessionsDone(t, b)
	// A replica that died holding a lease: it counts until it expires.
	if err = dbA.AcquireRealtimeLease(ctx, corekit.RandomHex(16), "test", "dead-replica", 1, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if status, _ = rtDial(t, addrB); !strings.Contains(status, "429") {
		t.Fatal(status)
	}
	time.Sleep(350 * time.Millisecond)
	// The last session only has to hold its slot: give it a long lease. With
	// the 300 ms test lease a renewal delayed by a loaded database (the fast
	// gate runs the package in parallel parts) let it expire before the check
	// below. No session runs on b here, so nothing reads the field meanwhile.
	b.realtimeState.leaseTTL = 30 * time.Second
	if client, _, status = rtConnect(t, addrB, provider); client == nil {
		t.Fatal("expired lease still counted", status)
	}
	// Under load (the fast gate runs the package in four parallel parts)
	// the new session's lease can land a moment after the client sees the
	// upgrade; wait for it before checking that it holds the only slot.
	for deadline := time.Now().Add(5 * time.Second); b.realtimeState.active.Load() != 1; {
		if time.Now().After(deadline) {
			t.Fatalf("the new session never counted as active (%d)", b.realtimeState.active.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	var exceeded *store.RealtimeSessionLimitExceeded
	if err = dbA.AcquireRealtimeLease(ctx, corekit.RandomHex(16), "test", "x", 1, time.Minute); !errors.As(err, &exceeded) || exceeded.Active != 1 {
		t.Fatal(err)
	}
}

// Many replicas racing for the last slot: exactly the limit wins.
func TestRealtimeLeaseConcurrentAcquirePostgres(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	results := make(chan error, 20)
	for range 20 {
		go func() { results <- db.AcquireRealtimeLease(ctx, corekit.RandomHex(16), "race", "i", 3, time.Minute) }()
	}
	won := 0
	for range 20 {
		var exceeded *store.RealtimeSessionLimitExceeded
		switch err := <-results; {
		case err == nil:
			won++
		case !errors.As(err, &exceeded):
			t.Fatal(err)
		}
	}
	if n, err := db.RealtimeLeases(ctx, "race"); won != 3 || n != 3 || err != nil {
		t.Fatal(won, n, err)
	}
	// A lease pruned while its session still runs is taken back by the next
	// heartbeat, without the limit check; release frees it.
	id := corekit.RandomHex(16)
	if ok, err := db.RenewRealtimeLease(ctx, id, time.Minute); ok || err != nil {
		t.Fatal("renewed a missing lease", ok, err)
	}
	if err := db.RestoreRealtimeLease(ctx, id, "race", "i", time.Minute); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.RenewRealtimeLease(ctx, id, time.Minute); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if n, _ := db.RealtimeLeases(ctx, "race"); n != 4 {
		t.Fatal(n)
	}
	if err := db.ReleaseRealtimeLease(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.RealtimeLeases(ctx, "race"); n != 3 {
		t.Fatal(n)
	}
	for _, bad := range []error{
		db.AcquireRealtimeLease(ctx, "not-hex", "race", "i", 3, time.Minute),
		db.AcquireRealtimeLease(ctx, corekit.RandomHex(16), "", "i", 3, time.Minute),
		db.AcquireRealtimeLease(ctx, corekit.RandomHex(16), "race", "i", 0, time.Minute),
		db.AcquireRealtimeLease(ctx, corekit.RandomHex(16), "race", "i", 3, 0),
	} {
		if !errors.Is(bad, store.ErrConflict) {
			t.Fatal(bad)
		}
	}
}

// Under a budget, an approved rate without audio prices cannot settle a
// realtime response, so the session is refused before the provider. (TPM
// alone needs no rate: TestRealtimeQuotaPolicyPostgres.)
func TestRealtimeBudgetNeedsAudioRatePostgres(t *testing.T) {
	provider := newRTProvider(t)
	s, addr := rtTestServer(t, provider)
	rtQuota(t, s, []string{"budget_limits", "tpm_limits"}, rtBudget("10"))
	c := s.config.Load()
	rate := rtRate(c)
	rate.AudioInputUSDPerMillion, rate.AudioOutputUSDPerMillion = "", ""
	c.Quotas.Rates = []config.QuotaRate{rate}
	if status, _ := rtDial(t, addr); !strings.Contains(status, "422") {
		t.Fatal(status)
	}
	select {
	case <-provider.conns:
		t.Fatal("refused session reached the provider")
	case <-time.After(50 * time.Millisecond):
	}
}
