package ui

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
	"github.com/mrpoundsign/CrowdDJ/internal/towncrierlink"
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
	defer func() { _ = p.Close() }()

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
	tmpTCNativeDir := t.TempDir()
	tmpTCPluginDir := t.TempDir()
	overlaysView := NewOverlaysTabView(testWin, cfg, mw.wsServer, nil)
	overlaysView.SetStreamDeckPluginsDir(tmpSDDir)
	overlaysView.SetTownCrierDirs(tmpTCNativeDir, tmpTCPluginDir)
	overlaysObj := overlaysView.Build()
	if overlaysObj == nil {
		t.Errorf("OverlaysTabView.Build returned nil")
	}
	overlaysView.Refresh()

	// Verify initial Stream Deck label shows not installed
	if overlaysView.sdStatusLbl == nil || overlaysView.sdInstallBtn == nil {
		t.Fatalf("expected stream deck status label and install button to be initialized")
	}
	if overlaysView.tcStatusLbl == nil || overlaysView.tcInstallBtn == nil || overlaysView.tcRemoveBtn == nil {
		t.Fatalf("expected towncrier integration controls to be initialized")
	}

	// Click install Stream Deck plugin
	test.Tap(overlaysView.sdInstallBtn)
	if !streamdeck.IsPluginInstalled(tmpSDDir) {
		t.Errorf("expected Stream Deck plugin to be installed in %s", tmpSDDir)
	}
	overlaysView.Refresh()

	// Click Register in TownCrier and then Remove Link
	test.Tap(overlaysView.tcInstallBtn)
	if linked, _ := towncrierlink.IsLinked(tmpTCNativeDir); !linked {
		t.Errorf("expected TownCrier link to be created in %s", tmpTCNativeDir)
	}
	if _, err := os.Stat(filepath.Join(tmpTCPluginDir, towncrierlink.ManifestFileName)); err != nil {
		t.Errorf("expected plugin.json created in %s: %v", tmpTCPluginDir, err)
	}
	test.Tap(overlaysView.tcRemoveBtn)
	if linked, _ := towncrierlink.IsLinked(tmpTCNativeDir); linked {
		t.Errorf("expected TownCrier link to be removed from %s", tmpTCNativeDir)
	}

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

