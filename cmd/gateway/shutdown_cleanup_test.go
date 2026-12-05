package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The chart refuses a grace below drain + shutdown + its cleanup allowance;
// that allowance must cover every bounded cleanup wait the binary performs
// after those two durations, or a rollout kills the last flushes.
func TestCleanupWindowsFitChartAllowance(t *testing.T) {
	helpers, err := os.ReadFile(filepath.Join("..", "..", "deploy", "helm", "gateway", "templates", "_helpers.tpl"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`define "gateway.lifecycleCleanupAllowance" -}}\s*(\d+)\s*{{-`).FindSubmatch(helpers)
	if match == nil {
		t.Fatal("chart cleanup allowance not found")
	}
	allowance, _ := strconv.Atoi(string(match[1]))
	var sum time.Duration
	for _, window := range cleanupWindows {
		sum += window
	}
	if sum != 38*time.Second {
		t.Fatalf("cleanup windows sum to %s; update the chart allowance and docs/shutdown.md", sum)
	}
	if time.Duration(allowance)*time.Second < sum {
		t.Fatalf("chart cleanup allowance %ds does not cover the cleanup windows (%s)", allowance, sum)
	}
}

// Every timeout in the shutdown path (deferred cleanups and the code after
// the listener returns) uses a named cleanup window, so a new wait added
// there cannot escape the allowance check above.
func TestShutdownTimeoutsUseCleanupWindows(t *testing.T) {
	data, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	used := map[string]bool{}
	check := func(n int, line string) {
		if !strings.Contains(line, "context.WithTimeout(") && !strings.Contains(line, "context.WithDeadline(") {
			return
		}
		for name := range cleanupWindows {
			if strings.Contains(line, name) {
				used[name] = true
				return
			}
		}
		t.Errorf("main.go:%d: shutdown timeout without a cleanup window: %s", n+1, strings.TrimSpace(line))
	}
	shutdown := false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.Contains(line, "err = server.Serve(ln)"):
			shutdown = true
		case shutdown && strings.TrimSpace(line) == "return exitCode":
			shutdown = false
		case strings.HasSuffix(line, "st.started(func() {"):
			indent := line[:len(line)-len(strings.TrimLeft(line, "\t"))]
			for i++; i < len(lines) && lines[i] != indent+"})"; i++ {
				check(i, lines[i])
			}
			continue
		}
		if shutdown {
			check(i, line)
		}
	}
	for name := range cleanupWindows {
		if !used[name] {
			t.Errorf("cleanup window %s is not used by the shutdown path", name)
		}
	}
}

// cleanupWindows lists every window above once, by the name the code uses.
var cleanupWindows = map[string]time.Duration{
	"cacheWritesWindow":     cacheWritesWindow,
	"logDestinationsWindow": logDestinationsWindow,
	"requestEventsWindow":   requestEventsWindow,
	"logQueueWindow":        logQueueWindow,
	"metricsFlushWindow":    metricsFlushWindow,
	"tracesFlushWindow":     tracesFlushWindow,
	"logsFlushWindow":       logsFlushWindow,
	"spanStoreWindow":       spanStoreWindow,
}
