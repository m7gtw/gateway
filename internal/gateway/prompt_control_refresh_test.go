package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/m7gtw/gateway/internal/controlrepo"
)

type promptControlReader struct {
	controlReaderFixture
	calls int
}

func (r *promptControlReader) ControlSnapshot(ctx context.Context) (controlrepo.Snapshot, error) {
	r.calls++
	return r.controlReaderFixture.ControlSnapshot(ctx)
}

func TestPromptControlRefreshRefusesHeldControlWithoutIO(t *testing.T) {
	s, _ := adminFixture(t)
	s.base.Storage.DatabaseURLEnv = "TEST_PROMPT_CONTROL_REPOSITORY_DATABASE"
	t.Setenv("TEST_PROMPT_CONTROL_REPOSITORY_DATABASE", "postgres://fixture@127.0.0.1/unused")
	reader := &promptControlReader{controlReaderFixture: controlReaderFixture{snapshot: controlrepo.Snapshot{Version: 1}}}
	s.SetControlRepository(reader)
	before, version := s.config.Load(), s.version.Load()
	s.controlMu.Lock()
	// Same-goroutine invocation: a blocking Lock here is a deterministic deadlock,
	// not a timing assertion or a race against the holder's release.
	err := s.refreshPromptControl(t.Context())
	s.controlMu.Unlock()
	if !errors.Is(err, errPromptControlBusy) || reader.calls != 0 || s.config.Load() != before || s.version.Load() != version {
		t.Fatal("contended prompt refresh performed I/O or changed admitted state")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(s.refreshPromptControl(ctx), context.Canceled) || reader.calls != 0 {
		t.Fatal("cancelled prompt refresh performed control I/O")
	}
	if err = s.refreshPromptControl(t.Context()); err != nil || reader.calls != 1 || s.version.Load() != 1 {
		t.Fatal("uncontended prompt refresh did not use the existing publication path", err)
	}
	accepted := s.config.Load()
	reader.failure = errors.New("controlled repository failure")
	if s.refreshPromptControl(t.Context()) == nil || s.config.Load() != accepted || s.version.Load() != 1 {
		t.Fatal("failed prompt refresh replaced the last accepted configuration")
	}
}
