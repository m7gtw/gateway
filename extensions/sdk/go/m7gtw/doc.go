// Package m7gtw is the Go SDK for m7gtw extensions (ABI m7gtw-ext-v1).
//
// Build a plugin with the standard toolchain:
//
//	GOOS=wasip1 GOARCH=wasm go build -o plugin.wasm .
//
// or with TinyGo (tinygo build -target=wasip1). The plugin runs once per
// call in a fresh sandbox: read the input with Input, write the answer with
// Output and return from main. The host functions are declared only for
// GOOS=wasip1; on other platforms this package holds the shared types.
package m7gtw

// GuardrailRequest is the input of a guardrail hook: the request or answer
// texts in order, after the gateway's own masking.
type GuardrailRequest struct {
	Hook   string   `json:"hook"`
	Stage  string   `json:"stage"`
	Texts  []string `json:"texts"`
	Model  string   `json:"model,omitempty"`
	TeamID string   `json:"team_id,omitempty"`
}

// Guardrail actions.
const (
	Allow  = "allow"
	Deny   = "deny"
	Redact = "redact"
)

// GuardrailVerdict is the plugin's answer. Redact returns one replacement per
// input text, in order; Reason is a short label (letters, digits, '_', '-',
// '.', '/'), never content.
type GuardrailVerdict struct {
	Action string   `json:"action"`
	Texts  []string `json:"texts,omitempty"`
	Reason string   `json:"reason,omitempty"`
}

// HTTPHeader is a request header; Secret names a per-team secret whose value
// the gateway appends to Value. The plugin never sees the secret value.
type HTTPHeader struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret string `json:"secret,omitempty"`
}

// HTTPRequest is sent by HTTPCall to an origin the team allows.
type HTTPRequest struct {
	Method  string       `json:"method"`
	URL     string       `json:"url"`
	Headers []HTTPHeader `json:"headers"`
	Body    string       `json:"body"`
}

// HTTPResponse is the bounded answer.
type HTTPResponse struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitempty"`
	Body        string `json:"body"`
}
