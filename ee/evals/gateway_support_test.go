package evals

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
	"github.com/m7gtw/gateway/internal/store"
)

// The tests in the *_gateway_test.go files drive a whole gateway on
// PostgreSQL and, in the middle of that, call one step of this
// module or change one of its bounds. They build that gateway with the
// fixtures the gateway's own tests use (internal/gatewaytest), under the
// names below.

// TestMain migrates the template database before the first test and drops
// it after the last (gatewaytest.Main).
func TestMain(m *testing.M) { gatewaytest.Main(m) }

// moduleOf is the evaluation family on a running gateway.
func moduleOf(s *gateway.Server) *module {
	return &module{gatewaytest.Host(s).(eehooks.EvalsHost)}
}

// editConfig changes the running configuration of s in place. Only between
// the requests of a gateway that runs no worker: nothing else reads the
// configuration then.
func editConfig(s *gateway.Server, change func(*config.Config)) { change(gatewaytest.Running(s)) }

func ownershipFixture(t *testing.T, upstream string) (*gateway.Server, *store.Store, string) {
	return gatewaytest.OwnershipFixture(t, gateway.New, upstream)
}

func adminRequest(s *gateway.Server, method, path, cookie, csrf, body string) *httptest.ResponseRecorder {
	return gatewaytest.AdminRequest(s, method, path, cookie, csrf, body)
}

// fixtureSQL is a connection to the database of the test's ownership
// fixture, for the rows a test plants and the counts it reads.
func fixtureSQL(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_OWNERSHIP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// chatUpstream is a provider that answers every chat completion with text.
func chatUpstream(t *testing.T, text string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "c1", "object": "chat.completion", "model": in.Model,
			"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": text}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// helperRow is the request log row of a helper call, once it is written.
type helperRow struct{ origin, kind, parent, team string }

func helperRowOf(t *testing.T, sql *pgx.Conn, requestID string) helperRow {
	t.Helper()
	var row helperRow
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := sql.QueryRow(context.Background(), `SELECT coalesce(origin,''),coalesce(helper_kind,''),coalesce(parent_request_id,''),team FROM gateway_usage_events WHERE request_id=$1`, requestID).Scan(&row.origin, &row.kind, &row.parent, &row.team)
		if err == nil {
			return row
		}
		if !errors.Is(err, pgx.ErrNoRows) || time.Now().After(deadline) {
			t.Fatal("the request log row of", requestID, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
