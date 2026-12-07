package ui

import (
	"context"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"

	"github.com/mrpoundsign/appinstaller/pkg/updater"
	"github.com/mrpoundsign/appinstaller/pkg/updaterui"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

// AppVersion is the current version of CrowdDJ, overridable at build time via -ldflags.
var AppVersion = "0.4.1"

// NewCrowdDJUpdater returns a GitHub Releases Checker configured for mrpoundsign/CrowdDJ.
func NewCrowdDJUpdater() *updater.Checker {
	return updater.NewChecker("mrpoundsign", "CrowdDJ")
}

// ShowCrowdDJUpdateDialog opens the Fyne Update Available dialog for a discovered release.
func ShowCrowdDJUpdateDialog(parent fyne.Window, cfg *config.Config, rel *updater.ReleaseInfo) {
	if parent == nil || rel == nil {
		return
	}
	checker := NewCrowdDJUpdater()
	updaterui.ShowUpdateDialog(updaterui.DialogConfig{
		Parent:         parent,
		AppName:        "CrowdDJ",
		CurrentVersion: AppVersion,
		Release:        rel,
		Checker:        checker,
		OnSkipVersion: func(ver string) {
			if cfg != nil {
				cfg.Update.SkippedVersion = ver
				_ = cfg.Save()
			}
		},
		OnQuitApp: func() {
			if a := fyne.CurrentApp(); a != nil {
				a.Quit()
			}
		},
	})
}

// TriggerManualUpdateCheck queries GitHub Releases asynchronously and either notifies the user
// that CrowdDJ is up to date or opens the Update Available dialog.
func TriggerManualUpdateCheck(parent fyne.Window, cfg *config.Config, onStatus func(msg string)) {
	if testing.Testing() {
		return
	}
	if onStatus != nil {
		onStatus("Checking GitHub Releases for updates...")
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		checker := NewCrowdDJUpdater()
		rel, isNewer, err := checker.CheckLatest(ctx, AppVersion)
		fyne.Do(func() {
			if err != nil {
				msg := "⚠️ Update check failed: " + err.Error()
				if onStatus != nil {
					onStatus(msg)
				}
				return
			}
			if !isNewer || rel == nil {
				msg := "✓ CrowdDJ v" + AppVersion + " is up to date."
				if onStatus != nil {
					onStatus(msg)
				} else if parent != nil {
					dialog.ShowInformation("Up to Date", msg, parent)
				}
				return
			}

			if onStatus != nil {
				onStatus("⬆ Update available: CrowdDJ v" + rel.Version)
			}
			ShowCrowdDJUpdateDialog(parent, cfg, rel)
		})
	}()
}
