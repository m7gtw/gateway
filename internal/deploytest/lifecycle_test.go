package deploytest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Compare actual Helm rendering with native Go duration semantics, including
// zero, signs and sub-nanosecond truncation. No wall clock or cluster is used.
func TestLifecycleHelmDurationsAndGrace(t *testing.T) {
	chart := filepath.Join("..", "..", "deploy", "helm", "gateway")
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("Helm required")
	}
	for _, tc := range []struct{ drain, shutdown string }{
		{"0", "130s"}, {"0s", "2m10s"}, {"+0", "1s"}, {"-0s", "1s"},
		{".5s", "1.5s"}, {"0.1ns", "1.999999999s"}, {"-.1ns", "1s"},
		{"30.0000000001s", "300s"}, {"1µs", "1s"}, {"1μs", "1s"},
		{"1us", "+2m10s"}, {"", ""}, {"30s", "5m"},
		{"+", "1s"}, {"-", "1s"}, {"00", "1s"}, {"-1ns", "1s"},
		{"31s", "1s"}, {"0s", ".999999999s"}, {"0s", "300.000000001s"},
		{"private-canary", "1s"}, {"1000000000000000000000h", "1s"},
	} {
		t.Run(tc.drain+"/"+tc.shutdown, func(t *testing.T) {
			dRaw, sRaw := tc.drain, tc.shutdown
			if dRaw == "" {
				// The chart runs in a Pod: an omitted drain is 10s there.
				dRaw = "10s"
			}
			if sRaw == "" {
				sRaw = "130s"
			}
			d, de := time.ParseDuration(dRaw)
			s, se := time.ParseDuration(sRaw)
			valid := de == nil && se == nil && d >= 0 && d <= 30*time.Second && s >= time.Second && s <= 5*time.Minute
			configPath := filepath.Join(t.TempDir(), "gateway.yaml")
			if err := os.WriteFile(configPath, []byte(fmt.Sprintf("lifecycle:\n  drain_delay: %q\n  shutdown_timeout: %q\n", tc.drain, tc.shutdown)), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"template", "gateway", chart, "--set-file", "gateway.config=" + configPath, "--set", "gateway.lifecycle.terminationGracePeriodSeconds=400"}
			output, err := exec.Command("helm", args...).CombinedOutput()
			if (err == nil) != valid {
				t.Fatalf("render/native mismatch valid=%t error=%v output=%s", valid, err, output)
			}
			if !valid {
				if strings.Contains(string(output), "private-canary") {
					t.Fatal("duration diagnostic disclosed input")
				}
				return
			}
			// The chart sums the exact durations before rounding up to seconds.
			minimum := int64((d+s+time.Second-1)/time.Second) + 40
			args[len(args)-1] = fmt.Sprintf("gateway.lifecycle.terminationGracePeriodSeconds=%d", minimum)
			if out, err := exec.Command("helm", args...).CombinedOutput(); err != nil {
				t.Fatalf("minimum grace refused: %s", out)
			}
			args[len(args)-1] = fmt.Sprintf("gateway.lifecycle.terminationGracePeriodSeconds=%d", minimum-1)
			if out, err := exec.Command("helm", args...).CombinedOutput(); err == nil {
				t.Fatalf("insufficient grace accepted: %s", out)
			}
		})
	}
}

func TestLifecycleHelmSelectionAndExternalUnknown(t *testing.T) {
	chart := filepath.Join("..", "..", "deploy", "helm", "gateway")
	render := func(extra ...string) ([]byte, error) {
		return exec.Command("helm", append([]string{"template", "gateway", chart}, extra...)...).CombinedOutput()
	}
	data, err := render()
	if err != nil {
		t.Fatal(string(data))
	}
	for _, name := range []string{"GATEWAY_DRAIN_DELAY", "GATEWAY_SHUTDOWN_TIMEOUT"} {
		if strings.Contains(string(data), "name: "+name) {
			t.Fatal("default chart masks lifecycle YAML")
		}
	}
	data, err = render("--set", "gateway.lifecycle.drainDelaySeconds=0")
	if err != nil || !strings.Contains(string(data), `name: GATEWAY_DRAIN_DELAY, value: "0s"`) {
		t.Fatal("explicit zero override lost", string(data))
	}
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(path, []byte("lifecycle:\n  drain_delay: 0s\n  shutdown_timeout: 1s\n"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err = render("--set-file", "gateway.config="+path, "--set", "gateway.lifecycle.terminationGracePeriodSeconds=41")
	if err != nil {
		t.Fatal("string YAML zero lost", string(data))
	}
	data, err = render("--set", "gateway.existingConfigMap=external-config", "--set", "gateway.lifecycle.terminationGracePeriodSeconds=41")
	if err != nil || !strings.Contains(string(data), "External lifecycle YAML is unknown") {
		t.Fatal("unknown config falsely defaulted/certified", string(data))
	}
	data, err = render("--set", "gateway.existingConfigMap=external-config", "--set", "gateway.lifecycle.drainDelaySeconds=0", "--set", "gateway.lifecycle.shutdownTimeoutSeconds=300", "--set", "gateway.lifecycle.terminationGracePeriodSeconds=339")
	if err == nil {
		t.Fatal("known external ENV grace not checked", string(data))
	}
	data, err = render("--set", "gateway.existingConfigMap=external-config", "--set", "gateway.lifecycle.drainDelaySeconds=0", "--set", "gateway.lifecycle.shutdownTimeoutSeconds=300", "--set", "gateway.lifecycle.terminationGracePeriodSeconds=340")
	if err != nil {
		t.Fatal("valid external override budget refused", string(data))
	}
}

func TestLifecycleHelmRejectsNonStringDurationScalars(t *testing.T) {
	chart := filepath.Join("..", "..", "deploy", "helm", "gateway")
	for _, raw := range []string{"0", "0.0", "0e0", "0x0", "true", "[0]"} {
		t.Run(raw, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "gateway.yaml")
			if err := os.WriteFile(path, []byte("lifecycle:\n  drain_delay: "+raw+"\n  shutdown_timeout: 1s\n"), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("helm", "template", "gateway", chart, "--set-file", "gateway.config="+path).CombinedOutput()
			if err == nil || !strings.Contains(string(out), "lifecycle.drain_delay must be a duration") {
				t.Fatalf("untyped duration accepted: %s", out)
			}
		})
	}
}
