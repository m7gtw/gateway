package gateway

import (
	"encoding/json"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// priceRef is one place a connection's prices can be read from. Direct refs
// are the provider's own published catalog; the others are community
// catalogs whose prices are compared.
type priceRef struct {
	Source   string // catalog source key
	Provider string // provider key inside a multi-provider catalog
	Direct   bool
}

// presetOpenRouterVendor maps a preset to its vendor prefix in OpenRouter's
// catalog, for providers no community catalog prices.
var presetOpenRouterVendor = map[string]string{"typesafe": "typesafe"}

// presetPriceKeys maps a provider preset to its key in each community
// catalog. Empty means the catalog does not list that provider.
var presetPriceKeys = map[string]struct{ CostMap, ModelsDev string }{
	"openai": {"openai", "openai"}, "anthropic": {"anthropic", "anthropic"},
	"gemini": {"gemini", "google"}, "gemini_openai": {"gemini", "google"},
	"groq": {"groq", "groq"}, "together": {"together_ai", "togetherai"},
	"fireworks": {"fireworks_ai", "fireworks-ai"}, "deepseek": {"deepseek", "deepseek"},
	"mistral": {"mistral", "mistral"}, "codestral": {"codestral", ""},
	"xai": {"xai", "xai"}, "perplexity": {"perplexity", "perplexity"},
	"openrouter": {"", "openrouter"}, "cerebras": {"cerebras", "cerebras"},
	"deepinfra": {"deepinfra", "deepinfra"}, "sambanova": {"sambanova", "sambanova"},
	"nebius": {"nebius", "nebius"}, "hyperbolic": {"hyperbolic", ""},
	"novita": {"novita", "novita-ai"}, "moonshot": {"moonshot", "moonshotai"},
	"dashscope": {"dashscope", "alibaba"}, "zai": {"zai", "zai"}, "zhipu": {"", "zhipuai"},
	"nvidia_nim": {"nvidia_nim", "nvidia"}, "huggingface": {"", "huggingface"},
	"featherless": {"featherless_ai", ""}, "baseten": {"baseten", "baseten"},
	"friendli": {"friendliai", "friendli"}, "scaleway": {"scaleway", "scaleway"},
	"ovhcloud": {"ovhcloud", "ovhcloud"}, "nscale": {"nscale", ""}, "chutes": {"", "chutes"},
	"siliconflow": {"", "siliconflow"}, "minimax": {"minimax", "minimax"},
	"volcengine": {"volcengine", "volcengine"}, "ai21": {"ai21", "ai21"},
	"cohere": {"cohere_chat", "cohere"}, "cohere_v2": {"cohere_chat", "cohere"}, "meta_llama": {"meta_llama", "meta"},
	"aimlapi": {"aiml", "aimlapi"}, "inference_net": {"", "inference"},
	"inception": {"inception", "inception"}, "wandb": {"wandb", "wandb"},
	"vercel_ai_gateway": {"vercel_ai_gateway", "vercel"}, "venice": {"", "venice"},
	"clarifai": {"", "clarifai"}, "modelscope": {"", "modelscope"}, "sarvam": {"sarvam", "sarvam"}, "refuseless": {"refuseless", ""},
	"azure_openai": {"azure", "azure"}, "azure_openai_entra": {"azure", "azure"},
	"azure_ai_foundry": {"azure_ai", "azure"}, "vertex_openai": {"vertex_ai-language-models", "google-vertex"},
	"vertex_ai":    {"vertex_ai-language-models", "google-vertex"},
	"dashscope_cn": {"dashscope", ""}, "github_models": {"github", ""},
	"gradient_ai": {"gradient_ai", ""}, "jina_ai": {"jina_ai", ""}, "voyage": {"voyage", ""},
	"azure_ai_foundry_api_key": {"azure_ai", "azure"}, "databricks": {"databricks", ""},
	"snowflake_cortex": {"snowflake", ""}, "bedrock_mantle": {"bedrock_mantle", ""}, "heroku": {"heroku", ""},
	"bedrock": {"bedrock_converse", "amazon-bedrock"}, "bedrock_converse_api_key": {"bedrock_converse", "amazon-bedrock"},
	"bedrock_openai": {"bedrock", "amazon-bedrock"}, "bedrock_api_key": {"bedrock", "amazon-bedrock"},
	"cloudflare_workers_ai": {"cloudflare", "cloudflare-workers-ai"},
	// BytePlus ModelArk: models.dev lists it under the preset's own base URL;
	// the cost map does not.
	"byteplus": {"", "byteplus"},
	// Media providers: the cost map prices them per image, character
	// or second.
	"fal": {"fal_ai", ""}, "bfl": {"black_forest_labs", ""}, "recraft": {"recraft", ""},
	"stability": {"stability", ""}, "replicate": {"replicate", ""},
	"elevenlabs": {"elevenlabs", ""}, "deepgram": {"deepgram", ""},
}

// connectionPreset returns the preset a provider connection is, by its
// explicit preset or, for a provider declared without one, by an exact
// official base URL. A display ID never proves origin.
func connectionPreset(p config.Provider) (config.ProviderPreset, bool) {
	if p.Preset != "" {
		// A named preset proves origin only when the connection still points
		// at that preset's official host; an overridden base_url is custom.
		preset, ok := config.LookupProviderPreset(p.Preset)
		if !ok || preset.Protocol != p.Protocol {
			return config.ProviderPreset{}, false
		}
		if preset.Template {
			return preset, templateHost(preset.BaseURL).MatchString(templateMatchURL(p.BaseURL))
		}
		return preset, !preset.Local && sameCatalogBase(p.BaseURL, preset.BaseURL)
	}
	var found config.ProviderPreset
	matched := false
	if base, ok := catalogBase(p.BaseURL); ok {
		config.RangeProviderPresets(func(preset config.ProviderPreset) bool {
			if !preset.Template && !preset.Local && preset.Protocol == p.Protocol && base == preset.BaseURL {
				found, matched = preset, true
			}
			return !matched
		})
	}
	if matched {
		return found, true
	}
	// A cloud connection written without its preset (Bedrock in a region) is
	// still recognized when its whole base URL fills a preset's template.
	// Presets with the same template share their catalog keys (a test holds
	// that), so the first match prices it like the named preset would.
	config.RangeProviderPresets(func(preset config.ProviderPreset) bool {
		if preset.Template && preset.Protocol == p.Protocol && templateBase(preset.BaseURL).MatchString(templateMatchURL(p.BaseURL)) {
			found, matched = preset, true
		}
		return !matched
	})
	if matched {
		return found, true
	}
	// Historical Anthropic and Gemini base URLs without the version suffix.
	switch {
	case p.Protocol == "anthropic" && sameCatalogBase(p.BaseURL, "https://api.anthropic.com/v1"):
		return config.LookupProviderPreset("anthropic")
	case p.Protocol == "gemini" && sameCatalogBase(p.BaseURL, "https://generativelanguage.googleapis.com/v1beta"):
		return config.LookupProviderPreset("gemini")
	}
	return config.ProviderPreset{}, false
}

// pricingSources lists the catalogs that may price a connection, direct
// provider catalogs first.
//
// Community catalogs are used only when their flag is on: with one source the
// rate is that source's; with both, decideVotes compares their rates.
func pricingSources(c *config.Config, p config.Provider) []priceRef {
	refs := []priceRef{}
	switch {
	case p.Protocol == "openai" && sameCatalogBase(p.BaseURL, "https://api.deepinfra.com/v1/openai"):
		refs = append(refs, priceRef{Source: "deepinfra", Direct: true})
	case p.Protocol == "openai" && sameCatalogBase(p.BaseURL, "https://openrouter.ai/api/v1"):
		refs = append(refs, priceRef{Source: "openrouter", Direct: true})
	case p.Protocol == "systemone" && sameCatalogBase(p.BaseURL, "https://openrouter.ai/api/alpha"):
		// OpenRouter decisions bill at its own catalog prices.
		refs = append(refs, priceRef{Source: "openrouter", Direct: true})
	}
	// OCI Generative AI has no preset, its host carries the
	// region; the cost map prices the on-demand models under oci, for every region.
	if p.Protocol == "oci" {
		if c.Features["price_source_cost_map"] {
			refs = append(refs, priceRef{Source: "cost_map", Provider: "oci"})
		}
		return refs
	}
	// IBM watsonx.ai: ibm_iam only reaches the official regional
	// hosts, and the cost map publishes IBM's per-token rates under watsonx
	// (watsonx/ibm/granite-3-8b-instruct), the same in every region.
	if p.Protocol == "watsonx" {
		if c.Features["price_source_cost_map"] {
			refs = append(refs, priceRef{Source: "cost_map", Provider: "watsonx"})
		}
		return refs
	}
	// Runway has no preset either; the cost map prices its models under
	// runwayml, read only for the official host.
	if p.Protocol == "runway" {
		if c.Features["price_source_cost_map"] && sameCatalogBase(p.BaseURL, "https://api.dev.runwayml.com/v1") {
			refs = append(refs, priceRef{Source: "cost_map", Provider: "runwayml"})
		}
		return refs
	}
	preset, ok := connectionPreset(p)
	if !ok {
		return refs
	}
	// A provider without a community catalog entry may still be resold by
	// OpenRouter, whose catalog publishes the provider's own rates under its
	// vendor prefix: TypeSafe Jev is priced only there.
	if vendor := presetOpenRouterVendor[preset.ID]; vendor != "" {
		refs = append(refs, priceRef{Source: "openrouter", Provider: vendor})
	}
	keys := presetPriceKeys[preset.ID]
	if keys.CostMap == "" {
		// Generated presets carry the cost map's own key.
		keys.CostMap = config.GeneratedCostMapProvider(preset.ID)
	}
	if keys.CostMap != "" && c.Features["price_source_cost_map"] {
		refs = append(refs, priceRef{Source: "cost_map", Provider: keys.CostMap})
	}
	// The cost map files Cohere's chat models under cohere_chat and its embedding
	// and rerank models under cohere (cohere/embed-v4.0); both presets read
	// both, so an embedding alias is priced too.
	if (preset.ID == "cohere" || preset.ID == "cohere_v2") && c.Features["price_source_cost_map"] {
		refs = append(refs, priceRef{Source: "cost_map", Provider: "cohere"})
	}
	// It files Vertex AI's embedding models under vertex_ai-embedding-models,
	// apart from the language models; findCatalogModel reads only the
	// token-billed gemini-embedding models there.
	if preset.ID == "vertex_ai" && c.Features["price_source_cost_map"] {
		refs = append(refs, priceRef{Source: "cost_map", Provider: vertexEmbeddingCostMap})
	}
	if keys.ModelsDev != "" && c.Features["price_source_modelsdev"] {
		refs = append(refs, priceRef{Source: "modelsdev", Provider: keys.ModelsDev})
	}
	return refs
}

// catalogKeyCandidates are the model IDs a catalog may use for a target.
// Only explicit normalizations: the provider prefix and Vertex's publisher
// prefix; never substring matching.
func catalogKeyCandidates(ref priceRef, model string) []string {
	ids := []string{model}
	if trimmed := strings.TrimPrefix(model, "google/"); trimmed != model {
		ids = append(ids, trimmed)
	}
	if ref.Source == "cost_map" {
		for _, id := range append([]string{}, ids...) {
			ids = append(ids, ref.Provider+"/"+id)
		}
	}
	// Stability's API names its Stable Image models core and ultra; the cost
	// map files them as stable-image-core and stable-image-ultra.
	if ref.Source == "cost_map" && ref.Provider == "stability" && (model == "core" || model == "ultra") {
		ids = append(ids, "stability/stable-image-"+model)
	}
	// OpenRouter namespaces models by vendor; "~vendor/x" is its floating
	// alias form (~typesafe/jev-latest).
	if ref.Source == "openrouter" && ref.Provider != "" {
		ids = []string{ref.Provider + "/" + model, "~" + ref.Provider + "/" + model}
	}
	return ids
}

// vertexEmbeddingCostMap is the cost map's provider key for Vertex AI's
// embedding models.
const vertexEmbeddingCostMap = "vertex_ai-embedding-models"

func findCatalogModel(snapshot catalogSnapshot, ref priceRef, model string) (catalogModel, bool) {
	if ref.Provider == vertexEmbeddingCostMap && vertexCharacterBilled(model) {
		// text-embedding-* bill per 1,000 characters, which a token price
		// listed beside it would misstate.
		return catalogModel{}, false
	}
	for _, id := range catalogKeyCandidates(ref, model) {
		for _, m := range snapshot.Models {
			if m.ID != id && !(ref.Source == "modelsdev" && m.ID == ref.Provider+"/"+id) {
				continue
			}
			if ref.Provider != "" && ref.Source != "openrouter" && m.Provider != ref.Provider {
				continue
			}
			return m, true
		}
	}
	return catalogModel{}, false
}

type priceVote struct {
	Source           string `json:"source"`
	Provider         string `json:"provider,omitempty"`
	InputPerMillion  string `json:"input_per_million"`
	OutputPerMillion string `json:"output_per_million"`
	Direct           bool   `json:"direct,omitempty"`
}

// agree reports whether two decimal rates are within 1% of each other.
func agree(a, b string) bool {
	x, okX := new(big.Rat).SetString(a)
	y, okY := new(big.Rat).SetString(b)
	if !okX || !okY {
		return false
	}
	if x.Cmp(y) == 0 {
		return true
	}
	diff := new(big.Rat).Sub(x, y)
	diff.Abs(diff)
	larger := x
	if y.Cmp(x) > 0 {
		larger = y
	}
	limit := new(big.Rat).Mul(larger, big.NewRat(1, 100))
	return diff.Cmp(limit) <= 0
}

func isZero(rate string) bool {
	r, ok := new(big.Rat).SetString(rate)
	return ok && r.Sign() == 0
}

const higherOfDisagreeing = "higher_of_disagreeing"

type priceDecision struct {
	vote       priceVote // Original vote supplying the price metadata.
	input      string
	output     string
	confidence string
}

// decideVotes takes a direct provider rate first. For community rates,
// each direction takes its maximum and metadata comes from the highest
// input-plus-output sum. Differences within 1% are marked corroborated.
// A lone all-zero community vote needs corroboration.
func decideVotes(votes []priceVote) priceDecision {
	var direct priceVote
	for _, vote := range votes {
		if !vote.Direct {
			continue
		}
		if vote.InputPerMillion != "" && vote.OutputPerMillion != "" {
			return priceDecision{vote, vote.InputPerMillion, vote.OutputPerMillion, "provider_published"}
		}
		if !direct.Direct {
			direct = vote
		}
	}
	community := slices.DeleteFunc(slices.Clone(votes), func(vote priceVote) bool { return vote.Direct })
	decision := communityPriceDecision(community)
	if direct.Direct {
		decision.vote, decision.confidence = direct, "provider_published"
		if direct.InputPerMillion != "" {
			decision.input = direct.InputPerMillion
		}
		if direct.OutputPerMillion != "" {
			decision.output = direct.OutputPerMillion
		}
	}
	return decision
}

func communityPriceDecision(votes []priceVote) priceDecision {
	if len(votes) == 0 {
		return priceDecision{}
	}
	sort.SliceStable(votes, func(i, j int) bool { return votes[i].Source < votes[j].Source })
	first := votes[0]
	decision := priceDecision{first, first.InputPerMillion, first.OutputPerMillion, "single_source"}
	for i, vote := range votes[1:] {
		for _, previous := range votes[:i+1] {
			inputCompared := previous.InputPerMillion != "" && vote.InputPerMillion != ""
			outputCompared := previous.OutputPerMillion != "" && vote.OutputPerMillion != ""
			if inputCompared && !agree(previous.InputPerMillion, vote.InputPerMillion) ||
				outputCompared && !agree(previous.OutputPerMillion, vote.OutputPerMillion) {
				decision.confidence = higherOfDisagreeing
				return highestPriceDecision(decision, votes[1:])
			}
			if inputCompared || outputCompared {
				decision.confidence = "corroborated"
			}
		}
	}
	if len(votes) > 1 {
		decision = highestPriceDecision(decision, votes[1:])
	}
	if isZero(decision.input) && isZero(decision.output) {
		complete := 0
		for _, vote := range votes {
			if isZero(vote.InputPerMillion) && isZero(vote.OutputPerMillion) {
				complete++
			}
		}
		if complete < 2 {
			return priceDecision{}
		}
	}
	return decision
}

func highestPriceDecision(decision priceDecision, rest []priceVote) priceDecision {
	sum := func(v priceVote) *big.Rat {
		total := new(big.Rat)
		for _, field := range [...]string{v.InputPerMillion, v.OutputPerMillion} {
			if rate, ok := new(big.Rat).SetString(field); ok {
				total.Add(total, rate)
			}
		}
		return total
	}
	largest := sum(decision.vote)
	for _, vote := range rest {
		total := sum(vote)
		if total.Cmp(largest) > 0 {
			decision.vote, largest = vote, total
		}
		decision.input = higherPublishedRate(decision.input, vote.InputPerMillion)
		decision.output = higherPublishedRate(decision.output, vote.OutputPerMillion)
	}
	return decision
}

// higherPublishedRate retains the highest price published for a comparable field.
func higherPublishedRate(chosen, other string) string {
	if chosen == "" {
		return other
	}
	if other == "" || chosen == other {
		return chosen
	}
	a, _ := new(big.Rat).SetString(chosen)
	b, _ := new(big.Rat).SetString(other)
	if b.Cmp(a) > 0 {
		return other
	}
	return chosen
}

// modelsDevMetadata keeps the facts the console shows next to a price.
func modelsDevMetadata(entry map[string]json.RawMessage) json.RawMessage {
	keep := map[string]json.RawMessage{}
	for _, k := range []string{"limit", "reasoning", "tool_call", "structured_output", "attachment", "knowledge", "release_date", "last_updated", "status", "open_weights", "family"} {
		if v, ok := entry[k]; ok && len(v) > 0 && string(v) != "null" {
			keep[k] = v
		}
	}
	if len(keep) == 0 {
		return nil
	}
	out, _ := json.Marshal(keep)
	return out
}

// vertexMultiRegionOrigin is the origin of Vertex AI's us and eu
// multi-region endpoints.
var vertexMultiRegionOrigin = lazyregexp.New(`^https://aiplatform\.(us|eu)\.rep\.googleapis\.com(/|$)`)

// vertexGlobalPath is the path of a global Vertex AI connection on the bare
// host: only the global location is served there.
var vertexGlobalPath = lazyregexp.New(`^v1/projects/[a-z0-9-]{1,63}/locations/global/publishers/google/?$`)

// templateMatchURL is the base URL as the preset templates are matched: a
// Vertex AI multi-region host (aiplatform.us.rep.googleapis.com) reads as
// the {region}-aiplatform.googleapis.com host its template names, so a us
// or eu connection is priced like any other Vertex AI location.
func templateMatchURL(base string) string {
	// The global location is the bare aiplatform.googleapis.com host, which
	// reads as the template's global-aiplatform.googleapis.com; without this
	// a global connection declared without its preset was never priced
	// (rate_unavailable on the real API, 2026-11-29).
	if rest, ok := strings.CutPrefix(base, "https://aiplatform.googleapis.com/"); ok && vertexGlobalPath.MatchString(rest) {
		return "https://global-aiplatform.googleapis.com/" + rest
	}
	m := vertexMultiRegionOrigin.FindStringSubmatch(base)
	if m == nil {
		return base
	}
	return "https://" + m[1] + "-aiplatform.googleapis.com" + strings.TrimPrefix(base, "https://aiplatform."+m[1]+".rep.googleapis.com")
}

// templateHost turns a preset URL template into an anchored pattern for the
// scheme and host: each {placeholder} is one DNS label. A leading
// "{region}-" is optional: Vertex AI's global location is the bare
// aiplatform.googleapis.com host.
// templateBase matches a base URL that fills every placeholder of a preset
// template, with an optional trailing slash.
func templateBase(template string) *regexp.Regexp {
	if re, ok := templateBaseCache.Load(template); ok {
		return re.(*regexp.Regexp)
	}
	pattern := templatePlaceholder.ReplaceAllString(regexp.QuoteMeta(strings.TrimSuffix(template, "/")), `[a-z0-9-]{1,63}`)
	re, _ := templateBaseCache.LoadOrStore(template, regexp.MustCompile(`^`+pattern+`/?$`))
	return re.(*regexp.Regexp)
}

func templateHost(template string) *regexp.Regexp {
	if re, ok := templateHostCache.Load(template); ok {
		return re.(*regexp.Regexp)
	}
	rest := strings.TrimPrefix(template, "https://")
	host := rest
	if i := strings.Index(rest, "/"); i >= 0 {
		host = rest[:i]
	}
	pattern := regexp.QuoteMeta(host)
	pattern = templateLeadingPlaceholder.ReplaceAllString(pattern, `([a-z0-9-]{1,63}-)?`)
	pattern = templatePlaceholder.ReplaceAllString(pattern, `[a-z0-9-]{1,63}`)
	re, _ := templateHostCache.LoadOrStore(template, regexp.MustCompile(`^https://`+pattern+`(/|$)`))
	return re.(*regexp.Regexp)
}

// The template patterns are compiled once per preset template: connection
// pricing resolves them on every request, and compiling them there was most
// of the request CPU. Templates come from the fixed preset catalog,
// so the caches stay bounded by its size.
var (
	templatePlaceholder        = lazyregexp.New(`\\\{[a-z]+\\\}`)
	templateLeadingPlaceholder = lazyregexp.New(`^\\\{[a-z]+\\\}-`)
	templateBaseCache          sync.Map
	templateHostCache          sync.Map
)
