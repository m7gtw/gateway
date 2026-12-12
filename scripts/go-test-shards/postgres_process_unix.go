//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func ownCommand(cmd *exec.Cmd) func() error {
	if os.Getenv("GATEWAY_TEST_PARENT_SHUTDOWN_GRACE_SECONDS") != "" {
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		return func() error { return nil }
	}
	// Standalone commands own their descendants; never signal the caller's group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	send := func(sig syscall.Signal) error {
		if err := syscall.Kill(-cmd.Process.Pid, sig); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else {
			return err
		}
	}
	cmd.Cancel = func() error { return send(syscall.SIGTERM) }
	return func() error {
		// The leader was reaped. Even a successful test cannot leave its
		// subprocesses running against the next qualification's fixtures.
		if err := send(syscall.SIGTERM); errors.Is(err, os.ErrProcessDone) {
			return nil
		} else if err != nil {
			return err
		}
		for stop := time.Now().Add(time.Second); time.Now().Before(stop); {
			time.Sleep(25 * time.Millisecond)
			if err := send(0); errors.Is(err, os.ErrProcessDone) {
				return nil
			} else if err != nil {
				return err
			}
		}
		if err := send(syscall.SIGKILL); !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return nil
	}
}
