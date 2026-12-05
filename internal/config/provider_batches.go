package config

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Provider-native batches (provider_batches). An alias opts in with
// models[].batch: provider; a /v1/batches or /v1/messages/batches file whose
// lines all name such aliases of one provider is then sent to that
// provider's own batch API (OpenAI, Anthropic, Gemini API, Vertex AI,
// Bedrock) and valued at the batch tier. Every other file keeps the
// gateway's line-by-line engine.

const (
	// BatchModeGateway (also the empty value) runs every line through the
	// gateway's own pipeline, as before.
	BatchModeGateway = "gateway"
	// BatchModeProvider sends the file to the provider's batch API.
	BatchModeProvider = "provider"
)

// ProviderBatchesConfig is the provider_batches block: how the leased job
// paces its polls, how long it waits for a provider batch to end and what a
// failed provider job falls back to. Boot configuration; zero or empty
// takes the default.
type ProviderBatchesConfig struct {
	// PollSeconds is how often an open provider batch is asked about.
	PollSeconds int `yaml:"poll_seconds" json:"poll_seconds"`
	// MaxWaitHours is how long after submission the gateway waits for a
	// provider batch to end; past it, the lines not collected are held as
	// unknown for reconciliation and the batch fails.
	MaxWaitHours int `yaml:"max_wait_hours" json:"max_wait_hours"`
	// OnFailure is what a provider job that fails as a whole (refused at
	// upload, or failed by the provider) does: none (the batch fails) or
	// gateway (the line-by-line engine runs the file). A provider batch
	// never falls back line by line.
	OnFailure string `yaml:"on_failure" json:"on_failure"`
}

// Effective returns the block with its defaults.
func (c ProviderBatchesConfig) Effective() ProviderBatchesConfig {
	if c.PollSeconds == 0 {
		c.PollSeconds = 60
	}
	if c.MaxWaitHours == 0 {
		c.MaxWaitHours = 48
	}
	if c.OnFailure == "" {
		c.OnFailure = "none"
	}
	return c
}

// ValidateProviderBatches checks the block whatever the flag says, so
// turning the flag on never activates a value that was never valid.
func (c *Config) ValidateProviderBatches() error {
	e := c.ProviderBatches.Effective()
	if e.PollSeconds < 5 || e.PollSeconds > 3600 {
		return fmt.Errorf("provider_batches.poll_seconds must be 5-3600")
	}
	if e.MaxWaitHours < 25 || e.MaxWaitHours > 200 {
		return fmt.Errorf("provider_batches.max_wait_hours must be 25-200")
	}
	if e.OnFailure != "none" && e.OnFailure != "gateway" {
		return fmt.Errorf("provider_batches.on_failure must be none or gateway")
	}
	if c.Features["provider_batches"] && !c.Features["batches"] {
		return fmt.Errorf("provider_batches requires batches")
	}
	return nil
}

// ProviderBatchStorage is where a provider's batch API reads its input and
// writes its output, for the two that need object storage: Vertex AI (Cloud
// Storage) and Bedrock (S3, with the service role the job runs as).
type ProviderBatchStorage struct {
	// InputURI is the prefix the gateway writes the input file under:
	// gs://bucket/prefix for Vertex AI, s3://bucket/prefix for Bedrock.
	InputURI string `yaml:"input_uri" json:"input_uri,omitempty"`
	// OutputURI is the prefix the provider writes the results under.
	OutputURI string `yaml:"output_uri" json:"output_uri,omitempty"`
	// RoleARN is the IAM service role a Bedrock batch job runs as.
	RoleARN string `yaml:"role_arn" json:"role_arn,omitempty"`
	// StorageURL overrides the object storage endpoint
	// (https://storage.googleapis.com, https://s3.<region>.amazonaws.com).
	StorageURL string `yaml:"storage_url" json:"storage_url,omitempty"`
	// ControlURL overrides the Bedrock control plane endpoint
	// (https://bedrock.<region>.amazonaws.com).
	ControlURL string `yaml:"control_url" json:"control_url,omitempty"`
}

// BatchProtocol names the provider batch API a provider speaks, or "" when
// it has none the gateway supports. Vertex AI's OpenAI-compatible endpoint
// has no OpenAI Batch API: its partner and open models (MaaS) run Vertex
// AI batch prediction jobs with OpenAI-shaped lines (vertex_openai).
func (p Provider) BatchProtocol() string {
	switch {
	case p.VertexOpenAI():
		return "vertex_openai"
	case p.Protocol == "openai":
		return "openai"
	case p.Protocol == "anthropic":
		return "anthropic"
	case p.Protocol == "gemini" && p.VertexGemini():
		return "vertex"
	case p.Protocol == "gemini":
		return "gemini"
	case p.Protocol == "bedrock":
		return "bedrock"
	}
	return ""
}

func validStorageURI(raw, scheme string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == scheme && u.Host != "" && u.RawQuery == "" && u.Fragment == "" && !strings.Contains(u.Path, "..")
}

