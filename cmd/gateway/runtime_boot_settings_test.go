package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

func TestRuntimeYAMLConsumedByValidate(t *testing.T) {
	path := lifecycleBootFixture(t, "runtime: {gc_percent: 0, memory_limit_share: 0.9, memory_limit_mib: -1}")
	var stdout, stderr bytes.Buffer
	if run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path}), &stdout, &stderr) != 0 || !strings.Contains(stdout.String(), "configuration valid") {
		t.Fatal("runtime policy YAML not consumed by validation")
	}
}

func TestRuntimePolicyValidationDoesNotApply(t *testing.T) {
	beforeGC, beforeMemory, err := observeRuntime()
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"runtime: {gc_percent: 0, memory_limit_mib: -1}",
		"runtime: {memory_limit_share: .nan}",
		"runtime: {memory_limit_share: .inf}",
		"runtime: {memory_limit_mib: 8796093022208}",
		"runtime: {gc_percent: -2}",
	} {
		path := lifecycleBootFixture(t, body)
		var stdout, stderr bytes.Buffer
		code := run([]string{"validate"}, envOf(map[string]string{"GATEWAY_CONFIG": path, "GOGC": "private-not-parsed-canary", "GOMEMLIMIT": "private-not-parsed-canary"}), &stdout, &stderr)
		if (code == 0) != strings.Contains(body, "gc_percent: 0") {
			t.Fatal("raw policy validation incorrect")
		}
		if strings.Contains(stderr.String(), "private-not-parsed-canary") {
			t.Fatal("validation disclosed ENV")
		}
	}
	gc, memory, err := observeRuntime()
	if err != nil || gc != beforeGC || memory != beforeMemory {
		t.Fatal("validate mutated process runtime")
	}
}

// This helper runs only in its own test process; it never changes the parent
// test process's runtime or starts a network/service/provider dependency.
func TestRuntimeProcessHelper(t *testing.T) {
	profile := os.Getenv("GATEWAY_RUNTIME_HELPER_PROFILE")
	if profile == "" {
		return
	}
	raw := config.RuntimeConfig{}
	if profile == "zero" {
		raw.GCPercent = runtimeTestPtr(0)
		raw.MemoryLimitMiB = runtimeTestPtr(int64(32))
	}
	if profile == "off" {
		raw.GCPercent = runtimeTestPtr(-1)
		raw.MemoryLimitMiB = runtimeTestPtr(int64(-1))
	}
	p, err := chooseGCPacing(os.Getenv, func() (int64, bool) { return 0, false }, raw)
	if err != nil {
		os.Exit(2)
	}
	p.apply()
	gc, memory, err := observeRuntime()
	if err != nil {
		os.Exit(3)
	}
	captured, err := raw.WithApplied(gc, memory, p.gcSource, p.memorySource)
	if err != nil {
		os.Exit(4)
	}
	if json.NewEncoder(os.Stdout).Encode(captured.Summary()) != nil {
		os.Exit(5)
	}
	os.Exit(0)
}

func TestRuntimeActualSubprocessObservation(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		profile, gcEnv, memoryEnv string
		gc                        int
		memory                    int64
		gcSource, memorySource    string
	}{
		{"default", "", "", 200, math.MaxInt64, "default", "runtime"},
		{"zero", "", "", 0, 32 << 20, "yaml", "yaml"},
		{"off", "", "", -1, math.MaxInt64, "yaml", "yaml"},
		{"env", "0", "12345B", 0, 12345, "environment", "environment"},
		{"env", "off", "off", -1, math.MaxInt64, "environment", "environment"},
		{"env", "-2", "0B", -1, 0, "environment", "environment"},
		{"env", "invalid-synthetic-GC", "off", 100, math.MaxInt64, "environment", "environment"},
	} {
		t.Run(tc.profile+"/"+tc.gcEnv+"/"+tc.memoryEnv, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestRuntimeProcessHelper$")
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "GOGC=") && !strings.HasPrefix(entry, "GOMEMLIMIT=") && !strings.HasPrefix(entry, "GATEWAY_RUNTIME_HELPER_PROFILE=") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "GATEWAY_RUNTIME_HELPER_PROFILE="+tc.profile, "GOGC="+tc.gcEnv, "GOMEMLIMIT="+tc.memoryEnv)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal("isolated runtime profile failed; raw diagnostics suppressed")
			}
			var summary config.RuntimeBootSummary
			if json.Unmarshal(output, &summary) != nil || summary.Applied.GCPercent == nil || *summary.Applied.GCPercent != tc.gc || summary.Applied.MemoryLimitBytes == nil || *summary.Applied.MemoryLimitBytes != strconv.FormatInt(tc.memory, 10) || *summary.Applied.GCSource != tc.gcSource || *summary.Applied.MemorySource != tc.memorySource {
				t.Fatal("actual pre-main/runtime observation mismatch")
			}
		})
	}
}

func TestRuntimeMalformedMemoryEnvironmentFailsBeforeHelper(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestRuntimeProcessHelper$")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GOGC=") && !strings.HasPrefix(entry, "GOMEMLIMIT=") && !strings.HasPrefix(entry, "GATEWAY_RUNTIME_HELPER_PROFILE=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GATEWAY_RUNTIME_HELPER_PROFILE=env", "GOGC=200", "GOMEMLIMIT=invalid-synthetic-memory")
	output, err := cmd.CombinedOutput()
	// Go may echo its malformed input before main. Never persist that output,
	// including in the failure message; this fixture contains no real secret.
	if err == nil || !bytes.Contains(output, []byte("malformed GOMEMLIMIT")) || bytes.Contains(output, []byte(`"restart_required"`)) {
		t.Fatal("malformed Go memory environment did not fail before helper; raw diagnostics suppressed")
	}
}
