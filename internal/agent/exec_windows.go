//go:build windows

package agent

import (
	"os/exec"
	"syscall"
)

func configureCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

func shellCommand(cmdStr string) (string, []string) {
	return "cmd.exe", []string{"/C", cmdStr}
}
