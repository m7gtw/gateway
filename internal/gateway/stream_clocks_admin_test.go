package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/store"
)

func TestStreamClocksPostgresEditorSnapshotAndGuards(t *testing.T) {
	db, url := isolatedPostgresStore(t)
	one, cookie := adminFixture(t)
	one.base.Features["stream_timeouts"], one.base.Features["stream_timeout_management"] = true, true
	one.base.Storage.DatabaseURLEnv = "TEST_STREAM_CLOCK_DB"
	t.Setenv("TEST_STREAM_CLOCK_DB", url)
	one.base.Network.StreamIdleTimeout = "10s"
	one.SetStore(db, 0)
	two := New(one.base, one.log)
	two.SetStore(db, 0)
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	csrf := strings.Split(cookie, ".")[1]
	write := func(s *Server, method, body, token, id string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/v1/admin/stream-timeouts", strings.NewReader(body))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("X-CSRF-Token", token)
		r.Header.Set("X-Request-Id", id)
		out := httptest.NewRecorder()
		s.Handler().ServeHTTP(out, r)
		return out
	}
	version := one.version.Load()
	body := func(v int64, clocks string) string {
		return fmt.Sprintf(`{"version":%d,"stream_timeouts":%s}`, v, clocks)
	}
	if got := write(one, "PUT", body(version, `{"idle":"0s"}`), "wrong", "clock-csrf"); got.Code != 403 {
		t.Fatalf("csrf=%d", got.Code)
	}
	for _, bad := range []string{body(version, `{}`), body(version, `{"idle":null,"first_byte":"1s"}`), body(version, `{"idle":"31m"}`), body(version, `{"idle":false}`), body(version, `{"unknown":"1s"}`), body(version, `{"idle":"1s","idle":"2s"}`), `{"version":null,"stream_timeouts":{"idle":"0s"}}`, body(version, `{"idle":"0s"}`) + ` {}`} {
		if got := write(one, "PUT", bad, csrf, "clock-invalid"); got.Code != 400 {
			t.Fatalf("invalid=%d %s", got.Code, got.Body.String())
		}
	}
	oldRequest := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), configContextKey{}, one.config.Load()))
	_, old, finish, ok := one.attemptContext(httptest.NewRecorder(), oldRequest, nil, true)
	if !ok {
		t.Fatal("old snapshot")
	}
	defer finish()
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i, s := range []*Server{one, two} {
		wg.Add(1)
		go func(i int, s *Server) {
			defer wg.Done()
			codes <- write(s, "PUT", body(version, `{"idle":"0s"}`), csrf, fmt.Sprintf("clock-race-%d", i)).Code
		}(i, s)
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatalf("optimistic writes=%v", counts)
	}
	for _, s := range []*Server{one, two} {
		if err := s.RefreshControl(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s.config.Load().StreamClocks(nil).Idle != 0 || s.config.Load().StreamClockSources()[1] != "console" {
			t.Fatal("replica/provenance mismatch")
		}
	}
	if clocks, _ := streamClocksFrom(old); clocks.Idle != 10*time.Second {
		t.Fatal("running operation changed snapshot")
	}
	got := adminGet(one, "/api/v1/admin/stream-timeouts", cookie)
	if got.Code != 200 || got.Header().Get("Cache-Control") != "private, no-store" || !strings.Contains(got.Body.String(), `"idle":"0s"`) {
		t.Fatalf("GET=%d %s", got.Code, got.Body.String())
	}
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var audits int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM gateway_control_audit WHERE action='stream_timeouts.set' AND request_id IN('clock-race-0','clock-race-1')`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit=%d %v", audits, err)
	}
	// Corrupt external stored settings fail closed, retaining the last valid snapshot.
	before := one.config.Load()
	for _, bad := range []string{`{}`, `{"unknown":"PRIVATE_SYNTHETIC_VALUE"}`, `{"idle":null,"first_byte":"1s"}`} {
		if _, err := conn.Exec(context.Background(), `UPDATE gateway_stream_clock_override SET body=$1 WHERE id=1`, bad); err != nil {
			t.Fatal(err)
		}
		if err := one.RefreshControl(context.Background()); err == nil || strings.Contains(err.Error(), "PRIVATE_SYNTHETIC_VALUE") || one.config.Load() != before {
			t.Fatal("invalid persisted override published or disclosed")
		}
	}
	if _, err := conn.Exec(context.Background(), `UPDATE gateway_stream_clock_override SET body='{"idle":"0s"}' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	version = one.version.Load()
	if got := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, version), csrf, "clock-revert"); got.Code != 204 {
		t.Fatalf("revert=%d %s", got.Code, got.Body.String())
	}
	if one.config.Load().StreamClocks(nil).Idle != 10*time.Second || one.config.Load().StreamClockSources()[1] != "yaml" {
		t.Fatal("revert did not restore YAML")
	}
	if got := write(one, "DELETE", fmt.Sprintf(`{"version":%d}`, one.version.Load()), csrf, "clock-missing"); got.Code != 404 {
		t.Fatalf("missing revert=%d", got.Code)
	}
	editLiveConfig(one, func(cfg *liveConfig) { cfg.Features["stream_timeout_management"] = false })
	if got := adminGet(one, "/api/v1/admin/stream-timeouts", cookie); got.Code != 404 {
		t.Fatal("flag-off API exposed")
	}
}

