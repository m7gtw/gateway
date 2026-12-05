package gateway

import "encoding/json"

// The bridge deliberately covers text/structured data and typed questions only.
// It rejects fields it cannot preserve instead of silently dropping semantics.
type decisionQuestion struct {
	ID, Kind, Instructions string
	Name                   *string
	Values                 []any
	Labels                 []string
	Descriptions           []string
}

type decisionBridge struct {
	Client    string
	Questions []decisionQuestion
}

func decisionWireCapability(client, protocol string) string {
	if client != "decisions" && client != "systemone" {
		return client
	}
	if protocol == "systemone" || protocol == "cloudflare_ai" {
		return "systemone"
	}
	return "decisions"
}

func rawJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
