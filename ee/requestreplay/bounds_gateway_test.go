package requestreplay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// A trace's replay links (traceReplays, read for the trace explorer) are a
// console step: the read had a fixed 3 s and now follows
// storage.database.admin_timeout (AdminStoreContext). With the links held
// 3.6 s, the fixture's generous admin_timeout (30 s) admits the read; the
// fixed 3 s lost it, and the trace showed no replay.
func TestRequestReplayStepsFollowTheDatabaseBoundsPostgres(t *testing.T) {
	s, db, _ := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	m := &module{h: gatewaytest.Host(s).(eehooks.ReplayHost)}
	link := store.RequestReplay{ReplayRequestID: "req_replay", TeamID: "platform", OriginalRequestID: "req_original", OriginalTraceID: "trace1", Actor: "console:admin", Status: 200}
	if err := db.InsertReplay(context.Background(), link, "req_audit"); err != nil {
		t.Fatal(err)
	}
	spans := []store.SpanRow{{TeamID: "platform", TraceID: "trace1", Kind: store.SpanKindRequest, RequestID: "req_original"}}
	released := gatewaytest.HoldTables(t, 3600*time.Millisecond, "gateway_request_replays")
	start := time.Now()
	links := m.traceReplays(httptest.NewRequest("GET", "/api/admin/traces/trace1", nil), spans)
	took := time.Since(start)
	<-released
	if len(links) != 1 || links[0].ReplayRequestID != "req_replay" {
		t.Fatal("the replay links held 3.6 s under a 30 s admin_timeout", links, took)
	}
	if took < 3*time.Second {
		t.Fatal("the read did not wait for the held links", took)
	}
}

// A replay claim stays only for a replay that was sent. A dispatch that
// fails before sending (503 replay_unavailable), or an operator whose
// connection dropped before the dispatch, releases it, so the retry with
// the same Idempotency-Key replays; a dispatched replay keeps it, whatever
// its answer. Before, a failure that sent nothing kept the claim, and the
// retry was refused with replay_already_attempted for 24 hours.
func TestReplayClaimReleasedWhenNothingWasSentPostgres(t *testing.T) {
	s, db, _ := gatewaytest.OwnershipFixture(t, gateway.New, "http://127.0.0.1:1")
	m := &module{h: gatewaytest.Host(s).(eehooks.ReplayHost)}
	ctx := context.Background()
	claim := store.ReplayClaim{TeamID: "platform", Actor: "console:admin", KeySHA256: strings.Repeat("cd", 32), OriginalRequestID: "req_original"}
	take := func() bool {
		t.Helper()
		claimed, _, err := db.ClaimReplay(ctx, claim)
		if err != nil {
			t.Fatal(err)
		}
		return claimed
	}
	dispatched := 0
	failing := func() (eehooks.ReplayResult, error) {
		dispatched++
		return eehooks.ReplayResult{}, errors.New("no handler")
	}
	answered := func() (eehooks.ReplayResult, error) {
		dispatched++
		return eehooks.ReplayResult{Status: 502, Header: http.Header{"X-Request-Id": {"req_replay"}}}, nil
	}

	if !take() {
		t.Fatal("first claim")
	}
	w := httptest.NewRecorder()
	if _, ok := m.send(w, httptest.NewRequest("POST", "/", nil), &claim, failing); ok || w.Code != 503 || !strings.Contains(w.Body.String(), "replay_unavailable") {
		t.Fatal("a failed dispatch", ok, w.Code, w.Body.String())
	}
	if !take() {
		t.Fatal("a dispatch that sent nothing kept its claim")
	}

	gone, cancel := context.WithCancel(ctx)
	cancel()
	w = httptest.NewRecorder()
	if _, ok := m.send(w, httptest.NewRequest("POST", "/", nil).WithContext(gone), &claim, answered); ok || dispatched != 1 {
		t.Fatal("a dropped connection dispatched", ok, dispatched)
	}
	if !take() {
		t.Fatal("a connection dropped before the dispatch kept its claim")
	}

	w = httptest.NewRecorder()
	if out, ok := m.send(w, httptest.NewRequest("POST", "/", nil), &claim, answered); !ok || out.Status != 502 || dispatched != 2 {
		t.Fatal("a dispatched replay", ok, out.Status, dispatched)
	}
	if take() {
		t.Fatal("a dispatched replay released its claim")
	}
	if _, earlier, _ := db.ClaimReplay(ctx, claim); earlier.ReplayRequestID != "req_replay" || earlier.Status != 502 {
		t.Fatalf("the replay the claim ran: %+v", earlier)
	}
}
