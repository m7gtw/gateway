package config

import (
	"fmt"
	"net"
	"net/url"
	"slices"
)

// validateMCPCredentialReuse checks the audience and reuse declarations of
// per-user OAuth servers. Reuse is never inferred from hosts,
// teams or a matching issuer: it is declared here and consented per user.
func (c *Config) validateMCPCredentialReuse() error {
	x := c.MCPExecution
	byID := map[string]MCPExecutionServer{}
	for _, s := range x.Servers {
		byID[s.ID] = s
	}
	for _, s := range x.Servers {
		o := s.OAuth
		if o == nil {
			continue
		}
		if o.Audience != "" {
			u, err := url.Parse(o.Audience)
			if err != nil {
				return fmt.Errorf("mcp_execution server %s: oauth audience must be an absolute https URI", s.ID)
			}
			ip := net.ParseIP(u.Hostname())
			if len(o.Audience) > 2048 || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || !(u.Scheme == "https" || x.AllowLoopbackHTTP && u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())) {
				return fmt.Errorf("mcp_execution server %s: oauth audience must be an absolute https URI", s.ID)
			}
			if o.OmitResource {
				return fmt.Errorf("mcp_execution server %s: oauth audience is sent as the resource and cannot be combined with omit_resource", s.ID)
			}
		}
		if o.ReuseFrom == "" {
			continue
		}
		src, ok := byID[o.ReuseFrom]
		switch {
		case o.ReuseFrom == s.ID:
			return fmt.Errorf("mcp_execution server %s: oauth reuse_from cannot name itself", s.ID)
		case !ok || src.Auth != MCPAuthPerUserOAuth || src.OAuth == nil:
			return fmt.Errorf("mcp_execution server %s: oauth reuse_from must name a per_user_oauth server with an oauth client", s.ID)
		case src.OAuth.ReuseFrom != "":
			return fmt.Errorf("mcp_execution server %s: oauth reuse_from cannot chain through %s", s.ID, src.ID)
		case o.ClientID == "" || o.ClientID != src.OAuth.ClientID:
			return fmt.Errorf("mcp_execution server %s: oauth reuse_from requires the same pre-registered client_id as %s", s.ID, src.ID)
		case o.Audience == "" || o.Audience != src.OAuth.Audience:
			return fmt.Errorf("mcp_execution server %s: oauth reuse_from requires the same audience as %s", s.ID, src.ID)
		case len(o.Scopes) == 0:
			return fmt.Errorf("mcp_execution server %s: oauth reuse_from requires explicit scopes", s.ID)
		}
		for _, scope := range o.Scopes {
			if !slices.Contains(src.OAuth.Scopes, scope) {
				return fmt.Errorf("mcp_execution server %s: oauth scope %q is not granted by %s", s.ID, scope, src.ID)
			}
		}
	}
	if c.Features["mcp_credential_reuse"] && !c.Features["mcp_user_oauth"] {
		return fmt.Errorf("mcp_credential_reuse requires mcp_user_oauth")
	}
	return nil
}
