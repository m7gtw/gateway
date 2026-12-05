package config

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Vertex AI serves Gemini's generateContent body, unchanged, under a
// publisher path of a project and location, authenticated with a Google
// OAuth token instead of an API key. The gateway reuses the
// gemini protocol for it, so Chat Completions translation, the native
// GenerateContent route and usage extraction are the same code; only the
// base URL, the credential and embeddings (:predict) differ.
var vertexPublisherPath = lazyregexp.New(`^/v1(beta1)?/projects/([a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]{1,20})/locations/([a-z][a-z0-9-]{0,39})/publishers/google/?$`)

// vertexOpenAIPath is the path of Vertex AI's OpenAI-compatible endpoint,
// which serves the partner and open models of Model Garden (MaaS) under
// names such as openai/gpt-oss-120b-maas.
var vertexOpenAIPath = lazyregexp.New(`^/v1(beta1)?/projects/([a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]{1,20})/locations/([a-z][a-z0-9-]{0,39})/endpoints/openapi/?$`)

// VertexLocationHost is the host that serves a Vertex AI location: the bare
// host for global, the multi-region hosts for us and eu, and
// <location>-aiplatform.googleapis.com for a region. A host of another
// location answers 404 after a paid hop.
func VertexLocationHost(location string) string {
	switch location {
	case "global":
		return "aiplatform.googleapis.com"
	case "us", "eu":
		return "aiplatform." + location + ".rep.googleapis.com"
	}
	return location + "-aiplatform.googleapis.com"
}

// VertexGemini reports whether a gemini-protocol provider is Gemini on Vertex
// AI. Validation guarantees such a base_url is on the official Vertex host
// for its location and uses gcp_adc, so the path alone decides at runtime.
func (p Provider) VertexGemini() bool {
	if p.Protocol != "gemini" {
		return false
	}
	u, err := url.Parse(p.BaseURL)
	return err == nil && vertexPublisherPath.MatchString(u.Path)
}

// VertexOpenAI reports whether an openai-protocol provider is Vertex AI's
// OpenAI-compatible endpoint (the vertex_openai preset): gcp_adc and the
// endpoints/openapi path. Validation already keeps a gcp_adc token on an
// official Vertex host, so, as for VertexGemini, the path decides.
func (p Provider) VertexOpenAI() bool {
	if p.Protocol != "openai" || p.AuthType() != "gcp_adc" {
		return false
	}
	u, err := url.Parse(p.BaseURL)
	return err == nil && vertexOpenAIPath.MatchString(u.Path)
}

// VertexLocation is the location of a Vertex AI provider's base URL
// (global, us, us-central1), or "" for any other provider.
func (p Provider) VertexLocation() string {
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return ""
	}
	switch {
	case p.VertexGemini():
		return vertexPublisherPath.FindStringSubmatch(u.Path)[3]
	case p.VertexOpenAI():
		return vertexOpenAIPath.FindStringSubmatch(u.Path)[3]
	}
	return ""
}

// validateVertexGemini keeps the Gemini API and Vertex apart: a Vertex
// publisher path only with the Vertex host of the same location and gcp_adc,
// so an API key is never sent to Vertex nor a Google token to another host.
func validateVertexGemini(p Provider) error {
	if err := validatePriorityPayGo(p); err != nil {
		return err
	}
	if p.Protocol != "gemini" {
		return nil
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return fmt.Errorf("provider %q: invalid base_url", p.ID)
	}
	host := strings.ToLower(u.Hostname())
	m := vertexPublisherPath.FindStringSubmatch(u.Path)
	if m == nil && !gcpHost.MatchString(host) {
		return nil
	}
	if m == nil || !gcpHost.MatchString(host) || u.Scheme != "https" || u.Port() != "" || p.AuthType() != "gcp_adc" {
		return fmt.Errorf("provider %q: Gemini on Vertex AI needs base_url https://<location>-aiplatform.googleapis.com/v1/projects/<project>/locations/<location>/publishers/google (aiplatform.googleapis.com for global, aiplatform.<us|eu>.rep.googleapis.com for us and eu) and auth gcp_adc", p.ID)
	}
	if want := VertexLocationHost(m[3]); host != want {
		return fmt.Errorf("provider %q: Vertex AI location %q is served by %s", p.ID, m[3], want)
	}
	return nil
}

// Priority PayGo on Gemini on Vertex AI (vertex_priority_paygo).
// Google documents it as request headers, not a body field
// (docs.cloud.google.com/vertex-ai/generative-ai/docs/priority-paygo, read
// 2026-11-29): X-Vertex-AI-LLM-Shared-Request-Type: priority alone uses the
// project's Provisioned Throughput first and spills over to Priority PayGo;
// with X-Vertex-AI-LLM-Request-Type: shared too, only Priority PayGo is
// used. The global location and the us and eu multi-regions serve it.
const (
	// PriorityPayGoOff (also the empty value) sends no priority header.
	PriorityPayGoOff = "off"
	// PriorityPayGoOn sends both headers: Priority PayGo only.
	PriorityPayGoOn = "on"
	// PriorityPayGoProvisionedFirst sends the shared request type alone:
	// Provisioned Throughput first, then Priority PayGo.
	PriorityPayGoProvisionedFirst = "provisioned_first"
)

// PriorityPayGoLocations are the Vertex AI locations that serve Priority
// PayGo.
var PriorityPayGoLocations = []string{"global", "us", "eu"}

// PriorityPayGoMode is the connection's effective priority_paygo value.
func (p Provider) PriorityPayGoMode() string {
	if p.PriorityPayGo == "" {
		return PriorityPayGoOff
	}
	return p.PriorityPayGo
}

// validatePriorityPayGo checks providers[].priority_paygo whatever the flag
// says, so turning vertex_priority_paygo on never activates a value that
// was never valid: only Gemini on Vertex AI at a location that serves it.
func validatePriorityPayGo(p Provider) error {
	switch p.PriorityPayGoMode() {
	case PriorityPayGoOff:
		return nil
	case PriorityPayGoOn, PriorityPayGoProvisionedFirst:
	default:
		return fmt.Errorf("provider %q: priority_paygo must be off, on or provisioned_first", p.ID)
	}
	if !p.VertexGemini() {
		return fmt.Errorf("provider %q: priority_paygo needs Gemini on Vertex AI (protocol gemini with a Vertex AI publisher base_url)", p.ID)
	}
	location := p.VertexLocation()
	for _, l := range PriorityPayGoLocations {
		if l == location {
			return nil
		}
	}
	return fmt.Errorf("provider %q: Vertex AI serves Priority PayGo at the global, us and eu locations only, not %q", p.ID, location)
}
