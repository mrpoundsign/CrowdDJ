//go:build windows

package proc

import (
	"os/exec"
	"syscall"
)

// HideWindow sets the process creation flags on Windows to prevent console windows from flashing.
func HideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}
