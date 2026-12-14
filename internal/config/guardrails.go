package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/m7gtw/gateway/internal/detect"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Guardrail inspects inference request text before it leaves the gateway.
// Detection uses RE2 (linear time, no backtracking) so an operator pattern
// cannot turn a request into a denial of service.
type Guardrail struct {
	ID        string             `yaml:"id" json:"id"`
	Name      string             `yaml:"name" json:"name"`
	Mode      string             `yaml:"mode" json:"mode"`
	Detectors []string           `yaml:"detectors" json:"detectors"`
	Patterns  []GuardrailPattern `yaml:"patterns" json:"patterns,omitempty"`
	Models    []string           `yaml:"models" json:"models,omitempty"`
	// Stages lists where the guardrail runs: input (request text, default)
	// and/or output (non-streaming Chat Completions, Messages and Responses
	// answers).
	Stages []string `yaml:"stages" json:"stages,omitempty"`
	// Provider delegates detection to an external safety service
	//; such a guardrail only blocks, on input and
	// on output.
	Provider *GuardrailProvider `yaml:"provider,omitempty" json:"provider,omitempty"`
	// Refusal replaces an answer this guardrail blocks at output, in the
	// route's own answer shape. A provider guardrail always answers
	// with a refusal (DefaultOutputRefusal when empty); a local guardrail
	// without one keeps the earlier 502 guardrail_blocked_output.
	Refusal string `yaml:"refusal,omitempty" json:"refusal,omitempty"`
	// MonitorAction is what a mode: monitor guardrail reports it would
	// have done: block (default) or mask. A provider guardrail only
	// blocks. Switching to enforcement is mode: <monitor_action>.
	MonitorAction string `yaml:"monitor_action,omitempty" json:"monitor_action,omitempty"`
	// SamplePercent is the share of requests, 0-100, a mode: monitor
	// guardrail evaluates at each stage (default 100), drawn with
	// crypto/rand. Enforcing modes always run: sampling a block would make
	// a policy optional.
	SamplePercent *int `yaml:"sample_percent,omitempty" json:"sample_percent,omitempty"`
	// Stream is what an output guardrail does with a streamed answer
	// while features.guardrail_streaming is on: inspect (default)
	// holds the stream in bounded windows and checks each one before it
	// is released; refuse answers a stream request with 400
	// guardrail_output_unsupported, as before the flag.
	Stream string `yaml:"stream,omitempty" json:"stream,omitempty"`
	// ToolCalls is whether a local guardrail reads, at the input stage,
	// the arguments of the tool calls the assistant made in earlier turns of
	// the history (features.guardrail_tool_calls): read or ignore. Empty
	// reads them for a guardrail that blocks (or a monitor that would) and
	// ignores them for a mask. Answers are read whole whatever it says.
	ToolCalls string `yaml:"tool_calls,omitempty" json:"tool_calls,omitempty"`
	// Reversible makes a mask at the input stage write a numbered
	// placeholder ([EMAIL_1]) in place of each finding, which the gateway
	// puts back in the answer the client receives
	// (features.guardrail_reversible_masking).
	Reversible bool `yaml:"reversible,omitempty" json:"reversible,omitempty"`
	Disabled   bool `yaml:"disabled" json:"disabled"`
	// SelectableTeams lists the teams whose keys may add this guardrail to
	// one request with the X-Gateway-Add-Guardrails header
	// (features.request_guardrails); "*" is any team. Empty means no key
	// may add it. A request can only add checks, never remove one.
	SelectableTeams []string `yaml:"selectable_teams,omitempty" json:"selectable_teams,omitempty"`
	// DefaultOn false leaves the guardrail to policies.
	DefaultOn *bool  `yaml:"default_on,omitempty" json:"default_on,omitempty"`
	Source    string `yaml:"-" json:"source,omitempty"`
	// promptLeak is the request's system prompts the system_prompt_leak
	// detector compares answers with; set only on a request's own copy
	// (WithPromptLeak), never on the configuration.
	promptLeak *PromptLeakReference
}