func TestBackupPlaylistLoadsOnStartupPaused(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	tracks := []*media.Track{
		{
			ID:        "track1",
			Title:     "Track 1",
			Artist:    "Artist 1",
			Duration:  180 * time.Second,
			IsBackup:  true,
			Requester: "Backup Playlist",
		},
		{
			ID:        "track2",
			Title:     "Track 2",
			Artist:    "Artist 2",
			Duration:  200 * time.Second,
			IsBackup:  true,
			Requester: "Backup Playlist",
		},
	}
	if err := media.SaveBackupPlaylistCache(tracks); err != nil {
		t.Fatalf("failed to save backup cache: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.ShuffleBackup = false
	cfg.DelayBetweenVideos = 1
	res := media.NewMockResolver()
	testApp := test.NewApp()

	mw, err := NewMainWindowWithApp(testApp, cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp failed: %v", err)
	}
	defer mw.Close()

	curr := mw.queueMgr.CurrentTrack()
	if curr == nil {
		t.Fatalf("expected initial track to be cued, got nil")
	}
	if curr.ID != "track1" {
		t.Errorf("expected track1 to be cued, got %s", curr.ID)
	}

	if mw.player.IsPlaying() {
		t.Errorf("player should NOT be playing automatically on startup")
	}

	snap := mw.SnapshotState()
	if !snap.Paused {
		t.Errorf("expected SnapshotState.Paused == true on startup")
	}
	if snap.Playing {
		t.Errorf("expected SnapshotState.Playing == false on startup")
	}
	if !mw.isPaused() {
		t.Errorf("expected mw.isPaused() == true on startup")
	}

	// Calling Play() clears cuedPaused without skipping the initial cued track
	mw.Play()

	if mw.cuedPaused.Load() {
		t.Errorf("expected mw.cuedPaused to be false after Play()")
	}
	currAfter := mw.queueMgr.CurrentTrack()
	if currAfter == nil || currAfter.ID != "track1" {
		t.Errorf("expected track1 to still be the current track after Play(), got %v", currAfter)
	}
}

func TestSettingsImportBackupPlaylistOneTime(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	res := media.NewMockResolver()
	testApp := test.NewApp()
	mw, err := NewMainWindowWithApp(testApp, cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp failed: %v", err)
	}
	defer mw.Close()

	if mw.settingsView.backupUrlEntry == nil || mw.settingsView.backupLoadBtn == nil || mw.settingsView.backupClearBtn == nil {
		t.Fatalf("settings backup import/clear controls not initialized")
	}

	mw.settingsView.backupUrlEntry.SetText("https://www.youtube.com/playlist?list=PLTEST")
	test.Tap(mw.settingsView.backupLoadBtn)

	deadline := time.Now().Add(2 * time.Second)
	loaded := false
	for time.Now().Before(deadline) {
		if mw.queueMgr.Snapshot().TotalBackupCount == len(res.Tracks) {
			loaded = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if !loaded {
		t.Fatalf("timed out waiting for import; count=%d, expected=%d",
			mw.queueMgr.Snapshot().TotalBackupCount, len(res.Tracks))
	}

	time.Sleep(50 * time.Millisecond)

	if mw.player.IsPlaying() {
		t.Errorf("expected player not to be playing after import")
	}
	if !mw.SnapshotState().Paused {
		t.Errorf("expected SnapshotState().Paused == true after import")
	}
	if got := mw.settingsView.backupUrlEntry.Text; got != "" {
		t.Errorf("expected backupUrlEntry to be cleared after import, got %q", got)
	}

	if err := mw.ClearBackupPlaylist(); err != nil {
		t.Fatalf("ClearBackupPlaylist failed: %v", err)
	}
	if got := mw.queueMgr.Snapshot().TotalBackupCount; got != 0 {
		t.Errorf("expected 0 backup tracks after ClearBackupPlaylist, got %d", got)
	}
	if dbCount, err := mw.playlistDB.CountActive(); err != nil || dbCount != 0 {
		t.Errorf("expected 0 active tracks in DB after clear, got count=%d err=%v", dbCount, err)
	}
}

func TestUnplayableSongsTrackingAndRemovalUI(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Autoplay = false
	cfg.ShuffleBackup = false
	res := media.NewMockResolver()
	res.StreamErrByID = map[string]error{
		"dQw4w9WgXcQ": errors.New("Video unavailable: The uploader has not made this video available in your country"),
	}

	tracks := []*media.Track{
		{
			ID:        "dQw4w9WgXcQ",
			Title:     "Never Gonna Give You Up",
			Artist:    "Rick Astley",
			Duration:  213 * time.Second,
			IsBackup:  true,
			Requester: "Backup Playlist",
		},
		{
			ID:        "fJ9rUzIMcZQ",
			Title:     "Bohemian Rhapsody",
			Artist:    "Queen",
			Duration:  359 * time.Second,
			IsBackup:  true,
			Requester: "Backup Playlist",
		},
	}
	if err := media.SaveBackupPlaylistCache(tracks); err != nil {
		t.Fatalf("failed to save backup cache: %v", err)
	}

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp failed: %v", err)
	}
	defer mw.Close()

	curr := mw.queueMgr.CurrentTrack()
	if curr == nil || curr.ID != "dQw4w9WgXcQ" {
		t.Fatalf("expected dQw4w9WgXcQ cued, got %v", curr)
	}

	mw.Play()

	deadline := time.Now().Add(2 * time.Second)
	recorded := false
	for time.Now().Before(deadline) {
		if mw.unplayableStore.Count() == 1 && !mw.queueMgr.HasBackupTrack("dQw4w9WgXcQ") && mw.queueMgr.CurrentTrack() == nil {
			recorded = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if !recorded {
		t.Fatalf("timed out waiting for unplayable store to record track failure; count=%d", mw.unplayableStore.Count())
	}

	items := mw.unplayableStore.List()
	if len(items) != 1 {
		t.Fatalf("expected 1 unplayable track, got %d", len(items))
	}
	if items[0].ID != "dQw4w9WgXcQ" {
		t.Errorf("expected ID dQw4w9WgXcQ, got %s", items[0].ID)
	}
	if !strings.Contains(items[0].Reason, "not made this video available in your country") {
		t.Errorf("expected reason to mention country restriction, got %q", items[0].Reason)
	}

	if mw.queueMgr.HasBackupTrack("dQw4w9WgXcQ") {
		t.Errorf("expected dQw4w9WgXcQ to be removed from backup playlist")
	}

	for _, h := range mw.queueMgr.Snapshot().History {
		if h.ID == "dQw4w9WgXcQ" {
			t.Errorf("expected dQw4w9WgXcQ not to be in playback history")
		}
	}

	mw.playerView.Refresh()
	if mw.playerView.unplayableModeBtn.Text != "Unplayable (1)" {
		t.Errorf("expected button text 'Unplayable (1)', got %q", mw.playerView.unplayableModeBtn.Text)
	}

	// Switch to unplayable view
	mw.playerView.viewMode = "unplayable"
	mw.playerView.Refresh()

	if len(mw.playerView.contentBox.Objects) == 0 {
		t.Errorf("expected contentBox to have unplayable objects")
	}

	// Test Block flow
	target := "dQw4w9WgXcQ"
	if !cfg.IsVideoBlacklisted(target, "") {
		cfg.VideoBlacklist = append(cfg.VideoBlacklist, target)
		_ = cfg.Save()
	}
	mw.unplayableStore.Remove(target)
	mw.playerView.Refresh()

	if !cfg.IsVideoBlacklisted("dQw4w9WgXcQ", "") {
		t.Errorf("expected dQw4w9WgXcQ to be blacklisted")
	}
	if mw.unplayableStore.Count() != 0 {
		t.Errorf("expected unplayableStore count 0 after removal, got %d", mw.unplayableStore.Count())
	}
	if mw.playerView.unplayableModeBtn.Text != "Unplayable" {
		t.Errorf("expected button text 'Unplayable' after clearing, got %q", mw.playerView.unplayableModeBtn.Text)
	}
}

func TestSQLiteBackupPlaylistPersistenceAndTombstone(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	wavPath := filepath.Join(t.TempDir(), "test_song.wav")
	if err := os.WriteFile(wavPath, []byte("RIFFtestWAVEfmt "), 0644); err != nil {
		t.Fatalf("failed to create dummy wav file: %v", err)
	}

	cfg := config.DefaultConfig()
	res := media.NewMockResolver()
	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp failed: %v", err)
	}
	defer mw.Close()

	importOnce := func() {
		t.Helper()
		doneCh := make(chan error, 1)
		mw.ImportBackupPlaylist("https://www.youtube.com/playlist?list=PLTEST", func(_ int, _ int, err error) {
			doneCh <- err
		})
		select {
		case importErr := <-doneCh:
			if importErr != nil {
				t.Fatalf("ImportBackupPlaylist returned error: %v", importErr)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for ImportBackupPlaylist")
		}
	}

	importOnce()
	if got := mw.queueMgr.Snapshot().TotalBackupCount; got != len(res.Tracks) {
		t.Fatalf("expected %d imported backup tracks, got %d", len(res.Tracks), got)
	}

	localTrack, err := media.NewLocalTrack(wavPath)
	if err != nil {
		t.Fatalf("NewLocalTrack failed: %v", err)
	}
	if err := mw.SaveTrackToBackup(localTrack); err != nil {
		t.Fatalf("SaveTrackToBackup failed: %v", err)
	}
	if !mw.queueMgr.HasBackupTrack(localTrack.ID) {
		t.Errorf("expected local track %s to be in backup playlist", localTrack.ID)
	}

	if err := mw.RemoveTrackFromBackup("dQw4w9WgXcQ"); err != nil {
		t.Fatalf("RemoveTrackFromBackup failed: %v", err)
	}
	if mw.queueMgr.HasBackupTrack("dQw4w9WgXcQ") {
		t.Errorf("expected dQw4w9WgXcQ to be removed from backup playlist")
	}

	importOnce()

	if !mw.queueMgr.HasBackupTrack(localTrack.ID) {
		t.Errorf("expected localTrack.ID to still be in backup playlist after re-import")
	}
	if mw.queueMgr.HasBackupTrack("dQw4w9WgXcQ") {
		t.Errorf("expected dQw4w9WgXcQ NOT to be re-added after re-import (it should be tombstoned)")
	}
}

type blockingWaveReader struct {
	ctx    context.Context
	hdr    []byte
	pos    int
	closed chan struct{}
	once   sync.Once
}

func newBlockingWaveReader(ctx context.Context) *blockingWaveReader {
	// 1.5s of 48kHz stereo 16-bit PCM silence (exceeds PlayReader's 1.0s prebuffer cushion)
	pcmLen := 48000 * 2 * 2 * 3 / 2
	totalDataLen := uint32(10 * 1024 * 1024)
	buf := make([]byte, 44+pcmLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], 36+totalDataLen)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 2)
	binary.LittleEndian.PutUint32(buf[24:28], 48000)
	binary.LittleEndian.PutUint32(buf[28:32], 48000*2*2)
	binary.LittleEndian.PutUint16(buf[32:34], 4)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], totalDataLen)
	return &blockingWaveReader{
		ctx:    ctx,
		hdr:    buf,
		closed: make(chan struct{}),
	}
}

func (r *blockingWaveReader) Read(p []byte) (int, error) {
	if r.pos < len(r.hdr) {
		n := copy(p, r.hdr[r.pos:])
		r.pos += n
		return n, nil
	}
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	case <-r.closed:
		return 0, io.EOF
	}
}

