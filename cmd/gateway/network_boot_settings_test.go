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

func TestNetworkStartupProcessHelper(t *testing.T) {
	profile := os.Getenv("GATEWAY_NETWORK_STARTUP_HELPER_PROFILE")
	if profile == "" {
		return
	}
	selected := false
	for _, arg := range os.Args[1:] {
		if arg == "-test.run=^TestNetworkStartupProcessHelper$" {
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
	if profile == "explicit" {
		input = "network: {request_timeout: 120s, response_header_timeout: 30s, connect_timeout: 10s, tls_handshake_timeout: 10s, idle_connection_timeout: 90s, max_idle_connections: 0, max_idle_connections_per_host: 0, force_ipv4: false, inflight_wait: 0s}"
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
		t.Fatal("owned occupied listener did not yield controlled late startup failure")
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
		t.Fatal("startup did not emit exactly one applied configuration event")
	}
}

func TestNetworkActualStartupSettings(t *testing.T) {
	dsn := bootDatabase(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"omitted", "explicit"} {
		t.Run(profile, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestNetworkStartupProcessHelper$")
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "GATEWAY_NETWORK_STARTUP_HELPER_PROFILE=") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "GATEWAY_NETWORK_STARTUP_HELPER_PROFILE="+profile, "GATEWAY_DATABASE_URL="+dsn)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal("isolated real startup profile failed; raw output suppressed")
			}
			count := 0
			for _, line := range bytes.Split(output, []byte("\n")) {
				var event struct {
					Message string               `json:"msg"`
					Rows    []config.BootSetting `json:"network_settings"`
				}
				if json.Unmarshal(line, &event) != nil || event.Message != "config_applied" {
					continue
				}
				count++
				if len(event.Rows) != 9 {
					t.Fatal("startup lost bounded nine-row projection")
				}
				for _, row := range event.Rows {
					source := "default"
					if profile == "explicit" {
						source = "yaml"
					}
					if row.Value == nil || row.Source == nil || *row.Source != source || row.Group != "network" || !row.RestartRequired {
						t.Fatal("actual startup capture/source unavailable")
					}
					if row.Key == "network.max_idle_connections" && *row.Value != "1024" {
						t.Fatal("explicit zero changed normalization")
					}
					if row.Key == "network.inflight_wait" && profile == "explicit" && *row.Value != "0s" {
						t.Fatal("explicit zero wait lost")
					}
				}
			}
			if count != 1 {
				t.Fatal("missing/duplicate real startup event")
			}
		})
	}
}
