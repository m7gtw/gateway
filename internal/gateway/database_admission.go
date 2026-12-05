package gateway

import (
	"context"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// admissionContext bounds one database step of an inference request's
// admission (managed key and JWT identity lookup, team and organization
// ceilings, entitlements, rate limits, budget precheck and reservation, the
// durable receipt, realtime and video admission) or of its quota settlement by
// storage.database.admission_timeout. The bound stays fail-closed:
// each caller refuses the request when the step does not finish in time,
// and the provider is not called. A Server built without New (tests) uses
// the parameter's default.
func (s *Server) admissionContext(parent context.Context) (context.Context, context.CancelFunc) {
	d := s.databaseAdmission
	if d <= 0 {
		d = config.DatabaseConfig{}.AdmissionBound()
	}
	return context.WithTimeout(parent, d)
}

// usageWriteTimeout bounds the usage event write at the end of a request.
// A single charge also settles the quota reservation in that
// write, so it gets the settlement's bound, admission_timeout, like the
// separate settlement it replaces: with a far database and a raised bound,
// a shorter one would fall back to settleQuotaSeparately and lose the event.
func (s *Server) usageWriteTimeout(settlesQuota bool) time.Duration {
	if !settlesQuota {
		return 1500 * time.Millisecond
	}
	if s.databaseAdmission > 0 {
		return s.databaseAdmission
	}
	return config.DatabaseConfig{}.AdmissionBound()
}
