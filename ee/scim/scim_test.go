package scim

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// record is one log record as a test sees it, attributes flattened.
type record struct {
	Level   slog.Level
	Message string
	Attrs   map[string]string
}

// capture keeps every record, at every level, for assertions.
type capture struct {
	mu      *sync.Mutex
	records *[]record
	attrs   []slog.Attr
}

func (h *capture) Enabled(context.Context, slog.Level) bool { return true }
func (h *capture) Handle(_ context.Context, r slog.Record) error {
	rec := record{Level: r.Level, Message: r.Message, Attrs: map[string]string{}}
	for _, a := range h.attrs {
		rec.Attrs[a.Key] = a.Value.Resolve().String()
	}
	r.Attrs(func(a slog.Attr) bool {
		rec.Attrs[a.Key] = a.Value.Resolve().String()
		return true
	})
	h.mu.Lock()
	*h.records = append(*h.records, rec)
	h.mu.Unlock()
	return nil
}
func (h *capture) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &capture{mu: h.mu, records: h.records, attrs: append(append([]slog.Attr(nil), h.attrs...), attrs...)}
}
func (h *capture) WithGroup(string) slog.Handler { return h }
func (h *capture) all() []record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]record(nil), *h.records...)
}
func (h *capture) one(t *testing.T, message string) record {
	t.Helper()
	var got []record
	for _, r := range h.all() {
		if r.Message == message {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Fatalf("want one %q record, got %d: %v", message, len(got), h.all())
	}
	return got[0]
}

// loggedHost is the gateway's host without a server, with a logger as main
// builds it (context handler on top) whose records the test reads.
type loggedHost struct {
	eehooks.SCIMHost
	log *slog.Logger
	// stopped makes the host answer as it does for a request the
	// emergency stop cancelled (the gateway's own tests cover how it
	// recognises one).
	stopped bool
}

// errHostStopped is the cause the stopped host gives.
var errHostStopped = errors.New("the host says the gateway is stopped")

func (h loggedHost) Interrupted(ctx context.Context) (error, bool) {
	if h.stopped {
		return errHostStopped, false
	}
	return h.SCIMHost.Interrupted(ctx)
}

func (h loggedHost) Log() *slog.Logger { return h.log }

func loggedModule() (*module, *capture) {
	logs := &capture{mu: &sync.Mutex{}, records: &[]record{}}
	return &module{h: loggedHost{SCIMHost: gatewaytest.BareHost(gateway.New).(eehooks.SCIMHost), log: slog.New(telemetry.NewContextHandler(logs))}}, logs
}

func fixtureRequest() *http.Request {
	r := httptest.NewRequest("POST", "/fixture", nil)
	span := telemetry.NewRoot("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	span.RequestID = "logging-coverage-request"
	r = r.WithContext(telemetry.ContextWithSpan(r.Context(), span))
	r.Pattern = "POST /fixture"
	return r
}

func TestLoggingCoverageSCIMFailureDistinguishesCancellation(t *testing.T) {
	for _, originalStatus := range []int{500, 503} {
		for _, outcome := range []string{"storage", "client", "operator", "deadline"} {
			t.Run(outcome+strconv.Itoa(originalStatus), func(t *testing.T) {
				m, logs := loggedModule()
				r := fixtureRequest()
				err := errors.New("fixture storage unavailable")
				wantStatus, wantEvent, wantCode, wantDetail, wantLevel := originalStatus, "scim_request_failed", "scim_storage_error", "Public SCIM detail", slog.LevelError
				switch outcome {
				case "client":
					ctx, cancel := context.WithCancel(r.Context())
					cancel()
					r = r.WithContext(ctx)
					err = context.Canceled
					wantStatus, wantEvent, wantCode, wantDetail, wantLevel = corekit.StatusClientClosedRequest, "client_closed_request", "client_closed_request", "The client closed the request", slog.LevelInfo
				case "operator":
					stopped := m.h.(loggedHost)
					stopped.stopped = true
					m = &module{h: stopped}
					err = context.Canceled
					wantStatus, wantEvent, wantCode, wantDetail, wantLevel = 503, "scim_request_stopped", "gateway_panic", "The gateway is stopped by an administrator", slog.LevelInfo
				case "deadline":
					ctx, cancel := context.WithDeadline(r.Context(), time.Time{})
					defer cancel()
					r = r.WithContext(ctx)
					err = context.DeadlineExceeded
				}
				w := httptest.NewRecorder()
				m.scimFailure(w, r, originalStatus, "Public SCIM detail", err)
				var body struct {
					Schemas []string `json:"schemas"`
					Status  string   `json:"status"`
					Detail  string   `json:"detail"`
				}
				if e := json.Unmarshal(w.Body.Bytes(), &body); e != nil {
					t.Fatal(e)
				}
				got := logs.one(t, wantEvent)
				if w.Code != wantStatus || body.Status != strconv.Itoa(wantStatus) || body.Detail != wantDetail || len(body.Schemas) != 1 || body.Schemas[0] != scimErrorSchema || w.Header().Get("Content-Type") != "application/scim+json" {
					t.Fatal(w.Code, body, w.Header())
				}
				if len(logs.all()) != 1 || got.Level != wantLevel || got.Attrs["code"] != wantCode || got.Attrs["status"] != strconv.Itoa(wantStatus) || got.Attrs["route"] != "POST /fixture" || got.Attrs["request_id"] != "logging-coverage-request" || got.Attrs["error"] == "" {
					t.Fatal(logs.all())
				}
				if outcome == "operator" && got.Attrs["error"] != errHostStopped.Error() {
					t.Fatal("the emergency stop is not the logged cause", got)
				}
				if strings.Contains(w.Body.String(), "fixture storage unavailable") {
					t.Fatal("storage cause leaked in SCIM response")
				}
			})
		}
	}
	// Group storage failures use the same failure owner; validation remains a
	// client refusal even when the request context has been cancelled.
	for _, clientError := range []bool{false, true} {
		t.Run("group-client-error-"+strconv.FormatBool(clientError), func(t *testing.T) {
			m, logs := loggedModule()
			r := fixtureRequest()
			ctx, cancel := context.WithCancel(r.Context())
			cancel()
			r = r.WithContext(ctx)
			err := error(context.Canceled)
			want := corekit.StatusClientClosedRequest
			if clientError {
				err = store.ErrSCIMMemberUnknown
				want = 400
			}
			w := httptest.NewRecorder()
			m.scimGroupFailure(w, r, err)
			if w.Code != want {
				t.Fatal(w.Code, w.Body.String())
			}
			if clientError && len(logs.all()) != 0 {
				t.Fatal("client validation gained a failure log", logs.all())
			}
			if !clientError {
				logs.one(t, "client_closed_request")
			}
		})
	}
}
