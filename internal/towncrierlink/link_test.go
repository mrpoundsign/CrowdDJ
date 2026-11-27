package towncrierlink_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/mrpoundsign/CrowdDJ/internal/towncrierlink"
)

func TestIsolationGuardsRejectDefaultUserDirs(t *testing.T) {
	if towncrierlink.IsTownCrierInstalled("") {
		t.Fatal("expected IsTownCrierInstalled(\"\") to return false during unit tests")
	}
	if linked, _ := towncrierlink.IsLinked(""); linked {
		t.Fatal("expected IsLinked(\"\") to return false during unit tests")
	}
	if _, err := towncrierlink.InstallLink(t.TempDir(), ""); err == nil {
		t.Fatal("expected InstallLink with empty targetNativeDir to fail during unit tests")
	}
	if err := towncrierlink.RemoveLink(""); err == nil {
		t.Fatal("expected RemoveLink with empty targetNativeDir to fail during unit tests")
	}
}

func TestInstallLinkStatusManifestAndRemove(t *testing.T) {
	root := t.TempDir()
	tcBase := filepath.Join(root, "com.github.mrpoundsign.towncrier")
	nativeDir := filepath.Join(tcBase, "plugins", "native")

	if towncrierlink.IsTownCrierInstalled(nativeDir) {
		t.Fatal("expected IsTownCrierInstalled=false before TownCrier dir exists")
	}
	if err := os.MkdirAll(tcBase, 0o755); err != nil {
		t.Fatal(err)
	}
	if !towncrierlink.IsTownCrierInstalled(nativeDir) {
		t.Fatal("expected IsTownCrierInstalled=true when TownCrier config root exists")
	}

	pluginDir := filepath.Join(root, "CrowdDJ")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := towncrierlink.EnsurePluginManifest(pluginDir, "custom-crowddj.exe"); err != nil {
		t.Fatalf("EnsurePluginManifest failed: %v", err)
	}

	manifestRaw, err := os.ReadFile(filepath.Join(pluginDir, towncrierlink.ManifestFileName))
	if err != nil {
		t.Fatalf("ReadFile(plugin.json) failed: %v", err)
	}
	var parsedManifest struct {
		UUID     string            `json:"uuid"`
		Binaries map[string]string `json:"binaries"`
	}
	if err := json.Unmarshal(manifestRaw, &parsedManifest); err != nil {
		t.Fatalf("Unmarshal plugin.json failed: %v", err)
	}
	if parsedManifest.UUID != towncrierlink.PluginUUID {
		t.Fatalf("manifest uuid = %q, want %q", parsedManifest.UUID, towncrierlink.PluginUUID)
	}
	if gotBin := parsedManifest.Binaries[runtime.GOOS+"/"+runtime.GOARCH]; gotBin != "custom-crowddj.exe" {
		t.Fatalf("manifest binary for current platform = %q, want custom-crowddj.exe", gotBin)
	}

	linkPath, err := towncrierlink.InstallLink(pluginDir, nativeDir)
	if err != nil {
		t.Fatalf("InstallLink failed: %v", err)
	}
	wantLink := filepath.Join(nativeDir, towncrierlink.LinkFileName)
	if linkPath != wantLink {
		t.Fatalf("linkPath = %q, want %q", linkPath, wantLink)
	}

	st := towncrierlink.CheckStatus(nativeDir)
	if !st.TownCrierDetected || !st.Linked || st.PluginDir != pluginDir || st.LinkPath != wantLink {
		t.Fatalf("unexpected status after InstallLink: %+v", st)
	}

	if err := towncrierlink.RemoveLink(nativeDir); err != nil {
		t.Fatalf("RemoveLink failed: %v", err)
	}
	if err := towncrierlink.RemoveLink(nativeDir); err != nil {
		t.Fatalf("RemoveLink second call failed: %v", err)
	}
	if linked, _ := towncrierlink.IsLinked(nativeDir); linked {
		t.Fatal("expected IsLinked=false after RemoveLink")
	}
}
