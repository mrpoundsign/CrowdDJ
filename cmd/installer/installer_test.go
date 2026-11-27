package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mrpoundsign/CrowdDJ/internal/towncrierlink"
)

func TestBuildAppSpec(t *testing.T) {
	prevSD := streamDeckPluginsDirOverride
	prevTC := townCrierNativeDirOverride
	t.Cleanup(func() {
		streamDeckPluginsDirOverride = prevSD
		townCrierNativeDirOverride = prevTC
	})

	sdDir := filepath.Join(t.TempDir(), "sd-plugins")
	tcNativeDir := filepath.Join(t.TempDir(), "tc-native")
	streamDeckPluginsDirOverride = sdDir
	townCrierNativeDirOverride = tcNativeDir

	spec := buildAppSpec()
	if spec.AppName != "CrowdDJ" {
		t.Errorf("expected AppName CrowdDJ, got %q", spec.AppName)
	}
	if spec.RepoOwner != "mrpoundsign" || spec.RepoName != "CrowdDJ" {
		t.Errorf("unexpected repo: %s/%s", spec.RepoOwner, spec.RepoName)
	}
	if len(spec.OptionalComponents) != 2 {
		t.Fatalf("expected 2 optional components, got %d", len(spec.OptionalComponents))
	}

	sdComp := spec.OptionalComponents[0]
	if sdComp.ID != "streamdeck_plugin" {
		t.Errorf("expected component 0 to be streamdeck_plugin, got %s", sdComp.ID)
	}
	if !sdComp.RunOnUpdate {
		t.Errorf("expected streamdeck_plugin RunOnUpdate=true")
	}
	if err := sdComp.Run(context.Background(), t.TempDir(), func(cur, total int64, status string) {}); err != nil {
		t.Fatalf("streamdeck_plugin run failed: %v", err)
	}
	if sdComp.IsInstalled == nil || !sdComp.IsInstalled(t.TempDir()) {
		t.Errorf("expected streamdeck_plugin IsInstalled()=true after Run")
	}

	tcComp := spec.OptionalComponents[1]
	if tcComp.ID != "towncrier_plugin" {
		t.Errorf("expected component 1 to be towncrier_plugin, got %s", tcComp.ID)
	}
	if !tcComp.RunOnUpdate {
		t.Errorf("expected towncrier_plugin RunOnUpdate=true")
	}
	installDir := t.TempDir()
	if err := tcComp.Run(context.Background(), installDir, func(cur, total int64, status string) {}); err != nil {
		t.Fatalf("towncrier_plugin run failed: %v", err)
	}
	if tcComp.IsInstalled == nil || !tcComp.IsInstalled(installDir) {
		t.Errorf("expected towncrier_plugin IsInstalled()=true after Run")
	}
	if linked, gotDir := towncrierlink.IsLinked(tcNativeDir); !linked || gotDir != installDir {
		t.Fatalf("IsLinked = (%v, %q), want (true, %q)", linked, gotDir, installDir)
	}
	if tcComp.Uninstall == nil {
		t.Fatal("expected non-nil Uninstall hook on towncrier_plugin")
	}
	if err := tcComp.Uninstall(context.Background(), installDir); err != nil {
		t.Fatalf("towncrier_plugin Uninstall failed: %v", err)
	}
	if tcComp.IsInstalled(installDir) {
		t.Errorf("expected towncrier_plugin IsInstalled()=false after Uninstall")
	}
}