func TestTimeoutKindPostgresAllPersistenceProfiles(t *testing.T) {
	db, _ := isolatedPostgresStore(t)
	ctx := context.Background()
	for i, profile := range []string{"ordinary", "valued", "durable"} {
		e := valuationEvent("platform")
		e.RequestID = "clock-persist-" + profile
		e.At = time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC)
		e.TimeoutKind = "idle"
		id := fmt.Sprintf("%032x", i+1)
		var err error
		switch profile {
		case "ordinary":
			err = db.Record(ctx, e)
		case "valued":
			err = db.RecordValuedUsage(ctx, id, e, store.EvaluateUsage(e, valuationRate(), ""))
		case "durable":
			if err = db.BeginDurableUsage(ctx, id, e, nil); err == nil {
				err = db.FinalizeDurableUsage(ctx, id, e, nil, false)
			}
		}
		if err != nil {
			t.Fatalf("%s insert: %v", profile, err)
		}
		got, err := db.RequestInTeams(ctx, e.RequestID, []string{"platform"})
		if err != nil || got.TimeoutKind != "idle" {
			t.Fatalf("%s read: %s %v", profile, got.TimeoutKind, err)
		}
	}
	page, err := db.ListUsage(ctx, store.LogFilter{Filter: store.Filter{From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Team: "platform"}, Limit: 10, Status: "all"})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("list=%d %v", len(page.Items), err)
	}
	for _, item := range page.Items {
		if item.TimeoutKind != "idle" {
			t.Fatal("listing lost timeout kind")
		}
	}
	encoded, _ := json.Marshal(store.UsageEvent{})
	if strings.Contains(string(encoded), "timeout_kind") {
		t.Fatal("normal event fingerprint changed by empty timeout")
	}
}

