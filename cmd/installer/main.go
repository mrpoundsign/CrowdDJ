// Command installer launches the guided Obsidian Slate setup and uninstall wizard for CrowdDJ.
package main

import (
	"context"
	"embed"
	"os"
	"path/filepath"
	"testing"

	"github.com/mrpoundsign/appinstaller/pkg/installer"
	"github.com/mrpoundsign/appinstaller/pkg/installerui"

	"github.com/mrpoundsign/CrowdDJ/assets"
	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
	"github.com/mrpoundsign/CrowdDJ/internal/towncrierlink"
)

//go:embed payload/*
var payloadFS embed.FS

const appID = "com.github.mrpoundsign.crowddj"

var (
	AppVersion = "0.5.1"

	// Overridable in unit tests to guarantee strict test isolation inside t.TempDir().
	streamDeckPluginsDirOverride string
	townCrierNativeDirOverride   string
)

func main() {
	spec := buildAppSpec()
	os.Exit(installerui.RunMain(spec, assets.AppIcon))
}

func configDir() (string, error) {
	if testing.Testing() {
		return filepath.Join(os.TempDir(), "crowddj-test-config"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, appID), nil
}

func resolveStreamDeckTargetDir() string {
	if streamDeckPluginsDirOverride != "" {
		return streamDeckPluginsDirOverride
	}
	if testing.Testing() {
		return filepath.Join(os.TempDir(), "crowddj-test-sd-plugins")
	}
	return ""
}

func resolveTownCrierNativeTargetDir() string {
	if townCrierNativeDirOverride != "" {
		return townCrierNativeDirOverride
	}
	if testing.Testing() {
		return filepath.Join(os.TempDir(), "crowddj-test-tc-native")
	}
	return ""
}

func buildAppSpec() installer.AppSpec {
	return installer.AppSpec{
		AppName:       "CrowdDJ",
		AppID:         appID,
		Description:   "Zero-auth interactive livestream song request & playback system",
		Publisher:     "mrpoundsign",
		Version:       AppVersion,
		RepoOwner:     "mrpoundsign",
		RepoName:      "CrowdDJ",
		BinaryName:    "CrowdDJ.exe",
		PayloadFS:     payloadFS,
		PayloadSubdir: "payload",
		FileRenames: map[string]string{
			"crowddj-core.exe": "CrowdDJ.exe",
		},
		DataDirsToPurge: func() []string {
			var dirs []string
			if cfgDir, err := configDir(); err == nil && cfgDir != "" {
				dirs = append(dirs, cfgDir)
			}
			return dirs
		},
		OptionalComponents: []installer.ComponentSpec{
			{
				ID:          "streamdeck_plugin",
				Title:       "Install / Update Elgato Stream Deck Plugin",
				Description: "Install com.github.mrpoundsign.crowddj.sdPlugin (v" + streamdeck.BundledPluginVersion() + ") for hardware keypad & dial control",
				DefaultOn:   streamdeck.IsElgatoInstalled(streamDeckPluginsDirOverride),
				RunOnUpdate: true,
				IsInstalled: func(_ string) bool {
					return streamdeck.IsPluginInstalled(resolveStreamDeckTargetDir())
				},
				Run: func(_ context.Context, _ string, progress func(cur, total int64, status string)) error {
					progress(0, 1, "Installing Elgato Stream Deck plugin...")
					if _, err := streamdeck.InstallPlugin(resolveStreamDeckTargetDir()); err != nil {
						return err
					}
					progress(1, 1, "Installed Elgato Stream Deck plugin v"+streamdeck.BundledPluginVersion()+".")
					return nil
				},
			},
			{
				ID:          "towncrier_plugin",
				Title:       "Install / Register in TownCrier",
				Description: "Register CrowdDJ as a TownCrier native plugin (creates a .link.json drop-in; approve once in TownCrier -> Plugins)",
				DefaultOn:   towncrierlink.IsTownCrierInstalled(townCrierNativeDirOverride),
				RunOnUpdate: true,
				IsInstalled: func(_ string) bool {
					linked, _ := towncrierlink.IsLinked(resolveTownCrierNativeTargetDir())
					return linked
				},
				Run: func(_ context.Context, installDir string, progress func(cur, total int64, status string)) error {
					progress(0, 1, "Registering CrowdDJ plugin link in TownCrier...")
					if _, err := towncrierlink.InstallLink(installDir, resolveTownCrierNativeTargetDir()); err != nil {
						return err
					}
					progress(1, 1, "Registered CrowdDJ in TownCrier (approve in TownCrier -> Settings -> Plugins).")
					return nil
				},
				Uninstall: func(_ context.Context, _ string) error {
					return towncrierlink.RemoveLink(resolveTownCrierNativeTargetDir())
				},
			},
		},
	}
}
