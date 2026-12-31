package streamdeck_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
)

func TestInstallPlugin(t *testing.T) {
	if streamdeck.IsElgatoInstalled("") {
		t.Fatal("expected IsElgatoInstalled(\"\") to return false during unit tests")
	}
	if streamdeck.IsPluginInstalled("") {
		t.Fatal("expected IsPluginInstalled(\"\") to return false during unit tests")
	}

	baseDir := t.TempDir()
	elgatoPluginsDir := filepath.Join(baseDir, "Elgato", "StreamDeck", "Plugins")
	if streamdeck.IsElgatoInstalled(elgatoPluginsDir) {
		t.Fatal("expected IsElgatoInstalled=false before Elgato directory exists")
	}
	if err := os.MkdirAll(filepath.Dir(elgatoPluginsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if !streamdeck.IsElgatoInstalled(elgatoPluginsDir) {
		t.Fatal("expected IsElgatoInstalled=true when StreamDeck parent directory exists")
	}

	if streamdeck.IsPluginInstalled(baseDir) {
		t.Fatalf("expected IsPluginInstalled=false before installation")
	}

	installedDir, err := streamdeck.InstallPlugin(baseDir)
	if err != nil {
		t.Fatalf("InstallPlugin failed: %v", err)
	}
	wantDir := filepath.Join(baseDir, streamdeck.PluginDirName)
	if installedDir != wantDir {
		t.Fatalf("installedDir = %q, want %q", installedDir, wantDir)
	}
	if !streamdeck.IsPluginInstalled(baseDir) {
		t.Fatalf("expected IsPluginInstalled=true after installation")
	}

	requiredFiles := []string{
		"manifest.json",
		filepath.Join("bin", "plugin.js"),
		filepath.Join("property-inspector", "index.html"),
		filepath.Join("property-inspector", "pi.js"),
		filepath.Join("imgs", "plugin.svg"),
		filepath.Join("imgs", "playpause.svg"),
		filepath.Join("imgs", "skip.svg"),
		filepath.Join("imgs", "requests.svg"),
		filepath.Join("imgs", "volume.svg"),
	}
	for _, rel := range requiredFiles {
		full := filepath.Join(installedDir, rel)
		info, statErr := os.Stat(full)
		if statErr != nil {
			t.Errorf("missing expected file %s: %v", rel, statErr)
			continue
		}
		if info.Size() == 0 {
			t.Errorf("expected non-empty file %s", rel)
		}
	}

	status := streamdeck.CheckPluginStatus(baseDir)
	if !status.Installed || status.NeedsUpdate {
		t.Fatalf("expected installed and up-to-date status, got %+v", status)
	}
	if status.InstalledVersion != streamdeck.BundledPluginVersion() {
		t.Fatalf("InstalledVersion = %q, want %q", status.InstalledVersion, streamdeck.BundledPluginVersion())
	}
	if status.BundledVersion != "1.0.1.0" {
		t.Fatalf("BundledVersion = %q, want 1.0.1.0", status.BundledVersion)
	}

	// Test older version in manifest.json triggers NeedsUpdate
	manifestPath := filepath.Join(installedDir, "manifest.json")
	if err := os.WriteFile(manifestPath, []byte(`{"Version":"0.9.0.0"}`), 0o600); err != nil {
		t.Fatalf("write older manifest.json: %v", err)
	}
	olderStatus := streamdeck.CheckPluginStatus(baseDir)
	if !olderStatus.Installed || !olderStatus.NeedsUpdate || olderStatus.InstalledVersion != "0.9.0.0" {
		t.Fatalf("expected NeedsUpdate=true for 0.9.0.0, got %+v", olderStatus)
	}
}
