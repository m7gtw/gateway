package config

import (
	"fmt"
	"strings"
)

// AgentRecognitionConfig (agent_recognition) says how the gateway
// recognizes coding-agent runs from the requests alone: which client made
// the request, which run it belongs to, the task the user typed and the
// tool steps, with nothing set up on the client. Every field is optional
// and is read on each request, so a change applies without a restart.
type AgentRecognitionConfig struct {
	// Clients are the operator's own rules, tried before the built-in
	// ones; the first rule that matches names the client.
	Clients []AgentClientRule `yaml:"clients,omitempty" json:"clients,omitempty"`
	// BuiltinClients keeps the shipped rules (default true). false leaves
	// only Clients.
	BuiltinClients *bool `yaml:"builtin_clients,omitempty" json:"builtin_clients,omitempty"`
	// UnknownClient says what a request no rule matches is called: none
	// (default, not recognized) or user_agent_product (the product token
	// of its User-Agent, as a name only: no run is derived for it).
	UnknownClient string `yaml:"unknown_client,omitempty" json:"unknown_client,omitempty"`
	// DeriveRun derives a run ID for a recognized client that sent none
	// (default true). false recognizes only runs the client identifies.
	DeriveRun *bool `yaml:"derive_run,omitempty" json:"derive_run,omitempty"`
	// TaskCapture keeps the text the user typed to start a run: off
	// (default, a keyed hash only), preview (first 200 characters) or full
	// (first 2,000). It needs features.content_capture, a content
	// encryption key and a content capture policy of the team.
	TaskCapture string `yaml:"task_capture,omitempty" json:"task_capture,omitempty"`
	// LinkWindowMinutes is how far back a subagent or a continued run is
	// looked for when the client names no parent (default 30, 1–1440).
	LinkWindowMinutes int `yaml:"link_window_minutes,omitempty" json:"link_window_minutes,omitempty"`
	// MaxToolSteps bounds the tool steps recorded from one request
	// (default 32, 1–256); the rest are counted.
	MaxToolSteps int `yaml:"max_tool_steps,omitempty" json:"max_tool_steps,omitempty"`
	// RetentionDays is how long a run is listed after its last request
	// (default 30, 1–3650); its spans follow spans.retention_days.
	RetentionDays int `yaml:"retention_days,omitempty" json:"retention_days,omitempty"`
	// TranscriptIngest bounds POST /v1/traces (agent_transcript_ingest).
	TranscriptIngest AgentTranscriptIngestConfig `yaml:"transcript_ingest,omitempty" json:"transcript_ingest,omitzero"`
}

// AgentTranscriptIngestConfig bounds one transcript upload.
type AgentTranscriptIngestConfig struct {
	// MaxRequestBytes is the largest body accepted (default 4 MiB,
	// 1 KiB–32 MiB).
	MaxRequestBytes int `yaml:"max_request_bytes,omitempty" json:"max_request_bytes,omitempty"`
	// MaxSpans is the most spans one upload may carry (default 1000,
	// 1–10000).
	MaxSpans int `yaml:"max_spans,omitempty" json:"max_spans,omitempty"`
}