func (r *blockingWaveReader) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

type blockingMockResolver struct {
	*media.MockResolver
}

func (r *blockingMockResolver) OpenAudioStream(ctx context.Context, videoIDOrURL string) (io.ReadCloser, error) {
	return newBlockingWaveReader(ctx), nil
}

func TestMainWindowWSControllerExecuteControl(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	tracks := []*media.Track{
		{
			ID:        "track-ws-1",
			Title:     "WS Control Track",
			Artist:    "Tester",
			Duration:  180 * time.Second,
			IsBackup:  true,
			Requester: "Backup Playlist",
		},
	}
	if err := media.SaveBackupPlaylistCache(tracks); err != nil {
		t.Fatalf("SaveBackupPlaylistCache: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.ShuffleBackup = false
	res := &blockingMockResolver{MockResolver: media.NewMockResolver()}

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp failed: %v", err)
	}
	defer mw.Close()

	// 1. Request gating actions reflect immediately in ExecuteControl return snapshot
	snap := mw.wsServer.ExecuteControl(ws.ControlAction{Action: "close_requests"})
	if snap.AcceptingRequests || mw.cfg.AcceptingRequests {
		t.Fatalf("expected AcceptingRequests=false after close_requests, got snap=%v cfg=%v", snap.AcceptingRequests, mw.cfg.AcceptingRequests)
	}

	snap = mw.wsServer.ExecuteControl(ws.ControlAction{Action: "open_requests"})
	if !snap.AcceptingRequests || !mw.cfg.AcceptingRequests {
		t.Fatalf("expected AcceptingRequests=true after open_requests, got snap=%v cfg=%v", snap.AcceptingRequests, mw.cfg.AcceptingRequests)
	}

	snap = mw.wsServer.ExecuteControl(ws.ControlAction{Action: "toggle_requests"})
	if snap.AcceptingRequests || mw.cfg.AcceptingRequests {
		t.Fatalf("expected AcceptingRequests=false after toggle_requests, got snap=%v cfg=%v", snap.AcceptingRequests, mw.cfg.AcceptingRequests)
	}

	// 2. Start playback via toggle_play and wait for audio buffer to transition to Playing
	mw.wsServer.ExecuteControl(ws.ControlAction{Action: "toggle_play"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mw.SnapshotState().Playing {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !mw.SnapshotState().Playing {
		t.Fatalf("timed out waiting for track to start playing")
	}

	// 3. Pause -> returned StateSnapshot must immediately report Playing=false, Paused=true
	snap = mw.wsServer.ExecuteControl(ws.ControlAction{Action: "pause"})
	if snap.Playing || !snap.Paused {
		t.Fatalf("expected Playing=false Paused=true immediately after pause, got playing=%v paused=%v", snap.Playing, snap.Paused)
	}

	// 4. toggle_play (resume) -> immediately Playing=true, Paused=false
	snap = mw.wsServer.ExecuteControl(ws.ControlAction{Action: "toggle_play"})
	if !snap.Playing || snap.Paused {
		t.Fatalf("expected Playing=true Paused=false immediately after toggle_play resume, got playing=%v paused=%v", snap.Playing, snap.Paused)
	}

	// 5. toggle_play (pause) -> immediately Playing=false, Paused=true
	snap = mw.wsServer.ExecuteControl(ws.ControlAction{Action: "toggle_play"})
	if snap.Playing || !snap.Paused {
		t.Fatalf("expected Playing=false Paused=true immediately after toggle_play pause, got playing=%v paused=%v", snap.Playing, snap.Paused)
	}

	// 6. Stop playback cleanly to unblock wave reader
	snap = mw.wsServer.ExecuteControl(ws.ControlAction{Action: "stop"})
	if snap.Playing || snap.Paused {
		t.Fatalf("expected Playing=false Paused=false after stop, got playing=%v paused=%v", snap.Playing, snap.Paused)
	}
}

func TestIsTransientStreamError(t *testing.T) {
	transient := []error{
		errors.New("open audio stream: unexpected status code: 403"),
		errors.New("HTTP 403 Forbidden"),
		errors.New("unexpected status code: 429"),
		errors.New("unexpected status code: 503"),
		io.ErrUnexpectedEOF,
		context.DeadlineExceeded,
		errors.New("read tcp 1.2.3.4: wsarecv: An existing connection was forcibly closed by the remote host"),
	}
	for _, err := range transient {
		if !isTransientStreamError(err) {
			t.Errorf("expected transient=true for %v", err)
		}
	}

	permanent := []error{
		nil,
		errors.New("Video unavailable: The uploader has not made this video available in your country"),
		errors.New("user restricted access to this video"),
		errors.New("login required to confirm your age"),
		errors.New("no compatible audio stream format found"),
	}
	for _, err := range permanent {
		if isTransientStreamError(err) {
			t.Errorf("expected transient=false for %v", err)
		}
	}
}

func TestHandleTrackFailureSkipsUnplayableFor403AndMidStream(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Autoplay = false
	cfg.ShuffleBackup = false
	res := media.NewMockResolver()

	track := &media.Track{
		ID:        "mPS8u_zngj8",
		Title:     "Make It Funky",
		Artist:    "Information Society",
		Duration:  69 * time.Second,
		IsBackup:  true,
		Requester: "Backup Playlist",
	}
	if err := media.SaveBackupPlaylistCache([]*media.Track{track}); err != nil {
		t.Fatalf("SaveBackupPlaylistCache: %v", err)
	}

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp: %v", err)
	}
	defer mw.Close()

	waitDiscard := func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if mw.queueMgr.CurrentTrack() == nil {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for handleTrackFailure fyne.Do completion")
	}

	// 1. HTTP 403 at stream open must NOT mark unplayable or remove from backup playlist.
	mw.queueMgr.SetCurrentTrack(track)
	mw.handleTrackFailure(mw.playGen.Load(), track, context.Background(), errors.New("open audio stream: unexpected status code: 403"), false)
	waitDiscard()

	if mw.unplayableStore.Count() != 0 {
		t.Errorf("expected HTTP 403 not to be recorded as unplayable, got count=%d", mw.unplayableStore.Count())
	}
	if !mw.queueMgr.HasBackupTrack(track.ID) {
		t.Errorf("expected track to remain in backup playlist after HTTP 403")
	}

	// 2. Any mid-stream interruption (even non-transient error) must NOT mark unplayable or remove from backup playlist.
	mw.queueMgr.SetCurrentTrack(track)
	mw.handleTrackFailure(mw.playGen.Load(), track, context.Background(), errors.New("unsupported audio container header: 68747470733a2f2f"), true)
	waitDiscard()

	if mw.unplayableStore.Count() != 0 {
		t.Errorf("expected midStream failure not to be recorded as unplayable, got count=%d", mw.unplayableStore.Count())
	}
	if !mw.queueMgr.HasBackupTrack(track.ID) {
		t.Errorf("expected track to remain in backup playlist after mid-stream interruption")
	}
}

type multiPlaylistMockResolver struct {
	*media.MockResolver
	playlists map[string][]*media.Track
}

func (m *multiPlaylistMockResolver) FetchPlaylist(_ context.Context, playlistURL string) ([]*media.Track, error) {
	if list, ok := m.playlists[playlistURL]; ok {
		out := make([]*media.Track, 0, len(list))
		for _, t := range list {
			cp := *t
			out = append(out, &cp)
		}
		return out, nil
	}
	return nil, errors.New("playlist not found")
}

func TestSaveTrackToBackup_DiscoveredByAndMultiplePlaylists(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.ShuffleBackup = false
	res := &multiPlaylistMockResolver{
		MockResolver: media.NewMockResolver(),
		playlists: map[string][]*media.Track{
			"https://youtube.com/playlist?list=PL1": {
				{ID: "pl1_a", Title: "Playlist One Song", Artist: "Artist 1", Duration: 120 * time.Second},
			},
			"https://youtube.com/playlist?list=PL2": {
				{ID: "pl2_a", Title: "Playlist Two Song", Artist: "Artist 2", Duration: 150 * time.Second},
			},
		},
	}

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp: %v", err)
	}
	defer mw.Close()

	// 1. Viewer @alice requests a track not in the backlog; streamer saves it to backup.
	viewerReq := &media.Track{
		ID:        "vid_alice",
		Title:     "Cool Viewer Track",
		Artist:    "Synth Artist",
		Duration:  180 * time.Second,
		Requester: "alice",
		IsBackup:  false,
	}
	if err := mw.SaveTrackToBackup(viewerReq); err != nil {
		t.Fatalf("SaveTrackToBackup failed: %v", err)
	}

	// 2. Another viewer @bob requests the same song; saving again must NOT overwrite DiscoveredBy.
	viewerReqBob := &media.Track{
		ID:        "vid_alice",
		Title:     "Cool Viewer Track",
		Artist:    "Synth Artist",
		Duration:  180 * time.Second,
		Requester: "bob",
		IsBackup:  false,
	}
	if err := mw.SaveTrackToBackup(viewerReqBob); err != nil {
		t.Fatalf("second SaveTrackToBackup failed: %v", err)
	}

	// 3. Import playlist 1, then import playlist 2 — both must merge into the backlog DB without replacing.
	importAndWait := func(plURL string) int {
		t.Helper()
		doneCh := make(chan int, 1)
		mw.ImportBackupPlaylist(plURL, func(_ int, total int, err error) {
			if err != nil {
				t.Errorf("ImportBackupPlaylist(%q) error: %v", plURL, err)
			}
			doneCh <- total
		})
		select {
		case c := <-doneCh:
			return c
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for ImportBackupPlaylist(%q)", plURL)
			return 0
		}
	}

	if c := importAndWait("https://youtube.com/playlist?list=PL1"); c != 2 {
		t.Fatalf("expected 2 tracks after importing PL1 (vid_alice + pl1_a), got %d", c)
	}
	if c := importAndWait("https://youtube.com/playlist?list=PL2"); c != 3 {
		t.Fatalf("expected 3 tracks after importing PL2 (vid_alice + pl1_a + pl2_a), got %d", c)
	}

	// 4. Verify DiscoveredBy persisted in SQLite and displays in transport UI when playing from backup.
	dbTracks, err := mw.playlistDB.LoadActiveBackupTracks()
	if err != nil {
		t.Fatalf("LoadActiveBackupTracks failed: %v", err)
	}
	var aliceBackup *media.Track
	for _, tr := range dbTracks {
		if tr.ID == "vid_alice" {
			aliceBackup = tr
		}
	}
	if aliceBackup == nil {
		t.Fatalf("expected vid_alice in playlistDB")
	}
	if aliceBackup.DiscoveredBy != "alice" {
		t.Errorf("expected DiscoveredBy 'alice', got %q", aliceBackup.DiscoveredBy)
	}

	mw.queueMgr.SetCurrentTrack(aliceBackup)
	mw.updateTransportUI()
	if !strings.Contains(mw.nowSubLbl.Text, "Discovered by @alice") {
		t.Errorf("expected transport subtitle to contain 'Discovered by @alice', got %q", mw.nowSubLbl.Text)
	}
}

func TestInitBackupPlaylistDoesNotFetchOnStartupAndImportPreservesOrder(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	// Seed SQLite DB with 10 tracks before startup
	db, err := media.OpenPlaylistDB()
	if err != nil {
		t.Fatalf("OpenPlaylistDB: %v", err)
	}
	existing := make([]*media.Track, 0, 10)
	for i := range 10 {
		tr := &media.Track{
			ID:       fmt.Sprintf("track_%02d", i),
			Title:    fmt.Sprintf("Track %02d", i),
			Artist:   "Artist",
			Duration: 120 * time.Second,
		}
		if err := db.AddTrack(tr); err != nil {
			t.Fatalf("AddTrack: %v", err)
		}
		existing = append(existing, tr)
	}
	_ = db.Close()

	remoteTracks := append([]*media.Track(nil), existing...)
	remoteTracks = append(remoteTracks, &media.Track{
		ID:       "track_new",
		Title:    "Brand New Track",
		Artist:   "New Artist",
		Duration: 150 * time.Second,
	})

	plURL := "https://youtube.com/playlist?list=PLSYNC"
	res := &delayedPlaylistResolver{
		MockResolver: media.NewMockResolver(),
		tracks:       remoteTracks,
		delay:        20 * time.Millisecond,
	}

	cfg := config.DefaultConfig()
	cfg.ShuffleBackup = true

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp: %v", err)
	}
	defer mw.Close()

	// Wait briefly and assert zero playlist fetches happen automatically on startup
	time.Sleep(60 * time.Millisecond)
	if got := res.fetches.Load(); got != 0 {
		t.Fatalf("expected 0 automatic FetchPlaylist calls on startup, got %d", got)
	}

	// Capture initial shuffled order immediately after synchronous load
	initialSnap := mw.queueMgr.Snapshot()
	if len(initialSnap.BackupQueue) != 10 {
		t.Fatalf("expected 10 initial backup tracks, got %d", len(initialSnap.BackupQueue))
	}
	initialOrder := make([]string, len(initialSnap.BackupQueue))
	for i, tr := range initialSnap.BackupQueue {
		initialOrder[i] = tr.ID
	}

	type importRes struct {
		added int
		total int
		err   error
	}
	doneCh := make(chan importRes, 1)
	mw.ImportBackupPlaylist(plURL, func(added int, total int, importErr error) {
		doneCh <- importRes{added: added, total: total, err: importErr}
	})

	select {
	case out := <-doneCh:
		if out.err != nil {
			t.Fatalf("ImportBackupPlaylist failed: %v", out.err)
		}
		if out.added != 1 || out.total != 11 {
			t.Fatalf("expected added=1 total=11, got added=%d total=%d", out.added, out.total)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for ImportBackupPlaylist")
	}

	afterSnap := mw.queueMgr.Snapshot()
	if len(afterSnap.BackupQueue) != 11 {
		t.Fatalf("expected 11 backup tracks after import, got %d", len(afterSnap.BackupQueue))
	}

	// Verify the first 10 tracks kept their exact initial shuffled order (no second shuffle!)
	for i := range 10 {
		if afterSnap.BackupQueue[i].ID != initialOrder[i] {
			t.Fatalf("backup track order changed at index %d: before=%q after=%q (playlist was re-shuffled!)",
				i, initialOrder[i], afterSnap.BackupQueue[i].ID)
		}
	}
	if afterSnap.BackupQueue[10].ID != "track_new" {
		t.Errorf("expected newly imported track at index 10, got %q", afterSnap.BackupQueue[10].ID)
	}
}

type delayedPlaylistResolver struct {
	*media.MockResolver
	tracks  []*media.Track
	delay   time.Duration
	fetches atomic.Int32
}

func (d *delayedPlaylistResolver) FetchPlaylist(_ context.Context, _ string) ([]*media.Track, error) {
	d.fetches.Add(1)
	time.Sleep(d.delay)
	out := make([]*media.Track, 0, len(d.tracks))
	for _, tr := range d.tracks {
		cp := *tr
		out = append(out, &cp)
	}
	return out, nil
}

func TestFilterBackupTracks_TypeAhead(t *testing.T) {
	tracks := []*media.Track{
		{ID: "1", Title: "Ava of Death", Artist: "Eleine - Topic", DiscoveredBy: "dark_3rd_dimension"},
		{ID: "2", Title: "Beggin'", Artist: "Måneskin - Topic", DiscoveredBy: "karenchaudesigns"},
		{ID: "3", Title: "The HU - Yuve Yuve Yu", Artist: "The HU", DiscoveredBy: "dark_3rd_dimension"},
		{ID: "4", Title: "No One Lives Forever", Artist: "Oingo Boingo"},
	}

	// Empty query returns all tracks starting from startIdx=2 in circular order
	all := filterBackupTracks(tracks, 2, "")
	if len(all) != 4 || all[0].ID != "3" || all[3].ID != "2" {
		t.Fatalf("unexpected unfiltered order: %+v", all)
	}

	// Multi-term title + artist match
	hu := filterBackupTracks(tracks, 0, "hu yuve")
	if len(hu) != 1 || hu[0].ID != "3" {
		t.Errorf("expected track 3 for 'hu yuve', got %+v", hu)
	}

	// Discoverer search with leading @
	disc := filterBackupTracks(tracks, 0, "@dark_3rd")
	if len(disc) != 2 || disc[0].ID != "1" || disc[1].ID != "3" {
		t.Errorf("expected tracks 1 and 3 for '@dark_3rd', got %+v", disc)
	}

	// Non-matching query
	none := filterBackupTracks(tracks, 0, "nonexistent")
	if len(none) != 0 {
		t.Errorf("expected 0 matches, got %d", len(none))
	}
}

func TestImportBackupPlaylist_ErrorLeavesBacklogIntact(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	res := &multiPlaylistMockResolver{
		MockResolver: media.NewMockResolver(),
		playlists:    map[string][]*media.Track{},
	}

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, res)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp: %v", err)
	}
	defer mw.Close()

	failURL := "https://music.youtube.com/playlist?list=RDTMAK5uy_fail"
	doneCh := make(chan error, 1)
	mw.ImportBackupPlaylist(failURL, func(_ int, _ int, fetchErr error) {
		doneCh <- fetchErr
	})

	select {
	case fetchErr := <-doneCh:
		if fetchErr == nil {
			t.Fatalf("expected ImportBackupPlaylist to fail for unknown playlist")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for ImportBackupPlaylist failure")
	}

	if got := mw.queueMgr.Snapshot().TotalBackupCount; got != 0 {
		t.Errorf("expected 0 backup tracks after failed import, got %d", got)
	}
}

func TestMainWindowStopAfterCurrent(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Autoplay = true
	cfg.RequestsCutIn = true

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, &blockingMockResolver{MockResolver: media.NewMockResolver()})
	if err != nil {
		t.Fatalf("NewMainWindowWithApp: %v", err)
	}
	defer mw.Close()

	tr1 := &media.Track{ID: "sa-1", Title: "Current Song", Artist: "Artist 1", Duration: 3 * time.Minute, IsBackup: true, Requester: "Backup Playlist"}
	tr2 := &media.Track{ID: "sa-2", Title: "Queued Song", Artist: "Artist 2", Duration: 3 * time.Minute, Requester: "viewer1"}
	mw.queueMgr.SetCurrentTrack(tr1)
	mw.queueMgr.AddStreamerRequest(tr2)

	// Toggle via ws.Controller
	mw.SetStopAfterCurrent(nil, true)
	if !mw.stopAfterCurrent.Load() || !mw.SnapshotState().StopAfterCurrent {
		t.Fatalf("expected StopAfterCurrent to be true after toggle")
	}
	if mw.stopAfterBtn == nil || mw.stopAfterBtn.Text != "Stopping After" {
		t.Fatalf("expected stopAfterBtn text 'Stopping After', got %v", mw.stopAfterBtn)
	}
	if !strings.Contains(mw.nowSubLbl.Text, "Stopping after this song") {
		t.Fatalf("expected subtitle to indicate stopping after this song, got %q", mw.nowSubLbl.Text)
	}

	// While armed, RequestsCutIn chat !sr should NOT interrupt current track
	mw.simulator.Send("viewer2", "subscriber", "!sr rick")
	if curr := mw.queueMgr.CurrentTrack(); curr == nil || curr.ID != "sa-1" {
		t.Fatalf("expected current track to remain sa-1 while armed, got %+v", curr)
	}

	// Simulate natural track completion for current generation -> stops instead of playing next
	gen := mw.playGen.Load()
	fyne.DoAndWait(func() {
		mw.onTrackFinished(gen, tr1)
	})

	if mw.stopAfterCurrent.Load() {
		t.Fatalf("expected stopAfterCurrent to disarm after track finish")
	}
	if curr := mw.queueMgr.CurrentTrack(); curr != nil {
		t.Fatalf("expected CurrentTrack to be nil after stopping, got %+v", curr)
	}
	snap := mw.queueMgr.Snapshot()
	if len(snap.History) == 0 || snap.History[0].ID != "sa-1" {
		t.Fatalf("expected sa-1 to move to history, got %+v", snap.History)
	}
	if snap.TotalRequestCount != 2 {
		t.Fatalf("expected queued tracks to remain untouched (2), got %d", snap.TotalRequestCount)
	}
	if mw.stopAfterBtn.Text != "After Song" {
		t.Fatalf("expected stopAfterBtn text reset to 'After Song', got %q", mw.stopAfterBtn.Text)
	}

	// Explicit enable then manual stopPlaybackInternal disarms
	en := true
	mw.SetStopAfterCurrent(&en, false)
	if !mw.stopAfterCurrent.Load() {
		t.Fatalf("expected StopAfterCurrent true after explicit enable")
	}
	fyne.DoAndWait(func() {
		mw.stopPlaybackInternal()
	})
	if mw.stopAfterCurrent.Load() {
		t.Fatalf("expected stopPlaybackInternal to clear stopAfterCurrent")
	}
}

