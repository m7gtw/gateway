package gateway

import (
	"context"
	"errors"
)

var errPromptControlBusy = errors.New("prompt control synchronization is busy")

// refreshPromptControl refuses contention before doing I/O. New prompt routes
// must not wait on the legacy mutex after their request has been cancelled.
// The snapshot publication and controller effects are otherwise unchanged.
func (s *Server) refreshPromptControl(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.controlRepository() == nil {
		return s.finishControlRefresh(ctx, nil)
	}
	if !s.controlMu.TryLock() {
		return errPromptControlBusy
	}
	err := func() error {
		defer s.controlMu.Unlock()
		return s.refreshControlSnapshotLocked(ctx)
	}()
	return s.finishControlRefresh(ctx, err)
}
