// Code generated from the community cost map catalog; DO NOT EDIT.

package config

// generatedPresets are the OpenAI-compatible endpoints of the cost map
// catalog not curated by hand in provider_presets.go. They are base URLs
// and key variable names only: none was validated live, and per-provider
// quirks (parameter mappings, constraints) are not carried.
var generatedPresets = []ProviderPreset{
	openaiPreset("abliteration", "Abliteration (OpenAI-compatible)", "https://api.abliteration.ai/v1", "ABLITERATION_API_KEY", false, true),                                   // providers.json
	openaiPreset("aihubmix", "Aihubmix (OpenAI-compatible)", "https://aihubmix.com/v1", "AIHUBMIX_API_KEY", false, true),                                                      // providers.json
	openaiPreset("apertis", "Apertis (OpenAI-compatible)", "https://api.stima.tech/v1", "STIMA_API_KEY", false, true),                                                         // providers.json
	openaiPreset("assemblyai", "Assemblyai (OpenAI-compatible)", "https://llm-gateway.assemblyai.com/v1", "ASSEMBLYAI_API_KEY", false, true),                                  // providers.json
	openaiPreset("charity_engine", "Charity Engine (OpenAI-compatible)", "https://api.charityengine.services/remotejobs/v2/inference", "CHARITY_ENGINE_API_KEY", false, true), // providers.json
	openaiPreset("cortecs", "Cortecs (OpenAI-compatible)", "https://api.cortecs.ai/v1", "CORTECS_API_KEY", false, true),                                                       // providers.json
	openaiPreset("crusoe", "Crusoe (OpenAI-compatible)", "https://managed-inference-api-proxy.crusoecloud.com/v1", "CRUSOE_API_KEY", false, true),                             // providers.json
	openaiPreset("darkbloom", "Darkbloom (OpenAI-compatible)", "https://api.darkbloom.dev/v1", "DARKBLOOM_API_KEY", false, true),                                              // providers.json
	openaiPreset("edenai", "Edenai (OpenAI-compatible)", "https://api.edenai.run/v3", "EDENAI_API_KEY", false, true),                                                          // openai_compatible_endpoints
	openaiPreset("empiriolabs", "Empiriolabs (OpenAI-compatible)", "https://api.empiriolabs.ai/v1", "EMPIRIOLABS_API_KEY", false, true),                                       // providers.json
	openaiPreset("gigachat", "Gigachat (OpenAI-compatible)", "https://gigachat.devices.sberbank.ru/api/v1", "GIGACHAT_API_KEY", false, true),                                  // openai_compatible_endpoints
	openaiPreset("gmi", "GMI (OpenAI-compatible)", "https://api.gmi-serving.com/v1", "GMI_API_KEY", false, true),                                                              // providers.json
	openaiPreset("helicone", "Helicone (OpenAI-compatible)", "https://ai-gateway.helicone.ai", "HELICONE_API_KEY", false, true),                                               // providers.json
	openaiPreset("libertai", "Libertai (OpenAI-compatible)", "https://api.libertai.io/v1", "LIBERTAI_API_KEY", false, true),                                                   // providers.json
	openaiPreset("meta", "Meta (OpenAI-compatible)", "https://api.meta.ai/v1", "META_API_KEY", false, true),                                                                   // providers.json
	openaiPreset("morph", "Morph (OpenAI-compatible)", "https://api.morphllm.com/v1", "MORPH_API_KEY", false, true),                                                           // openai_compatible_providers
	openaiPreset("nadir", "Nadir (OpenAI-compatible)", "https://api.getnadir.com/v1", "NADIR_API_KEY", false, true),                                                           // openai_compatible_endpoints
	openaiPreset("nano_gpt", "Nano GPT (OpenAI-compatible)", "https://nano-gpt.com/api/v1", "NANOGPT_API_KEY", false, true),                                                   // providers.json
	openaiPreset("neosantara", "Neosantara (OpenAI-compatible)", "https://api.neosantara.xyz/v1", "NEOSANTARA_API_KEY", false, true),                                          // providers.json
	openaiPreset("pinstripes", "Pinstripes (OpenAI-compatible)", "https://pinstripes.io/v1", "PINSTRIPES_API_KEY", false, true),                                               // providers.json
	openaiPreset("poe", "Poe (OpenAI-compatible)", "https://api.poe.com/v1", "POE_API_KEY", false, true),                                                                      // providers.json
	openaiPreset("prism", "Prism (OpenAI-compatible)", "https://api.prisminference.com/v1", "PRISM_API_KEY", false, true),                                                     // providers.json
	openaiPreset("publicai", "Publicai (OpenAI-compatible)", "https://api.publicai.co/v1", "PUBLICAI_API_KEY", false, true),                                                   // providers.json
	openaiPreset("reka", "Reka (OpenAI-compatible)", "https://api.reka.ai/v1", "REKA_API_KEY", false, true),                                                                   // providers.json
	openaiPreset("sail", "Sail (OpenAI-compatible)", "https://api.sailresearch.com/v1", "SAIL_API_KEY", false, true),                                                          // providers.json
	openaiPreset("scx_ai", "SCX AI (OpenAI-compatible)", "https://api.scx.ai/v1", "SCX_API_KEY", false, true),                                                                 // providers.json
	openaiPreset("synthetic", "Synthetic (OpenAI-compatible)", "https://api.synthetic.new/openai/v1", "SYNTHETIC_API_KEY", false, true),                                       // providers.json
	openaiPreset("tencent", "Tencent (OpenAI-compatible)", "https://tokenhub-intl.tencentcloudmaas.com/v1", "TENCENT_API_KEY", false, true),                                   // openai_compatible_providers
	openaiPreset("tensormesh", "Tensormesh (OpenAI-compatible)", "https://serverless.tensormesh.ai/v1", "TENSORMESH_INFERENCE_API_KEY", false, true),                          // providers.json
	openaiPreset("v0", "v0 (OpenAI-compatible)", "https://api.v0.dev/v1", "V0_API_KEY", false, true),                                                                          // openai_compatible_endpoints
	openaiPreset("xiaomi_mimo", "Xiaomi Mimo (OpenAI-compatible)", "https://api.xiaomimimo.com/v1", "XIAOMI_MIMO_API_KEY", false, true),                                       // providers.json
}

// generatedCostMapProviders is the provider key of each generated preset
// in the cost map, for the automatic price catalog.
var generatedCostMapProviders = map[string]string{
	"abliteration":   "abliteration",
	"aihubmix":       "aihubmix",
	"apertis":        "apertis",
	"assemblyai":     "assemblyai",
	"charity_engine": "charity_engine",
	"cortecs":        "cortecs",
	"crusoe":         "crusoe",
	"darkbloom":      "darkbloom",
	"edenai":         "edenai",
	"empiriolabs":    "empiriolabs",
	"gigachat":       "gigachat",
	"gmi":            "gmi",
	"helicone":       "helicone",
	"libertai":       "libertai",
	"meta":           "meta",
	"morph":          "morph",
	"nadir":          "nadir",
	"nano_gpt":       "nano-gpt",
	"neosantara":     "neosantara",
	"pinstripes":     "pinstripes",
	"poe":            "poe",
	"prism":          "prism",
	"publicai":       "publicai",
	"reka":           "reka",
	"sail":           "sail",
	"scx_ai":         "scx-ai",
	"synthetic":      "synthetic",
	"tencent":        "tencent",
	"tensormesh":     "tensormesh",
	"v0":             "v0",
	"xiaomi_mimo":    "xiaomi_mimo",
}
