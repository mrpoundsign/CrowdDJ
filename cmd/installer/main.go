package main

import (
	"context"
	"embed"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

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
			{
				ID:          "ytdlp_helper",
				Title:       "Verify / Pre-download yt-dlp Streaming Helper",
				Description: "Ensures yt-dlp is present in AppData bin for unthrottled streaming (~40 MB)",
				DefaultOn:   true,
				Run: func(ctx context.Context, _ string, progress func(cur, total int64, status string)) error {
					if testing.Testing() {
						progress(1, 1, "Skipped yt-dlp download in test environment.")
						return nil
					}

					cfgDir, err := config.ConfigDir()
					if err != nil {
						return fmt.Errorf("locate config dir: %w", err)
					}
					binDir := filepath.Join(cfgDir, "bin")
					if err := os.MkdirAll(binDir, 0755); err != nil {
						return fmt.Errorf("create bin dir: %w", err)
					}
					targetExe := filepath.Join(binDir, "yt-dlp.exe")
					if fi, err := os.Stat(targetExe); err == nil && fi.Size() > 10*1024*1024 {
						progress(1, 1, "yt-dlp helper already installed.")
						return nil
					}

					progress(0, 100, "Downloading yt-dlp.exe from GitHub...")
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe", nil)
					if err != nil {
						return err
					}
					client := &http.Client{Timeout: 5 * time.Minute}
					resp, err := client.Do(req)
					if err != nil {
						return fmt.Errorf("download yt-dlp: %w", err)
					}
					defer resp.Body.Close()

					if resp.StatusCode != http.StatusOK {
						return fmt.Errorf("yt-dlp download returned HTTP %d", resp.StatusCode)
					}

					totalSize := resp.ContentLength
					tmpFile := targetExe + ".tmp"
					out, err := os.Create(tmpFile)
					if err != nil {
						return err
					}
					defer func() {
						out.Close()
						_ = os.Remove(tmpFile)
					}()

					buf := make([]byte, 64*1024)
					var downloaded int64
					for {
						select {
						case <-ctx.Done():
							return ctx.Err()
						default:
						}
						n, readErr := resp.Body.Read(buf)
						if n > 0 {
							if _, writeErr := out.Write(buf[:n]); writeErr != nil {
								return writeErr
							}
							downloaded += int64(n)
							curMB := float64(downloaded) / (1024 * 1024)
							totMB := float64(totalSize) / (1024 * 1024)
							if totalSize > 0 {
								progress(downloaded, totalSize, fmt.Sprintf("Downloading yt-dlp.exe... %.1f / %.1f MB", curMB, totMB))
							} else {
								progress(downloaded, downloaded+1, fmt.Sprintf("Downloading yt-dlp.exe... %.1f MB", curMB))
							}
						}
						if readErr != nil {
							if readErr == io.EOF {
								break
							}
							return readErr
						}
					}
					out.Close()

					_ = os.Remove(targetExe)
					if err := os.Rename(tmpFile, targetExe); err != nil {
						return fmt.Errorf("finalize yt-dlp: %w", err)
					}
					progress(1, 1, "yt-dlp helper verified and ready.")
					return nil
				},
			},
		},
	}
}