// AgentClientRule recognizes one client and says where its requests carry
// what the gateway reads. A rule matches when any of its identity fields
// matches; every other field only applies to a request the rule matched.
// Header names are case-insensitive; text matches are exact prefixes or
// substrings of the client's own fixed text, never patterns.
type AgentClientRule struct {
	// Name is the agent name recorded for the client: 1–64 characters of
	// lowercase letters, digits, dots, underscores and dashes.
	Name string `yaml:"name" json:"name"`
	// Identity: any one is enough.
	UserAgentPrefixes    []string `yaml:"user_agent_prefixes,omitempty" json:"user_agent_prefixes,omitempty"`
	IdentityHeaders      []string `yaml:"identity_headers,omitempty" json:"identity_headers,omitempty"`
	SystemPromptContains []string `yaml:"system_prompt_contains,omitempty" json:"system_prompt_contains,omitempty"`
	// RunHeaders name the request headers that carry the client's own run
	// (session) ID, the first one present wins; RunBodyFields are body
	// fields tried after them, as dotted paths where ">" reads a string
	// field as a JSON document ("metadata.user_id>session_id").
	RunHeaders    []string `yaml:"run_headers,omitempty" json:"run_headers,omitempty"`
	RunBodyFields []string `yaml:"run_body_fields,omitempty" json:"run_body_fields,omitempty"`
	// AgentHeaders carry the ID of the agent inside the run that made the
	// request; a value equal to the run ID is the main agent, any other a
	// subagent. ParentAgentHeaders name the agent that spawned it.
	AgentHeaders       []string `yaml:"agent_headers,omitempty" json:"agent_headers,omitempty"`
	ParentAgentHeaders []string `yaml:"parent_agent_headers,omitempty" json:"parent_agent_headers,omitempty"`
	// AgentTypeHeaders carry the subagent's declared type.
	AgentTypeHeaders []string `yaml:"agent_type_headers,omitempty" json:"agent_type_headers,omitempty"`
	// ParentRunHeaders name the run that spawned this one, for a client
	// that gives every agent its own run ID.
	ParentRunHeaders []string `yaml:"parent_run_headers,omitempty" json:"parent_run_headers,omitempty"`
	// ClassHeader is a header whose value classes the request, through
	// ClassValues (its value to main, subagent, compaction or auxiliary).
	ClassHeader string            `yaml:"class_header,omitempty" json:"class_header,omitempty"`
	ClassValues map[string]string `yaml:"class_values,omitempty" json:"class_values,omitempty"`
	// SubagentSystemContains marks a subagent's request by text of its
	// system prompt, when no header says so.
	SubagentSystemContains []string `yaml:"subagent_system_contains,omitempty" json:"subagent_system_contains,omitempty"`
	// AuxiliarySystemPrefixes mark a helper call of the client (a title, a
	// routing decision) that is not a step of the run.
	AuxiliarySystemPrefixes []string `yaml:"auxiliary_system_prefixes,omitempty" json:"auxiliary_system_prefixes,omitempty"`
	// ContextPrefixes: a user text block that starts with one of these is
	// context the client added, not what the user typed.
	ContextPrefixes []string `yaml:"context_prefixes,omitempty" json:"context_prefixes,omitempty"`
	// TaskWrappers are tag names the client wraps a task in
	// ("objective" for <objective>…</objective>); the tags are dropped.
	TaskWrappers []string `yaml:"task_wrappers,omitempty" json:"task_wrappers,omitempty"`
	// SpawnTools are the tools the client starts a subagent with, and
	// SpawnPromptFields the input fields that carry the subagent's task.
	SpawnTools        []string `yaml:"spawn_tools,omitempty" json:"spawn_tools,omitempty"`
	SpawnPromptFields []string `yaml:"spawn_prompt_fields,omitempty" json:"spawn_prompt_fields,omitempty"`
	// CompactionRequestPrefixes: the last user text of the request that
	// asks the model to summarize the conversation starts with one.
	CompactionRequestPrefixes []string `yaml:"compaction_request_prefixes,omitempty" json:"compaction_request_prefixes,omitempty"`
	// ContinuationPrefixes: after compacting, the conversation restarts
	// with a user text that starts with one of these.
	ContinuationPrefixes []string `yaml:"continuation_prefixes,omitempty" json:"continuation_prefixes,omitempty"`
	// Source says where the rule's facts come from (documentation or
	// source of the client, with a version); shown with the rule.
	Source string `yaml:"source,omitempty" json:"source,omitempty"`
}

// Agent recognition bounds and defaults.
const (
	AgentTaskCaptureOff     = "off"
	AgentTaskCapturePreview = "preview"
	AgentTaskCaptureFull    = "full"
	// AgentTaskPreviewChars and AgentTaskFullChars are the characters kept
	// by each task_capture mode.
	AgentTaskPreviewChars = 200
	AgentTaskFullChars    = 2000

	AgentUnknownClientNone      = "none"
	AgentUnknownClientUserAgent = "user_agent_product"

	AgentDefaultLinkWindowMinutes = 30
	AgentMaxLinkWindowMinutes     = 1440
	AgentDefaultMaxToolSteps      = 32
	AgentMaxToolSteps             = 256
	AgentDefaultRetentionDays     = 30
	AgentMaxRetentionDays         = 3650
	AgentDefaultIngestBytes       = 4 << 20
	AgentMinIngestBytes           = 1 << 10
	AgentMaxIngestBytes           = 32 << 20
	AgentDefaultIngestSpans       = 1000
	AgentMaxIngestSpans           = 10000

	agentRuleMaxClients = 32
	agentRuleMaxList    = 16
	agentRuleMaxText    = 256
)

