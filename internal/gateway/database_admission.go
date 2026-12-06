package gateway

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// databaseBounds are the named bounds of a database step this process
// applies (storage.database.admission_timeout, admin_timeout,
// background_timeout and startup_timeout): captured from the YAML in New
// and replaced once, at boot, by a console override (AdoptBootSettings).
// They are atomic because background workers may already read them while
// the boot adopts the override. Zero means a Server built without New, and
// the parameter's default applies.
type databaseBounds struct {
	admission, admin, background, startup atomic.Int64
}

func (b *databaseBounds) set(p config.DatabaseConfig) {
	b.admission.Store(int64(p.AdmissionBound()))
	b.admin.Store(int64(p.AdminBound()))
	b.background.Store(int64(p.BackgroundBound()))
	b.startup.Store(int64(p.StartupBound()))
}

func boundOr(v *atomic.Int64, fallback func(config.DatabaseConfig) time.Duration) time.Duration {
	if d := time.Duration(v.Load()); d > 0 {
		return d
	}
	return fallback(config.DatabaseConfig{})
}

// admissionContext bounds one database step of an inference request's
// admission (managed key and JWT identity lookup, team and organization
// ceilings, entitlements, rate limits, the customer the request names,
// budget precheck and reservation, the durable receipt, realtime and video
// admission) or of its quota settlement by
// storage.database.admission_timeout. The bound stays fail-closed:
// each caller refuses the request when the step does not finish in time,
// and the provider is not called. The bound includes the wait for a pool
// connection; admission may use the connections reserved for it
// (storage.database.admission_reserved_connections).
func (s *Server) admissionContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, s.admissionBound())
	return store.WithStepClass(ctx, store.StepAdmission), cancel
}

// admissionBound is storage.database.admission_timeout, or its default for
// a Server built without New.
func (s *Server) admissionBound() time.Duration {
	return boundOr(&s.databaseBounds.admission, config.DatabaseConfig.AdmissionBound)
}

// adminStoreContext bounds one database step of an administrative request
// (a console or admin API read or write) by its own budget, or by
// storage.database.admin_timeout when that is larger (left out, 5 s or
// admission_timeout when larger): where an operator raised the bound for a
// far or busy database, every console step gets the room, and none gets
// less than its own budget. The step's connections come
// from the console's share of the pool (admin_max_connections), and the
// wait for one counts inside the bound.
func (s *Server) adminStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, max(own, s.adminBound()))
	return store.WithStepClass(ctx, store.StepAdmin), cancel
}

// adminBound is storage.database.admin_timeout, or its default.
func (s *Server) adminBound() time.Duration {
	return boundOr(&s.databaseBounds.admin, config.DatabaseConfig.AdminBound)
}

// backgroundStoreContext bounds one database step of a background job
// (worker, sweep, alert evaluation, retention, flush) by its own budget,
// or by storage.database.background_timeout when that is larger. Neither
// admission_timeout nor admin_timeout raises it, and its connections come
// from the background share of the pool (background_max_connections): when
// the database is slow, background work gives way first, and the job
// yields and tries again on its next tick.
func (s *Server) backgroundStoreContext(parent context.Context, own time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, max(own, s.backgroundBound()))
	return store.WithStepClass(ctx, store.StepBackground), cancel
}

// backgroundBound is storage.database.background_timeout, or its default.
func (s *Server) backgroundBound() time.Duration {
	return boundOr(&s.databaseBounds.background, config.DatabaseConfig.BackgroundBound)
}

// StartupStoreContext bounds one database step of the boot, before the
// gateway serves (declared configuration, the first control read), by
// storage.database.startup_timeout.
func (s *Server) StartupStoreContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, boundOr(&s.databaseBounds.startup, config.DatabaseConfig.StartupBound))
}

// usageWriteTimeout bounds the usage event write at the end of a request,
// and the fallback write of a single charge that did not commit: never
// below the admission bound, which the request's own admission steps had.
// A single charge also settles the quota reservation in that write, like
// the separate settlement it replaces; with a far database and a raised
// bound, a shorter one would fall back to settleQuotaSeparately and leave
// the event to the deferred writer (usage_retry.go).
func (s *Server) usageWriteTimeout() time.Duration {
	return max(1500*time.Millisecond, s.admissionBound())
}

// usageWriteContext bounds one usage write by usageWriteTimeout, in the
// admission class: the write that records (and, for a single charge,
// settles) what a served request cost takes the connections reserved for
// admission too, so console and background work that fills the rest of a
// small pool never sends it to the deferred writer.
func (s *Server) usageWriteContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, s.usageWriteTimeout())
	return store.WithStepClass(ctx, store.StepAdmission), cancel
}

// adoptDatabaseStepBounds applies, at boot, the stored console override of
// the step bounds when boot_settings_management is on (precedence: console
// override, then YAML, then default), and logs the effective bounds and
// every cross-check warning once. Called by AdoptBootSettings under
// controlMu, on the configurations it is about to publish.
func (s *Server) adoptDatabaseStepBounds(manage bool, base, next *config.Config) error {
	var override *config.DatabaseStepBounds
	if manage {
		override = s.databaseBoundsDesired
	}
	adopted, err := base.Storage.Database.AdoptStepBounds(override)
	if err != nil {
		return err
	}
	base.Storage.Database = adopted
	if next.Storage.Database, err = next.Storage.Database.AdoptStepBounds(override); err != nil {
		return err
	}
	s.databaseBounds.set(adopted)
	view := adopted.SettingsView(override, manage)
	attrs := []any{}
	for _, row := range view.Settings[:3] {
		attrs = append(attrs, row.Key, row.Value, row.Key+".source", row.Source)
		// A derived admin_timeout (left out, raised to admission_timeout)
		// is logged with what it was derived from, once, here.
		if row.Source == "derived" && row.DerivedFrom != nil {
			attrs = append(attrs, row.Key+".derived_from", *row.DerivedFrom)
		}
	}
	s.log.Info("database_step_bounds", attrs...)
	for _, w := range view.Warnings {
		s.log.Warn("database_bound_warning", "check", w.Check, "setting", w.Setting, "value", w.Value, "bound", w.Bound, "bound_value", w.BoundValue)
	}
	return nil
}
