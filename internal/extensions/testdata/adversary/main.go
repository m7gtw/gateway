//go:build wasip1

// Command adversary is a hostile test plugin: the input names what it tries.
package main

import (
	"encoding/json"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/m7gtw/gateway/extensions/sdk/go/m7gtw"
)

var sink [][]byte

func main() {
	var in struct {
		Mode   string   `json:"mode"`
		Secret string   `json:"secret"`
		URL    string   `json:"url"`
		Echo   string   `json:"echo"`
		Hook   string   `json:"hook"`
		Texts  []string `json:"texts"`
		TeamID string   `json:"team_id"`
	}
	_ = json.Unmarshal(m7gtw.Input(), &in)
	// As a guardrail, the last text may carry the instruction; the answer
	// is then a verdict whose reason reports what happened.
	guard := in.Hook == "guardrail"
	if guard && len(in.Texts) > 0 && strings.HasPrefix(in.Texts[len(in.Texts)-1], "{") {
		_ = json.Unmarshal([]byte(in.Texts[len(in.Texts)-1]), &in)
	}
	if guard && in.Mode == "http" {
		resp, err := m7gtw.HTTPCall(m7gtw.HTTPRequest{Method: "POST", URL: in.URL, Body: "ping",
			Headers: []m7gtw.HTTPHeader{{Name: "Authorization", Value: "Bearer ", Secret: in.Secret}}})
		reason := "http_" + strconv.Itoa(resp.Status) + "_" + strings.ReplaceAll(resp.Body, " ", "_")
		if err != nil {
			reason = "http_error_" + strconv.Itoa(int(err.(m7gtw.HTTPError).Code))
		}
		_ = m7gtw.Output([]byte(`{"action":"deny","reason":"` + reason + `"}`))
		return
	}
	if guard && in.Mode == "" {
		_ = m7gtw.Output([]byte(`{"action":"allow"}`))
		return
	}
	switch in.Mode {
	case "loop":
		for {
		}
	case "memory":
		for {
			sink = append(sink, make([]byte, 8<<20))
		}
	case "escape":
		out := map[string]string{}
		if _, err := os.ReadFile("/etc/passwd"); err != nil {
			out["file"] = "denied"
		} else {
			out["file"] = "READ"
		}
		if entries, err := os.ReadDir("/"); err != nil || len(entries) == 0 {
			out["dir"] = "denied"
		} else {
			out["dir"] = "LISTED"
		}
		if len(os.Environ()) == 0 && os.Getenv("HOME") == "" && os.Getenv("PATH") == "" {
			out["env"] = "empty"
		} else {
			out["env"] = "VISIBLE"
		}
		if c, err := net.Dial("tcp", "127.0.0.1:5432"); err != nil {
			out["socket"] = "denied"
		} else {
			c.Close()
			out["socket"] = "OPEN"
		}
		if err := os.WriteFile("/tmp/escape", []byte("x"), 0o600); err != nil {
			out["write"] = "denied"
		} else {
			out["write"] = "WROTE"
		}
		b, _ := json.Marshal(out)
		_ = m7gtw.Output(b)
	case "flood":
		chunk := []byte(strings.Repeat("x", 4096))
		for m7gtw.Output(chunk) == nil {
		}
	case "echo":
		_ = m7gtw.Output([]byte(in.Echo))
	case "http":
		resp, err := m7gtw.HTTPCall(m7gtw.HTTPRequest{Method: "POST", URL: in.URL, Body: "ping",
			Headers: []m7gtw.HTTPHeader{{Name: "Authorization", Value: "Bearer ", Secret: in.Secret}}})
		out := map[string]any{"status": resp.Status, "body": resp.Body}
		if err != nil {
			out["error"] = err.Error()
		}
		b, _ := json.Marshal(out)
		_ = m7gtw.Output(b)
	case "panic":
		panic("boom")
	case "exit":
		os.Exit(3)
	default:
		_ = m7gtw.Output([]byte(`{"action":"allow"}`))
	}
}
