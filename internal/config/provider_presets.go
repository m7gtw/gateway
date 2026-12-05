package config

import (
	"fmt"
	"net/url"
	"sort"
)

// ProviderPreset is a known provider endpoint. A provider that names a preset
// inherits its protocol, base_url, auth and conventional key variable unless
// it sets them itself, so adding Groq or Mistral is one line of YAML.
// Embeddings and Models record what the endpoint serves; Local presets run on
// the operator's own hardware and need no key.
type ProviderPreset struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Protocol   string        `json:"protocol"`
	BaseURL    string        `json:"base_url"`
	KeyEnv     string        `json:"api_key_env,omitempty"`
	Auth       *ProviderAuth `json:"auth,omitempty"`
	Embeddings bool          `json:"embeddings"`
	Models     bool          `json:"models_endpoint"`
	Local      bool          `json:"local,omitempty"`
	// Template marks base URLs with a placeholder the operator must replace
	// (Azure resource, Vertex project, Bedrock region).
	Template bool `json:"template,omitempty"`
	// FreeSource is the provider's own page saying the API is free of
	// charge, for a provider no catalog prices. A published
	// catalog rate wins over it, and a manual price book entry over both.
	FreeSource string `json:"free_source,omitempty"`
}

func openaiPreset(id, name, base, env string, embeddings, models bool) ProviderPreset {
	return ProviderPreset{ID: id, Name: name, Protocol: "openai", BaseURL: base, KeyEnv: env, Embeddings: embeddings, Models: models}
}

