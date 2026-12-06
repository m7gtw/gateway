package requestreplay

import (
	"context"
	"net/http/httptest"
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
