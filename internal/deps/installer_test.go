package deps

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestBinDir(t *testing.T) {
	dir, err := BinDir()
	if err != nil {
		t.Fatalf("unexpected error from BinDir: %v", err)
	}
	if filepath.Base(dir) != "bin" {
		t.Errorf("expected base directory 'bin', got %q", filepath.Base(dir))
	}
}

func TestFindBinaryLookPath(t *testing.T) {
	// Look for a standard binary like "cmd" or "powershell" on Windows, or "sh" on unix
	testBin := "powershell"
	if runtime.GOOS != "windows" {
		testBin = "sh"
	}

	p, err := FindBinary(testBin)
	if err != nil {
		t.Logf("Notice: binary %s not found: %v", testBin, err)
	} else if p == "" {
		t.Errorf("expected non-empty path for %s", testBin)
	}
}

func TestCheckStatus(t *testing.T) {
	status := CheckStatus()
	// Just verify function executes without panic
	_ = status.Ready()
}
