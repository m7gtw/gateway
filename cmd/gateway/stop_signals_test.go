package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A stop delivered twice (a cgroup or group signal plus the NPX launcher's
// forward) is ignored within the window; a later signal forces the exit with
// the status its default action gave. The clock is the test's, so no
// elapsed time decides the outcome.
func TestWatchStopSignalsIgnoresRepeatsWithinTheWindowAndForcesAfter(t *testing.T) {
	first := time.Unix(1_700_000_000, 0)
	for _, test := range []struct {
		name     string
		arrivals []time.Duration
		signals  []os.Signal
		exit     int
		ignored  int
	}{
		{"cgroup and forward, then a deliberate Ctrl+C", []time.Duration{0, 3 * time.Millisecond, repeatedSignalWindow + time.Millisecond}, []os.Signal{syscall.SIGTERM, syscall.SIGTERM, syscall.SIGINT}, 130, 2},
		{"a later SIGTERM", []time.Duration{repeatedSignalWindow}, []os.Signal{syscall.SIGTERM}, 143, 0},
		// The window counts from the first signal: duplicates never extend it.
		{"duplicates do not extend the window", []time.Duration{900 * time.Millisecond, 1100 * time.Millisecond}, []os.Signal{syscall.SIGINT, syscall.SIGTERM}, 143, 1},
		{"only repeats", []time.Duration{0, 999 * time.Millisecond}, []os.Signal{syscall.SIGINT, syscall.SIGINT}, -1, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			signals := make(chan os.Signal, len(test.signals))
			for _, received := range test.signals {
				signals <- received
			}
			close(signals)
			arrival := 0
			now := func() time.Time {
				at := first.Add(test.arrivals[arrival])
				arrival++
				return at
			}
			var info, forced bytes.Buffer
			exit := -1
			watchStopSignals(signals, nil, first, now, slog.New(slog.NewJSONHandler(&info, nil)), slog.New(slog.NewJSONHandler(&forced, nil)), func(code int) { exit = code })
			if exit != test.exit {
				t.Fatalf("exit=%d, want %d", exit, test.exit)
			}
			if got := strings.Count(info.String(), "gateway stop signal repeated, ignored"); got != test.ignored {
				t.Fatalf("ignored=%d, want %d: %s", got, test.ignored, info.String())
			}
			if test.exit < 0 {
				if forced.Len() != 0 {
					t.Fatalf("forced a repeat: %s", forced.String())
				}
				return
			}
			var record map[string]any
			if err := json.Unmarshal(forced.Bytes(), &record); err != nil || record["level"] != "WARN" || record["msg"] != "gateway forced exit" {
				t.Fatalf("forced record=%s %v", forced.String(), err)
			}
			if arrival != len(test.signals) {
				t.Fatalf("read %d signals, want the exit at the last of %d", arrival, len(test.signals))
			}
		})
	}
}

func TestForcedExitCodeIsTheShellStatusOfTheSignal(t *testing.T) {
	if forcedExitCode(syscall.SIGINT) != 130 || forcedExitCode(syscall.SIGTERM) != 143 {
		t.Fatalf("SIGINT=%d SIGTERM=%d", forcedExitCode(syscall.SIGINT), forcedExitCode(syscall.SIGTERM))
	}
}
