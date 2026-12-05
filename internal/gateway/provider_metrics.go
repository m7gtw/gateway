package gateway

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/telemetry"
)

// Model server metrics (provider_metrics_scrape). A self-hosted model
// server (vLLM, llama.cpp) publishes Prometheus series the gateway cannot
// observe from outside: its queue, its cache, its batch. With the flag on,
// a worker scrapes every provider that declares metrics_path and keeps the
// last good answer; /metrics, and through it the OTLP metrics exporter,
// then carry those series with a provider label.
//
// The trust boundary (internal ADR):
//   - Where: the origin of the provider's own base_url plus metrics_path,
//     never another host; redirects are not followed. The call goes through
//     the provider's captured network profile (proxy, CA, mTLS).
//   - What is sent: a GET with no body, no client header and no credential,
//     unless the connection sets metrics_credential, which sends its one
//     static bearer secret to the host that already receives it.
//   - What comes back: text the gateway does not control. It is bounded in
//     size, parsed by a fixed grammar and filtered by an allowlist of name
//     prefixes and a series limit before anything is kept; it is never
//     logged and never interpreted as usage, health or routing input.
//
// Scope: process. Every replica scrapes and exports on its own; the series
// are infrastructure facts of an operator-owned connection, with no key,
// principal, team, organization or request in them, so they are global.

// providerMetricsWorkers bounds the scrapes in flight in one cycle.
const providerMetricsWorkers = 4

// Fixed reasons of a failed scrape; nothing from the server's answer.
const (
	scrapeTransport  = "transport"
	scrapeTimeout    = "timeout"
	scrapeStatus     = "status"
	scrapeTooLarge   = "too_large"
	scrapeRedirect   = "redirect"
	scrapeCredential = "credential"
	scrapeInvalid    = "invalid_answer"
	scrapeEmpty      = "empty_answer"
)

// StartProviderMetrics runs the scrape worker until ctx ends. It reads the
// flag and the settings on every cycle: turning the flag off forgets every
// scraped series at the next cycle.
func (s *Server) StartProviderMetrics(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer corekit.RecoverWorker(s.log, "StartProviderMetrics")
		defer close(done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			s.scrapeProviderMetrics(ctx)
			timer.Reset(s.config.Load().ProviderMetrics.IntervalDuration())
		}
	}()
	return done
}

// scrapeProviderMetrics is one cycle: every opted-in provider once, at most
// providerMetricsWorkers at a time.
func (s *Server) scrapeProviderMetrics(parent context.Context) {
	if s.providerMetrics == nil {
		return
	}
	request := s.withProviderNetworkSnapshot((&http.Request{Header: make(http.Header)}).WithContext(parent))
	c := s.current(request)
	if !c.Features["provider_metrics_scrape"] {
		s.providerMetrics.Retain(nil)
		return
	}
	var targets []*config.Provider
	ids := []string{}
	for i := range c.Providers {
		// A replica of a local inference pool is not called at all while
		// that flag is off.
		if p := &c.Providers[i]; p.MetricsPath != "" && len(targets) < config.MaxProviderMetricsTargets && (p.Source != config.LocalInferenceSource || c.Features["local_inference"]) {
			targets = append(targets, p)
			ids = append(ids, p.ID)
		}
	}
	s.providerMetrics.Retain(ids)
	settings := c.ProviderMetrics
	queue := make(chan *config.Provider)
	var wg sync.WaitGroup
	for range min(providerMetricsWorkers, len(targets)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer corekit.RecoverWorker(s.log, "providerMetricsScrape")
			for p := range queue {
				s.scrapeProvider(request.Context(), p, settings)
			}
		}()
	}
	for _, p := range targets {
		select {
		case <-parent.Done():
		case queue <- p:
			continue
		}
		break
	}
	close(queue)
	wg.Wait()
}