// Request classes a rule's class_values may name.
const (
	AgentClassMain       = "main"
	AgentClassSubagent   = "subagent"
	AgentClassCompaction = "compaction"
	AgentClassAuxiliary  = "auxiliary"
)

// builtinAgentClients are the shipped rules. Every fact is one the client's
// own documentation or source states, or one observed in the requests of
// the named version sent to a local capture server (https://m7gtw.com/docs/features/agent-recognition/
// lists them with their evidence). Nothing here is guessed: a client whose
// requests carry no run ID gets none, and its runs are derived.
var builtinAgentClients = []AgentClientRule{
	{
		Name:                      "claude-code",
		UserAgentPrefixes:         []string{"claude-cli/"},
		RunHeaders:                []string{"X-Claude-Code-Session-Id"},
		RunBodyFields:             []string{"metadata.user_id>session_id"},
		AgentHeaders:              []string{"x-claude-code-agent-id"},
		ParentAgentHeaders:        []string{"x-claude-code-parent-agent-id"},
		AgentTypeHeaders:          []string{"x-claude-code-agent-type"},
		ClassHeader:               "x-claude-code-request-class",
		ClassValues:               map[string]string{"main": AgentClassMain, "workflow": AgentClassMain, "subagent": AgentClassSubagent, "compaction": AgentClassCompaction, "auxiliary": AgentClassAuxiliary},
		SubagentSystemContains:    []string{"cc_is_subagent=true"},
		ContextPrefixes:           []string{"<system-reminder>", "<local-command-caveat>", "<command-name>", "<local-command-stdout>", "<task-notification>"},
		SpawnTools:                []string{"Agent", "Task"},
		SpawnPromptFields:         []string{"prompt"},
		CompactionRequestPrefixes: []string{"CRITICAL: Respond with TEXT ONLY. Do NOT call any tools."},
		ContinuationPrefixes:      []string{"This session is being continued from a previous conversation that ran out of context."},
		Source:                    "Claude Code LLM gateway protocol reference (request headers, gateway hint headers); requests of Claude Code 2.1.332 observed 2026-11-25",
	},
	{
		Name:                      "codex",
		UserAgentPrefixes:         []string{"codex_cli_rs/", "codex_exec/"},
		IdentityHeaders:           []string{"x-codex-turn-metadata", "x-codex-window-id"},
		RunHeaders:                []string{"session-id"},
		RunBodyFields:             []string{"client_metadata.session_id", "prompt_cache_key"},
		AgentHeaders:              []string{"thread-id"},
		ParentAgentHeaders:        []string{"x-codex-parent-thread-id"},
		ClassHeader:               "x-openai-subagent",
		ClassValues:               map[string]string{"collab_spawn": AgentClassSubagent, "review": AgentClassSubagent, "compact": AgentClassCompaction, "memory_consolidation": AgentClassAuxiliary},
		ContextPrefixes:           []string{"<environment_context>", "# AGENTS.md instructions for "},
		SpawnTools:                []string{"spawn_agent"},
		SpawnPromptFields:         []string{"message"},
		CompactionRequestPrefixes: []string{"You are performing a CONTEXT CHECKPOINT COMPACTION."},
		ContinuationPrefixes:      []string{"Another language model started to solve this problem and produced a summary of its thinking process."},
		Source:                    "Codex CLI source at rust-v0.172.0 (login/src/auth/default_client.rs, codex-api/src/requests/headers.rs, core/src/client.rs, protocol/src/protocol.rs, prompts/templates/compact); requests of Codex CLI 0.172.0 observed 2026-11-25",
	},
	{
		Name:                    "gemini-cli",
		UserAgentPrefixes:       []string{"GeminiCLI/", "GeminiCLI-"},
		ContextPrefixes:         []string{"<session_context>"},
		TaskWrappers:            []string{"objective"},
		SpawnTools:              []string{"invoke_agent"},
		SpawnPromptFields:       []string{"prompt"},
		SubagentSystemContains:  []string{"You are a sub-agent within a larger development system."},
		AuxiliarySystemPrefixes: []string{"You are a specialized Task Routing AI.", "You are a specialized system component responsible for distilling chat history"},
		Source:                  "Gemini CLI source at v0.71.1 (packages/core/src/core/contentGenerator.ts, prompts/snippets.ts); requests of Gemini CLI 0.71.1 in API key mode observed 2026-11-25",
	},
	{
		// agy reaches the gateway only through the Code Assist route
		// (subscription passthrough), which hands recognition the
		// envelope's "request" member, a Gemini request: the session field
		// is read there. agy encodes it as protobuf JSON (sessionId);
		// session_id is the field's own name.
		Name:              "antigravity",
		UserAgentPrefixes: []string{"antigravity/cli/"},
		RunBodyFields:     []string{"sessionId", "session_id"},
		Source:            "requests of the Antigravity CLI (agy) 1.5.27 on a personal Antigravity plan observed 2026-12-08 (User-Agent, envelope members); the session field read in the request descriptor agy 1.5.27 embeds (google.cloud.aiplatform GenerateContentRequest.session_id)",
	},
	{
		Name:                    "opencode",
		UserAgentPrefixes:       []string{"opencode/"},
		RunHeaders:              []string{"x-opencode-session-id", "x-opencode-session"},
		ParentRunHeaders:        []string{"x-opencode-parent-session-id"},
		SpawnTools:              []string{"task"},
		SpawnPromptFields:       []string{"prompt"},
		AuxiliarySystemPrefixes: []string{"You are a title generator.", "You are a context summarization agent."},
		Source:                  "OpenCode source at v1.19.6 (packages/opencode/src/session/llm/request.ts, agent/prompt/compaction.txt); requests of OpenCode 1.19.6 observed 2026-11-25",
	},
	{
		Name:                 "pi",
		SystemPromptContains: []string{"operating inside pi, a coding agent harness"},
		RunHeaders:           []string{"session_id"},
		RunBodyFields:        []string{"prompt_cache_key"},
		ContinuationPrefixes: []string{"The conversation history before this point was compacted into the following summary:"},
		Source:               "pi source at v0.73.1 (packages/ai/src/providers/openai-responses.ts, packages/coding-agent/src/core/messages.ts); requests of pi 0.73.1 observed 2026-11-25",
	},
	{
		Name:                    "grok-cli",
		UserAgentPrefixes:       []string{"grok-shell/"},
		IdentityHeaders:         []string{"x-grok-client-identifier"},
		RunHeaders:              []string{"x-grok-session-id"},
		ContextPrefixes:         []string{"<user_info>", "<system-reminder>"},
		TaskWrappers:            []string{"user_query"},
		AuxiliarySystemPrefixes: []string{"You are tasked with generating the session title.", "Write an ultra-short dashboard line that captures the AGENT'S REPLY"},
		Source:                  "Grok CLI settings reference (docs.x.ai/build/settings/reference: custom models, api_backend); requests of Grok CLI 1.0.92 (@xai-official/grok) on its three backends observed 2026-11-27",
	},
	// Agent apps that call the gateway themselves. None sends a header that
	// names it or a run ID: each is known by the opening of its own system
	// prompt, and its runs are derived.
	{
		Name:                 "openclaw",
		SystemPromptContains: []string{"You are a personal assistant running inside OpenClaw."},
		ContextPrefixes:      []string{"OpenClaw runtime context:"},
		Source:               "OpenClaw custom provider reference (docs.openclaw.ai/concepts/model-providers/custom-providers); requests of OpenClaw 2026.12.4 (npm openclaw) on Chat Completions, Responses and Messages observed 2026-12-06",
	},
	{
		Name:                 "hermes-agent",
		SystemPromptContains: []string{"You are Hermes Agent, built by Nous Research."},
		Source:               "Hermes Agent provider reference (hermes-agent.nousresearch.com/docs/integrations/providers); requests of Hermes Agent 0.23.6 on Chat Completions observed 2026-12-06",
	},
	{
		Name:                 "nod",
		SystemPromptContains: []string{"You are Nod. Complete currentInstruction."},
		ContextPrefixes:      []string{"Owner context."},
		Source:               "Nod model connections reference (nod.n8n.io/docs/connect/models); requests of the Nod server at revision 3f8fcd76 (desktop release 0.10.9) on Chat Completions observed 2026-12-06",
	},
}

