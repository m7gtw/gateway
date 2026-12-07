package gateway

import (
	"context"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/telemetry"
)

var quotaNativeRequestID = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// quotaProviderReceiptTimeout bounds the receipt write below. It is a
// variable so a test that asserts the receipt can raise it: on a loaded
// machine one write can miss the second and leave no receipt, which is the
// designed outcome on the relay path and not what such a test checks.
var quotaProviderReceiptTimeout = time.Second

// Only a provider response supplies this identity. Client correlation headers
// are deliberately not candidates for evidence of a provider charge.
func (s *Server) observeQuotaProviderReceipt(r *http.Request, response *http.Response, profile string) {
	u := usageFor(r)
	if u == nil || u.quota == nil || response == nil || s.quotaRepository() == nil || !s.current(r).Features["quota_finance"] {
		return
	}
	var header string
	switch profile {
	case "messages":
		header = "Request-Id"
	case "chat", "responses", "embeddings", "images", "image_edits", "audio_transcriptions", "audio_speech", "video", "rerank":
		header = "X-Request-Id"
	}
	values := response.Header.Values(header)
	if len(values) != 1 {
		return
	}
	native := values[0]
	if !quotaNativeRequestID.MatchString(native) {
		return
	}
	// This write runs after the provider answered and before its headers
	// are relayed (observeDurableResponse), so it sits inside the time to
	// the first byte or token of every response with quota_finance on. Its
	// bound stays a short, fixed latency cap on purpose, below the
	// admission bound: a slow database delays the answer by at most this
	// second, and a receipt it does not take is only logged, since the
	// reservation still settles from the measured usage.
	// timeout-policy:fixed a latency cap on the relay path, below the admission bound on purpose (see above)
	ctx, cancel := context.WithTimeout(context.Background(), quotaProviderReceiptTimeout)
	cancel = s.watchStep(ctx, "quota_provider_receipt", cancel)
	defer cancel()
	if err := s.quotaRepository().RecordQuotaProviderReceipt(ctx, u.quota.reservation.ID, native); err != nil {
		s.log.ErrorContext(r.Context(), "quota_provider_receipt_failed", "request_id", telemetry.FromContext(r.Context()).RequestID, "error", err)
	}
}
