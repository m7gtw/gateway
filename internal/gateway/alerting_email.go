package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/mcpclient"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// sendEmail delivers one alert over SMTP. Implicit TLS (smtps) or STARTTLS
// is required; plaintext is accepted only for loopback when the boot policy
// allows it (local testing). The destination passes the same IP guard as
// webhooks, and SMTP 4xx replies are retried while 5xx are final.
func (s *Server) sendEmail(ctx context.Context, c *config.Config, target string, p alertPayload, started time.Time) alertResult {
	finish := func(r alertResult) alertResult {
		r.LatencyMS = time.Since(started).Milliseconds()
		return r
	}
	d, err := config.ParseEmailDestination(target)
	if err != nil {
		return finish(alertResult{ErrorClass: "destination_rejected", Permanent: true})
	}
	policy := mcpclient.NetworkPolicy{AllowedPrivateCIDRs: s.base.Alerting.AllowedPrivateCIDRs, AllowLoopbackHTTP: s.base.Alerting.AllowLoopbackHTTP}
	mode := "starttls"
	if d.Scheme == "smtps" {
		mode = "implicit"
	}
	text := alertText(c, p)
	subject := text
	if len(subject) > 120 {
		subject = subject[:120]
	}
	span := telemetry.FromContext(ctx)
	correlation := ""
	if span.TraceID != "" {
		correlation = "X-Request-Id: " + headerSafe(span.RequestID) + "\r\ntraceparent: " + headerSafe(span.Traceparent()) + "\r\n"
	}
	message := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nX-Gateway-Event: %s\r\nX-Gateway-Delivery: %s\r\n%s\r\n%s\r\n",
		d.From, strings.Join(d.To, ", "), headerSafe(subject), time.Now().UTC().Format(time.RFC1123Z), headerSafe(p.Event), headerSafe(p.DeliveryID), correlation, text)
	err = smtpDeliver(ctx, smtpTarget{Host: d.Host, Port: d.Port, Mode: mode, PlainLoopbackFallback: s.base.Alerting.AllowLoopbackHTTP && isLoopbackHost(d.Host), Username: d.Username, Password: d.Password, From: d.From, To: d.To, Policy: policy}, []byte(message), alertSendTimeout)
	switch {
	case errors.Is(err, errSMTPDestination):
		return finish(alertResult{ErrorClass: "destination_rejected", Permanent: true})
	case errors.Is(err, errSMTPTLSRequired):
		return finish(alertResult{ErrorClass: "tls_required", Permanent: true})
	case err != nil:
		return finish(smtpFailure(err))
	}
	return finish(alertResult{Delivered: true})
}

func smtpFailure(err error) alertResult {
	var reply *textproto.Error
	if errors.As(err, &reply) {
		if reply.Code >= 500 {
			return alertResult{HTTPStatus: reply.Code, ErrorClass: "upstream_rejected", Permanent: true}
		}
		return alertResult{HTTPStatus: reply.Code, ErrorClass: "upstream_retryable"}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return alertResult{ErrorClass: "timeout"}
	}
	return alertResult{ErrorClass: "network"}
}

// headerSafe strips line breaks so alert text cannot inject mail headers.
func headerSafe(v string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(v)
}
