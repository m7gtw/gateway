package config

import (
	"fmt"
	"time"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Prompt revision on traffic.
//
// features.prompt_tracking (a tenant action) records, on the request log
// row and the request span, the registry prompt and revision a request
// was built from and how the gateway knows it: rendered (the request
// carried a render token the gateway itself signed when it rendered that
// revision for the key's team), declared (the client named the prompt in
// X-Gateway-Prompt-Id and X-Gateway-Prompt-Revision: a claim, marked as
// such) or system (the required system prompt the gateway applied).
// features.prompt_events (an operator control) turns the registry's
// changes into alert events: prompt_created, prompt_version_published and
// prompt_deleted.

// PromptTrackingFlag and PromptEventsFlag are the two flags.
const (
	PromptTrackingFlag = "prompt_tracking"
	PromptEventsFlag   = "prompt_events"
)

// The prompt events, deliverable to alert channels and matched by alert
// rules of the prompts signal.
const (
	PromptCreatedEvent   = "prompt_created"
	PromptPublishedEvent = "prompt_version_published"
	PromptDeletedEvent   = "prompt_deleted"
	// PromptLabelDeployedEvent: Deploy to moved a label
	// (prompt_labels) to a revision.
	PromptLabelDeployedEvent = "prompt_label_deployed"
)

// PromptLabelsFlag turns on prompt labels and Deploy to.
const PromptLabelsFlag = "prompt_labels"

// MaxPromptLabels bounds the labels of one prompt.
const MaxPromptLabels = 20

var promptLabelPattern = lazyregexp.New(`^[a-z][a-z0-9_-]{0,31}$`)

// ValidPromptLabel accepts a label name: lowercase, 1–32 characters,
// starting with a letter (production, staging, canary-eu).
func ValidPromptLabel(v string) bool { return promptLabelPattern.MatchString(v) }

// PromptEvents lists the prompt events in the order the documentation
// gives them.
var PromptEvents = []string{PromptCreatedEvent, PromptPublishedEvent, PromptDeletedEvent, PromptLabelDeployedEvent}

// The sources of a recorded prompt revision. Rendered and system are
// observed by the gateway; declared is the client's claim.
const (
	PromptSourceRendered = "rendered"
	PromptSourceDeclared = "declared"
	PromptSourceSystem   = "system"
)

// PromptSources lists them, observed first.
var PromptSources = []string{PromptSourceRendered, PromptSourceSystem, PromptSourceDeclared}

// Bounds of prompt_tracking.render_token_ttl.
const (
	DefaultPromptRenderTokenTTL = time.Hour
	MinPromptRenderTokenTTL     = time.Minute
	MaxPromptRenderTokenTTL     = 24 * time.Hour
)

// PromptTrackingConfig is the YAML block `prompt_tracking`, read at
// startup. Unset values take their defaults.
type PromptTrackingConfig struct {
	// RenderTokenTTL is how long the render token of a published-prompt
	// render stays valid on an inference request.
	RenderTokenTTL string `yaml:"render_token_ttl" json:"render_token_ttl,omitempty"`
	// DeclaredHeaders accepts X-Gateway-Prompt-Id and
	// X-Gateway-Prompt-Revision, recorded as declared. nil is true.
	DeclaredHeaders *bool `yaml:"declared_headers" json:"declared_headers,omitempty"`
}

// TokenTTL is the effective render token lifetime.
func (p PromptTrackingConfig) TokenTTL() time.Duration {
	if d, err := time.ParseDuration(p.RenderTokenTTL); err == nil && p.RenderTokenTTL != "" {
		return d
	}
	return DefaultPromptRenderTokenTTL
}

// AcceptsDeclared reports whether declared prompt headers are read.
func (p PromptTrackingConfig) AcceptsDeclared() bool {
	return p.DeclaredHeaders == nil || *p.DeclaredHeaders
}

// Validate checks the block.
func (p PromptTrackingConfig) Validate() error {
	if p.RenderTokenTTL != "" {
		if d, err := time.ParseDuration(p.RenderTokenTTL); err != nil || d < MinPromptRenderTokenTTL || d > MaxPromptRenderTokenTTL {
			return fmt.Errorf("prompt_tracking.render_token_ttl must be a duration from %s to %s", MinPromptRenderTokenTTL, MaxPromptRenderTokenTTL)
		}
	}
	return nil
}
