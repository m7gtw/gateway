package gateway

import (
	"context"
)

// WithdrawReadiness makes readiness answer 503 while every request is still
// served normally. Load balancers learn of the withdrawal on their own
// schedule (a kube-proxy per node), so requests keep arriving for a while:
// serving them, instead of refusing them as draining, is what keeps a
// rollout free of client-visible errors. BeginDrain follows when the
// drain delay ends.
func (s *Server) WithdrawReadiness() { s.unready.Store(true) }

// stopping reports a shutdown from its first moment: background work (durable
// queues, batches, evaluation runs, live evaluation, purges, analytics copy)
// stops claiming and dispatching new items at SIGTERM. Unlike requests, it
// does not arrive through a load balancer, so the drain delay that keeps
// serving requests has nothing to wait for here; work it started would only
// be cancelled at the deadline and resumed, and paid for, on another replica.
func (s *Server) stopping() bool { return s.unready.Load() || s.draining.Load() }

// BeginDrain stops admission of new HTTP operations. Already admitted handlers
// continue until their request contexts or the HTTP server shutdown deadline ends.
func (s *Server) BeginDrain() { s.draining.Store(true) }

func (s *Server) CloseIdleConnections() {
	if m := s.exactCache.Load(); m != nil && m.remote != nil {
		_ = m.remote.Close()
	}
	s.providerNetworks.Load().retire()
	s.client.CloseIdleConnections()
	s.clientHTTP1.CloseIdleConnections()
	s.catalogClient.CloseIdleConnections()
}

// FlushLogDestinations sends what the log destinations still hold (ADR
// 0144), including sinks a reload replaced that are still sending, bounded
// by ctx, so a rollout does not lose the last batch.
func (s *Server) FlushLogDestinations(ctx context.Context) {
	s.logs.flush(ctx)
}
