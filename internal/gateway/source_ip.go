package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/eehooks"
)

type sourceIPContextKey struct{}
type requestSourceIP struct {
	owner    *Server
	addr     netip.Addr
	invalid  bool
	internal bool
	enabled  bool
}
type sourceIPPolicy struct {
	enabled           bool
	valid             bool
	trusted, admin    []netip.Prefix
	maxHops, maxBytes int
}

var errManagedSourceProof = errors.New("managed key source policy proof unavailable")

func newSourceIPPolicy(c *config.Config) *sourceIPPolicy {
	p := &sourceIPPolicy{enabled: c.Features["source_ip_controls"], valid: true}
	p.maxHops, p.maxBytes = c.Server.SourceForwardingLimits()
	if p.maxHops < 1 || p.maxHops > 128 || p.maxBytes < 64 || p.maxBytes > 16384 {
		p.valid = false
		return p
	}
	load := func(raw []string, trust bool) ([]netip.Prefix, bool) {
		values, e := config.NormalizeSourceCIDRs(raw)
		if e != nil {
			return nil, false
		}
		out := make([]netip.Prefix, 0, len(values))
		for _, v := range values {
			n, _ := netip.ParsePrefix(v)
			if trust && n.Bits() == 0 {
				return nil, false
			}
			out = append(out, n)
		}
		return out, true
	}
	var ok bool
	p.trusted, ok = load(c.Server.TrustedProxies, true)
	p.valid = p.valid && ok
	p.admin, ok = load(c.Admin.AllowedSourceCIDRs, false)
	p.valid = p.valid && ok
	return p
}
func sourceContains(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
func sourcePeer(raw string) (netip.Addr, bool) {
	host, port, e := net.SplitHostPort(raw)
	if e != nil {
		return netip.Addr{}, false
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 0 || n > 65535 {
		return netip.Addr{}, false
	}
	ip, e := netip.ParseAddr(host)
	if e != nil {
		return netip.Addr{}, false
	}
	return ip.WithZone("").Unmap(), true
}
func (s *Server) withRequestSourceIP(r *http.Request) *http.Request {
	p := s.sourceIP
	if p == nil || !p.enabled {
		return r
	}
	if parent, ok := r.Context().Value(sourceIPContextKey{}).(requestSourceIP); ok {
		if parent.owner == s {
			return r
		}
		return r.WithContext(context.WithValue(r.Context(), sourceIPContextKey{}, requestSourceIP{owner: s, enabled: true, invalid: true}))
	}
	result := requestSourceIP{owner: s, enabled: true}
	if isInternalCall(r) {
		result.internal = true
		return r.WithContext(context.WithValue(r.Context(), sourceIPContextKey{}, result))
	}
	if !p.valid {
		result.invalid = true
		return r.WithContext(context.WithValue(r.Context(), sourceIPContextKey{}, result))
	}
	peer, ok := sourcePeer(r.RemoteAddr)
	if !ok {
		result.invalid = true
		return r.WithContext(context.WithValue(r.Context(), sourceIPContextKey{}, result))
	}
	result.addr = peer
	if sourceContains(p.trusted, peer) {
		values := r.Header.Values("X-Forwarded-For")
		if len(values) > p.maxHops {
			result.invalid = true
			return r.WithContext(context.WithValue(r.Context(), sourceIPContextKey{}, result))
		}
		if len(values) > 0 {
			total := len(values) - 1
			parts := make([]netip.Addr, 0, min(p.maxHops, 16))
			for _, line := range values {
				total += len(line)
				if total > p.maxBytes {
					result.invalid = true
					break
				}
				for _, part := range strings.Split(line, ",") {
					if len(parts) >= p.maxHops {
						result.invalid = true
						break
					}
					text := strings.Trim(part, " \t")
					ip, e := netip.ParseAddr(text)
					if e != nil || ip.Zone() != "" {
						result.invalid = true
						break
					}
					parts = append(parts, ip.Unmap())
				}
				if result.invalid {
					break
				}
			}
			if !result.invalid {
				for i := len(parts) - 1; i >= 0; i-- {
					result.addr = parts[i]
					if !sourceContains(p.trusted, result.addr) {
						break
					}
				}
			}
		}
	}
	return r.WithContext(context.WithValue(r.Context(), sourceIPContextKey{}, result))
}
func sourceOf(r *http.Request) (requestSourceIP, bool) {
	p, ok := r.Context().Value(sourceIPContextKey{}).(requestSourceIP)
	return p, ok && p.enabled
}
func inheritRequestSourceIP(ctx context.Context, parent *http.Request) context.Context {
	if source, ok := sourceOf(parent); ok {
		return context.WithValue(ctx, sourceIPContextKey{}, source)
	}
	return ctx
}
func protectedSourcePath(path string) bool {
	if path == "/v1/registry" || strings.HasPrefix(path, "/v1/registry/") || path == "/v1/hub" || strings.HasPrefix(path, "/v1/hub/") {
		return false
	}
	return administrativeSourcePath(path) || strings.HasPrefix(path, "/v1/") || strings.HasPrefix(path, "/v1beta/") || path == "/a2a" || strings.HasPrefix(path, "/a2a/") || path == "/ag-ui" || strings.HasPrefix(path, "/ag-ui/")
}
func administrativeSourcePath(path string) bool {
	return path == "/ui" || strings.HasPrefix(path, "/ui/") || path == "/api/admin" || strings.HasPrefix(path, "/api/admin/") || path == "/api/v1/admin" || strings.HasPrefix(path, "/api/v1/admin/") || path == "/scim/v2" || strings.HasPrefix(path, "/scim/v2/")
}
func (s *Server) admitRequestSourceIP(w http.ResponseWriter, r *http.Request) bool {
	p := s.sourceIP
	if p == nil || !p.enabled || !protectedSourcePath(r.URL.Path) {
		return true
	}
	source, ok := sourceOf(r)
	if !ok || source.invalid {
		sourceProblem(w, r, 400, "invalid_client_source", "Client source address cannot be validated")
		return false
	}
	if administrativeSourcePath(r.URL.Path) && len(p.admin) > 0 && (!source.addr.IsValid() || !sourceContains(p.admin, source.addr)) {
		sourceProblem(w, r, 403, "source_ip_forbidden", "Source network is not allowed")
		return false
	}
	return true
}
func sourceProblem(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	// The SCIM error envelope belongs to the Enterprise module; a
	// build without it has no SCIM routes and answers as everywhere else.
	if (r.URL.Path == "/scim/v2" || strings.HasPrefix(r.URL.Path, "/scim/v2/")) && eehooks.SCIMError != nil {
		// gateway:problem-policy source validation and CIDR ceilings return only expected 400/403 admission outcomes
		eehooks.SCIMError(w, status, "", message)
		return
	}
	// gateway:problem-policy source validation and CIDR ceilings return only expected 400/403 admission outcomes
	problem(w, status, code, message)
}
func (s *Server) enforceKeySourceIP(w http.ResponseWriter, r *http.Request, k *config.Key) bool {
	if s.sourceIP == nil || !s.sourceIP.enabled || len(k.AllowedSourceCIDRs) == 0 {
		return true
	}
	source, ok := sourceOf(r)
	normalized, e := config.NormalizeSourceCIDRs(k.AllowedSourceCIDRs)
	if e != nil {
		s.fail(w, r, 503, "source_policy_unavailable", "Key source policy unavailable", errManagedSourceProof)
		return false
	}
	if ok && source.internal && isInternalCall(r) && !source.addr.IsValid() {
		return true
	}
	if ok && !source.invalid && source.addr.IsValid() {
		for _, raw := range normalized {
			p, _ := netip.ParsePrefix(raw)
			if p.Contains(source.addr) {
				return true
			}
		}
	}
	// Authentication has already proved this identity. Retain only its safe
	// attribution for the request log; denial grants no caller, operation,
	// team policy, quota, durable receipt or upstream access.
	if u := usageFor(r); u != nil {
		u.principal, u.keyID, u.team = k.Principal, k.ID, k.Team
		u.syncIdentity()
	}
	problem(w, 403, "source_ip_forbidden", "Source network is not allowed")
	return false
}
func managedSourceProof(c *config.Config, k *config.Key, err error) (*config.Key, error) {
	if err == nil && k != nil && c.Features["source_ip_controls"] && !k.ManagedSourceCIDRProof {
		return nil, errManagedSourceProof
	}
	return k, err
}
func (s *Server) loggedClientIP(r *http.Request) string {
	if !s.current(r).Features["client_ip_logging"] {
		return ""
	}
	p, ok := sourceOf(r)
	if !ok || p.invalid || !p.addr.IsValid() {
		return ""
	}
	return p.addr.String()
}
func stripSourceIdentityHeaders(h http.Header) {
	for name := range h {
		if config.SourceIdentityHeader(name) {
			delete(h, name)
		}
	}
}
