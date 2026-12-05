package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// holdingRealtimeUpstream upgrades and keeps the session open until the
// gateway closes it, counting the sessions that reached it.
func holdingRealtimeUpstream(t *testing.T, dialed *atomic.Int64) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dialed.Add(1)
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		buf.Flush()
		_, _ = io.Copy(io.Discard, conn)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func realtimeServer(t *testing.T, upstream string) (*Server, string) {
	t.Helper()
	s := fixture(t, upstream+"/v1")
	c := s.config.Load()
	c.Features["realtime"] = true
	c.Models[0].Capabilities = []string{"chat", "realtime"}
	gateway := httptest.NewServer(s.Handler())
	t.Cleanup(gateway.Close)
	return s, strings.TrimPrefix(gateway.URL, "http://")
}

func waitInflight(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		used, _, _ := s.inference.snapshot()
		if used == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("in-flight inference=%d want %d", used, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A realtime session holds one inference admission slot for its whole life
// and gives it back when it closes.
func TestRealtimeSessionHoldsInferenceAdmissionSlot(t *testing.T) {
	var dialed atomic.Int64
	upstream := holdingRealtimeUpstream(t, &dialed)
	s, addr := realtimeServer(t, upstream.URL)
	s.inference = newInferenceGate(1, 1<<20, 0)
	first, _, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	if !strings.Contains(status, "101") {
		t.Fatal("first session", status)
	}
	waitInflight(t, s, 1)
	second, _, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	second.Close()
	if !strings.Contains(status, "503") {
		t.Fatalf("session above the inference limit was admitted: %s", status)
	}
	if dialed.Load() != 1 {
		t.Fatalf("refused session reached the provider: %d", dialed.Load())
	}
	first.Close()
	waitInflight(t, s, 0)
	third, _, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
	defer third.Close()
	if !strings.Contains(status, "101") {
		t.Fatal("slot not returned when the session closed", status)
	}
}

// A refusal before the upgrade gives the slot back at once.
func TestRealtimeRefusalReleasesAdmissionSlot(t *testing.T) {
	var dialed atomic.Int64
	upstream := holdingRealtimeUpstream(t, &dialed)
	s, addr := realtimeServer(t, upstream.URL)
	s.inference = newInferenceGate(1, 1<<20, 0)
	for _, path := range []string{"/v1/realtime?model=public", "/v1/realtime?model=unknown", "/v1/realtime"} {
		conn, _, status := dialRealtime(t, addr, path, "gw_wrong_token_for_realtime_0000")
		conn.Close()
		if !strings.Contains(status, "401") {
			t.Fatal(path, status)
		}
	}
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Keys[0].AllowedModels = []string{"public", "unknown"} })
	conn, _, status := dialRealtime(t, addr, "/v1/realtime?model=unknown", testToken)
	conn.Close()
	if !strings.Contains(status, "404") {
		t.Fatal(status)
	}
	waitInflight(t, s, 0)
	if dialed.Load() != 0 {
		t.Fatal("refused session reached the provider")
	}
}

// Budgets and TPM apply to realtime: without quota storage the session is
// refused fail-closed before the provider is called.
func TestRealtimeQuotaUnavailableFailsClosed(t *testing.T) {
	var dialed atomic.Int64
	upstream := holdingRealtimeUpstream(t, &dialed)
	for _, flag := range []string{"budget_limits", "tpm_limits"} {
		t.Run(flag, func(t *testing.T) {
			s, addr := realtimeServer(t, upstream.URL)
			editLiveConfig(s, func(cfg *liveConfig) { cfg.Features[flag] = true })
			conn, _, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
			conn.Close()
			if !strings.Contains(status, "503") {
				t.Fatalf("realtime bypassed quota admission: %s", status)
			}
			waitInflight(t, s, 0)
		})
	}
	if dialed.Load() != 0 {
		t.Fatal("refused session reached the provider")
	}
}

// An applicable TPM policy no longer refuses the session: each response is
// reserved on its own once the session runs (realtime_quota_test.go). A
// policy for another subject leaves the session as it was.
func TestRealtimeQuotaPolicyPostgres(t *testing.T) {
	for _, tc := range []struct {
		subject, want string
		dialed        int64
	}{
		{"test", "101", 1},
		{"someone_else", "101", 1},
	} {
		t.Run(tc.subject, func(t *testing.T) {
			var dialed atomic.Int64
			upstream := holdingRealtimeUpstream(t, &dialed)
			db, _ := isolatedPostgresStore(t)
			s, addr := realtimeServer(t, upstream.URL)
			s.SetStore(db, 0)
			c := s.config.Load()
			c.Features["tpm_limits"] = true
			c.Quotas = config.QuotaConfig{Policies: []config.QuotaPolicy{{ID: "realtime_tpm", Subject: "key", SubjectID: tc.subject, TPM: 100000}}}
			conn, _, status := dialRealtime(t, addr, "/v1/realtime?model=public", testToken)
			conn.Close()
			if !strings.Contains(status, tc.want) {
				t.Fatalf("status %s want %s", status, tc.want)
			}
			waitInflight(t, s, 0)
			if dialed.Load() != tc.dialed {
				t.Fatalf("provider sessions=%d want %d", dialed.Load(), tc.dialed)
			}
		})
	}
}
