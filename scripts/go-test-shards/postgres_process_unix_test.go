//go:build unix

package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDatabaseCLICancellation(t *testing.T) {
	if root := os.Getenv("M7_PG_SIGNAL_FIXTURE"); os.Args[len(os.Args)-1] == "pg-signal-fixture" && root != "" {
		if os.Getenv("M7_PG_SIGNAL_PROOF") == "yes" {
			os.Exit(postgresMain([]string{"--deny-network"}, root, os.Stdout, os.Stderr))
		}
		os.Exit(postgresMain(nil, root, os.Stdout, os.Stderr))
	}

	dir := dbFixture(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The direct child must observe TERM. Its grandchild holds stderr and
	// ignores TERM, exercising both the pipe deadline and the group escalation.
	stub := `#!/bin/sh
trap 'echo stopped > "$PG_RECEIPT"; exit 0' TERM
sh -c 'trap "" TERM; echo "$$" >&2; exec sleep 60' &
wait
`
	if err := os.WriteFile(filepath.Join(dir, "stub", "go"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("M7_PG_SIGNAL_FIXTURE", dir)
	t.Setenv("GATEWAY_TEST_PARENT_SHUTDOWN_GRACE_SECONDS", "")
	for _, tc := range []struct {
		name, proof string
		sig         syscall.Signal
	}{{"compile", "no", syscall.SIGINT}, {"proof-build", "yes", syscall.SIGTERM}, {"launcher-bootstrap", "no", syscall.SIGTERM}} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := filepath.Join(t.TempDir(), "stopped")
			t.Setenv("PG_RECEIPT", receipt)
			t.Setenv("M7_PG_SIGNAL_PROOF", tc.proof)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDatabaseCLICancellation$", "--", "pg-signal-fixture") // #nosec G204 -- this test executable invoking its disposable fixture above.
			if tc.name == "launcher-bootstrap" {
				cmd = exec.CommandContext(ctx, "sh", "../go-test-shards.sh", "postgres")
			}
			pipe, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			row, err := bufio.NewReader(pipe).ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(row))
			if err != nil || pid < 2 {
				t.Fatalf("invalid grandchild PID %q", row)
			}
			t.Cleanup(func() {
				if t.Failed() {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			})
			if err := cmd.Process.Signal(tc.sig); err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 128+int(tc.sig) {
				t.Fatalf("unexpected runner status: %v", err)
			}
			if data, err := os.ReadFile(receipt); err != nil || string(data) != "stopped\n" {
				t.Fatalf("child did not receive graceful TERM: %q, %v", data, err)
			}
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				select {
				case <-ctx.Done():
					t.Fatal("grandchild still holds its descriptors")
				case <-tick.C:
				}
			}
		})
	}
}
