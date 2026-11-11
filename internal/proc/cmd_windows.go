//go:build windows

package proc

import (
	"os/exec"
	"syscall"
)

// HideWindow sets Windows process creation attributes to suppress console window popup
// when executing CLI utilities like yt-dlp or ffmpeg from a GUI application.
func HideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= 0x08000000 // CREATE_NO_WINDOW
}
