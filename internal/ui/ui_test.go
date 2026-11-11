package ui

import (
	"testing"

	"fyne.io/fyne/v2/test"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
)

func TestUIComponentsBuild(t *testing.T) {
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

	// 5. Test MainWindow construction
	mw, err := NewMainWindowWithApp(testApp, cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp failed: %v", err)
	}
	defer mw.Close()
	if mw.Window == nil {
		t.Errorf("MainWindow.Window is nil")
	}
}
