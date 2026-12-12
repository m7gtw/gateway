package config

import "fmt"

// ReversibleMaskFlag is the feature that lets a mask guardrail be
// reversible: its findings leave the gateway as numbered placeholders and
// come back as the values they stand for, in the answer only.
const ReversibleMaskFlag = "guardrail_reversible_masking"

// validateReversible: a reversible mask rewrites the request, so it is a
// mask that enforces at the input stage. It reads the assistant's earlier
// tool calls whatever tool_calls says, because the gateway put real values
// back into them; tool_calls: ignore would send those values on unmasked.
func (g Guardrail) validateReversible() error {
	switch {
	case !g.Reversible:
		return nil
	case g.Mode != "mask" || !g.RunsAt("input"):
		return fmt.Errorf("guardrail %s reversible applies only to mode mask with the input stage", g.ID)
	case g.ToolCalls == "ignore":
		return fmt.Errorf("guardrail %s is reversible: it reads the assistant's tool calls, so tool_calls cannot be ignore", g.ID)
	}
	return nil
}
