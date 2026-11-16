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
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
)

//go:embed payload/*
var payloadFS embed.FS

var (
	AppVersion = "0.0.1"

	// Overridable in unit tests to guarantee strict test isolation inside os.TempDir().
	streamDeckPluginsDirOverride string
)

func main() {
	spec := buildAppSpec()
	os.Exit(installerui.RunMain(spec, assets.AppIcon))
}

func buildAppSpec() installer.AppSpec {
	return installer.AppSpec{
		AppName:       "CrowdDJ",
		AppID:         config.AppID,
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
			if cfgDir, err := config.ConfigDir(); err == nil && cfgDir != "" {
				dirs = append(dirs, cfgDir)
			}
			return dirs
		},
		OptionalComponents: []installer.ComponentSpec{
			{
				ID:          "streamdeck_plugin",
				Title:       "Install / Update Elgato Stream Deck Plugin",
				Description: "Install com.github.mrpoundsign.crowddj.sdPlugin (v" + streamdeck.BundledPluginVersion() + ") for hardware keypad & dial control",
				DefaultOn:   true,
				Run: func(_ context.Context, _ string, progress func(cur, total int64, status string)) error {
					progress(0, 1, "Installing Elgato Stream Deck plugin...")
					targetDir := streamDeckPluginsDirOverride
					if targetDir == "" && testing.Testing() {
						targetDir = filepath.Join(os.TempDir(), "crowddj-test-sd-plugins")
					}
					if _, err := streamdeck.InstallPlugin(targetDir); err != nil {
						return err
					}
					progress(1, 1, "Installed Elgato Stream Deck plugin v"+streamdeck.BundledPluginVersion()+".")
					return nil
				},
			},
		},
	}
}