// BuiltinAgentClients returns a copy of the shipped rules.
func BuiltinAgentClients() []AgentClientRule {
	out := make([]AgentClientRule, len(builtinAgentClients))
	for i, r := range builtinAgentClients {
		out[i] = r.clone()
	}
	return out
}

func (r AgentClientRule) clone() AgentClientRule {
	c := r
	for _, list := range []*[]string{&c.UserAgentPrefixes, &c.IdentityHeaders, &c.SystemPromptContains, &c.RunHeaders, &c.RunBodyFields, &c.AgentHeaders, &c.ParentAgentHeaders, &c.AgentTypeHeaders, &c.ParentRunHeaders,
		&c.SubagentSystemContains, &c.AuxiliarySystemPrefixes, &c.ContextPrefixes, &c.TaskWrappers, &c.SpawnTools, &c.SpawnPromptFields, &c.CompactionRequestPrefixes, &c.ContinuationPrefixes} {
		*list = append([]string(nil), *list...)
	}
	if r.ClassValues != nil {
		c.ClassValues = make(map[string]string, len(r.ClassValues))
		for k, v := range r.ClassValues {
			c.ClassValues[k] = v
		}
	}
	return c
}

// Clone copies the block, so a configuration copy shares no rule.
func (a AgentRecognitionConfig) Clone() AgentRecognitionConfig {
	c := a
	if a.Clients != nil {
		c.Clients = make([]AgentClientRule, len(a.Clients))
		for i, r := range a.Clients {
			c.Clients[i] = r.clone()
		}
	}
	if a.BuiltinClients != nil {
		v := *a.BuiltinClients
		c.BuiltinClients = &v
	}
	if a.DeriveRun != nil {
		v := *a.DeriveRun
		c.DeriveRun = &v
	}
	return c
}

