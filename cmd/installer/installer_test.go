package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildAppSpec(t *testing.T) {
	spec := buildAppSpec()
	if spec.AppName != "CrowdDJ" {
		t.Errorf("expected AppName CrowdDJ, got %q", spec.AppName)
	}
	if spec.RepoOwner != "mrpoundsign" || spec.RepoName != "CrowdDJ" {
		t.Errorf("unexpected repo: %s/%s", spec.RepoOwner, spec.RepoName)
	}
	if len(spec.OptionalComponents) != 1 {
		t.Fatalf("expected 1 optional component, got %d", len(spec.OptionalComponents))
	}

	// Test stream deck component execution in isolated temp dir
	tmpDir := filepath.Join(os.TempDir(), "crowddj-installer-test-sd")
	defer os.RemoveAll(tmpDir)
	streamDeckPluginsDirOverride = tmpDir

	sdComp := spec.OptionalComponents[0]
	if sdComp.ID != "streamdeck_plugin" {
		t.Errorf("expected component 0 to be streamdeck_plugin, got %s", sdComp.ID)
	}
	err := sdComp.Run(context.Background(), t.TempDir(), func(cur, total int64, status string) {})
	if err != nil {
		t.Fatalf("streamdeck_plugin run failed: %v", err)
	}
}
