package gateway

import (
	"context"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/telemetry"
	"net/http"
	"time"
)

func (s *Server) quotaFinanceImportNative(w http.ResponseWriter, r *http.Request) {
	if !s.quotaFinanceReady(w, r, true) {
		return
	}
	var in struct {
		Version   *int64                          `json:"version"`
		Statement config.NativeQuotaBillingImport `json:"statement"`
	}
	if !decodeAdminJSON(w, r, &in, 520<<10) {
		return
	}
	if in.Version == nil || *in.Version < 0 {
		problem(w, 400, "invalid_version", "A nonnegative finance version is required")
		return
	}
	normalized, e := config.NormalizeNativeQuotaBilling(in.Statement)
	if e != nil {
		problem(w, 422, "invalid_native_billing_import", e.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	v, e := s.store.ImportQuotaBilling(ctx, normalized, *in.Version, telemetry.FromContext(r.Context()).RequestID)
	if e != nil {
		s.quotaFinanceError(w, r, e)
		return
	}
	adminJSONResponse(w, v)
}
