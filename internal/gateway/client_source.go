package gateway

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
)

// The verified client address of an inference request, persisted
// apart from usage and financial records (store/client_source.go). Collection
// and reads need the client_source_metadata flag; erasure and the retention
// sweep do not, so turning the flag off stops collection and reads while the
// stored addresses still expire or can be erased.

// clientSourceReadable says whether this session may see addresses: global
// console roles always, team roles only with client_source_metadata.read
// team (their reads stay inside their memberships, as every log read does).
func (s *Server) clientSourceReadable(r *http.Request, session adminSession) bool {
	c := s.current(r)
	if !c.Features["client_source_metadata"] || s.store == nil {
		return false
	}
	if !corekit.ScopedConsoleRole(session.Role) {
		return true
	}
	return c.ClientSourceMetadata.EffectiveRead() == config.ClientSourceReadTeam
}

// recordClientSource stores the canonical address captured once by the
// source policy. It runs after the usage write and never alters it; a
// failure is logged and leaves the request and its usage unaffected. ctx
// bounds it with the rest of the job it belongs to (afterResponse, or a
// deferred usage write).
func (s *Server) recordClientSource(ctx context.Context, r *http.Request, c *config.Config, event store.UsageEvent) {
	if !c.Features["client_source_metadata"] || s.store == nil || event.KeyID == "" {
		return
	}
	p, ok := sourceOf(r)
	if !ok || p.invalid || p.internal || !p.addr.IsValid() {
		return
	}
	ctx, cancel := s.backgroundStoreContext(ctx, 1500*time.Millisecond)
	defer cancel()
	err := s.store.RecordClientSource(ctx, store.ClientSource{RequestID: event.RequestID, TraceID: event.TraceID, KeyID: event.KeyID, Team: event.Team, ClientIP: p.addr, ObservedAt: event.At}, c.ClientSourceMetadata.EffectiveRetentionDays())
	if err != nil {
		s.log.ErrorContext(r.Context(), "client_source_record_failed", "request_id", event.RequestID, "error", err)
	}
}

// parseClientPrefix accepts one address or CIDR and returns its canonical
// masked form. Prefixes shorter than /8 (IPv4) or /32 (IPv6) are refused so
// a filter or an erasure cannot sweep everything by accident.
func parseClientPrefix(raw string) (string, bool) {
	if raw == "" || len(raw) > 64 {
		return "", false
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		if addr.Zone() != "" {
			return "", false
		}
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()).String(), true
	}
	p, err := netip.ParsePrefix(raw)
	if err != nil || p.Addr().Zone() != "" {
		return "", false
	}
	if p.Addr().Is4In6() {
		if p.Bits() < 96 {
			return "", false
		}
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	p = p.Masked()
	if (p.Addr().Is4() && p.Bits() < 8) || (p.Addr().Is6() && p.Bits() < 32) {
		return "", false
	}
	return p.String(), true
}

// clientSourcesOf looks up the addresses of already-authorized events.
func (s *Server) clientSourcesOf(ctx context.Context, events []store.UsageEvent) (map[store.ClientSourceKey]string, error) {
	keys := make([]store.ClientSourceKey, 0, len(events))
	for _, e := range events {
		keys = append(keys, store.ClientSourceKey{RequestID: e.RequestID, TraceID: e.TraceID, KeyID: e.KeyID})
	}
	return s.store.ClientSourcesFor(ctx, keys)
}

// eraseClientSources (global administrators only) deletes the stored
// addresses of one request ID or inside one address/CIDR, and audits the
// count without repeating the erased address.
func (s *Server) eraseClientSources(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, true) {
		return
	}
	session, _ := s.readSession(r)
	if session.Role != "admin" {
		problem(w, 403, "role_forbidden", "Global administrator required")
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Client source storage unavailable", errNoStorage)
		return
	}
	var in struct {
		RequestID string `json:"request_id"`
		ClientIP  string `json:"client_ip"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	erasure := store.ClientSourceErasure{RequestID: in.RequestID}
	switch {
	case (in.RequestID == "") == (in.ClientIP == ""):
		problem(w, 400, "invalid_request", "Name exactly one of request_id or client_ip")
		return
	case in.RequestID != "" && !safeRequestID.MatchString(in.RequestID):
		problem(w, 400, "invalid_request_id", "Invalid request ID")
		return
	case in.ClientIP != "":
		prefix, ok := parseClientPrefix(in.ClientIP)
		if !ok {
			problem(w, 400, "invalid_client_ip", "client_ip must be an address or a CIDR of at least /8 (IPv4) or /32 (IPv6)")
			return
		}
		erasure.Prefix = prefix
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 10*time.Second)
	defer cancel()
	n, err := s.store.EraseClientSources(ctx, erasure, requestIDOf(r))
	if err != nil {
		s.failAs(w, r, "client_source_erase_failed", 503, "storage_unavailable", "Client source erasure unavailable", err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"deleted": n})
}

// runClientSourceRetention deletes expired addresses in bounded batches,
// whether or not collection is still enabled.
func (s *Server) runClientSourceRetention(ctx context.Context) {
	if s.store == nil {
		return
	}
	// Drain until a short batch or a 40 s budget inside the one-minute tick;
	// a backlog left after the budget is logged and resumes next tick.
	deadline := time.Now().Add(40 * time.Second)
	var total int64
	defer func() {
		if total > 0 {
			s.log.InfoContext(ctx, "client_source_retention", "deleted", total)
		}
	}()
	for {
		if time.Now().After(deadline) {
			s.log.WarnContext(ctx, "client_source_retention_backlog", "deleted", total)
			return
		}
		bounded, cancel := s.backgroundStoreContext(ctx, 5*time.Second)
		n, err := s.store.PurgeExpiredClientSources(bounded, 1000)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.log.ErrorContext(ctx, "client_source_retention_failed", "error", err)
			}
			return
		}
		total += n
		if n < 1000 {
			return
		}
	}
}