// Rules is the effective ordered rule list: the operator's, then the
// shipped ones unless builtin_clients is false.
func (a AgentRecognitionConfig) Rules() []AgentClientRule {
	out := make([]AgentClientRule, 0, len(a.Clients)+len(builtinAgentClients))
	out = append(out, a.Clients...)
	if a.BuiltinClients == nil || *a.BuiltinClients {
		out = append(out, builtinAgentClients...)
	}
	return out
}

// BuiltinsOn reports whether the shipped rules apply.
func (a AgentRecognitionConfig) BuiltinsOn() bool {
	return a.BuiltinClients == nil || *a.BuiltinClients
}

// DerivesRun reports whether a run ID is derived when the client sent none.
func (a AgentRecognitionConfig) DerivesRun() bool { return a.DeriveRun == nil || *a.DeriveRun }

// TaskCaptureMode is the effective task_capture.
func (a AgentRecognitionConfig) TaskCaptureMode() string {
	if a.TaskCapture == "" {
		return AgentTaskCaptureOff
	}
	return a.TaskCapture
}

// TaskCaptureChars is how many characters of the task the mode keeps.
func (a AgentRecognitionConfig) TaskCaptureChars() int {
	switch a.TaskCaptureMode() {
	case AgentTaskCapturePreview:
		return AgentTaskPreviewChars
	case AgentTaskCaptureFull:
		return AgentTaskFullChars
	}
	return 0
}

// UnknownClientMode is the effective unknown_client.
func (a AgentRecognitionConfig) UnknownClientMode() string {
	if a.UnknownClient == "" {
		return AgentUnknownClientNone
	}
	return a.UnknownClient
}

func orDefault(v, fallback int) int {
	if v == 0 {
		return fallback
	}
	return v
}

