package config

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MCPClientIdentity is how the gateway names itself to the authorization
// servers of per-user OAuth MCP servers: in its OAuth Client ID Metadata
// Document (MCP authorization, draft-ietf-oauth-client-id-metadata-document)
// and in RFC 7591 dynamic registration. Boot configuration; the console and
// the admin API show the effective values read-only.
type MCPClientIdentity struct {
	// Name is the client_name an authorization server shows on its consent
	// screen; empty takes the console branding's product name, else m7gtw.
	Name string `yaml:"name,omitempty"`
	// URI is client_uri, a page about the client; empty takes the
	// gateway's own public origin (the origin of oauth_redirect_url).
	// LogoURI is logo_uri; empty sends none. Both are absolute https URLs.
	URI     string `yaml:"uri,omitempty"`
	LogoURI string `yaml:"logo_uri,omitempty"`
	// MetadataDocument lets the gateway identify itself with its metadata
	// document URL as client_id when an authorization server advertises
	// client_id_metadata_document_supported; nil means true. False always
	// registers dynamically instead.
	MetadataDocument *bool `yaml:"metadata_document,omitempty"`
}

const (
	// MCPClientMetadataPath is where the gateway serves its client
	// metadata document, on the origin of mcp_execution.oauth_redirect_url.
	// It sits outside /api and /v1 so source-IP controls for the console
	// and the API never hide it from an authorization server.
	MCPClientMetadataPath = "/mcp/oauth/client-metadata.json"
	// The product's name, when neither the YAML nor the console branding
	// names the client.
	mcpClientDefaultName = "m7gtw"
	mcpClientNameMax     = 64
	mcpClientURLMax      = 512
)

// Sources of an effective client identity field.
const (
	MCPIdentitySourceYAML     = "yaml"
	MCPIdentitySourceBranding = "branding"
	MCPIdentitySourceDefault  = "default"
	MCPIdentitySourceGateway  = "gateway_origin"
	MCPIdentitySourceNone     = "none"
)

// MCPClientIdentityView is the effective identity with the source of each
// field, and whether and where the metadata document is served.
type MCPClientIdentityView struct {
	Name                string `json:"name"`
	NameSource          string `json:"name_source"`
	URI                 string `json:"uri,omitempty"`
	URISource           string `json:"uri_source"`
	LogoURI             string `json:"logo_uri,omitempty"`
	LogoURISource       string `json:"logo_uri_source"`
	MetadataDocument    bool   `json:"metadata_document"`
	MetadataDocumentURL string `json:"metadata_document_url,omitempty"`
}

// MetadataDocumentServed says whether the gateway publishes its document:
// an https redirect, and the global switch or one server's override on.
func (x MCPExecutionConfig) MetadataDocumentServed() bool {
	if x.ClientMetadataURL() == "" {
		return false
	}
	if x.ClientIdentity.MetadataDocumentEnabled() {
		return true
	}
	for _, s := range x.Servers {
		if s.OAuth != nil && s.OAuth.MetadataDocument != nil && *s.OAuth.MetadataDocument {
			return true
		}
	}
	return false
}

// MetadataDocumentEnabled is the effective metadata_document switch.
func (i MCPClientIdentity) MetadataDocumentEnabled() bool {
	return i.MetadataDocument == nil || *i.MetadataDocument
}

// ClientMetadataURL is the client_id of the metadata document: the
// redirect's origin and MCPClientMetadataPath. It is empty unless that
// origin is https, as the document's URL must be. Never derived from a
// request's Host header.
func (x MCPExecutionConfig) ClientMetadataURL() string {
	u, err := url.Parse(x.OAuthRedirectURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return "https://" + u.Host + MCPClientMetadataPath
}

// EffectiveClientIdentity resolves each field. The name: the YAML, else
// the console branding's product name (when console_branding is on), else
// m7gtw. client_uri: the YAML, else the gateway's own public origin.
// logo_uri: the YAML only. A default URL is never on another host than the
// gateway: authorization servers commonly accept registration only for
// client URLs on the redirect's trusted host (Keycloak's default Trusted
// Hosts policy refuses any other), so a product or branding URL elsewhere
// would break a registration that works without it.
func (x MCPExecutionConfig) EffectiveClientIdentity(b Branding, brandingOn bool) MCPClientIdentityView {
	id := x.ClientIdentity
	// metadata_document reports whether the document is in use at all: on
	// globally or for at least one server.
	v := MCPClientIdentityView{MetadataDocument: x.MetadataDocumentServed(), MetadataDocumentURL: x.ClientMetadataURL()}
	switch {
	case id.Name != "":
		v.Name, v.NameSource = id.Name, MCPIdentitySourceYAML
	case brandingOn && b.ProductName != "":
		v.Name, v.NameSource = b.ProductName, MCPIdentitySourceBranding
	default:
		v.Name, v.NameSource = mcpClientDefaultName, MCPIdentitySourceDefault
	}
	switch u, err := url.Parse(x.OAuthRedirectURL); {
	case id.URI != "":
		v.URI, v.URISource = id.URI, MCPIdentitySourceYAML
	case err == nil && x.OAuthRedirectURL != "" && u.Host != "" && u.User == nil:
		v.URI, v.URISource = u.Scheme+"://"+u.Host, MCPIdentitySourceGateway
	default:
		v.URISource = MCPIdentitySourceNone
	}
	v.LogoURISource = MCPIdentitySourceNone
	if id.LogoURI != "" {
		v.LogoURI, v.LogoURISource = id.LogoURI, MCPIdentitySourceYAML
	}
	return v
}

func validClientIdentityURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == "" && len(raw) <= mcpClientURLMax && !strings.ContainsAny(raw, " \r\n\t\\\"")
}

func (i MCPClientIdentity) validate() error {
	if i.Name != "" {
		if strings.TrimSpace(i.Name) != i.Name || utf8.RuneCountInString(i.Name) > mcpClientNameMax || strings.IndexFunc(i.Name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0 || !utf8.ValidString(i.Name) {
			return errors.New("mcp_execution.client_identity.name must be 1-64 characters without surrounding spaces, control or invisible format characters")
		}
	}
	if i.URI != "" && !validClientIdentityURL(i.URI) {
		return errors.New("mcp_execution.client_identity.uri must be an absolute https URL of at most 512 bytes, without credentials or fragment")
	}
	if i.LogoURI != "" && !validClientIdentityURL(i.LogoURI) {
		return errors.New("mcp_execution.client_identity.logo_uri must be an absolute https URL of at most 512 bytes, without credentials or fragment")
	}
	return nil
}