func TestStreamClocksCanonicalEnvelopePostgres(t *testing.T) {
	for _, method := range []string{"PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			db, url := isolatedPostgresStore(t)
			s, cookie := adminFixture(t)
			s.base.Features["stream_timeouts"], s.base.Features["stream_timeout_management"] = true, true
			s.base.Storage.DatabaseURLEnv = "TEST_CANONICAL_CLOCK_DB"
			t.Setenv("TEST_CANONICAL_CLOCK_DB", url)
			s.base.Network.StreamIdleTimeout = "10s"
			s.SetStore(db, 0)
			if err := s.RefreshControl(t.Context()); err != nil {
				t.Fatal(err)
			}
			csrf := strings.Split(cookie, ".")[1]
			write := func(method, body, token, id string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, "/api/v1/admin/stream-timeouts", strings.NewReader(body))
				r.Header.Set("Cookie", cookie)
				r.Header.Set("X-CSRF-Token", token)
				r.Header.Set("X-Request-Id", id)
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, r)
				return w
			}
			read := func() map[string]any {
				w := adminGet(s, "/api/v1/admin/stream-timeouts", cookie)
				if w.Code != 200 {
					t.Fatalf("read status%d", w.Code)
				}
				var v map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
					t.Fatal(err)
				}
				return v
			}
			initial := read()
			if initial["version"] != float64(0) {
				t.Fatal("fresh version0 fixture")
			}
			canonical := func(version int64) string {
				return fmt.Sprintf(`{"version":%d,"stream_timeouts":{"idle":"0s","first_byte":""}}`, version)
			}
			if method == "DELETE" {
				if w := write("PUT", canonical(0), csrf, "canonical-prime"); w.Code != 204 {
					t.Fatalf("prime%d", w.Code)
				}
			}
			before := read()
			version := int64(before["version"].(float64))
			cases := []string{}
			if method == "PUT" {
				cases = []string{
					`{"Version":%d,"stream_timeouts":{"idle":"0s"}}`,
					`{"version":%d,"Stream_Timeouts":{"idle":"0s"}}`,
					`{"VERSION":%d,"stream_timeouts":{"idle":"0s"}}`,
					`{"version":%d,"stream_timeouts":{"idle":"0s"},"Version":0}`,
					`{"version":%d,"stream_timeouts":{"Idle":"0s"}}`,
					`{"version":%d,"stream_timeouts":{"idle":null,"first_byte":"1s"}}`,
					`{"version":%d,"stream_timeouts":{"idle":false}}`,
					`{"version":%d,"stream_timeouts":{}}`,
					`{"version":%d,"stream_timeouts":{"idle":""}}`,
					`{"version":%d,"stream_timeouts":null}`,
					`{"version":%d,"stream_timeouts":{"idle":"1s","idle":"2s"}}`,
					`{"version":%d,"stream_timeouts":{"idle":"0s"},"stream_timeouts":{"idle":"1s"}}`,
					`{"version":%d,"\u0076ersion":0,"stream_timeouts":{"idle":"0s"}}`,
					`{"version":%d,"stream_timeouts":{"idle":"0s"}} {}`,
					`{"version":%d,"stream_timeouts":{"idle":"0s"},"PRIVATE_CANARY":"do not echo"}`,
				}
			} else {
				cases = []string{
					`{"Version":%d}`,
					`{"version":%d,"stream_timeouts":null}`,
					`{"version":%d,"stream_timeouts":{"idle":"0s"}}`,
					`{"version":%d,"version":0}`,
					`{"version":%d,"PRIVATE_CANARY":"do not echo"}`,
					`{"version":%d} {}`,
				}
			}
			cases = append(cases, `{"version":null}`, `{"version":"0"}`, `{"version":false}`, `{"version":0.5}`, `{"version":-1}`, `null`, `[]`, `{"version":`+string([]byte{0xff})+`}`)
			for i, format := range cases {
				body := format
				if strings.Contains(format, "%d") {
					body = fmt.Sprintf(format, version)
				}
				w := write(method, body, csrf, fmt.Sprintf("canonical-bad-%s-%d", method, i))
				if w.Code != 400 {
					t.Fatalf("negative case%d status%d expected400", i, w.Code)
				}
				if strings.Contains(w.Body.String(), "PRIVATE_CANARY") {
					t.Fatal("invalid field disclosed")
				}
				if !reflect.DeepEqual(read(), before) {
					t.Fatalf("negative case%d changed snapshot/version", i)
				}
			}
			oversized := fmt.Sprintf(`{"version":%d,"padding":"`, version) + strings.Repeat("x", 4096) + `"}`
			if w := write(method, oversized, csrf, "canonical-oversized"); w.Code != 413 {
				t.Fatalf("body cap%d", w.Code)
			}
			if w := write(method, fmt.Sprintf(`{"Version":%d}`, version), "wrong", "canonical-csrf"); w.Code != 403 {
				t.Fatal("auth/CSRF must precede payload parsing")
			}
			conn, err := pgx.Connect(t.Context(), url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			var badAudits int
			if err = conn.QueryRow(t.Context(), `SELECT count(*) FROM gateway_control_audit WHERE request_id LIKE 'canonical-bad-%'`).Scan(&badAudits); err != nil || badAudits != 0 {
				t.Fatalf("invalid mutations audited%d %v", badAudits, err)
			}
			// Escaped canonical JSON names are valid names, not case aliases. Explicit
			// version0/idle0 and empty-field inheritance survive stricter root validation.
			var accepted string
			if method == "PUT" {
				accepted = fmt.Sprintf(`{"\u0076ersion":%d,"stream_timeouts":{"idle":"0s","first_byte":""}}`, version)
			} else {
				accepted = fmt.Sprintf(`{"\u0076ersion":%d}`, version)
			}
			if w := write(method, accepted, csrf, "canonical-valid"); w.Code != 204 {
				t.Fatalf("valid canonical mutation%d", w.Code)
			}
			after := read()
			if after["version"] != float64(version+1) {
				t.Fatal("valid mutation version")
			}
			if method == "PUT" {
				if s.config.Load().StreamClocks(nil).Idle != 0 || s.config.Load().StreamClocks(nil).FirstByte != time.Minute {
					t.Fatal("zero/inheritance semantics changed")
				}
			} else if s.config.Load().StreamClocks(nil).Idle != 10*time.Second || after["override"] != nil {
				t.Fatal("DELETE did not restore YAML")
			}
		})
	}
}
