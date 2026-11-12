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
	if len(spec.OptionalComponents) < 2 {
		t.Fatalf("expected at least 2 optional components, got %d", len(spec.OptionalComponents))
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

	// Test ytdlp component in test mode (should skip gracefully)
	ytdlpComp := spec.OptionalComponents[1]
	if ytdlpComp.ID != "ytdlp_helper" {
		t.Errorf("expected component 1 to be ytdlp_helper, got %s", ytdlpComp.ID)
	}
	err = ytdlpComp.Run(context.Background(), t.TempDir(), func(cur, total int64, status string) {})
	if err != nil {
		t.Fatalf("ytdlp_helper run failed in test: %v", err)
	}
}