// validEndpointURL admits an https origin, or http on a loopback host (a
// local stand-in): the gateway sends the provider's cloud credential there.
func validEndpointURL(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host := u.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

// validateProviderBatch checks providers[].batch.
func validateProviderBatch(p Provider) error {
	b := p.Batch
	if b == nil {
		return nil
	}
	if !validEndpointURL(b.StorageURL) || !validEndpointURL(b.ControlURL) {
		return fmt.Errorf("provider %q: batch.storage_url and batch.control_url must be https origins (http only on a loopback host), without credentials or query", p.ID)
	}
	switch p.BatchProtocol() {
	case "vertex", "vertex_openai":
		if !validStorageURI(b.InputURI, "gs") || !validStorageURI(b.OutputURI, "gs") || b.RoleARN != "" || b.ControlURL != "" {
			return fmt.Errorf("provider %q: a Vertex AI batch needs batch.input_uri and batch.output_uri as gs://bucket/prefix, and no role_arn or control_url", p.ID)
		}
		if p.BatchProtocol() == "vertex_openai" {
			return validateVertexOpenAIBatch(p)
		}
	case "bedrock":
		if !validStorageURI(b.InputURI, "s3") || !validStorageURI(b.OutputURI, "s3") || !strings.HasPrefix(b.RoleARN, "arn:aws") || !strings.Contains(b.RoleARN, ":role/") {
			return fmt.Errorf("provider %q: a Bedrock batch needs batch.input_uri and batch.output_uri as s3://bucket/prefix and batch.role_arn as an IAM role ARN", p.ID)
		}
		if p.Auth == nil || p.Auth.Region == "" {
			return fmt.Errorf("provider %q: a Bedrock batch needs auth.region", p.ID)
		}
	default:
		return fmt.Errorf("provider %q: batch storage applies only to Vertex AI and Bedrock providers", p.ID)
	}
	return nil
}

// validateModelBatch checks models[].batch. A provider batch has no
// fallback and no routing choice: the alias names one target of a provider
// with a batch API, and none of the policies that would send a line
// elsewhere or answer it from somewhere else.
func validateModelBatch(m Model, providers map[string]Provider) error {
	switch m.Batch {
	case "", BatchModeGateway:
		return nil
	case BatchModeProvider:
	default:
		return fmt.Errorf("model %q: batch must be gateway or provider", m.ID)
	}
	if m.IsAlias() || m.AutoRoute != nil || len(m.Targets) != 1 || m.Canary != nil || m.ContextWindowFallback != "" || m.ContentPolicyFallback != "" || m.Affinity != nil || m.LatencyRouting != nil || m.AdaptiveRouting != nil {
		return fmt.Errorf("model %q: batch provider needs exactly one target and no auto route, canary, affinity, latency or adaptive routing, or fallbacks", m.ID)
	}
	p, ok := providers[m.Targets[0].Provider]
	if !ok {
		return nil // the target check names the missing provider
	}
	switch p.BatchProtocol() {
	case "openai", "anthropic", "gemini":
	case "vertex", "vertex_openai", "bedrock":
		if p.Batch == nil {
			return fmt.Errorf("model %q: provider %q needs batch storage (providers[].batch) for provider batches", m.ID, p.ID)
		}
	default:
		return fmt.Errorf("model %q: provider %q has no batch API the gateway supports (OpenAI, Anthropic, Gemini API, Vertex AI, Bedrock)", m.ID, p.ID)
	}
	model := m.Targets[0].Model
	switch p.BatchProtocol() {
	case "vertex":
		if strings.Contains(model, "/") {
			return fmt.Errorf("model %q: %q is a partner or open model (<publisher>/<id>); Vertex AI serves those on its OpenAI-compatible endpoint, so its provider batch needs a target on a connection with base_url .../locations/<region>/endpoints/openapi (preset vertex_openai), not the Gemini publisher path", m.ID, model)
		}
	case "vertex_openai":
		if _, _, ok := VertexPartnerModel(model); !ok {
			return fmt.Errorf("model %q: a Vertex AI batch on the OpenAI-compatible endpoint needs a partner or open model named <publisher>/<id> (openai/gpt-oss-120b-maas, meta/llama-3.3-70b-instruct-maas), not %q; Gemini models batch on a Gemini on Vertex AI connection", m.ID, model)
		}
	}
	return nil
}

// vertexPartnerModel is a Model Garden model name: a publisher and a model
// ID, each a lowercase name.
var vertexPartnerModel = lazyregexp.New(`^([a-z0-9][a-z0-9-]{0,62})/([a-z0-9][a-z0-9._@-]{0,127})$`)

// VertexPartnerModel splits a partner or open model name of Vertex AI's
// OpenAI-compatible endpoint (openai/gpt-oss-120b-maas) into its publisher
// and model ID. Google's own models (google/...) are not partner models:
// they batch through the Gemini publisher path, with Gemini-shaped lines.
func VertexPartnerModel(name string) (publisher, id string, ok bool) {
	m := vertexPartnerModel.FindStringSubmatch(name)
	if m == nil || m[1] == "google" {
		return "", "", false
	}
	return m[1], m[2], true
}

// validateVertexOpenAIBatch checks the connection a partner model batch
// runs on: the Vertex host of its location, and a region. Google documents
// batch prediction for partner and open models in a region that serves the
// model and not at the global endpoint
// (docs.cloud.google.com/vertex-ai/generative-ai/docs/maas/capabilities/batch-prediction,
// read 2026-11-29); the us and eu multi-regions are not regions either.
func validateVertexOpenAIBatch(p Provider) error {
	u, err := url.Parse(p.BaseURL)
	if err != nil {
		return fmt.Errorf("provider %q: invalid base_url", p.ID)
	}
	location := p.VertexLocation()
	if host := strings.ToLower(u.Hostname()); host != VertexLocationHost(location) {
		return fmt.Errorf("provider %q: Vertex AI location %q is served by %s", p.ID, location, VertexLocationHost(location))
	}
	switch location {
	case "global", "us", "eu":
		return fmt.Errorf("provider %q: Vertex AI runs batch prediction for partner and open models in a region that serves the model (us-central1), not at the %q location", p.ID, location)
	}
	return nil
}
