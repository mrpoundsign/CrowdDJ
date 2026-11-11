package logging

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoggingInitAndWrite(t *testing.T) {
	tempDir := t.TempDir()
	logTarget := filepath.Join(tempDir, "test.log")

	p, err := Init(logTarget)
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer Close()

	if p != logTarget {
		t.Errorf("expected path %s, got %s", logTarget, p)
	}

	testMessage := "CrowdDJ logging verification line"
	log.Println(testMessage)
	Sync()

	data, err := os.ReadFile(logTarget)
	if err != nil {
		t.Fatalf("failed to read log file: %v", err)
	}

	if !strings.Contains(string(data), testMessage) {
		t.Errorf("log file does not contain expected message, got: %s", string(data))
	}
}
