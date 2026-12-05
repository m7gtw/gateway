package evals

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/gateway"
	"github.com/m7gtw/gateway/internal/gatewaytest"
)

// The hosts of these tests. statelessModule is the module on the gateway's
// own host without a server: what reads no state works, anything else
// panics and so names the missing piece. moduleOn is the module on a real
// gateway built from a configuration, without a database.

func statelessModule() *module {
	return &module{gatewaytest.BareHost(gateway.New).(eehooks.EvalsHost)}
}

// zeroModule is the module on a gateway with an empty configuration.
func zeroModule() *module { return statelessModule() }

func moduleOn(t testing.TB, c *config.Config, log *slog.Logger) *module {
	t.Helper()
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	m := &module{gatewaytest.Host(gatewaytest.Build(t, gateway.New, c, log)).(eehooks.EvalsHost)}
	t.Cleanup(func() {
		if st := m.st().evaluatorRuntime.Load(); st != nil && st.code != nil && st.code.engine != nil {
			st.code.engine.Close(context.Background())
		}
	})
	return m
}

// syncBuffer is a log destination a test reads while the module writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for", what)
}