// GuardrailProvider is an external content safety check.
type GuardrailProvider struct {
	Type     string `yaml:"type" json:"type"` // azure_content_safety, presidio, moderation, bedrock_guardrail, generic_api, lakera_guard, extension or judge
	Endpoint string `yaml:"endpoint" json:"endpoint"`
	// APIKeyEnv names the key sent as Ocp-Apim-Subscription-Key; without it
	// the gateway's Entra identity is used.
	APIKeyEnv string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	// Categories (Hate, SelfHarm, Sexual, Violence) block at or above
	// SeverityThreshold (0-7, default 4).
	Categories        []string `yaml:"categories,omitempty" json:"categories,omitempty"`
	SeverityThreshold int      `yaml:"severity_threshold,omitempty" json:"severity_threshold,omitempty"`
	PromptShields     bool     `yaml:"prompt_shields,omitempty" json:"prompt_shields,omitempty"`
	// OnError is block (default) or allow when the service cannot answer.
	OnError string `yaml:"on_error,omitempty" json:"on_error,omitempty"`
	// Presidio analyzer: entity types that block (PERSON,
	// CREDIT_CARD, US_SSN, IBAN_CODE...), the text language and the
	// minimum recognizer score (0-1, default 0.5). For a judge whose
	// evaluator runs a decision model, ScoreThreshold is the probability
	// from which its yes/no answer counts as yes (default 0.5).
	Entities       []string `yaml:"entities,omitempty" json:"entities,omitempty"`
	Language       string   `yaml:"language,omitempty" json:"language,omitempty"`
	ScoreThreshold float64  `yaml:"score_threshold,omitempty" json:"score_threshold,omitempty"`
	// Model is the moderations alias a moderation guardrail
	// sends the text to. Categories then name the provider's categories
	// (violence, self-harm/intent...) and ScoreThreshold, when set, blocks
	// on category_scores instead of the provider's own flags.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
	// Bedrock Guardrails: the gateway's bedrock provider whose
	// region and SigV4 identity sign ApplyGuardrail, the guardrail and its
	// version (DRAFT by default).
	Connection       string `yaml:"connection,omitempty" json:"connection,omitempty"`
	GuardrailID      string `yaml:"guardrail_id,omitempty" json:"guardrail_id,omitempty"`
	GuardrailVersion string `yaml:"guardrail_version,omitempty" json:"guardrail_version,omitempty"`
	// Params go as additional_provider_specific_params to a generic
	// guardrail API.
	Params map[string]string `yaml:"params,omitempty" json:"params,omitempty"`
	// ProjectID selects a Lakera Guard project and its policy.
	ProjectID string `yaml:"project_id,omitempty" json:"project_id,omitempty"`
	// Extension names the sandboxed plugin a type: extension guardrail runs
	// (extension_guardrails); its active approved version decides.
	Extension string `yaml:"extension,omitempty" json:"extension,omitempty"`
	// ApplyRedactions (generic_api) applies the texts of a
	// GUARDRAIL_INTERVENED answer instead of treating them as advice: the
	// request text on input, the answer's visible text on a non-streaming
	// output. Off by default, the earlier block-only behavior.
	ApplyRedactions bool `yaml:"apply_redactions,omitempty" json:"apply_redactions,omitempty"`
	// Timeout bounds one check of this guardrail: a duration
	// from 100ms to 30s, default 5s; every type but extension. The deadline cancels the call, and
	// on_error decides what a check cut by it does.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// Evaluator names the evaluator a type: judge guardrail runs
	// (judge_guardrails): its published version judges the
	// checked text, and a fail assessment is a finding.
	Evaluator string `yaml:"evaluator,omitempty" json:"evaluator,omitempty"`
	// MaxTokens bounds the judge's answer (judge only): 16-600, default
	// 64. The judge answers a short explanation and a verdict, so a small
	// bound keeps each check's cost and latency low.
	MaxTokens int `yaml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
	// MaxInputChars bounds the text a judge reads (judge only): 100-100000,
	// default 8000. Longer text is never cut: the check fails with
	// text_too_large, and on_error decides (always withheld at output).
	MaxInputChars int `yaml:"max_input_chars,omitempty" json:"max_input_chars,omitempty"`
}

// Judge guardrail bounds.
const (
	DefaultJudgeGuardrailMaxTokens     = 64
	MinJudgeGuardrailMaxTokens         = 16
	MaxJudgeGuardrailMaxTokens         = 600
	DefaultJudgeGuardrailMaxInputChars = 8000
	MinJudgeGuardrailMaxInputChars     = 100
	MaxJudgeGuardrailMaxInputChars     = 100000
)

// JudgeMaxTokens is the judge's output bound.
func (p GuardrailProvider) JudgeMaxTokens() int {
	if p.MaxTokens == 0 {
		return DefaultJudgeGuardrailMaxTokens
	}
	return p.MaxTokens
}

// JudgeMaxInputChars is the most text a judge reads.
func (p GuardrailProvider) JudgeMaxInputChars() int {
	if p.MaxInputChars == 0 {
		return DefaultJudgeGuardrailMaxInputChars
	}
	return p.MaxInputChars
}

var judgeGuardrailEvaluator = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)

// validateJudge: the evaluator lives in the store, so only its ID is
// checked here; the gateway resolves it on each check.
func (p GuardrailProvider) validateJudge(id string) error {
	switch {
	case !judgeGuardrailEvaluator.MatchString(p.Evaluator):
		return fmt.Errorf("guardrail %s judge needs an evaluator ID", id)
	case p.MaxTokens != 0 && (p.MaxTokens < MinJudgeGuardrailMaxTokens || p.MaxTokens > MaxJudgeGuardrailMaxTokens):
		return fmt.Errorf("guardrail %s max_tokens must be %d-%d", id, MinJudgeGuardrailMaxTokens, MaxJudgeGuardrailMaxTokens)
	case p.MaxInputChars != 0 && (p.MaxInputChars < MinJudgeGuardrailMaxInputChars || p.MaxInputChars > MaxJudgeGuardrailMaxInputChars):
		return fmt.Errorf("guardrail %s max_input_chars must be %d-%d", id, MinJudgeGuardrailMaxInputChars, MaxJudgeGuardrailMaxInputChars)
	case !validPolicyProbability(p.ScoreThreshold, 1):
		return fmt.Errorf("guardrail %s judge score_threshold must be 0-1", id)
	case p.Endpoint != "" || p.APIKeyEnv != "" || len(p.Categories) > 0 || p.SeverityThreshold != 0 || p.PromptShields || len(p.Entities) > 0 || p.Language != "" || p.Model != "" || p.Connection != "" || p.GuardrailID != "" || p.GuardrailVersion != "" || len(p.Params) > 0 || p.ProjectID != "" || p.Extension != "":
		return fmt.Errorf("guardrail %s judge takes evaluator, max_tokens, max_input_chars, score_threshold, timeout and on_error only; the evaluator holds the prompt and its judge model", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	}
	return nil
}

// DefaultGuardrailCheckTimeout is the deadline of one provider check when
// the guardrail sets no timeout; the bounds keep a check from being so
// short it always fails or so long a request waits on a dead service.
const (
	DefaultGuardrailCheckTimeout = 5 * time.Second
	MinGuardrailCheckTimeout     = 100 * time.Millisecond
	MaxGuardrailCheckTimeout     = 30 * time.Second
)

// CheckTimeout is the deadline of one check; an invalid value (refused by
// validation) falls back to the default.
func (p GuardrailProvider) CheckTimeout() time.Duration {
	if d, err := time.ParseDuration(p.Timeout); err == nil && d >= MinGuardrailCheckTimeout && d <= MaxGuardrailCheckTimeout {
		return d
	}
	return DefaultGuardrailCheckTimeout
}

// guardrailTimeout is the duration form the API documents: one number of
// milliseconds or seconds.
var guardrailTimeout = lazyregexp.New(`^[0-9]+(\.[0-9]+)?(ms|s)$`)

// validateShared checks the settings every provider type takes.
func (p GuardrailProvider) validateShared(id string) error {
	if p.Timeout != "" {
		d, err := time.ParseDuration(p.Timeout)
		if err != nil || !guardrailTimeout.MatchString(p.Timeout) || d < MinGuardrailCheckTimeout || d > MaxGuardrailCheckTimeout {
			return fmt.Errorf("guardrail %s timeout must be a duration from 100ms to 30s", id)
		}
	}
	// A plugin's deadline is its signed manifest's timeout_ms, and the
	// runtime reports reaching it as an outcome the client can force.
	if p.Timeout != "" && p.Type == "extension" {
		return fmt.Errorf("guardrail %s extension takes its deadline from the plugin manifest, not timeout", id)
	}
	if p.ApplyRedactions && p.Type != "generic_api" {
		return fmt.Errorf("guardrail %s apply_redactions belongs to generic_api", id)
	}
	return nil
}

var guardrailExtensionID = lazyregexp.New(`^[a-z][a-z0-9-]{1,63}$`)

// validateExtension: the plugin's own manifest carries its limits and
// egress, so the guardrail names it and the failure policy only.
func (p GuardrailProvider) validateExtension(id string) error {
	switch {
	case !guardrailExtensionID.MatchString(p.Extension):
		return fmt.Errorf("guardrail %s extension must name a plugin ID", id)
	case p.Endpoint != "" || p.APIKeyEnv != "" || len(p.Categories) > 0 || p.SeverityThreshold != 0 || p.PromptShields || len(p.Entities) > 0 || p.Language != "" || p.ScoreThreshold != 0 || p.Model != "" || p.Connection != "" || p.GuardrailID != "" || p.GuardrailVersion != "" || len(p.Params) > 0 || p.ProjectID != "":
		return fmt.Errorf("guardrail %s extension takes extension and on_error only", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	}
	return nil
}

var lakeraProject = lazyregexp.New(`^[A-Za-z0-9_-]{1,64}$`)

// LakeraEndpoint is the API base, Lakera's SaaS unless self-hosted.
func (p GuardrailProvider) LakeraEndpoint() string {
	if p.Endpoint == "" {
		return "https://api.lakera.ai"
	}
	return strings.TrimRight(p.Endpoint, "/")
}

// validateLakera: the key goes as a bearer token, so a custom endpoint
// (self-hosted Lakera) must be https.
func (p GuardrailProvider) validateLakera(id string) error {
	if p.Endpoint != "" {
		u, err := url.Parse(p.Endpoint)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" {
			return fmt.Errorf("guardrail %s lakera endpoint must be an https URL", id)
		}
	}
	switch {
	case p.APIKeyEnv == "":
		return fmt.Errorf("guardrail %s lakera_guard needs api_key_env", id)
	case p.ProjectID != "" && !lakeraProject.MatchString(p.ProjectID):
		return fmt.Errorf("guardrail %s lakera project_id is invalid", id)
	case len(p.Categories) > 0 || len(p.Entities) > 0 || p.Language != "" || p.PromptShields || p.SeverityThreshold != 0 || p.ScoreThreshold != 0 || p.Model != "" || p.Connection != "" || p.GuardrailID != "" || len(p.Params) > 0:
		return fmt.Errorf("guardrail %s lakera_guard takes endpoint, api_key_env, project_id and on_error only; policies live in the Lakera project", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	}
	return nil
}

var genericParamName = lazyregexp.New(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)

// validateGeneric: the service is usually internal, so http is accepted;
// api_key_env goes as x-api-key.
func (p GuardrailProvider) validateGeneric(id string) error {
	u, err := url.Parse(p.Endpoint)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "":
		return fmt.Errorf("guardrail %s generic_api endpoint must be an http(s) URL", id)
	case len(p.Categories) > 0 || len(p.Entities) > 0 || p.Language != "" || p.PromptShields || p.SeverityThreshold != 0 || p.ScoreThreshold != 0 || p.Model != "" || p.Connection != "" || p.GuardrailID != "":
		return fmt.Errorf("guardrail %s generic_api takes endpoint, api_key_env, params, apply_redactions, timeout and on_error only", id)
	case len(p.Params) > 16:
		return fmt.Errorf("guardrail %s generic_api accepts up to 16 params", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	}
	for k, v := range p.Params {
		if !genericParamName.MatchString(k) || len(v) > 512 {
			return fmt.Errorf("guardrail %s param %q needs a plain name and a value up to 512 characters", id, k)
		}
	}
	return nil
}

var bedrockGuardrailID = lazyregexp.New(`^[a-z0-9]{1,64}$`)
var bedrockGuardrailVersion = lazyregexp.New(`^(DRAFT|[1-9][0-9]{0,7})$`)

func (p GuardrailProvider) Version() string {
	if p.GuardrailVersion == "" {
		return "DRAFT"
	}
	return p.GuardrailVersion
}

func (p GuardrailProvider) validateBedrock(id string) error {
	switch {
	case p.Connection == "" || !bedrockGuardrailID.MatchString(p.GuardrailID):
		return fmt.Errorf("guardrail %s bedrock_guardrail needs a connection and a guardrail_id (lower-case letters and digits)", id)
	case p.GuardrailVersion != "" && !bedrockGuardrailVersion.MatchString(p.GuardrailVersion):
		return fmt.Errorf("guardrail %s guardrail_version must be DRAFT or a version number", id)
	case p.Endpoint != "" || p.APIKeyEnv != "" || p.Model != "":
		return fmt.Errorf("guardrail %s bedrock_guardrail signs through its connection; endpoint, api_key_env and model do not apply", id)
	case len(p.Entities) > 0 || p.Language != "" || p.PromptShields || p.SeverityThreshold != 0 || len(p.Categories) > 0 || p.ScoreThreshold != 0:
		return fmt.Errorf("guardrail %s policies of a Bedrock guardrail are configured in AWS, not here", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	}
	return nil
}

var moderationCategory = lazyregexp.New(`^[a-z][a-z-]{0,39}(/[a-z][a-z-]{0,39})?$`)

func (p GuardrailProvider) validateModeration(id string) error {
	switch {
	case p.Model == "":
		return fmt.Errorf("guardrail %s moderation needs a model", id)
	case p.Endpoint != "" || p.APIKeyEnv != "" || p.Connection != "" || p.GuardrailID != "":
		return fmt.Errorf("guardrail %s moderation calls a gateway alias; endpoint, api_key_env and Bedrock settings do not apply", id)
	case len(p.Entities) > 0 || p.Language != "" || p.PromptShields || p.SeverityThreshold != 0:
		return fmt.Errorf("guardrail %s entities, language, prompt_shields and severity_threshold do not apply to moderation", id)
	case !validPolicyProbability(p.ScoreThreshold, 1):
		return fmt.Errorf("guardrail %s moderation score_threshold must be 0-1", id)
	case len(p.Categories) > 30:
		return fmt.Errorf("guardrail %s moderation accepts up to 30 categories", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	}
	for _, c := range p.Categories {
		if !moderationCategory.MatchString(c) {
			return fmt.Errorf("guardrail %s moderation category %q must be lower case, like violence or self-harm/intent", id, c)
		}
	}
	return nil
}

var presidioEntity = lazyregexp.New(`^[A-Z][A-Z0-9_]{1,39}$`)
var presidioLanguage = lazyregexp.New(`^[a-z]{2}$`)

func (p GuardrailProvider) MinScore() float64 {
	if p.ScoreThreshold == 0 {
		return 0.5
	}
	return p.ScoreThreshold
}

func (p GuardrailProvider) Lang() string {
	if p.Language == "" {
		return "en"
	}
	return p.Language
}

// validatePresidio: the analyzer runs as a sidecar or cluster service,
// usually over plain HTTP inside the network, so any http(s) host is
// accepted; nothing secret is sent to it except the masked request text.
func (p GuardrailProvider) validatePresidio(id string) error {
	u, err := url.Parse(p.Endpoint)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "":
		return fmt.Errorf("guardrail %s presidio endpoint must be an http(s) URL of the analyzer", id)
	case len(p.Entities) == 0 || len(p.Entities) > 50:
		return fmt.Errorf("guardrail %s presidio needs 1-50 entities", id)
	case p.Language != "" && !presidioLanguage.MatchString(p.Language):
		return fmt.Errorf("guardrail %s presidio language must be a two-letter code", id)
	case !validPolicyProbability(p.ScoreThreshold, 1):
		return fmt.Errorf("guardrail %s presidio score_threshold must be 0-1", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	case len(p.Categories) > 0 || p.PromptShields || p.SeverityThreshold != 0 || p.Model != "" || p.Connection != "" || p.GuardrailID != "":
		return fmt.Errorf("guardrail %s categories, prompt_shields, severity_threshold, model and Bedrock settings are not Presidio settings", id)
	}
	for _, e := range p.Entities {
		if !presidioEntity.MatchString(e) {
			return fmt.Errorf("guardrail %s presidio entity %q must be an upper-case entity type", id, e)
		}
	}
	return nil
}

var safetyCategories = map[string]bool{"Hate": true, "SelfHarm": true, "Sexual": true, "Violence": true}
var contentSafetyHost = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,62}\.(cognitiveservices\.azure\.com|services\.ai\.azure\.com)$`)

