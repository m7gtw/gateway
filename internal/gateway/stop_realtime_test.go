package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRealtimePreUpgradeDistinguishesAdministrativeClientAndProviderFailure(t *testing.T) {
	for _, cause := range []string{"gateway", "client", "provider"} {
		t.Run(cause, func(t *testing.T) {
			s := fixture(t, "http://provider.invalid/v1")
			log, logs := gatewaytest.CaptureLogger()
			s.log = log
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if cause == "gateway" {
				cancel(errGatewayStopped)
			} else if cause == "client" {
				cancel(context.Canceled)
			}
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, errors.New("bounded provider fixture failure")
			})
			r := httptest.NewRequest("GET", "/v1/realtime?model=public", nil).WithContext(ctx)
			w := httptest.NewRecorder()
			u, _ := url.Parse("http://provider.invalid/v1/realtime")
			if _, ok := s.dialRealtime(w, r, &s.config.Load().Providers[0], s.config.Load().Models[0].Targets[0], u); ok {
				t.Fatal("failed handshake succeeded")
			}
			wantStatus, wantCode := http.StatusBadGateway, "upstream_unavailable"
			if cause == "gateway" {
				wantStatus, wantCode = http.StatusServiceUnavailable, "gateway_panic"
			} else if cause == "client" {
				wantStatus, wantCode = corekit.StatusClientClosedRequest, "client_closed_request"
			}
			if w.Code != wantStatus || !strings.Contains(w.Body.String(), `"`+wantCode+`"`) {
				t.Fatalf("%s: %d %s", cause, w.Code, w.Body.String())
			}
			if cause == "client" {
				if got := logs.One(t, "client_closed_request"); got.Level != slog.LevelInfo {
					t.Fatal(got)
				}
			} else {
				wantLevel := slog.LevelWarn
				if cause == "gateway" {
					wantLevel = slog.LevelInfo
				}
				if got := logs.One(t, "realtime_upstream_failed"); got.Level != wantLevel || cause == "gateway" && got.Attrs["error"] != errGatewayStopped.Error() {
					t.Fatal(got)
				}
			}
		})
	}
}
