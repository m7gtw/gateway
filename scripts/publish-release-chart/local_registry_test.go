package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestLocalRegistry(t *testing.T) {
	if os.Getenv("GATEWAY_TEST_CHART_REGISTRY") != "1" {
		t.Skip("registry integration runs in Unit scripts")
	}
	crane, err := exec.LookPath("crane")
	if err != nil {
		t.Fatal("the registry test requires the pinned crane")
	}
	realHelm, err := exec.LookPath("helm")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	t.Setenv("DOCKER_CONFIG", work)
	t.Setenv("HELM_REGISTRY_CONFIG", filepath.Join(work, "registry.json"))
	t.Setenv("TEST_REAL_HELM", realHelm)
	// Only this loopback registry uses an unencrypted local connection.
	wrapper := []byte("#!/bin/sh\nif [ \"$1\" = push ]; then exec \"$TEST_REAL_HELM\" \"$@\" --plain-http; fi\nexec \"$TEST_REAL_HELM\" \"$@\"\n")
	if err := os.WriteFile(filepath.Join(work, "helm"), wrapper, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", work+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	server := exec.CommandContext(ctx, crane, "registry", "serve", "--address", "127.0.0.1:0")
	logs, err := server.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = server.Wait() }()
	started := make(chan string, 1)
	go func() {
		defer close(started)
		portPattern := regexp.MustCompile(`serving on port ([0-9]+)$`)
		scanner := bufio.NewScanner(logs)
		for scanner.Scan() {
			if m := portPattern.FindStringSubmatch(scanner.Text()); m != nil {
				started <- m[1]
			}
		}
	}()
	var port string
	select {
	case port = <-started:
		if port == "" {
			t.Fatal("registry exited before listening")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	repo := net.JoinHostPort("127.0.0.1", port) + "/qa/charts"
	if err := publish("../..", "example", "1.2.3", work, true, io.Discard, os.Stderr); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(work, "gateway-1.2.3.tgz")
	if err := pushVerified(path, repo, "1.2.3", os.Stderr); err != nil {
		t.Fatal(err)
	}
	if err := pushVerified(path, repo, "1.2.3", os.Stderr); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("different content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := pushVerified(path, repo, "1.2.3", io.Discard); err == nil {
		t.Fatal("replaced existing release")
	}
}