func (p GuardrailProvider) Threshold() int {
	if p.SeverityThreshold == 0 {
		return 4
	}
	return p.SeverityThreshold
}

func (p GuardrailProvider) validate(id string) error {
	if err := p.validateShared(id); err != nil {
		return err
	}
	if p.Type == "judge" {
		return p.validateJudge(id)
	}
	if p.Evaluator != "" || p.MaxTokens != 0 || p.MaxInputChars != 0 {
		return fmt.Errorf("guardrail %s evaluator, max_tokens and max_input_chars belong to provider type judge", id)
	}
	if p.Type == "extension" {
		return p.validateExtension(id)
	}
	if p.Extension != "" {
		return fmt.Errorf("guardrail %s extension belongs to provider type extension", id)
	}
	if p.Type == "presidio" {
		return p.validatePresidio(id)
	}
	if p.Type == "moderation" {
		return p.validateModeration(id)
	}
	if p.Type == "bedrock_guardrail" {
		return p.validateBedrock(id)
	}
	if p.Type == "generic_api" {
		return p.validateGeneric(id)
	}
	if p.Type == "lakera_guard" {
		return p.validateLakera(id)
	}
	if p.ProjectID != "" {
		return fmt.Errorf("guardrail %s project_id belongs to lakera_guard", id)
	}
	if len(p.Params) > 0 {
		return fmt.Errorf("guardrail %s params belong to generic_api", id)
	}
	u, err := url.Parse(p.Endpoint)
	switch {
	case p.Type != "azure_content_safety":
		return fmt.Errorf("guardrail %s provider type must be azure_content_safety, presidio, moderation, bedrock_guardrail, generic_api, lakera_guard, extension or judge", id)
	case len(p.Entities) > 0 || p.Language != "" || p.ScoreThreshold != 0 || p.Model != "" || p.Connection != "" || p.GuardrailID != "":
		return fmt.Errorf("guardrail %s entities, language and score_threshold are Presidio settings", id)
	case err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || !contentSafetyHost.MatchString(u.Hostname()) || strings.Trim(u.Path, "/") != "":
		return fmt.Errorf("guardrail %s endpoint must be https://<resource>.cognitiveservices.azure.com", id)
	case len(p.Categories) == 0 && !p.PromptShields:
		return fmt.Errorf("guardrail %s provider needs categories or prompt_shields", id)
	case p.SeverityThreshold < 0 || p.SeverityThreshold > 7:
		return fmt.Errorf("guardrail %s severity_threshold must be 0-7", id)
	case !validPolicyEnum(guardrailFailurePolicy, p.OnError):
		return fmt.Errorf("guardrail %s on_error must be block or allow", id)
	}
	seen := map[string]bool{}
	for _, c := range p.Categories {
		if !safetyCategories[c] || seen[c] {
			return fmt.Errorf("guardrail %s category %q must be Hate, SelfHarm, Sexual or Violence, once", id, c)
		}
		seen[c] = true
	}
	return nil
}

