package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// logging.write_mode: the actual startup writes the same records, in
// the same order, whether they go through the queue or not, and everything
// queued is on stdout when run returns (a late startup failure here).
func TestLogWriteModesWriteTheSameRecords(t *testing.T) {
	t.Setenv("GATEWAY_DATABASE_URL", bootDatabase(t))
	previous := slog.Default()
	defer slog.SetDefault(previous)
	t.Setenv("LOG_WRITE_MODE_PROVIDER", "synthetic")
	messages := map[string][]string{}
	for _, mode := range []string{"sync", "async", ""} {
		occupied, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		logging := ""
		if mode != "" {
			logging = "logging: {write_mode: " + mode + "}\n"
		}
		path := filepath.Join(t.TempDir(), "gateway.yaml")
		raw := fmt.Sprintf(`version: 1
listen: %q
features: {chat_completions: true}
%skeys: [{id: test, principal: synthetic, kind: virtual, sha256: %q, allowed_models: [public], scopes: [route:chat]}]
providers: [{id: provider, protocol: openai, base_url: "http://127.0.0.1:1/v1", api_key_env: LOG_WRITE_MODE_PROVIDER}]
models: [{id: public, capabilities: [chat], targets: [{provider: provider, model: exact-model}]}]
`, occupied.Addr().String(), logging, strings.Repeat("c", 64))
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
		done := make(chan int, 1)
		go func() { done <- run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path}), stdout, stderr) }()
		select {
		case code := <-done:
			if code != 1 {
				t.Fatalf("%s: exit %d: %s", mode, code, stderr.String())
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: run did not return", mode)
		}
		_ = occupied.Close()
		// A record logged after run returned is written directly, after
		// the queued ones.
		slog.Default().Info("after_run")
		var gcLine map[string]any
		for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
			var record map[string]any
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("%s: not one JSON record per line: %q", mode, line)
			}
			msg, _ := record["msg"].(string)
			// The first run migrates the shared database; the others do not.
			if msg != "migration_applied" {
				messages[mode] = append(messages[mode], msg)
			}
			if msg == "gc_pacing" {
				gcLine = record
			}
		}
		if got := messages[mode]; len(got) < 3 || got[len(got)-1] != "after_run" || got[len(got)-2] != "server failed" {
			t.Fatalf("%s: records %v", mode, got)
		}
		if gcLine == nil || gcLine["gc_source"] == nil || gcLine["memory_source"] == nil || gcLine["gc_percent"] == nil || gcLine["memory_limit_bytes"] == nil {
			t.Fatalf("%s: gc_pacing %v", mode, gcLine)
		}
	}
	if !reflect.DeepEqual(messages["sync"], messages["async"]) || !reflect.DeepEqual(messages["async"], messages[""]) {
		t.Fatalf("records differ:\nsync  %v\nasync %v\ndefault %v", messages["sync"], messages["async"], messages[""])
	}
}
