package gateway

import (
	"context"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// admissionContext bounds one database step of an inference request's
// admission (managed key and JWT identity lookup, team and organization
// ceilings, entitlements, rate limits, the customer the request names,
// budget precheck and reservation, the durable receipt, realtime and video
// admission) or of its quota settlement by
// storage.database.admission_timeout. The bound stays fail-closed:
// each caller refuses the request when the step does not finish in time,
// and the provider is not called. A Server built without New (tests) uses
// the parameter's default.
func (s *Server) admissionContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, s.admissionBound())
}

// admissionBound is storage.database.admission_timeout, or its default for
// a Server built without New.
func (s *Server) admissionBound() time.Duration {
	if s.databaseAdmission > 0 {
		return s.databaseAdmission
	}
	return config.DatabaseConfig{}.AdmissionBound()
}

// adminStoreContext bounds one database step of an administrative request
// (a console or admin API read or write) by its own budget, or by
// storage.database.admission_timeout when that is larger: where an operator
// raised the admission bound for a far or busy database, administrative
// steps get the same room, and none gets less than its own budget.
func (s *Server) adminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, max(own, s.admissionBound()))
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
	return s.admissionBound()
}