// LinkWindow, ToolStepLimit, Retention, IngestBytes and IngestSpans are the
// effective numbers.
func (a AgentRecognitionConfig) LinkWindow() int {
	return orDefault(a.LinkWindowMinutes, AgentDefaultLinkWindowMinutes)
}
func (a AgentRecognitionConfig) ToolStepLimit() int {
	return orDefault(a.MaxToolSteps, AgentDefaultMaxToolSteps)
}
func (a AgentRecognitionConfig) Retention() int {
	return orDefault(a.RetentionDays, AgentDefaultRetentionDays)
}
func (a AgentRecognitionConfig) IngestBytes() int {
	return orDefault(a.TranscriptIngest.MaxRequestBytes, AgentDefaultIngestBytes)
}
func (a AgentRecognitionConfig) IngestSpans() int {
	return orDefault(a.TranscriptIngest.MaxSpans, AgentDefaultIngestSpans)
}

// Sources says, field by field, whether the effective value is the YAML's
// or the default.
func (a AgentRecognitionConfig) Sources() map[string]string {
	src := func(declared bool) string {
		if declared {
			return "yaml"
		}
		return "default"
	}
	return map[string]string{
		"clients":                             src(len(a.Clients) > 0),
		"builtin_clients":                     src(a.BuiltinClients != nil),
		"unknown_client":                      src(a.UnknownClient != ""),
		"derive_run":                          src(a.DeriveRun != nil),
		"task_capture":                        src(a.TaskCapture != ""),
		"link_window_minutes":                 src(a.LinkWindowMinutes != 0),
		"max_tool_steps":                      src(a.MaxToolSteps != 0),
		"retention_days":                      src(a.RetentionDays != 0),
		"transcript_ingest.max_request_bytes": src(a.TranscriptIngest.MaxRequestBytes != 0),
		"transcript_ingest.max_spans":         src(a.TranscriptIngest.MaxSpans != 0),
	}
}

func validAgentName(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// validHeaderName accepts an HTTP field name (RFC 9110 token), bounded.
func validHeaderName(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for _, c := range v {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
			return false
		}
	}
	return true
}

// agentCredentialHeaders are never read as a run or agent ID: their value
// is a secret, and an ID is stored and shown.
var agentCredentialHeaders = map[string]bool{"authorization": true, "proxy-authorization": true, "cookie": true, "set-cookie": true, "x-api-key": true, "api-key": true, "x-goog-api-key": true}

func validAgentText(v string) bool {
	if v == "" || len(v) > agentRuleMaxText {
		return false
	}
	for _, c := range v {
		if c < 0x20 && c != '\n' && c != '\t' {
			return false
		}
	}
	return true
}

