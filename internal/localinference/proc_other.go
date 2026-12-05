//go:build !unix

package localinference

import "os/exec"

func ownGroup(*exec.Cmd) {}

// There is no polite signal to send here: the process is ended at once.
func terminate(cmd *exec.Cmd) { kill(cmd) }

func kill(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
