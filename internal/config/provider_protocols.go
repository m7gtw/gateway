package config

// providerProtocols is private so callers cannot change validation globally.
var providerProtocols = [...]string{
	"openai", "anthropic", "gemini", "systemone", "cloudflare_ai", "runway", "bedrock",
	"cohere", "elevenlabs", "deepgram", "stability", "replicate", "fal", "bfl", "sagemaker", "oci",
	"polly", "azure_speech", "watsonx", "sap_ai_core", "triton", "code_assist",
}

func KnownProviderProtocol(protocol string) bool {
	for _, candidate := range providerProtocols {
		if protocol == candidate {
			return true
		}
	}
	return false
}

// SupportedProviderProtocols returns an independent copy of the wire protocols.
func SupportedProviderProtocols() []string {
	return append([]string(nil), providerProtocols[:]...)
}