func (s *Server) scrapeProvider(parent context.Context, p *config.Provider, settings config.ProviderMetricsConfig) {
	ctx, cancel := context.WithTimeout(parent, settings.TimeoutDuration())
	defer cancel()
	body, reason, err := s.fetchProviderMetrics(ctx, p)
	now := time.Now().UTC()
	if reason == "" {
		families, kept, dropped, parseErr := telemetry.ParseProviderMetrics(body, settings.AllowedPrefixes(), settings.SeriesLimit())
		switch {
		case parseErr != nil:
			reason, err = scrapeInvalid, parseErr
		case kept == 0 && dropped == 0:
			// Nothing the allowlist admits: most likely the wrong path or
			// the wrong prefixes, which should not read as a healthy scrape.
			reason = scrapeEmpty
		default:
			s.providerMetrics.Succeeded(p.ID, now, families, kept, dropped)
			return
		}
	}
	if parent.Err() != nil {
		return // shutting down: not the provider's failure
	}
	// Logged on the transition only, so a server that stays down does not
	// write a line every interval.
	if s.providerMetrics.Failed(p.ID, now, reason) {
		s.log.WarnContext(parent, "provider_metrics_scrape_failed", "provider", p.ID, "reason", reason, "error", upstreamCause(err))
	}
}

// fetchProviderMetrics makes the one outbound call. It returns the answer's
// body, or a fixed reason and the cause for the log.
func (s *Server) fetchProviderMetrics(ctx context.Context, p *config.Provider) ([]byte, string, error) {
	target, err := config.ProviderMetricsURL(*p)
	if err != nil {
		return nil, scrapeTransport, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil) // #nosec G704 -- the operator's provider origin plus its validated metrics_path
	if err != nil {
		return nil, scrapeTransport, err
	}
	req.Header.Set("Accept", "text/plain")
	// No transparent decoding surprises: the size bound is on what is read.
	req.Header.Set("Accept-Encoding", "identity")
	if p.MetricsCredential {
		captured, credentialErr := primaryCredentialProvider(p)
		if credentialErr != nil || captured == nil {
			return nil, scrapeCredential, credentialErr
		}
		secret := captured.APIKey
		if secret == "" {
			secret = config.Secret(captured.APIKeyEnv)
		}
		if secret == "" || captured.AuthType() != "bearer" || captured.HasCredentialPool() {
			return nil, scrapeCredential, errors.New("no static bearer secret")
		}
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	selected, release, err := s.providerNetworkClient(ctx, p)
	if err != nil {
		return nil, scrapeTransport, err
	}
	defer release()
	// A copy, so the shared client is not changed; a redirect is refused,
	// since it would move the call (and the credential) to another place.
	client := *selected
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req) // #nosec G704 -- configured provider origin
	if err != nil {
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
			return nil, scrapeTimeout, err
		}
		return nil, scrapeTransport, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, scrapeRedirect, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, scrapeStatus, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, telemetry.ProviderMetricsMaxBody+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, scrapeTimeout, err
		}
		return nil, scrapeTransport, err
	}
	if len(body) > telemetry.ProviderMetricsMaxBody {
		return nil, scrapeTooLarge, nil
	}
	return body, "", nil
}

// writeProviderMetrics adds the scraped series to /metrics while the flag
// is on.
func (s *Server) writeProviderMetrics(w io.Writer, c *config.Config) {
	if s.providerMetrics == nil || !c.Features["provider_metrics_scrape"] {
		return
	}
	s.providerMetrics.Write(w)
}

// providerMetricsStatus is one provider's scrape state for the admin API,
// or nil when the flag is off or the provider is not scraped.
func (s *Server) providerMetricsStatus(c *config.Config, id string) *telemetry.ProviderMetricsStatus {
	if s.providerMetrics == nil || !c.Features["provider_metrics_scrape"] {
		return nil
	}
	for _, status := range s.providerMetrics.Statuses() {
		if status.Provider == id {
			return &status
		}
	}
	return nil
}

// providerMetricsSettingsView is the effective provider_metrics block for
// the admin API and the console: the values the worker uses on its next
// cycle, defaults filled in, and where they are changed.
func providerMetricsSettingsView(c *config.Config) map[string]any {
	m := c.ProviderMetrics
	return map[string]any{
		"enabled":          c.Features["provider_metrics_scrape"],
		"interval":         m.IntervalDuration().String(),
		"timeout":          m.TimeoutDuration().String(),
		"max_series":       m.SeriesLimit(),
		"allow":            m.AllowedPrefixes(),
		"max_body_bytes":   telemetry.ProviderMetricsMaxBody,
		"max_providers":    config.MaxProviderMetricsTargets,
		"source":           "yaml",
		"restart_required": false,
	}
}
