// Package communitybuild_test builds the gateway as the Community edition
// does: no package under ee/ is linked into this test binary.
package communitybuild_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
)

// Without the evaluation module (ee/evals) the gateway serves as
// with the evaluation features off: the module's routes do not exist, the
// routes the core shares with it answer that the feature is disabled, and
// the background worker still runs what is the core's own.
func TestEvaluationModuleAbsent(t *testing.T) {
	if eehooks.Evals != nil {
		t.Fatal("an Enterprise module is linked into this test")
	}
	features := map[string]bool{}
	for _, feature := range config.FeatureCatalog {
		features[feature.ID] = true
	}
	s := gateway.New(&config.Config{Features: features}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := s.Handler()
	call := func(method, path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		return rec.Code, rec.Body.String()
	}
	unknownCode, unknown := call(http.MethodGet, "/api/admin/no-such-route")
	for _, route := range [][2]string{
		{http.MethodGet, "/api/admin/evals/datasets"},
		{http.MethodGet, "/api/admin/evals/evaluators"},
		{http.MethodGet, "/api/admin/evals/runs"},
		{http.MethodGet, "/api/admin/evals/queues"},
		{http.MethodGet, "/api/admin/evals/results"},
		{http.MethodPost, "/v1/scores"},
	} {
		if code, body := call(route[0], route[1]); code != unknownCode || body != unknown {
			t.Errorf("%s %s is served without the module: %d %s", route[0], route[1], code, body)
		}
	}
	// The core's own routes that the module's route list used to carry or
	// that hand over to it are still there.
	for _, route := range [][2]string{
		{http.MethodPost, "/v1/sessions/s1/close"},
		{http.MethodGet, "/v1/evaluators"},
		{http.MethodGet, "/api/admin/evaluation/settings"},
	} {
		if code, body := call(route[0], route[1]); code == unknownCode && body == unknown {
			t.Errorf("%s %s is gone without the module", route[0], route[1])
		}
	}
	// The evaluator API answers as with the flag off.
	if code, body := call(http.MethodGet, "/v1/evaluators"); code != http.StatusNotFound && code != http.StatusUnauthorized {
		t.Errorf("GET /v1/evaluators = %d %s", code, body)
	}
	// With no database the worker has nothing to run, and resuming runs is
	// a no-op.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.ResumeEvalRuns(ctx)
	select {
	case <-s.StartEvalWorker(ctx):
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not end without a database")
	}
}
