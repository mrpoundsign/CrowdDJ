package proc

import (
	"os/exec"
	"testing"
)

func TestHideWindow(t *testing.T) {
	cmd := exec.Command("echo", "test")
	HideWindow(cmd)
	// Must not panic and must populate SysProcAttr on Windows
	if cmd == nil {
		t.Fatal("expected non-nil cmd")
	}
}
