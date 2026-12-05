package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

// Run the real startup path in a separate process: its inherited default GC
// application and global logger/signal lifecycle must not affect other tests.
func TestPoolStartupProcessHelper(t *testing.T) {
	profile := os.Getenv("GATEWAY_POOL_STARTUP_HELPER_PROFILE")
	if profile == "" {
		return
	}
	selected := false
	for _, arg := range os.Args[1:] {
		if arg == "-test.run=^TestPoolStartupProcessHelper$" {
			selected = true
		}
	}
	if !selected {
		return
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	input := ""
	if profile == "zero" {
		input = "network: {max_connections_per_host: 0}"
	}
	path := lifecycleBootFixture(t, input)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), `listen: "127.0.0.1:0"`, fmt.Sprintf("listen: %q", listener.Addr().String()), 1))
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	if run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path}), stdout, stderr) != 1 {
		t.Fatal("retained listener did not produce controlled late startup failure")
	}
	count := 0
	for _, line := range strings.Split(stdout.String(), "\n") {
		var event struct {
			Message string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && event.Message == "config_applied" {
			count++
			fmt.Println(line)
		}
	}
	if count != 1 {
		t.Fatal("startup did not log one applied snapshot")
	}
}

func TestPoolActualStartupCapture(t *testing.T) {
	dsn := bootDatabase(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"omitted", "zero"} {
		t.Run(profile, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestPoolStartupProcessHelper$")
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "GATEWAY_POOL_STARTUP_HELPER_PROFILE=") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "GATEWAY_POOL_STARTUP_HELPER_PROFILE="+profile, "GATEWAY_DATABASE_URL="+dsn)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal("isolated actual startup failed; raw diagnostics suppressed")
			}
			count := 0
			for _, line := range bytes.Split(output, []byte("\n")) {
				var event struct {
					Message string               `json:"msg"`
					Rows    []config.BootSetting `json:"pool_settings"`
					HTTP    []config.BootSetting `json:"settings"`
				}
				if json.Unmarshal(line, &event) != nil || event.Message != "config_applied" {
					continue
				}
				count++
				if len(event.Rows) != 3 || len(event.HTTP) != 4 || event.Rows[0].Value == nil || *event.Rows[0].Value != "0" || event.Rows[0].Source == nil {
					t.Fatal("successful transport not captured")
				}
				want := "default"
				if profile == "zero" {
					want = "yaml"
				}
				if *event.Rows[0].Source != want {
					t.Fatal("explicit zero provenance lost")
				}
				for _, row := range event.Rows[1:] {
					if row.Value == nil || row.Source == nil {
						t.Fatal("applied pool of the opened database not captured")
					}
				}
				for _, private := range []string{"GATEWAY_", "LIFECYCLE_FIXTURE_PROVIDER", "127.0.0.1", "http://"} {
					if bytes.Contains(line, []byte(private)) {
						t.Fatal("safe pool startup log disclosed private input")
					}
				}
			}
			if count != 1 {
				t.Fatal("missing/duplicate actual startup snapshot")
			}
		})
	}
}
