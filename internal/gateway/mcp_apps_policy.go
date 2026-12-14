package gateway

import (
	"encoding/base64"
	"encoding/json"
	"mime"
	"strings"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/config"
)

// The content policy of an app document (mcp_execution.apps). It is one
// pure step between whoever produced a ui:// HTML document and the client
// that will render it: it takes the document and its declared _meta.ui and
// returns what may be served, or the code of the refusal. It knows nothing
// of where the document came from, so every source of app documents passes
// the same check.
//
// The gateway does not rewrite or sanitize the HTML: the sandboxed frame,
// and the content security policy built from the declared domains, are the
// host's. What the policy decides is which declarations reach the host.

// appDocument is one HTML document with what it declares about itself. A
// document arrives as text or as a base64 blob; an admitted one is text.
type appDocument struct {
	MIMEType string
	Text     *string
	Blob     *string
	// UI is the document's _meta.ui, nil when it declares nothing.
	UI json.RawMessage
}

// appCSPDomains are the members of _meta.ui.csp that name origins.
var appCSPDomains = []string{"connectDomains", "resourceDomains", "frameDomains", "baseUriDomains"}

// admitAppMeta applies the policy to a declared _meta.ui: every origin of
// its csp must fall within allowed_domains, and permissions leave unless
// the policy passes them. It returns the _meta.ui to serve (nil for none),
// or the refusal code. Members the policy does not govern (domain,
// prefersBorder and any later ones) are kept as written.
func admitAppMeta(policy config.MCPAppsConfig, ui json.RawMessage) (json.RawMessage, string) {
	if len(ui) == 0 {
		return nil, ""
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(ui, &members) != nil || members == nil {
		// Declarations that cannot be read cannot be checked.
		return nil, appDomainRefused
	}
	if raw, ok := members["csp"]; ok {
		var csp map[string]json.RawMessage
		if json.Unmarshal(raw, &csp) != nil {
			return nil, appDomainRefused
		}
		for _, name := range appCSPDomains {
			list, ok := csp[name]
			if !ok {
				continue
			}
			var domains []string
			if json.Unmarshal(list, &domains) != nil {
				return nil, appDomainRefused
			}
			for _, domain := range domains {
				if !policy.AllowsDomain(domain) {
					return nil, appDomainRefused
				}
			}
		}
	}
	if policy.Permissions != config.MCPAppsPermissionsPass {
		delete(members, "permissions")
	}
	if len(members) == 0 {
		return nil, ""
	}
	out, _ := json.Marshal(members)
	return out, ""
}

// admitAppDocument applies the whole policy to one document: the MCP App
// MIME type, one UTF-8 HTML text of at most room bytes, and admitAppMeta on
// what it declares. room is what is left of max_resource_bytes for this
// read.
func admitAppDocument(policy config.MCPAppsConfig, doc appDocument, room int) (appDocument, string) {
	media, params, err := mime.ParseMediaType(doc.MIMEType)
	if err != nil || media != "text/html" || !strings.EqualFold(params["profile"], "mcp-app") {
		return doc, appMIMERefused
	}
	var text string
	switch {
	case doc.Text != nil && doc.Blob == nil:
		text = *doc.Text
	case doc.Blob != nil && doc.Text == nil:
		// Checked before decoding, so an oversized blob costs nothing.
		if base64.StdEncoding.DecodedLen(len(*doc.Blob)) > room+2 {
			return doc, appTooLarge
		}
		raw, err := base64.StdEncoding.DecodeString(*doc.Blob)
		if err != nil {
			return doc, appContentInvalid
		}
		text = string(raw)
	default:
		return doc, appContentInvalid
	}
	if len(text) > room {
		return doc, appTooLarge
	}
	if text == "" || !utf8.ValidString(text) {
		return doc, appContentInvalid
	}
	ui, refusal := admitAppMeta(policy, doc.UI)
	if refusal != "" {
		return doc, refusal
	}
	return appDocument{MIMEType: doc.MIMEType, Text: &text, UI: ui}, ""
}
