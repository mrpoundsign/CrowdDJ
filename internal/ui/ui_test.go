package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
	"github.com/mrpoundsign/CrowdDJ/internal/ws"
)

func TestUIComponentsBuild(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	testApp := test.NewApp()
	testWin := testApp.NewWindow("Test CrowdDJ")

	cfg := config.DefaultConfig()
	qm := queue.NewManager(cfg)
	p, err := audio.NewStreamPlayer("")
	if err != nil {
		t.Fatalf("failed to create audio player: %v", err)
	}
	defer p.Close()

	res := media.NewMockResolver()
	vs := queue.NewVoteSkip()
	proc := platform.NewCommandProcessor(cfg, qm, vs, res)
	tc := platform.NewTwitchClient(cfg, proc, nil)
	sim := platform.NewSimulator(proc, nil)

	// 1. Test PlayerTabView build and refresh
	playerView := NewPlayerTabView(testWin, cfg, qm, p, res, nil)
	playerObj := playerView.Build()
	if playerObj == nil {
		t.Errorf("PlayerTabView.Build returned nil")
	}
	playerView.Refresh()

	// Switch to history mode and back
	playerView.viewMode = "history"
	playerView.Refresh()
	playerView.viewMode = "queue"
	playerView.Refresh()

	// 2. Test SettingsTabView build
	settingsView := NewSettingsTabView(testWin, cfg, qm, p, res, nil)
	settingsObj := settingsView.Build()
	if settingsObj == nil {
		t.Errorf("SettingsTabView.Build returned nil")
	}

	// 3. Test ConnectionsTabView build
	connView := NewConnectionsTabView(testWin, cfg, p, tc, nil)
	connObj := connView.Build()
	if connObj == nil {
		t.Errorf("ConnectionsTabView.Build returned nil")
	}

	// 4. Test SimulatorTabView build
	simView := NewSimulatorTabView(sim, nil)
	simObj := simView.Build()
	if simObj == nil {
		t.Errorf("SimulatorTabView.Build returned nil")
	}

	// 5. Test MainWindow construction and 5 tabs
	mw, err := NewMainWindowWithApp(testApp, cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp failed: %v", err)
	}
	defer mw.Close()
	if mw.Window == nil {
		t.Errorf("MainWindow.Window is nil")
	}
	if len(mw.mainTabs.Items) != 5 {
		t.Errorf("expected 5 main tabs, got %d", len(mw.mainTabs.Items))
	}
	if mw.mainTabs.Items[4].Text != "OBS & Stream Deck" {
		t.Errorf("expected 5th tab to be 'OBS & Stream Deck', got %q", mw.mainTabs.Items[4].Text)
	}

	// 6. Test OverlaysTabView build, refresh and controls
	tmpSDDir := t.TempDir()
	overlaysView := NewOverlaysTabView(testWin, cfg, mw.wsServer, nil)
	overlaysView.SetStreamDeckPluginsDir(tmpSDDir)
	overlaysObj := overlaysView.Build()
	if overlaysObj == nil {
		t.Errorf("OverlaysTabView.Build returned nil")
	}
	overlaysView.Refresh()

	// Verify initial Stream Deck label shows not installed
	if overlaysView.sdStatusLbl == nil || overlaysView.sdInstallBtn == nil {
		t.Fatalf("expected stream deck status label and install button to be initialized")
	}

	// Click install Stream Deck plugin
	test.Tap(overlaysView.sdInstallBtn)
	if !streamdeck.IsPluginInstalled(tmpSDDir) {
		t.Errorf("expected Stream Deck plugin to be installed in %s", tmpSDDir)
	}
	overlaysView.Refresh()

	// Test action buttons
	test.Tap(overlaysView.copyOverlayBtn)
	test.Tap(overlaysView.designerBtn)
	test.Tap(overlaysView.testAlertBtn)

	// Test network configuration button
	overlaysView.hostEntry.SetText("127.0.0.1")
	overlaysView.portEntry.SetText("8767")
	overlaysView.tokenEntry.SetText("secret123")
	test.Tap(overlaysView.applyNetBtn)

	// Test invalid port
	overlaysView.portEntry.SetText("999999")
	test.Tap(overlaysView.applyNetBtn)

	// Test inline style controls
	overlaysView.posSelect.SetSelected("Top-Right")
	if cfg.WebServer.OverlayPosition != "Top-Right" {
		t.Errorf("expected overlay position Top-Right, got %s", cfg.WebServer.OverlayPosition)
	}
	overlaysView.displayModeSelect.SetSelected("Always Visible")
	if cfg.WebServer.OverlayDisplayMode != "Always Visible" {
		t.Errorf("expected overlay display mode Always Visible, got %s", cfg.WebServer.OverlayDisplayMode)
	}
	overlaysView.scaleEntry.SetText("120")
	overlaysView.opacityEntry.SetText("85")
	overlaysView.accentEntry.SetText("#FF5722")
	overlaysView.thumbCheck.SetChecked(false)
	overlaysView.requesterCheck.SetChecked(false)
	overlaysView.progressCheck.SetChecked(false)

	// 7. Test MainWindow as ws.Controller
	var ctrl ws.Controller = mw

	// Snapshot
	snap := ctrl.SnapshotState()
	if snap.Volume <= 0 {
		t.Errorf("expected snapshot volume > 0, got %f", snap.Volume)
	}

	// Requests gating
	ctrl.SetAcceptingRequests(nil, true)
	if mw.cfg.AcceptingRequests {
		t.Errorf("expected AcceptingRequests to be false after toggle")
	}
	f := true
	ctrl.SetAcceptingRequests(&f, false)
	if !mw.cfg.AcceptingRequests {
		t.Errorf("expected AcceptingRequests to be true after explicit set")
	}

	// Volume adjustments
	v50 := float32(0.5)
	ctrl.AdjustVolume(&v50, nil, false)
	if mw.cfg.Volume != 0.5 {
		t.Errorf("expected volume 0.5, got %f", mw.cfg.Volume)
	}

	d10 := float32(0.1)
	ctrl.AdjustVolume(nil, &d10, false)
	if mw.cfg.Volume < 0.59 || mw.cfg.Volume > 0.61 {
		t.Errorf("expected volume ~0.6, got %f", mw.cfg.Volume)
	}

	// Mute toggle
	ctrl.AdjustVolume(nil, nil, true)
	if mw.cfg.Volume != 0 {
		t.Errorf("expected volume 0 after mute toggle, got %f", mw.cfg.Volume)
	}
	ctrl.AdjustVolume(nil, nil, true)
	if mw.cfg.Volume <= 0 {
		t.Errorf("expected unmute volume > 0, got %f", mw.cfg.Volume)
	}

	// Playback control
	ctrl.Play()
	ctrl.Pause()
	ctrl.PlayPauseToggle()
	ctrl.StopPlayback()
	ctrl.Skip()

	// Add track to queue and test ClearQueue
	track := &media.Track{
		ID:        "test-track-controller",
		Title:     "Test Song",
		Artist:    "Test Artist",
		Duration:  120 * 1000000000,
		Requester: "tester",
	}
	_, _, _ = mw.queueMgr.AddRequest(track, []string{config.UserLevelEveryone})
	if mw.queueMgr.Snapshot().TotalRequestCount != 1 {
		t.Errorf("expected 1 queued request, got %d", mw.queueMgr.Snapshot().TotalRequestCount)
	}
	ctrl.ClearQueue()
	if mw.queueMgr.Snapshot().TotalRequestCount != 0 {
		t.Errorf("expected 0 queued requests after ClearQueue, got %d", mw.queueMgr.Snapshot().TotalRequestCount)
	}

	// 8. Test ScrollFriendlyEntry focus behaviors
	entry := NewScrollEntry()
	if entry.Scroll != fyne.ScrollNone {
		t.Errorf("expected ScrollNone when unfocused, got %v", entry.Scroll)
	}
	entry.FocusGained()
	if entry.Scroll != fyne.ScrollHorizontalOnly {
		t.Errorf("expected ScrollHorizontalOnly when focused, got %v", entry.Scroll)
	}
	entry.FocusLost()
	if entry.Scroll != fyne.ScrollNone {
		t.Errorf("expected ScrollNone when focus lost, got %v", entry.Scroll)
	}
}