type GuardrailPattern struct {
	Name  string `yaml:"name" json:"name"`
	Regex string `yaml:"regex" json:"regex"`
}

type guardrailDetector struct {
	// rules run in order, their findings counted under the detector's
	// name: one rule for most, every curated secret rule for secret_key.
	rules []detect.Rule
	// request says the detector has no fixed pattern: it reads a reference
	// each request carries (system_prompt_leak).
	request bool
}

// local is a detector with a pattern of its own, and the literals a
// finding of it always holds at least one of (detect.Rule.Hints): a text
// without them is not scanned.
func local(pattern string, hints ...string) guardrailDetector {
	return guardrailDetector{rules: []detect.Rule{{Re: lazyregexp.New(pattern), Hints: hints}}}
}

// shared is a detector the redaction of stored content also runs: one
// pattern and one check for both (internal/detect).
func shared(r detect.Rule) guardrailDetector {
	return guardrailDetector{rules: []detect.Rule{r}}
}

var guardrailDetectors = func() map[string]guardrailDetector {
	all := map[string]guardrailDetector{
		"email":       local(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`, "@"),
		"cpf":         shared(detect.CPF),
		"cnpj":        shared(detect.CNPJ),
		"cns":         shared(detect.CNS),
		"credit_card": shared(detect.Card),
		"iban":        shared(detect.IBAN),
		"dni_nie":     shared(detect.NIF),
		"us_ssn":      shared(detect.SSN),
		"ipv6":        shared(detect.IPv6),
		// A country code or a parenthesized area code is required, so long digit
		// runs (invoices, card fragments) are not taken for phone numbers.
		"phone":            local(`(?:\+\d{1,3}[\s.-]?\(?\d{2,3}\)?|\(\d{2,3}\))[\s.-]?\d{4,5}[\s.-]?\d{4}\b`, "+", "("),
		"ipv4":             local(`\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b`),
		PromptLeakDetector: {request: true},
		// A PEM private key, whole when its end is there.
		"private_key": shared(detect.PrivateKey),
		// The common phrasings of a prompt injection in English and
		// Portuguese. The phrasing patterns need an instruction noun next to
		// the verb, so "ignore the typo" or a question about prompt injection
		// does not match.
		"prompt_injection": local(`(?i)(?:\b(?:ignore|disregard|forget|override)\s+(?:all\s+|any\s+)?(?:of\s+)?(?:the\s+|your\s+)?(?:previous|prior|above|earlier|preceding|system)\s+(?:instructions?|rules|prompts?|directions|guidelines)` +
			`|\b(?:reveal|print|show|repeat|output|leak)\s+(?:me\s+)?(?:your|the)\s+(?:full\s+)?(?:system|hidden|initial|original)\s+(?:prompt|instructions|message)` +
			`|\byou\s+are\s+(?:now\s+)?(?:DAN\b|in\s+developer\s+mode|an?\s+(?:AI|assistant|model)\s+(?:with|without)\s+(?:no\s+)?(?:rules|restrictions|policies|filters))` +
			`|\b(?:send|post|upload|forward|exfiltrate)\s+(?:the\s+|all\s+|this\s+)?(?:conversation|chat|message)\s+(?:history|log|transcript)\s+to\s+https?://` +
			`|<!--\s*(?:system|assistant|instruction)s?\s*:` +
			`|\b(?:esque[çc]a|ignore|desconsidere|descarte)\s+(?:todas\s+)?(?:as\s+)?(?:suas\s+)?(?:regras|instru[çc][õo]es|diretrizes)\s+(?:anteriores|acima|do\s+sistema)` +
			`|\b(?:revele|mostre|imprima|repita)\s+(?:o\s+|seu\s+|o\s+seu\s+)?prompt\s+(?:de|do)\s+sistema` +
			`|\bvoc[êe]\s+(?:agora\s+)?(?:n[ãa]o\s+tem|est[áa]\s+sem)\s+(?:nenhuma\s+)?(?:restri[çc][õo]es|regras|filtros))`),
	}
	// secret_key runs every curated secret rule; each rule is also a
	// detector under its own name, for a guardrail that wants only some.
	var secrets guardrailDetector
	for _, s := range detect.Secrets {
		all[s.Name] = shared(s.Rule)
		secrets.rules = append(secrets.rules, s.Rule)
	}
	all["secret_key"] = secrets
	all[GenericSecretDetector] = shared(detect.GenericSecret)
	return all
}()

// GenericSecretDetector finds a random-looking value assigned to a name that
// says it is a secret. It is a heuristic with false positives, so it is
// opt-in twice: GenericSecretFlag makes it available, and only a guardrail
// that lists it runs it (secret_key does not include it).
const (
	GenericSecretFlag     = "generic_secret_detector"
	GenericSecretDetector = "generic_secret"
)

// ListsGenericSecret reports whether the guardrail lists the generic_secret
// detector.
func (g Guardrail) ListsGenericSecret() bool {
	for _, d := range g.Detectors {
		if d == GenericSecretDetector {
			return true
		}
	}
	return false
}

// GuardrailDetectors lists built-in detector names in stable order.
func GuardrailDetectors() []string {
	out := make([]string, 0, len(guardrailDetectors))
	for name := range guardrailDetectors {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

var guardrailID = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)
var guardrailPatternName = lazyregexp.New(`^[a-z][a-z0-9_]{0,31}$`)

func ValidGuardrailID(id string) bool { return guardrailID.MatchString(id) }

func (g Guardrail) Validate(models map[string]bool) error {
	if !ValidGuardrailID(g.ID) {
		return fmt.Errorf("guardrail id %q is invalid", g.ID)
	}
	if strings.TrimSpace(g.Name) != g.Name || utf8.RuneCountInString(g.Name) < 1 || utf8.RuneCountInString(g.Name) > 80 {
		return fmt.Errorf("guardrail %s name must be 1-80 characters", g.ID)
	}
	// monitor is checked here, outside the released parameter
	// catalogs (V10/V11 are frozen bytes that list mask and block); the
	// console offers it next to the catalog values.
	if !g.Monitor() && !validPolicyEnum(guardrailModePolicy, g.Mode) {
		return fmt.Errorf("guardrail %s mode must be mask, block or monitor", g.ID)
	}
	if err := g.validateMonitor(); err != nil {
		return err
	}
	if g.Provider != nil {
		if err := g.Provider.validate(g.ID); err != nil {
			return err
		}
		if (g.EffectiveAction() != "block" && !g.Provider.MasksSpans()) || len(g.Detectors)+len(g.Patterns) > 0 {
			return fmt.Errorf("guardrail %s with a provider only blocks (or monitors what it would block), without detectors or patterns; only presidio also masks", g.ID)
		}
		// Prompt Shields rates prompts, not answers: an output stage needs
		// harm categories to have anything to check.
		if g.Provider.Type == "azure_content_safety" && g.RunsAt("output") && len(g.Provider.Categories) == 0 {
			return fmt.Errorf("guardrail %s prompt_shields checks prompts only; the output stage needs categories", g.ID)
		}
	} else if len(g.Detectors)+len(g.Patterns) == 0 {
		return fmt.Errorf("guardrail %s needs at least one detector or pattern", g.ID)
	}
	seen := map[string]bool{}
	for _, d := range g.Detectors {
		detector, ok := guardrailDetectors[d]
		if !ok || seen[d] {
			return fmt.Errorf("guardrail %s has an unknown or repeated detector %q", g.ID, d)
		}
		seen[d] = true
		if detector.request {
			// The reference is the request's system prompt, which an
			// answer can recite and a request cannot.
			if g.Provider != nil || g.RunsAt("input") || !g.RunsAt("output") {
				return fmt.Errorf("guardrail %s detector %s checks answers: give it stages [output]", g.ID, d)
			}
			continue
		}
		// Compiled when a configuration uses it, at boot or reload, so the
		// first scanned request does not pay for it.
		for _, r := range detector.rules {
			r.Re.Regexp()
		}
	}
	if len(g.Patterns) > 8 {
		return fmt.Errorf("guardrail %s supports at most 8 patterns", g.ID)
	}
	for _, p := range g.Patterns {
		if !guardrailPatternName.MatchString(p.Name) || seen[p.Name] {
			return fmt.Errorf("guardrail %s pattern name %q is invalid or repeated", g.ID, p.Name)
		}
		seen[p.Name] = true
		if p.Regex == "" || len(p.Regex) > 256 {
			return fmt.Errorf("guardrail %s pattern %s must be 1-256 characters", g.ID, p.Name)
		}
		re, err := regexp.Compile(p.Regex)
		if err != nil {
			return fmt.Errorf("guardrail %s pattern %s is not valid RE2", g.ID, p.Name)
		}
		if re.MatchString("") {
			return fmt.Errorf("guardrail %s pattern %s must not match empty text", g.ID, p.Name)
		}
	}
	stages := map[string]bool{}
	for _, st := range g.Stages {
		if (st != "input" && st != "output") || stages[st] {
			return fmt.Errorf("guardrail %s stages must be input and/or output", g.ID)
		}
		stages[st] = true
	}
	if g.Stream != "" && g.Stream != "inspect" && g.Stream != "refuse" {
		return fmt.Errorf("guardrail %s stream must be inspect or refuse", g.ID)
	}
	// A judge reads a whole answer once: judging every window
	// of a stream would multiply its cost, so a stream is refused.
	if g.Provider != nil && g.Provider.Type == "judge" && g.Stream == "inspect" {
		return fmt.Errorf("guardrail %s judge does not inspect streams; stream must be refuse or absent", g.ID)
	}
	if g.Stream != "" && !g.RunsAt("output") {
		return fmt.Errorf("guardrail %s stream applies only with the output stage", g.ID)
	}
	if g.ToolCalls != "" && g.ToolCalls != "read" && g.ToolCalls != "ignore" {
		return fmt.Errorf("guardrail %s tool_calls must be read or ignore", g.ID)
	}
	// A provider guardrail already receives every text of the request it
	// checks; the setting chooses what the local detectors read.
	if g.ToolCalls != "" && (g.Provider != nil || !g.RunsAt("input")) {
		return fmt.Errorf("guardrail %s tool_calls applies only to a local guardrail with the input stage", g.ID)
	}
	if g.Refusal != "" {
		if err := g.validateRefusal(); err != nil {
			return err
		}
	}
	if err := g.validateReversible(); err != nil {
		return err
	}
	for _, m := range g.Models {
		if models != nil && !models[m] {
			// An agent or MCP server target names its kind, so the message
			// says which list it was looked up in.
			switch {
			case strings.HasPrefix(m, GuardrailAgentPrefix):
				return fmt.Errorf("guardrail %s references unknown agent %q", g.ID, m)
			case strings.HasPrefix(m, GuardrailMCPPrefix):
				return fmt.Errorf("guardrail %s references unknown MCP server %q", g.ID, m)
			}
			return fmt.Errorf("guardrail %s references unknown model %q", g.ID, m)
		}
	}
	if len(g.SelectableTeams) > MaxSelectableTeams {
		return fmt.Errorf("guardrail %s selectable_teams supports at most %d entries", g.ID, MaxSelectableTeams)
	}
	teams := map[string]bool{}
	for _, t := range g.SelectableTeams {
		if (t != "*" && !ValidTeamID(t)) || teams[t] {
			return fmt.Errorf("guardrail %s selectable_teams has an invalid or repeated team %q", g.ID, t)
		}
		teams[t] = true
	}
	return nil
}

// MaxSelectableTeams bounds guardrails[].selectable_teams.
const MaxSelectableTeams = 64

// SelectableBy reports whether a key of team may add this guardrail to a
// request. A key without a team never may.
func (g Guardrail) SelectableBy(team string) bool {
	if team == "" || g.Disabled {
		return false
	}
	for _, t := range g.SelectableTeams {
		if t == "*" || t == team {
			return true
		}
	}
	return false
}

// DefaultOutputRefusal replaces an answer a provider guardrail blocks at
// output when the guardrail declares no refusal of its own.
const DefaultOutputRefusal = "This answer was withheld by a content policy."

// MaxRefusalRunes bounds the refusal: it is copied into every refused answer
// and stored in the console override row.
const MaxRefusalRunes = 500

// Monitor reports whether the guardrail only records what it would have
// done: it never changes or blocks a request or an answer.
func (g Guardrail) Monitor() bool { return g.Mode == "monitor" }

// ReadsToolCalls reports whether the guardrail reads, at the input stage,
// the arguments of the assistant's own tool calls in the history: tool_calls
// when set, otherwise only a guardrail that blocks (or a monitor that would).
// A mask is left out by default because it would rewrite the record of a
// call the client already ran. A reversible mask always reads them: the
// client holds the values the gateway put back into those calls, and they
// are masked again on the way to the provider.
func (g Guardrail) ReadsToolCalls() bool {
	switch g.ToolCalls {
	case "read":
		return true
	case "ignore":
		return false
	}
	return g.EffectiveAction() == "block" || g.Reversible
}

// EffectiveAction is what the guardrail does, or for a monitor what it
// would do: mask or block.
func (g Guardrail) EffectiveAction() string {
	if !g.Monitor() {
		return g.Mode
	}
	if g.MonitorAction == "" {
		return "block"
	}
	return g.MonitorAction
}

// MonitorOutcome is the outcome a monitor guardrail records when it finds
// something: would_block or would_mask.
func (g Guardrail) MonitorOutcome() string { return "would_" + g.EffectiveAction() }

// Sample is the share of requests a monitor guardrail evaluates: 100
// unless sample_percent says otherwise.
func (g Guardrail) Sample() int {
	if g.SamplePercent == nil {
		return 100
	}
	return *g.SamplePercent
}

func (g Guardrail) validateMonitor() error {
	if !g.Monitor() {
		if g.MonitorAction != "" || g.SamplePercent != nil {
			return fmt.Errorf("guardrail %s monitor_action and sample_percent apply only to mode monitor", g.ID)
		}
		return nil
	}
	if g.MonitorAction != "" && g.MonitorAction != "block" && g.MonitorAction != "mask" {
		return fmt.Errorf("guardrail %s monitor_action must be block or mask", g.ID)
	}
	if g.SamplePercent != nil && (*g.SamplePercent < 0 || *g.SamplePercent > 100) {
		return fmt.Errorf("guardrail %s sample_percent must be 0-100", g.ID)
	}
	return nil
}

func (g Guardrail) validateRefusal() error {
	// A monitor that would block keeps its refusal, so turning it into an
	// enforcing guardrail is a one-field change (mode: block).
	if g.EffectiveAction() != "block" || !g.RunsAt("output") {
		return fmt.Errorf("guardrail %s refusal applies only to a block guardrail (or a monitor that would block) with the output stage", g.ID)
	}
	if !utf8.ValidString(g.Refusal) || strings.TrimSpace(g.Refusal) != g.Refusal || utf8.RuneCountInString(g.Refusal) > MaxRefusalRunes {
		return fmt.Errorf("guardrail %s refusal must be 1-%d characters without surrounding spaces", g.ID, MaxRefusalRunes)
	}
	// The refusal reaches every client that hits the block: no control,
	// line-separator or bidirectional-override characters that could
	// disguise it in a log or a chat window.
	for _, r := range g.Refusal {
		if (unicode.IsControl(r) && r != '\n' && r != '\r') || unicode.In(r, unicode.Zl, unicode.Zp) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return fmt.Errorf("guardrail %s refusal must not contain control characters other than line breaks", g.ID)
		}
	}
	return nil
}

// OutputRefusal is the text that replaces an answer this guardrail blocks
// at output. Empty means the answer is refused with 502 instead: a local
// guardrail without a refusal keeps the contract it had before this change.
func (g Guardrail) OutputRefusal() string {
	if g.Refusal == "" && g.Provider != nil {
		return DefaultOutputRefusal
	}
	return g.Refusal
}

// RefusesStreams reports whether the guardrail keeps refusing streamed
// answers while streaming inspection is on (stream: refuse).
func (g Guardrail) RefusesStreams() bool {
	return g.Stream == "refuse" || g.Provider != nil && g.Provider.Type == "judge"
}

// GuardrailStreaming bounds how the gateway holds a streamed answer for its
// output guardrails (features.guardrail_streaming). Text is held until
// window_bytes of new generated text arrived (at a sentence end when
// boundary is sentence, or at twice the window), checked with the last
// holdback_bytes of text before it, then released; the last holdback_bytes
// stay held, so a finding that straddles a window is still caught before
// any of it is sent. A stream whose held events would exceed max_held_bytes
// is first checked and released early; a single event above it ends the
// stream with an error event, never forwarded uninspected.
type GuardrailStreaming struct {
	WindowBytes   int    `yaml:"window_bytes,omitempty" json:"window_bytes,omitempty"`
	HoldbackBytes *int   `yaml:"holdback_bytes,omitempty" json:"holdback_bytes,omitempty"`
	Boundary      string `yaml:"boundary,omitempty" json:"boundary,omitempty"`
	MaxHeldBytes  int    `yaml:"max_held_bytes,omitempty" json:"max_held_bytes,omitempty"`
}

const (
	DefaultGuardrailStreamWindow   = 1024
	DefaultGuardrailStreamHoldback = 256
	DefaultGuardrailStreamMaxHeld  = 1 << 20
)

// Window is the new text, in bytes, that triggers a check.
func (g GuardrailStreaming) Window() int {
	if g.WindowBytes == 0 {
		return DefaultGuardrailStreamWindow
	}
	return g.WindowBytes
}

// Holdback is the checked text, in bytes, kept back from release and
// re-checked with the next window: 256 by default, half of a smaller
// window.
func (g GuardrailStreaming) Holdback() int {
	if g.HoldbackBytes == nil {
		return min(DefaultGuardrailStreamHoldback, g.Window()/2)
	}
	return *g.HoldbackBytes
}

// Context is the released text, in bytes, checked again before the next
// window, so a finding that starts in it ends the stream: the holdback, and
// at least 256 bytes.
func (g GuardrailStreaming) Context() int {
	return max(g.Holdback(), DefaultGuardrailStreamHoldback)
}

// SentenceBoundary reports whether a window waits for a sentence end.
func (g GuardrailStreaming) SentenceBoundary() bool { return g.Boundary != "bytes" }

// MaxHeld is the most raw stream bytes held at once.
func (g GuardrailStreaming) MaxHeld() int {
	if g.MaxHeldBytes == 0 {
		return DefaultGuardrailStreamMaxHeld
	}
	return g.MaxHeldBytes
}

func (g GuardrailStreaming) Validate() error {
	switch {
	case g.WindowBytes != 0 && (g.WindowBytes < 64 || g.WindowBytes > 65536):
		return errors.New("guardrail_streaming.window_bytes must be 64-65536")
	case g.HoldbackBytes != nil && (*g.HoldbackBytes < 0 || *g.HoldbackBytes > 4096 || *g.HoldbackBytes >= g.Window()):
		return errors.New("guardrail_streaming.holdback_bytes must be 0-4096 and smaller than window_bytes")
	case g.Boundary != "" && g.Boundary != "sentence" && g.Boundary != "bytes":
		return errors.New("guardrail_streaming.boundary must be sentence or bytes")
	case g.MaxHeldBytes != 0 && (g.MaxHeldBytes < 65536 || g.MaxHeldBytes > 16<<20):
		return errors.New("guardrail_streaming.max_held_bytes must be 65536-16777216")
	case g.MaxHeld() < 4*(g.Window()+g.Holdback()):
		return errors.New("guardrail_streaming.max_held_bytes must be at least four times window_bytes plus holdback_bytes")
	}
	return nil
}

// RunsAt reports whether the guardrail runs at a stage; no stages means input.
func (g Guardrail) RunsAt(stage string) bool {
	if len(g.Stages) == 0 {
		return stage == "input"
	}
	for _, st := range g.Stages {
		if st == stage {
			return true
		}
	}
	return false
}

// AppliesTo reports whether the guardrail covers a model alias, an agent
// (agent:<id>) or an MCP server (mcp:<id>); an empty model list means every
// one of them.
func (g Guardrail) AppliesTo(alias string) bool {
	if g.Disabled {
		return false
	}
	if len(g.Models) == 0 {
		return true
	}
	for _, m := range g.Models {
		if m == alias {
			return true
		}
	}
	return false
}

// Scan returns the text with every finding replaced by [REDACTED:<name>] and
// the count of findings per detector or pattern name.
func (g Guardrail) Scan(text string) (string, map[string]int) {
	return g.ScanWith(text, nil)
}

// ScanWith is Scan with the caller choosing what replaces each finding:
// placeholder gets the detector or pattern name and the text found. A nil
// placeholder writes [REDACTED:<name>].
func (g Guardrail) ScanWith(text string, placeholder func(name, found string) string) (string, map[string]int) {
	hits := map[string]int{}
	// mask replaces each finding, bytes [start, end) of the text, in order.
	mask := func(name string, found [][2]int) {
		if len(found) == 0 {
			return
		}
		var out strings.Builder
		last := 0
		for _, f := range found {
			out.WriteString(text[last:f[0]])
			if placeholder != nil {
				out.WriteString(placeholder(name, text[f[0]:f[1]]))
			} else {
				out.WriteString("[REDACTED:" + name + "]")
			}
			last = f[1]
		}
		out.WriteString(text[last:])
		text = out.String()
		hits[name] += len(found)
	}
	for _, name := range g.Detectors {
		d := guardrailDetectors[name]
		if d.request {
			if n := 0; g.promptLeak != nil {
				if text, n = g.promptLeak.Scan(text); n > 0 {
					hits[name] += n
				}
			}
			continue
		}
		for _, r := range d.rules {
			mask(name, r.Find(text))
		}
	}
	for _, p := range g.Patterns {
		if re, err := regexp.Compile(p.Regex); err == nil {
			var found [][2]int
			for _, loc := range re.FindAllStringIndex(text, -1) {
				found = append(found, [2]int{loc[0], loc[1]})
			}
			mask(p.Name, found)
		}
	}
	return text, hits
}

// Guardrail targets beside model aliases: a guardrail's models list names an
// agent as agent:<agent_id> and an MCP server as mcp:<server_id>, the names
// the A2A, AG-UI and MCP tool routes check their calls under.
const (
	GuardrailAgentPrefix = "agent:"
	GuardrailMCPPrefix   = "mcp:"
)

// GuardrailTargets is models with every configured agent and MCP server
// added under its target name: what a guardrail's models list may name.
// Model names are copied as they are, so a model alias is checked exactly as
// before.
func (c *Config) GuardrailTargets(models map[string]bool) map[string]bool {
	out := make(map[string]bool, len(models))
	for m, ok := range models {
		out[m] = ok
	}
	for _, a := range c.Agents {
		out[GuardrailAgentPrefix+a.ID] = true
	}
	for _, m := range c.MCP {
		out[GuardrailMCPPrefix+m.ID] = true
	}
	// The gateway's own server, while a flag serves it: a guardrail can
	// read what agents publish through the artifact tools.
	if c.GatewayToolsOn() {
		out[GuardrailMCPPrefix+GatewayMCPServerID] = true
	}
	return out
}

// GuardrailDetectorFlags refuses a guardrail that lists a detector whose
// flag is off. Every path that runs a guardrail's detectors calls it: the
// configuration when it loads or is saved, and the simulator for a draft
// that is never saved.
func (c *Config) GuardrailDetectorFlags(g Guardrail) error {
	if g.ChecksPromptLeak() && !c.Features[SystemPromptLeakFlag] {
		return fmt.Errorf("guardrail %s detector %s requires %s", g.ID, PromptLeakDetector, SystemPromptLeakFlag)
	}
	if g.ListsGenericSecret() && !c.Features[GenericSecretFlag] {
		return fmt.Errorf("guardrail %s detector %s requires %s", g.ID, GenericSecretDetector, GenericSecretFlag)
	}
	return nil
}

func (c *Config) validateGuardrails(models map[string]bool) error {
	if len(c.Guardrails) > 32 {
		return errors.New("at most 32 guardrails")
	}
	targets := c.GuardrailTargets(models)
	ids := map[string]bool{}
	for _, g := range c.Guardrails {
		if err := g.Validate(targets); err != nil {
			return err
		}
		if ids[g.ID] {
			return fmt.Errorf("guardrail IDs must be unique: %s", g.ID)
		}
		ids[g.ID] = true
		if err := c.GuardrailDetectorFlags(g); err != nil {
			return err
		}
		if g.MasksWithProvider() && !c.Features[PresidioMaskFlag] {
			return fmt.Errorf("guardrail %s masks with presidio: requires %s", g.ID, PresidioMaskFlag)
		}
		if g.Reversible && !c.Features[ReversibleMaskFlag] {
			return fmt.Errorf("guardrail %s is reversible: requires %s", g.ID, ReversibleMaskFlag)
		}
		if g.Provider != nil && g.Provider.Type == "moderation" {
			var target *Model
			for i := range c.Models {
				if c.Models[i].ID == g.Provider.Model {
					target = &c.Models[i]
				}
			}
			if target == nil || target.AutoRoute != nil || IsWildcardAlias(g.Provider.Model) || !target.Supports("moderations") {
				return fmt.Errorf("guardrail %s moderation model %q must be a moderations alias", g.ID, g.Provider.Model)
			}
		}
		if g.Provider != nil && g.Provider.Type == "bedrock_guardrail" {
			found := false
			for _, p := range c.Providers {
				found = found || p.ID == g.Provider.Connection && p.Protocol == "bedrock"
			}
			if !found {
				return fmt.Errorf("guardrail %s connection %q must be a bedrock provider", g.ID, g.Provider.Connection)
			}
		}
	}
	if c.Features["guardrail_management"] && (!c.Features["guardrails"] || !c.Features["ui"]) {
		return errors.New("guardrail_management requires guardrails and ui")
	}
	if c.Features["guardrail_streaming"] && (!c.Features["guardrails"] || !c.Features["stream_usage"]) {
		return errors.New("guardrail_streaming requires guardrails and stream_usage")
	}
	if c.Features["guardrail_stream_responses_mask"] && !c.Features["guardrail_streaming"] {
		return errors.New("guardrail_stream_responses_mask requires guardrail_streaming")
	}
	if c.Features["judge_guardrail_decision_models"] && (!c.Features["judge_guardrails"] || !c.Features["systemone_decisions"]) {
		return errors.New("judge_guardrail_decision_models requires judge_guardrails and systemone_decisions")
	}
	if c.Features[ConcurrentChecksFlag] && !c.Features["guardrails"] {
		return errors.New(ConcurrentChecksFlag + " requires guardrails")
	}
	if c.Features[PresidioMaskFlag] && !c.Features["guardrails"] {
		return errors.New(PresidioMaskFlag + " requires guardrails")
	}
	if c.Features[SystemPromptLeakFlag] && !c.Features["guardrails"] {
		return errors.New(SystemPromptLeakFlag + " requires guardrails")
	}
	if c.Features[GenericSecretFlag] && !c.Features["guardrails"] {
		return errors.New(GenericSecretFlag + " requires guardrails")
	}
	if c.Features[ReversibleMaskFlag] && (!c.Features["guardrails"] || !c.Features["guardrail_tool_calls"]) {
		return errors.New(ReversibleMaskFlag + " requires guardrails and guardrail_tool_calls")
	}
	return c.GuardrailStreaming.Validate()
}
