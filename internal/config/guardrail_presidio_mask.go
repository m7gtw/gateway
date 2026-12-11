package config

// PresidioMaskFlag is the feature that lets a presidio guardrail mask what
// the analyzer finds instead of blocking the text.
const PresidioMaskFlag = "guardrail_presidio_mask"

// MasksSpans reports whether the provider's findings come with offsets the
// gateway can rewrite in place. Only the Presidio analyzer contract
// answers them; every other service answers a verdict.
func (p GuardrailProvider) MasksSpans() bool { return p.Type == "presidio" }

// MasksWithProvider reports whether the guardrail replaces each finding of
// its provider with [REDACTED:<ENTITY>], or as a monitor reports that it
// would.
func (g Guardrail) MasksWithProvider() bool {
	return g.Provider != nil && g.Provider.MasksSpans() && g.EffectiveAction() == "mask"
}
