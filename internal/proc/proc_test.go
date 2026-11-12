package proc

import (
	"os/exec"
	"testing"
)

func TestHideWindow(t *testing.T) {
	cmd := exec.Command("echo", "test")
	HideWindow(cmd)
	// Verifies no panic and sets flags on windows
}