// ValidateAgentRecognition checks the block even with the flag off, so
// turning the flag on never applies a rule that cannot work.
func (c *Config) ValidateAgentRecognition() error {
	a := c.AgentRecognition
	switch a.TaskCaptureMode() {
	case AgentTaskCaptureOff, AgentTaskCapturePreview, AgentTaskCaptureFull:
	default:
		return fmt.Errorf("agent_recognition.task_capture must be off, preview or full")
	}
	switch a.UnknownClientMode() {
	case AgentUnknownClientNone, AgentUnknownClientUserAgent:
	default:
		return fmt.Errorf("agent_recognition.unknown_client must be none or user_agent_product")
	}
	if a.LinkWindowMinutes < 0 || a.LinkWindowMinutes > AgentMaxLinkWindowMinutes {
		return fmt.Errorf("agent_recognition.link_window_minutes must be between 1 and %d", AgentMaxLinkWindowMinutes)
	}
	if a.MaxToolSteps < 0 || a.MaxToolSteps > AgentMaxToolSteps {
		return fmt.Errorf("agent_recognition.max_tool_steps must be between 1 and %d", AgentMaxToolSteps)
	}
	if a.RetentionDays < 0 || a.RetentionDays > AgentMaxRetentionDays {
		return fmt.Errorf("agent_recognition.retention_days must be between 1 and %d", AgentMaxRetentionDays)
	}
	if b := a.TranscriptIngest.MaxRequestBytes; b != 0 && (b < AgentMinIngestBytes || b > AgentMaxIngestBytes) {
		return fmt.Errorf("agent_recognition.transcript_ingest.max_request_bytes must be between %d and %d", AgentMinIngestBytes, AgentMaxIngestBytes)
	}
	if n := a.TranscriptIngest.MaxSpans; n < 0 || n > AgentMaxIngestSpans {
		return fmt.Errorf("agent_recognition.transcript_ingest.max_spans must be between 1 and %d", AgentMaxIngestSpans)
	}
	if len(a.Clients) > agentRuleMaxClients {
		return fmt.Errorf("agent_recognition.clients accepts at most %d rules", agentRuleMaxClients)
	}
	if a.TaskCaptureMode() != AgentTaskCaptureOff && c.Features["agent_recognition"] && !c.Features["content_capture"] {
		return fmt.Errorf("agent_recognition.task_capture %s requires features.content_capture", a.TaskCaptureMode())
	}
	seen := map[string]bool{}
	for i, r := range a.Clients {
		at := fmt.Sprintf("agent_recognition.clients[%d]", i)
		if !validAgentName(r.Name) {
			return fmt.Errorf("%s.name must be 1 to 64 lowercase letters, digits, dots, underscores or dashes", at)
		}
		if seen[r.Name] {
			return fmt.Errorf("%s.name %q is listed twice", at, r.Name)
		}
		seen[r.Name] = true
		if len(r.UserAgentPrefixes)+len(r.IdentityHeaders)+len(r.SystemPromptContains) == 0 {
			return fmt.Errorf("%s needs user_agent_prefixes, identity_headers or system_prompt_contains", at)
		}
		headers := map[string][]string{"identity_headers": r.IdentityHeaders, "run_headers": r.RunHeaders, "agent_headers": r.AgentHeaders, "parent_agent_headers": r.ParentAgentHeaders, "agent_type_headers": r.AgentTypeHeaders, "parent_run_headers": r.ParentRunHeaders}
		if r.ClassHeader != "" {
			headers["class_header"] = []string{r.ClassHeader}
		}
		for field, list := range headers {
			if len(list) > agentRuleMaxList {
				return fmt.Errorf("%s.%s accepts at most %d entries", at, field, agentRuleMaxList)
			}
			for _, h := range list {
				if !validHeaderName(h) {
					return fmt.Errorf("%s.%s: %q is not a header name", at, field, h)
				}
				if agentCredentialHeaders[strings.ToLower(h)] {
					return fmt.Errorf("%s.%s: %s carries a credential and is never read", at, field, h)
				}
			}
		}
		texts := map[string][]string{"user_agent_prefixes": r.UserAgentPrefixes, "system_prompt_contains": r.SystemPromptContains, "run_body_fields": r.RunBodyFields, "subagent_system_contains": r.SubagentSystemContains,
			"auxiliary_system_prefixes": r.AuxiliarySystemPrefixes, "context_prefixes": r.ContextPrefixes, "task_wrappers": r.TaskWrappers, "spawn_tools": r.SpawnTools, "spawn_prompt_fields": r.SpawnPromptFields,
			"compaction_request_prefixes": r.CompactionRequestPrefixes, "continuation_prefixes": r.ContinuationPrefixes}
		for field, list := range texts {
			if len(list) > agentRuleMaxList {
				return fmt.Errorf("%s.%s accepts at most %d entries", at, field, agentRuleMaxList)
			}
			for _, v := range list {
				if !validAgentText(v) {
					return fmt.Errorf("%s.%s entries must be 1 to %d characters without control characters", at, field, agentRuleMaxText)
				}
			}
		}
		if len(r.ClassValues) > agentRuleMaxList {
			return fmt.Errorf("%s.class_values accepts at most %d entries", at, agentRuleMaxList)
		}
		for value, class := range r.ClassValues {
			if !validAgentText(value) {
				return fmt.Errorf("%s.class_values keys must be 1 to %d characters", at, agentRuleMaxText)
			}
			switch class {
			case AgentClassMain, AgentClassSubagent, AgentClassCompaction, AgentClassAuxiliary:
			default:
				return fmt.Errorf("%s.class_values[%q] must be main, subagent, compaction or auxiliary", at, value)
			}
		}
		if len(r.Source) > 512 {
			return fmt.Errorf("%s.source must be at most 512 characters", at)
		}
	}
	return nil
}
