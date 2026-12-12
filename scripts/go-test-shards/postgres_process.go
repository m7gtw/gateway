package main

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

// A cancelled command gets TERM first. Bound both its exit and any stdout or
// stderr pipe kept open by a descendant. The fixture supervisor owns teardown
// of its whole group when present.
func runQualification(ctx context.Context, cmd *exec.Cmd) error {
	if ctx.Done() == nil {
		return cmd.Run()
	}
	cmd.WaitDelay = 2 * time.Second
	cleanup := ownCommand(cmd)
	err := cmd.Run()
	if cmd.Process != nil {
		err = errors.Join(err, cleanup())
	}
	return err
}
