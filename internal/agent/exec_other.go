//go:build !windows

package agent

import "os/exec"

func configureCmd(_ *exec.Cmd) {}

func shellCommand(cmdStr string) (string, []string) {
	return "sh", []string{"-c", cmdStr}
}
