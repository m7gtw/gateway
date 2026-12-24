package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/controlrepo"
	"time"
)

type providerDeadlineRepository struct {
	controlrepo.Repository
	deadline time.Duration
}

func (p *providerDeadlineRepository) ControlSnapshot(ctx context.Context) (controlrepo.Snapshot, error) {
	if deadline, ok := ctx.Deadline(); ok {
		p.deadline = deadline.Sub(time.Now())
	}
	<-ctx.Done()
	return controlrepo.Snapshot{}, ctx.Err()
}