func TestMainWindowResumeAndSessionState(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Autoplay = true
	cfg.RequestsCutIn = true

	mw, err := NewMainWindowWithApp(test.NewApp(), cfg, &blockingMockResolver{MockResolver: media.NewMockResolver()})
	if err != nil {
		t.Fatalf("NewMainWindowWithApp: %v", err)
	}
	defer mw.Close()

	// 1. Resuming a cued backup track with Stop After armed must NOT cut in to a queued request.
	backup := &media.Track{ID: "mw-bkp-1", Title: "Backup Track", Artist: "Bkp", Duration: 2 * time.Minute, IsBackup: true, Requester: "Backup Playlist"}
	req := &media.Track{ID: "mw-req-1", Title: "Viewer Track", Artist: "Viewer", Duration: 2 * time.Minute, Requester: "viewer1"}
	mw.queueMgr.SetCurrentTrack(backup)
	mw.cuedPaused.Store(true)
	mw.queueMgr.AddStreamerRequest(req)
	en := true
	mw.SetStopAfterCurrent(&en, false)

	fyne.DoAndWait(func() {
		mw.resumeOrPlay()
	})
	if curr := mw.queueMgr.CurrentTrack(); curr == nil || curr.ID != "mw-bkp-1" {
		t.Fatalf("expected cued backup track mw-bkp-1 to remain active on resume, got %+v", curr)
	}
	if !mw.isPlaying() || !mw.SnapshotState().Playing {
		t.Fatalf("expected continuous playMode session state to report Playing during stream setup")
	}

	// 2. Skipping past the last track clears both playMode and stopAfterCurrent when queue becomes empty.
	mw.queueMgr.ClearRequests()
	fyne.DoAndWait(func() {
		mw.skipCurrent()
	})
	if mw.stopAfterCurrent.Load() {
		t.Fatalf("expected stopAfterCurrent to clear when queue becomes empty")
	}
	if mw.isPlaying() || mw.playMode.Load() {
		t.Fatalf("expected playMode to clear when queue becomes empty")
	}
}
