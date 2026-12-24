package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"github.com/m7gtw/gateway/internal/telemetry"
	"time"
)

func (s *Server) StartKeyLifecycle(parent context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer corekit.RecoverWorker(s.log, "keyLifecycle")
		for {
			if parent.Err() != nil {
				return
			}
			s.runKeyLifecycle(parent)
			timer := time.NewTimer(s.config.Load().EffectiveKeySecurity().KeyLifecycle.IntervalDuration())
			select {
			case <-parent.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return done
}
func (s *Server) runKeyLifecycle(parent context.Context) {
	c := s.config.Load()
	if s.store == nil || (!c.Features["scheduled_key_rotation"] && !c.Features["key_expiry_warnings"] && !c.Features[config.EventWebhooksFlag]) {
		return
	}
	ctx, cancel := context.WithTimeout(parent, c.EffectiveKeySecurity().KeyLifecycle.StateTimeoutDuration())
	defer cancel()
	version, e := s.resilienceVersion(c)
	root := telemetry.NewRoot("")
	root.RequestID = "key-lifecycle-" + root.SpanID
	ctx = telemetry.ContextWithSpan(ctx, root)
	if e != nil {
		s.log.WarnContext(ctx, "key_lifecycle_snapshot_unavailable", "error_class", "configuration_changed")
		return
	}
	catalog, e := config.CompiledEnterpriseCatalog()
	if e != nil {
		s.log.ErrorContext(ctx, "key_lifecycle_failed", "error_class", "license_catalog_unavailable")
		return
	}
	if len(catalog.Features) > 0 {
		ctx = store.WithEntitlementGrantVersion(ctx, version, c.License.Trial.LicenseID, enterpriseRights(catalog)...)
	}
	ctx = store.WithEntitlementGrantGuard(ctx, entitlementLicenseGuard(c, catalog))
	ctx = store.WithKeySecurityContext(s.customRoleContext(ctx), c, version)
	started := time.Now()
	result, e := s.store.RunKeyLifecycle(ctx)
	if result.Activated > 0 {
		s.forgetUnknownKeys()
	}
	if e != nil && parent.Err() == nil {
		s.log.ErrorContext(ctx, "key_lifecycle_failed", "error_class", safeResilienceCause(e))
	}
	for _, event := range result.Events {
		span := keyLifecycleSpan(event)
		eventCtx := telemetry.ContextWithSpan(ctx, span)
		s.log.InfoContext(eventCtx, "key_lifecycle_action", "action", event.Action, "key_id", event.KeyID, "credential_id", event.CredentialID, "correlation_id", span.RequestID)
		if s.tracer != nil {
			s.tracer.Record(telemetry.Span{Context: span, Name: "key.lifecycle." + event.Action, Kind: 1, Started: started, Ended: time.Now(), StatusCode: 200, RequestID: span.RequestID})
		}
	}
}
func keyLifecycleSpan(event store.KeyLifecycleEvent) telemetry.SpanContext {
	incoming := "00-" + event.TraceID + "-" + event.SpanID + "-01"
	span := telemetry.NewRoot(incoming)
	span.RequestID = event.RequestID
	if span.RequestID == "" {
		span.RequestID = store.KeyLifecycleOperationID(event.KeyID, event.Version)
	}
	return span
}
