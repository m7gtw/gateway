//go:build wasip1

// Command go-guardrail is the Go example guardrail extension: it denies a
// request that mentions a forbidden project code name and redacts strings
// that look like internal ticket references.
//
//	GOOS=wasip1 GOARCH=wasm go build -o go-guardrail.wasm ./extensions/examples/go-guardrail
package main

import (
	"regexp"
	"strings"

	"github.com/m7gtw/gateway/extensions/sdk/go/m7gtw"
)

var ticket = regexp.MustCompile(`\bTCK-[0-9]{3,8}\b`)

func main() {
	m7gtw.RunGuardrail(func(req m7gtw.GuardrailRequest) m7gtw.GuardrailVerdict {
		redacted := make([]string, len(req.Texts))
		changed := false
		for i, text := range req.Texts {
			if strings.Contains(strings.ToLower(text), "project bluebird") {
				return m7gtw.GuardrailVerdict{Action: m7gtw.Deny, Reason: "codename"}
			}
			redacted[i] = ticket.ReplaceAllString(text, "[TICKET]")
			changed = changed || redacted[i] != text
		}
		if changed {
			return m7gtw.GuardrailVerdict{Action: m7gtw.Redact, Texts: redacted, Reason: "ticket_reference"}
		}
		return m7gtw.GuardrailVerdict{Action: m7gtw.Allow}
	})
}
