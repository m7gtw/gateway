// Command driver runs the Go prompt client for the real-gateway
// certification (scripts/certify-prompt-sdk.py). It reads one JSON request
// per line on stdin and answers one JSON line on stdout. Keys arrive on
// stdin, never in argv; nothing is logged.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"

	prompts "github.com/m7gtw/gateway/clients/go"
)

type request struct {
	Base        string         `json:"base"`
	Key         string         `json:"key"`
	Op          string         `json:"op"`
	ID          string         `json:"id"`
	Revision    int            `json:"revision"`
	Variables   map[string]any `json:"variables"`
	RequestID   string         `json:"request_id"`
	Traceparent string         `json:"traceparent"`
}

func run(r request) map[string]any {
	client, err := prompts.New(r.Base, r.Key)
	if err != nil {
		return map[string]any{"ok": false, "kind": "invalid"}
	}
	ctx := context.Background()
	o := prompts.RequestOptions{Revision: r.Revision, RequestID: r.RequestID, Traceparent: r.Traceparent}
	var rendered *prompts.Rendered
	out := map[string]any{}
	switch r.Op {
	case "get":
		p, e := client.Get(ctx, r.ID, o)
		err = e
		if p != nil {
			rendered = &p.Rendered
			out["schema_profile"] = p.SchemaProfile
			if p.Variables != nil {
				names := []string{}
				for name := range p.Variables {
					names = append(names, name)
				}
				out["variables"] = names
			}
		}
	case "render":
		vars := map[string]string{}
		for k, v := range r.Variables {
			s, ok := v.(string)
			if !ok {
				return map[string]any{"ok": false, "kind": "invalid"}
			}
			vars[k] = s
		}
		rendered, err = client.Render(ctx, r.ID, vars, o)
	case "render_json":
		rendered, err = client.RenderJSON(ctx, r.ID, r.Variables, o)
	default:
		return map[string]any{"ok": false, "kind": "invalid"}
	}
	var gatewayErr *prompts.Error
	switch {
	case errors.As(err, &gatewayErr):
		return map[string]any{"ok": false, "kind": "prompt", "status": gatewayErr.Status, "code": gatewayErr.Code}
	case errors.Is(err, prompts.ErrProtocol):
		return map[string]any{"ok": false, "kind": "protocol"}
	case errors.Is(err, prompts.ErrTransport):
		return map[string]any{"ok": false, "kind": "transport"}
	case err != nil:
		return map[string]any{"ok": false, "kind": "invalid"}
	}
	out["id"], out["revision"], out["content_hash"] = rendered.ID, rendered.Revision, rendered.ContentHash
	out["messages"] = rendered.AsMessages()
	return map[string]any{"ok": true, "value": out}
}

func main() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 1<<20), 8<<20)
	enc := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var r request
		if json.Unmarshal(in.Bytes(), &r) != nil {
			_ = enc.Encode(map[string]any{"ok": false, "kind": "invalid"})
			continue
		}
		_ = enc.Encode(run(r))
	}
}
