package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestPostgresStartupProcessHelper(t *testing.T) {
	profile := os.Getenv("GATEWAY_POSTGRES_STARTUP_HELPER_PROFILE")
	if profile == "" {
		return
	}
	selected := false
	for _, arg := range os.Args[1:] {
		if arg == "-test.run=^TestPostgresStartupProcessHelper$" {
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
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("owned database missing")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("owned database URL invalid")
	}
	q := u.Query()
	value := "60000"
	if profile == "opaque" {
		value = "1s"
	}
	q.Set("statement_timeout", value)
	u.RawQuery = q.Encode()
	t.Setenv("POSTGRES_BOOT_STARTUP_DATABASE", u.String())
	input := "storage: {database_url_env: POSTGRES_BOOT_STARTUP_DATABASE, database: {statement_timeout: 2s, tls: {mode: disable}}}"
	path := lifecycleBootFixture(t, input)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(raw), `listen: "127.0.0.1:0"`, fmt.Sprintf("listen: %q", listener.Addr().String()), 1)
	text = strings.Replace(text, "features: {chat_completions: true}", "features: {chat_completions: true, usage_analytics: true}", 1)
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	if run(nil, envOf(map[string]string{"GATEWAY_CONFIG": path}), stdout, stderr) != 1 {
		t.Fatal("occupied owned listener did not yield controlled startup completion/failure")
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
		t.Fatal("actual startup did not reach exactly one applied configuration event")
	}
}

func TestPostgresActualStartupSettings(t *testing.T) {
	if os.Getenv("GATEWAY_TEST_DATABASE_URL") == "" {
		t.Skip("requires owned isolated PostgreSQL")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"opened", "opaque"} {
		t.Run(profile, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestPostgresStartupProcessHelper$")
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "GATEWAY_POSTGRES_STARTUP_HELPER_PROFILE=") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "GATEWAY_POSTGRES_STARTUP_HELPER_PROFILE="+profile)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal("isolated owned startup failed; raw output suppressed")
			}
			count := 0
			for _, line := range bytes.Split(output, []byte("\n")) {
				var event struct {
					Message  string                     `json:"msg"`
					Settings config.PostgresBootSummary `json:"database_settings"`
				}
				if json.Unmarshal(line, &event) != nil || event.Message != "config_applied" {
					continue
				}
				count++
				if len(event.Settings.Configured) != 12 || !event.Settings.RestartRequired || event.Settings.Configured[11].Key != "storage.database.admission_timeout" {
					t.Fatal("bounded startup metadata missing")
				}
				for _, row := range event.Settings.Configured {
					source := "default"
					if row.Key == "storage.database.statement_timeout" || row.Key == "storage.database.tls.mode" {
						source = "yaml"
					}
					if row.Value == nil || row.Source == nil || *row.Source != source {
						t.Fatal("actual startup policy source lost")
					}
				}
				selection := event.Settings.SessionDefaults.StatementTimeout
				if profile == "opened" {
					if selection.Value == nil || *selection.Value != "1m" || selection.Source == nil || *selection.Source != "connection" {
						t.Fatal("actual startup override selected metadata wrong")
					}
				} else if selection.Value != nil || selection.Source != nil {
					t.Fatal("opaque startup parameter leaked or invented")
				}
			}
			if count != 1 {
				t.Fatal("duplicate/missing actual startup event")
			}
		})
	}
}