// Base URLs come from the providers' documentation; see https://m7gtw.com/docs/features/providers/.
var providerPresets = func() map[string]ProviderPreset {
	list := []ProviderPreset{
		openaiPreset("openai", "OpenAI", "https://api.openai.com/v1", "OPENAI_API_KEY", true, true),
		{ID: "anthropic", Name: "Anthropic", Protocol: "anthropic", BaseURL: "https://api.anthropic.com/v1", KeyEnv: "ANTHROPIC_API_KEY", Models: true},
		{ID: "gemini", Name: "Google Gemini API", Protocol: "gemini", BaseURL: "https://generativelanguage.googleapis.com", KeyEnv: "GEMINI_API_KEY", Embeddings: true, Models: true},
		// System One decisions: Jev answers typed
		// questions; /v1/models lists jev-latest, jev-preview...
		{ID: "typesafe", Name: "TypeSafe (Jev, System One)", Protocol: "systemone", BaseURL: "https://api.typesafe.ai/v1", KeyEnv: "TYPESAFE_API_KEY", Models: true},
		// OpenRouter's decisions API speaks System One at /api/alpha/decisions
		//; models are vendor-prefixed (typesafe/jev-1.14).
		{ID: "openrouter_decisions", Name: "OpenRouter Decisions (System One)", Protocol: "systemone", BaseURL: "https://openrouter.ai/api/alpha", KeyEnv: "OPENROUTER_API_KEY"},
		// vLLM Semantic Router's decision models (d3-*) speak System One and
		// list themselves at /v1/models; the service documents itself as free
		// and may log requests.
		// Recraft serves images at an OpenAI-compatible /v1/images/generations.
		openaiPreset("recraft", "Recraft (images, OpenAI-compatible)", "https://external.api.recraft.ai/v1", "RECRAFT_API_KEY", false, false),
		// Fal image models at the synchronous fal.run.
		{ID: "fal", Name: "Fal (images)", Protocol: "fal", BaseURL: "https://fal.run", KeyEnv: "FAL_AI_API_KEY"},
		// Black Forest Labs FLUX models, submitted and polled.
		{ID: "bfl", Name: "Black Forest Labs (images)", Protocol: "bfl", BaseURL: "https://api.bfl.ai/v1", KeyEnv: "BFL_API_KEY"},
		// Replicate image models as owner/name.
		{ID: "replicate", Name: "Replicate (images)", Protocol: "replicate", BaseURL: "https://api.replicate.com", KeyEnv: "REPLICATE_API_TOKEN"},
		// Stability AI images: core, ultra and sd3 models.
		{ID: "stability", Name: "Stability AI (images)", Protocol: "stability", BaseURL: "https://api.stability.ai", KeyEnv: "STABILITY_API_KEY"},
		// Deepgram transcription; the key goes as "Token <key>".
		{ID: "deepgram", Name: "Deepgram (transcription)", Protocol: "deepgram", BaseURL: "https://api.deepgram.com", KeyEnv: "DEEPGRAM_API_KEY"},
		// ElevenLabs text to speech; the key goes in xi-api-key.
		{ID: "elevenlabs", Name: "ElevenLabs (text to speech)", Protocol: "elevenlabs", BaseURL: "https://api.elevenlabs.io", KeyEnv: "ELEVENLABS_API_KEY", Auth: &ProviderAuth{Type: "header", Header: "xi-api-key"}},
		// Azure AI Speech text to speech (speech_azure); the resource
		// key goes in Ocp-Apim-Subscription-Key.
		{ID: "azure_speech", Name: "Azure AI Speech (text to speech)", Protocol: "azure_speech", BaseURL: "https://{region}.tts.speech.microsoft.com", KeyEnv: "AZURE_SPEECH_KEY", Auth: &ProviderAuth{Type: "header", Header: "Ocp-Apim-Subscription-Key"}, Template: true},
		// Amazon Polly text to speech (speech_polly), signed with SigV4.
		{ID: "polly", Name: "Amazon Polly (text to speech, SigV4)", Protocol: "polly", BaseURL: "https://polly.{region}.amazonaws.com", Auth: &ProviderAuth{Type: "aws_sigv4", Region: "{region}"}, Template: true},
		{ID: "vllm_sr", Name: "vLLM Semantic Router Decision (System One)", Protocol: "systemone", BaseURL: "https://decision.vllm-sr.ai/v1", KeyEnv: "VLLM_SR_API_KEY", Models: true, FreeSource: "https://decision.vllm-sr.ai/"},
		// Chat Completions to Claude without translation; /v1/messages keeps
		// the native contract through the anthropic preset.
		openaiPreset("anthropic_openai", "Anthropic (OpenAI-compatible)", "https://api.anthropic.com/v1", "ANTHROPIC_API_KEY", false, true),
		openaiPreset("gemini_openai", "Google Gemini API (OpenAI-compatible)", "https://generativelanguage.googleapis.com/v1beta/openai", "GEMINI_API_KEY", true, true),
		openaiPreset("groq", "Groq", "https://api.groq.com/openai/v1", "GROQ_API_KEY", false, true),
		openaiPreset("together", "Together AI", "https://api.together.xyz/v1", "TOGETHER_API_KEY", true, true),
		openaiPreset("fireworks", "Fireworks AI", "https://api.fireworks.ai/inference/v1", "FIREWORKS_API_KEY", true, true),
		openaiPreset("deepseek", "DeepSeek", "https://api.deepseek.com/v1", "DEEPSEEK_API_KEY", false, true),
		openaiPreset("mistral", "Mistral AI", "https://api.mistral.ai/v1", "MISTRAL_API_KEY", true, true),
		openaiPreset("codestral", "Mistral Codestral", "https://codestral.mistral.ai/v1", "CODESTRAL_API_KEY", false, true),
		openaiPreset("xai", "xAI", "https://api.x.ai/v1", "XAI_API_KEY", false, true),
		openaiPreset("perplexity", "Perplexity", "https://api.perplexity.ai", "PERPLEXITY_API_KEY", false, false),
		openaiPreset("openrouter", "OpenRouter", "https://openrouter.ai/api/v1", "OPENROUTER_API_KEY", true, true),
		openaiPreset("cerebras", "Cerebras", "https://api.cerebras.ai/v1", "CEREBRAS_API_KEY", false, true),
		openaiPreset("deepinfra", "DeepInfra", "https://api.deepinfra.com/v1/openai", "DEEPINFRA_API_KEY", true, true),
		openaiPreset("sambanova", "SambaNova", "https://api.sambanova.ai/v1", "SAMBANOVA_API_KEY", true, true),
		openaiPreset("nebius", "Nebius Token Factory", "https://api.tokenfactory.nebius.com/v1", "NEBIUS_API_KEY", true, true),
		openaiPreset("hyperbolic", "Hyperbolic", "https://api.hyperbolic.xyz/v1", "HYPERBOLIC_API_KEY", false, true),
		openaiPreset("novita", "Novita AI", "https://api.novita.ai/v3/openai", "NOVITA_API_KEY", true, true),
		openaiPreset("moonshot", "Moonshot AI (Kimi)", "https://api.moonshot.ai/v1", "MOONSHOT_API_KEY", false, true),
		openaiPreset("dashscope", "Alibaba Cloud Model Studio (Qwen)", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", "DASHSCOPE_API_KEY", true, true),
		openaiPreset("zai", "Z.ai (GLM)", "https://api.z.ai/api/paas/v4", "ZAI_API_KEY", true, false),
		openaiPreset("zhipu", "Zhipu BigModel", "https://open.bigmodel.cn/api/paas/v4", "ZHIPU_API_KEY", true, false),
		openaiPreset("nvidia_nim", "NVIDIA NIM", "https://integrate.api.nvidia.com/v1", "NVIDIA_API_KEY", true, true),
		openaiPreset("huggingface", "Hugging Face Inference Providers", "https://router.huggingface.co/v1", "HF_TOKEN", false, true),
		openaiPreset("featherless", "Featherless AI", "https://api.featherless.ai/v1", "FEATHERLESS_API_KEY", false, true),
		openaiPreset("baseten", "Baseten Model APIs", "https://inference.baseten.co/v1", "BASETEN_API_KEY", false, true),
		openaiPreset("friendli", "FriendliAI", "https://api.friendli.ai/serverless/v1", "FRIENDLI_TOKEN", false, true),
		openaiPreset("scaleway", "Scaleway Generative APIs", "https://api.scaleway.ai/v1", "SCALEWAY_API_KEY", true, true),
		openaiPreset("ovhcloud", "OVHcloud AI Endpoints", "https://oai.endpoints.kepler.ai.cloud.ovh.net/v1", "OVHCLOUD_API_KEY", true, true),
		openaiPreset("nscale", "Nscale", "https://inference.api.nscale.com/v1", "NSCALE_API_KEY", false, true),
		openaiPreset("chutes", "Chutes", "https://llm.chutes.ai/v1", "CHUTES_API_KEY", false, true),
		openaiPreset("parasail", "Parasail", "https://api.parasail.io/v1", "PARASAIL_API_KEY", false, true),
		openaiPreset("siliconflow", "SiliconFlow", "https://api.siliconflow.cn/v1", "SILICONFLOW_API_KEY", true, true),
		openaiPreset("minimax", "MiniMax", "https://api.minimax.io/v1", "MINIMAX_API_KEY", false, false),
		// Ark also serves the Seedream image models at /images/generations;
		// the gateway maps image edits onto it for these two presets.
		openaiPreset("volcengine", "Volcengine Ark", "https://ark.cn-beijing.volces.com/api/v3", "ARK_API_KEY", true, true),
		openaiPreset("byteplus", "BytePlus ModelArk", "https://ark.ap-southeast.bytepluses.com/api/v3", "ARK_API_KEY", true, true),
		openaiPreset("ai21", "AI21 Labs", "https://api.ai21.com/studio/v1", "AI21_API_KEY", false, false),
		openaiPreset("cohere", "Cohere (OpenAI-compatible)", "https://api.cohere.ai/compatibility/v1", "COHERE_API_KEY", true, false),
		// Native v2: citations, documents, safety_mode, thinking.
		{ID: "cohere_v2", Name: "Cohere (native v2)", Protocol: "cohere", BaseURL: "https://api.cohere.com/v2", KeyEnv: "COHERE_API_KEY", Embeddings: true},
		openaiPreset("meta_llama", "Meta Llama API", "https://api.llama.com/compat/v1", "LLAMA_API_KEY", false, true),
		openaiPreset("aimlapi", "AI/ML API", "https://api.aimlapi.com/v1", "AIMLAPI_API_KEY", true, true),
		openaiPreset("cometapi", "CometAPI", "https://api.cometapi.com/v1", "COMETAPI_KEY", true, true),
		openaiPreset("inference_net", "Inference.net", "https://api.inference.net/v1", "INFERENCE_API_KEY", false, true),
		openaiPreset("kluster", "kluster.ai", "https://api.kluster.ai/v1", "KLUSTER_API_KEY", true, true),
		openaiPreset("inception", "Inception Labs", "https://api.inceptionlabs.ai/v1", "INCEPTION_API_KEY", false, true),
		openaiPreset("wandb", "W&B Inference", "https://api.inference.wandb.ai/v1", "WANDB_API_KEY", false, true),
		openaiPreset("vercel_ai_gateway", "Vercel AI Gateway", "https://ai-gateway.vercel.sh/v1", "AI_GATEWAY_API_KEY", true, true),
		openaiPreset("venice", "Venice.ai", "https://api.venice.ai/api/v1", "VENICE_API_KEY", true, true),
		openaiPreset("clarifai", "Clarifai", "https://api.clarifai.com/v2/ext/openai/v1", "CLARIFAI_PAT", false, true),
		openaiPreset("modelscope", "ModelScope", "https://api-inference.modelscope.cn/v1", "MODELSCOPE_API_KEY", false, true),
		openaiPreset("sarvam", "Sarvam AI", "https://api.sarvam.ai/v1", "SARVAM_API_KEY", false, false),
		// Listed in the community catalog's development branch but in no
		// release yet, so the generator cannot see it; it skips this host once
		// a release lists it.
		openaiPreset("refuseless", "Refuseless", "https://api.refuseless.com/v1", "REFUSELESS_API_KEY", false, true),
		// OpenAI-compatible endpoints the cost map lists whose default
		// base it gets wrong or that are not chat; curated so the generator
		// skips them.
		openaiPreset("dashscope_cn", "Alibaba Cloud Model Studio China (Qwen)", "https://dashscope.aliyuncs.com/compatible-mode/v1", "DASHSCOPE_API_KEY", true, true),
		openaiPreset("github_models", "GitHub Models", "https://models.github.ai/inference", "GITHUB_TOKEN", true, false),
		openaiPreset("gradient_ai", "DigitalOcean Gradient AI", "https://inference.do-ai.run/v1", "GRADIENT_AI_API_KEY", false, true),
		// Maritaca AI: chat, Responses and Batch only; its models
		// and BRL prices are in maritaca.go.
		openaiPreset("maritaca", "Maritaca AI (Sabiá)", "https://chat.maritaca.ai/api", "MARITACA_API_KEY", false, true),
		openaiPreset("heroku", "Heroku Managed Inference", "https://us.inference.heroku.com/v1", "INFERENCE_KEY", false, false),
		// Embeddings-only APIs with the OpenAI /embeddings body.
		openaiPreset("jina_ai", "Jina AI (embeddings)", "https://api.jina.ai/v1", "JINA_AI_API_KEY", true, false),
		openaiPreset("voyage", "Voyage AI (embeddings)", "https://api.voyageai.com/v1", "VOYAGE_API_KEY", true, false),
		// Cloud platforms: the operator fills the resource, project or region.
		{ID: "azure_openai", Name: "Azure OpenAI (v1 API)", Protocol: "openai", BaseURL: "https://{resource}.openai.azure.com/openai/v1", KeyEnv: "AZURE_OPENAI_API_KEY", Auth: &ProviderAuth{Type: "header", Header: "api-key"}, Embeddings: true, Models: true, Template: true},
		{ID: "azure_openai_entra", Name: "Azure OpenAI (v1 API, Entra ID)", Protocol: "openai", BaseURL: "https://{resource}.openai.azure.com/openai/v1", Auth: &ProviderAuth{Type: "azure_entra"}, Embeddings: true, Models: true, Template: true},
		{ID: "azure_mistral_ocr", Name: "Azure AI Foundry Mistral OCR / Document AI", Protocol: "openai", BaseURL: "https://{resource}.services.ai.azure.com/providers/mistral/azure", KeyEnv: "AZURE_AI_API_KEY", Auth: &ProviderAuth{Type: "header", Header: "api-key"}, Template: true},
		{ID: "azure_ai_foundry", Name: "Azure AI Foundry (v1 API, Entra ID)", Protocol: "openai", BaseURL: "https://{resource}.services.ai.azure.com/openai/v1", Auth: &ProviderAuth{Type: "azure_entra"}, Embeddings: true, Models: true, Template: true},
		{ID: "azure_ai_foundry_api_key", Name: "Azure AI Foundry (v1 API, API key)", Protocol: "openai", BaseURL: "https://{resource}.services.ai.azure.com/openai/v1", KeyEnv: "AZURE_AI_API_KEY", Auth: &ProviderAuth{Type: "header", Header: "api-key"}, Embeddings: true, Models: true, Template: true},
		{ID: "databricks", Name: "Databricks Model Serving", Protocol: "openai", BaseURL: "https://{workspace}.cloud.databricks.com/serving-endpoints", KeyEnv: "DATABRICKS_TOKEN", Embeddings: true, Template: true},
		{ID: "snowflake_cortex", Name: "Snowflake Cortex (OpenAI-compatible)", Protocol: "openai", BaseURL: "https://{account}.snowflakecomputing.com/api/v2/cortex/v1", KeyEnv: "SNOWFLAKE_PAT", Template: true},
		{ID: "bedrock_mantle", Name: "Amazon Bedrock Mantle (OpenAI-compatible, API key)", Protocol: "openai", BaseURL: "https://bedrock-mantle.{region}.api.aws/v1", KeyEnv: "AWS_BEARER_TOKEN_BEDROCK", Models: true, Template: true},
		{ID: "vertex_openai", Name: "Google Vertex AI (OpenAI-compatible)", Protocol: "openai", BaseURL: "https://{region}-aiplatform.googleapis.com/v1/projects/{project}/locations/{region}/endpoints/openapi", Auth: &ProviderAuth{Type: "gcp_adc"}, Embeddings: false, Models: false, Template: true},
		// Gemini on Vertex through the native generateContent body (chat
		// translated, GenerateContent route, :predict embeddings); {region}
		// "global" is served by aiplatform.googleapis.com.
		{ID: "vertex_ai", Name: "Google Vertex AI (Gemini native, ADC)", Protocol: "gemini", BaseURL: "https://{region}-aiplatform.googleapis.com/v1/projects/{project}/locations/{region}/publishers/google", Auth: &ProviderAuth{Type: "gcp_adc"}, Embeddings: true, Template: true},
		{ID: "bedrock", Name: "Amazon Bedrock (Converse, every chat model, SigV4)", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.{region}.amazonaws.com", Auth: &ProviderAuth{Type: "aws_sigv4", Region: "{region}"}, Template: true},
		{ID: "bedrock_converse_api_key", Name: "Amazon Bedrock (Converse, API key)", Protocol: "bedrock", BaseURL: "https://bedrock-runtime.{region}.amazonaws.com", KeyEnv: "AWS_BEARER_TOKEN_BEDROCK", Template: true},
		{ID: "bedrock_openai", Name: "Amazon Bedrock (OpenAI-compatible, SigV4)", Protocol: "openai", BaseURL: "https://bedrock-runtime.{region}.amazonaws.com/openai/v1", Auth: &ProviderAuth{Type: "aws_sigv4", Region: "{region}"}, Template: true},
		{ID: "bedrock_api_key", Name: "Amazon Bedrock (OpenAI-compatible, API key)", Protocol: "openai", BaseURL: "https://bedrock-runtime.{region}.amazonaws.com/openai/v1", KeyEnv: "AWS_BEARER_TOKEN_BEDROCK", Template: true},
		{ID: "cloudflare_workers_ai", Name: "Cloudflare Workers AI (OpenAI-compatible)", Protocol: "openai", BaseURL: "https://api.cloudflare.com/client/v4/accounts/{account}/ai/v1", KeyEnv: "CLOUDFLARE_API_TOKEN", Embeddings: true, Template: true},
		// IBM watsonx.ai chat and embeddings: the IBM Cloud API key is
		// exchanged for an IAM token; auth.project names the project.
		{ID: "watsonx", Name: "IBM watsonx.ai", Protocol: "watsonx", BaseURL: "https://{region}.ml.cloud.ibm.com", KeyEnv: "WATSONX_API_KEY", Auth: &ProviderAuth{Type: "ibm_iam"}, Embeddings: true, Template: true},
		// SAP Generative AI Hub through an orchestration deployment of SAP AI
		// Core; the service key's client secret is the key.
		{ID: "sap_ai_core", Name: "SAP Generative AI Hub (SAP AI Core orchestration)", Protocol: "sap_ai_core", BaseURL: "https://api.ai.{region}.ml.hana.ondemand.com/v2/inference/deployments/{deployment}", KeyEnv: "AICORE_CLIENT_SECRET", Auth: &ProviderAuth{Type: "oauth_client_credentials"}, Template: true},
		// Self-hosted runtimes.
		{ID: "ollama", Name: "Ollama", Protocol: "openai", BaseURL: "http://localhost:11434/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "vllm", Name: "vLLM", Protocol: "openai", BaseURL: "http://localhost:8000/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "lm_studio", Name: "LM Studio", Protocol: "openai", BaseURL: "http://localhost:1234/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "llama_cpp", Name: "llama.cpp server", Protocol: "openai", BaseURL: "http://localhost:8080/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "sglang", Name: "SGLang", Protocol: "openai", BaseURL: "http://localhost:30000/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "xinference", Name: "Xinference", Protocol: "openai", BaseURL: "http://localhost:9997/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "tgi", Name: "Hugging Face Text Generation Inference", Protocol: "openai", BaseURL: "http://localhost:8080/v1", Auth: &ProviderAuth{Type: "none"}, Models: true, Local: true},
		{ID: "llamafile", Name: "llamafile", Protocol: "openai", BaseURL: "http://localhost:8080/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "docker_model_runner", Name: "Docker Model Runner", Protocol: "openai", BaseURL: "http://localhost:12434/engines/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "lemonade", Name: "Lemonade Server", Protocol: "openai", BaseURL: "http://localhost:8000/api/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		{ID: "text_generation_webui", Name: "text-generation-webui (oobabooga)", Protocol: "openai", BaseURL: "http://localhost:5000/v1", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
		// NVIDIA Triton Inference Server's generate extension; a
		// Triton running its OpenAI-compatible frontend uses the openai protocol.
		{ID: "triton", Name: "NVIDIA Triton Inference Server", Protocol: "triton", BaseURL: "http://localhost:8000", Auth: &ProviderAuth{Type: "none"}, Local: true},
		{ID: "infinity", Name: "Infinity (embeddings)", Protocol: "openai", BaseURL: "http://localhost:7997", Auth: &ProviderAuth{Type: "none"}, Embeddings: true, Models: true, Local: true},
	}
	out := make(map[string]ProviderPreset, len(list)+len(generatedPresets))
	for _, p := range list {
		out[p.ID] = p
	}
	// Generated from the community cost map catalog;
	// a hand-written preset always wins.
	for _, p := range generatedPresets {
		if _, curated := out[p.ID]; !curated {
			out[p.ID] = p
		}
	}
	return out
}()

// sortedProviderPresets is the catalog sorted by name once at start: the
// catalog is immutable after init, and request-time preset resolution used to
// copy and sort all of it on every call (a review found it on the hot path).
var sortedProviderPresets = func() []ProviderPreset {
	out := make([]ProviderPreset, 0, len(providerPresets))
	for _, p := range providerPresets {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}()

// ProviderPresets lists presets sorted by name for the API and console. It
// returns a copy, so a caller may change it freely.
func ProviderPresets() []ProviderPreset {
	return append([]ProviderPreset(nil), sortedProviderPresets...)
}

// RangeProviderPresets calls fn for each preset in name order, without
// copying the catalog, until fn returns false. It is for request paths;
// fn must not keep or change the preset's slices.
func RangeProviderPresets(fn func(ProviderPreset) bool) {
	for _, p := range sortedProviderPresets {
		if !fn(p) {
			return
		}
	}
}

// GeneratedCostMapProvider returns the cost-map provider key of a
// generated preset, or "" for a curated or unknown one.
func GeneratedCostMapProvider(id string) string {
	if p, ok := providerPresets[id]; !ok || p.Name != generatedName(id) {
		return ""
	}
	return generatedCostMapProviders[id]
}

func generatedName(id string) string {
	for _, p := range generatedPresets {
		if p.ID == id {
			return p.Name
		}
	}
	return ""
}

// LookupProviderPreset returns a preset by ID.
func LookupProviderPreset(id string) (ProviderPreset, bool) {
	p, ok := providerPresets[id]
	return p, ok
}

// ApplyPreset fills unset protocol, base_url, auth and api_key_env from the
// named preset. Explicit values win, so an operator can point a preset at a
// regional endpoint or a different key variable.
func ApplyPreset(p *Provider) error {
	if p.Preset == "" {
		return nil
	}
	preset, ok := providerPresets[p.Preset]
	if !ok {
		return fmt.Errorf("provider %q: unknown preset %q", p.ID, p.Preset)
	}
	if p.Protocol == "" {
		p.Protocol = preset.Protocol
	}
	if p.Protocol != preset.Protocol {
		return fmt.Errorf("provider %q: preset %q uses the %s protocol", p.ID, p.Preset, preset.Protocol)
	}
	if p.BaseURL == "" {
		if preset.Template {
			return fmt.Errorf("provider %q: preset %q needs base_url (%s)", p.ID, p.Preset, preset.BaseURL)
		}
		p.BaseURL = preset.BaseURL
	}
	if p.Auth == nil && preset.Auth != nil {
		auth := *preset.Auth
		if auth.Region == "{region}" {
			// The SigV4 region is the endpoint's; derive it from base_url.
			auth.Region = ""
			if u, err := url.Parse(p.BaseURL); err == nil {
				if m := awsHost.FindStringSubmatch(u.Hostname()); m != nil {
					auth.Region = m[2]
				}
			}
		}
		p.Auth = &auth
	}
	if !p.HasCredentialPool() && p.APIKeyEnv == "" && p.APIKey == "" && p.UsesStaticSecret() {
		p.APIKeyEnv = preset.KeyEnv
	}
	return nil
}

// ExpandProviderPresets applies every provider preset in place.
func (c *Config) ExpandProviderPresets() error {
	for i := range c.Providers {
		if err := ApplyPreset(&c.Providers[i]); err != nil {
			return err
		}
	}
	return nil
}
