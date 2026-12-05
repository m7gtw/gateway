package gateway

import (
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/querylang"
)

// The matching of the live rules of before evaluators, kept for the tests
// that prove their conversion (foldRules) judges what the rule judged.

// ruleFacts are a captured request's facts as the rules scope names them.
func ruleFacts(alias string, f evaltypes.CaptureFacts) querylang.MapFacts {
	return querylang.MapFacts{Values: map[string]any{"model": alias, "key": f.KeyID, "end_user": f.EndUser, "session": f.Session}, Tags: f.Tags, Topics: f.Topics}
}
