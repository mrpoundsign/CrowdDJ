package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/mrpoundsign/CrowdDJ/assets"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
	"github.com/mrpoundsign/CrowdDJ/internal/ws"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
)

// MainWindow coordinates the full CrowdDJ desktop application UI.
type MainWindow struct {
	App    fyne.App
	Window fyne.Window

	cfg          *config.Config
	queueMgr     *queue.Manager
	voteSkip     *queue.VoteSkip
	player       *audio.StreamPlayer
	resolver     media.Resolver
	processor    *platform.CommandProcessor
	twitchClient *platform.TwitchClient
	simulator    *platform.Simulator
	wsServer     *ws.Server
	playlistDB   *media.PlaylistDB

	// Header
	statusBadge   *widget.Label
	acceptReqBtn  *widget.Button

	// Transport Bar (Bottom)
	nowTitleLbl   *widget.Label
	nowSubLbl     *widget.Label
	progressSlide *widget.Slider
	timeLbl       *widget.Label
	playPauseBtn  *TooltipButton
	skipBtn       *TooltipButton
	stopBtn       *TooltipButton
	stopAfterBtn  *TooltipButton
	saveBackupBtn *TooltipButton
	volumeSlide   *widget.Slider
	muteBtn       *TooltipButton
	lastVol       float32

	// Tabs
	mainTabs        *container.AppTabs
	playerView      *PlayerTabView
	settingsView    *SettingsTabView
	connectionsView *ConnectionsTabView
	simulatorView   *SimulatorTabView
	overlaysView    *OverlaysTabView

	curCancel         context.CancelFunc
	playGen           atomic.Uint64
	tickerDone        chan struct{}
	consecutiveErrors atomic.Int32
	transportMu       sync.Mutex
	cfgMu             sync.RWMutex
	unplayableStore   *media.UnplayableStore
	cuedPaused        atomic.Bool
	stopAfterCurrent  atomic.Bool
	playMode          atomic.Bool
}

// NewMainWindow creates and initializes the CrowdDJ main window.
func NewMainWindow(cfg *config.Config, res media.Resolver) (*MainWindow, error) {
	a := app.NewWithID(config.AppID)
	if assets.AppIcon != nil {
		a.SetIcon(assets.AppIcon)
	}
	a.Settings().SetTheme(&CrowdDJTheme{})
	return NewMainWindowWithApp(a, cfg, res)
}

// NewMainWindowWithApp creates a MainWindow using an existing Fyne application instance.
func NewMainWindowWithApp(a fyne.App, cfg *config.Config, res media.Resolver) (*MainWindow, error) {
	w := a.NewWindow("CrowdDJ — Stream Song Request")
	w.Resize(fyne.NewSize(1000, 720))
	if assets.AppIcon != nil {
		a.SetIcon(assets.AppIcon)
		w.SetIcon(assets.AppIcon)
	}

	p, err := audio.NewStreamPlayer(cfg.AudioDeviceID)
	if err != nil {
		log.Printf("Warning: hardware audio device init failed (%v), falling back to default", err)
		p, _ = audio.NewStreamPlayer("")
	}
	p.SetVolume(cfg.Volume)

	qm := queue.NewManager(cfg)
	vs := queue.NewVoteSkip()
	proc := platform.NewCommandProcessor(cfg, qm, vs, res)

	playlistDB, dbErr := media.OpenPlaylistDB()
	if dbErr != nil {
		log.Printf("Warning: failed to open playlist database: %v", dbErr)
	}

	mw := &MainWindow{
		App:             a,
		Window:          w,
		cfg:             cfg,
		queueMgr:        qm,
		voteSkip:        vs,
		player:          p,
		resolver:        res,
		processor:       proc,
		playlistDB:      playlistDB,
		lastVol:         cfg.Volume,
		tickerDone:      make(chan struct{}),
		unplayableStore: media.NewUnplayableStore(),
	}
	mw.wsServer = ws.NewServer(cfg, mw)

	// Action dispatcher for Twitch and Simulator
	onAction := func(res platform.CommandResult) {
		fyne.Do(func() {
			switch res.Action {
			case platform.ActionPlay:
				if !mw.isPaused() && (!mw.stopAfterCurrent.Load() || mw.queueMgr.CurrentTrack() == nil) {
					mw.playNext(true)
				} else {
					mw.refreshViews()
				}
			case platform.ActionAdd:
				mw.refreshViews()
			case platform.ActionSkip:
				mw.skipCurrent()
			case platform.ActionPause:
				mw.pausePlaybackInternal()
			case platform.ActionResume:
				mw.resumeOrPlay()
			case platform.ActionStopAfterCurrent:
				target := !mw.stopAfterCurrent.Load()
				if res.StopAfterCurrent != nil {
					target = *res.StopAfterCurrent
				}
				mw.setStopAfterCurrent(target)
			case platform.ActionVolume:
				mw.player.SetVolume(res.VolumeTarget)
				mw.volumeSlide.SetValue(float64(res.VolumeTarget * 100))
				mw.refreshViews()
			default:
				mw.refreshViews()
			}
			if mw.wsServer != nil {
				mw.wsServer.BroadcastState()
			}
		})
	}

	mw.twitchClient = platform.NewTwitchClient(cfg, proc, onAction)
	mw.simulator = platform.NewSimulator(proc, onAction)

	// 1. Build UI before auto-loading backup playlist so all controls and views are non-nil
	mw.buildUI()

	// 2. Auto-load backup playlist if configured
	mw.initBackupPlaylist()

	// 2. Auto-start local control & OBS overlay server if either is enabled
	if (mw.cfg.WebServer.Enabled || mw.cfg.WebServer.NowPlayingEnabled) && !mw.wsServer.IsRunning() {
		if err := mw.wsServer.Start(); err != nil {
			log.Printf("Warning: failed to start local web server: %v", err)
		}
	}

	// 3. Auto-connect Twitch if authorized or channel configured
	if !testing.Testing() {
		go func() {
			channel := mw.cfg.Twitch.Channel
			if channel == "" {
				_, login, _ := mw.twitchClient.OAuth().StoredUser()
				if login == "" && mw.cfg.Twitch.BotUser != "" {
					login = mw.cfg.Twitch.BotUser
				}
				if login != "" {
					channel = login
					mw.cfg.Twitch.Channel = login
					_ = mw.cfg.Save()
				}
			}
			if channel != "" {
				_ = mw.twitchClient.Connect(context.Background(), channel)
			}
		}()
	}

	// 4. Background update check
	if mw.cfg.Update.CheckOnStartup {
		go func() {
			if testing.Testing() {
				return
			}
			time.Sleep(3 * time.Second)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			checker := NewCrowdDJUpdater()
			rel, isNewer, err := checker.CheckLatest(ctx, AppVersion)
			if err == nil && isNewer && rel != nil {
				if rel.Version != mw.cfg.Update.SkippedVersion {
					fyne.Do(func() {
						ShowCrowdDJUpdateDialog(mw.Window, mw.cfg, rel)
					})
				}
			}
		}()
	}

	return mw, nil
}

func (mw *MainWindow) buildUI() {
	// 1. Header Bar
	mw.statusBadge = widget.NewLabelWithStyle("🟢 Accepting Requests", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	mw.acceptReqBtn = widget.NewButtonWithIcon("Toggle Requests", theme.MediaRecordIcon(), func() {
		mw.cfg.AcceptingRequests = !mw.cfg.AcceptingRequests
		_ = mw.cfg.Save()
		mw.updateHeader()
		if mw.settingsView != nil {
			mw.settingsView.Refresh()
		}
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	})
	mw.updateHeader()

	headerBar := container.NewBorder(nil, nil, mw.statusBadge, mw.acceptReqBtn, widget.NewLabelWithStyle("CrowdDJ", fyne.TextAlignCenter, fyne.TextStyle{Bold: true}))

	// 2. Transport Controls (Bottom)
	mw.nowTitleLbl = widget.NewLabelWithStyle("No track playing", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	mw.nowSubLbl = widget.NewLabel("Queue is empty")

	mw.progressSlide = widget.NewSlider(0, 100)
	mw.progressSlide.Step = 0.1
	mw.timeLbl = widget.NewLabel("00:00 / 00:00")

	mw.playPauseBtn = NewTooltipIconButton(theme.MediaPlayIcon(), "Play", func() {
		mw.togglePlayPause()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	})

	mw.skipBtn = NewTooltipIconButton(theme.MediaFastForwardIcon(), "Skip current track", func() {
		mw.skipCurrent()
	})

	mw.stopBtn = NewTooltipIconButton(theme.MediaStopIcon(), "Stop playback", func() {
		mw.stopPlaybackInternal()
	})

	mw.stopAfterBtn = NewTooltipButtonWithIcon("After Song", theme.MediaStopIcon(), "Stop playing after this song ends", func() {
		mw.setStopAfterCurrent(!mw.stopAfterCurrent.Load())
	})

	mw.saveBackupBtn = NewTooltipIconButton(theme.DocumentSaveIcon(), "Save current track to Backup Playlist", func() {
		if curr := mw.queueMgr.CurrentTrack(); curr != nil {
			if err := mw.SaveTrackToBackup(curr); err != nil {
				if mw.playerView != nil && mw.playerView.addStatusLbl != nil {
					mw.playerView.addStatusLbl.SetText(fmt.Sprintf("Failed to save track to backup: %v", err))
				}
			} else {
				if mw.playerView != nil && mw.playerView.addStatusLbl != nil {
					mw.playerView.addStatusLbl.SetText(fmt.Sprintf("✓ Saved %q to Backup Playlist.", curr.Title))
				}
			}
		}
	})

	mw.volumeSlide = widget.NewSlider(0, 100)
	mw.volumeSlide.SetValue(float64(mw.cfg.Volume * 100))
	mw.volumeSlide.OnChanged = func(v float64) {
		vol := float32(v / 100.0)
		mw.cfg.Volume = vol
		mw.player.SetVolume(vol)
		_ = mw.cfg.Save()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	}

	mw.muteBtn = NewTooltipIconButton(theme.VolumeUpIcon(), "Mute", func() {
		if mw.player.Volume() > 0 {
			mw.lastVol = mw.player.Volume()
			mw.player.SetVolume(0)
			mw.volumeSlide.SetValue(0)
			mw.muteBtn.SetIcon(theme.VolumeMuteIcon())
			mw.muteBtn.SetTooltip("Unmute")
		} else {
			if mw.lastVol <= 0 {
				mw.lastVol = 0.8
			}
			mw.player.SetVolume(mw.lastVol)
			mw.volumeSlide.SetValue(float64(mw.lastVol * 100))
			mw.muteBtn.SetIcon(theme.VolumeUpIcon())
			mw.muteBtn.SetTooltip("Mute")
		}
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	})

	transportControls := container.NewHBox(mw.playPauseBtn, mw.skipBtn, mw.stopBtn, mw.stopAfterBtn, mw.saveBackupBtn)
	volBox := container.NewBorder(nil, nil, mw.muteBtn, nil, container.NewHBox(widget.NewLabel("Vol:"), mw.volumeSlide))
	scrubRow := container.NewBorder(nil, nil, nil, mw.timeLbl, mw.progressSlide)

	leftMeta := container.NewVBox(mw.nowTitleLbl, mw.nowSubLbl)
	transportBar := container.NewVBox(
		widget.NewSeparator(),
		scrubRow,
		container.NewBorder(nil, nil, leftMeta, volBox, container.NewCenter(transportControls)),
	)
	transportPanel := container.NewStack(canvas.NewRectangle(theme.Color(theme.ColorNameBackground)), transportBar)

	// 3. Tab Views
	mw.playerView = NewPlayerTabView(mw.Window, mw.cfg, mw.queueMgr, mw.player, mw.resolver, func() {
		mw.playNext(false)
	})
	mw.playerView.SetUnplayableStore(mw.unplayableStore)
	mw.playerView.SetIsPausedFunc(mw.isPaused)
	mw.playerView.SetOnPlayTrack(func(t *media.Track) {
		if t != nil {
			mw.startStreamingTrack(t)
		} else {
			mw.playNext(false)
		}
	})
	mw.playerView.SetOnSaveToBackup(mw.SaveTrackToBackup)
	mw.playerView.SetOnRemoveBackupTrack(mw.RemoveTrackFromBackup)
	mw.playerView.SetOnBlacklistChanged(func() {
		if mw.settingsView != nil {
			mw.settingsView.Refresh()
		}
	})

	mw.settingsView = NewSettingsTabView(mw.Window, mw.cfg, mw.queueMgr, mw.player, mw.resolver, func() {
		mw.updateHeader()
		mw.playerView.Refresh()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	})
	mw.settingsView.SetOnImportBackup(mw.ImportBackupPlaylist)
	mw.settingsView.SetOnClearBackup(mw.ClearBackupPlaylist)
	mw.connectionsView = NewConnectionsTabView(mw.Window, mw.cfg, mw.player, mw.twitchClient, func() {
		mw.updateHeader()
	})
	mw.simulatorView = NewSimulatorTabView(mw.simulator, func() {
		mw.playerView.Refresh()
		mw.updateTransportUI()
	})
	mw.overlaysView = NewOverlaysTabView(mw.Window, mw.cfg, mw.wsServer, func() {
		mw.updateHeader()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	})

	mw.mainTabs = container.NewAppTabs(
		container.NewTabItemWithIcon("Player", theme.MediaMusicIcon(), mw.playerView.Build()),
		container.NewTabItemWithIcon("Settings", theme.SettingsIcon(), mw.settingsView.Build()),
		container.NewTabItemWithIcon("Connections", theme.AccountIcon(), mw.connectionsView.Build()),
		container.NewTabItemWithIcon("Chat Simulator", theme.ComputerIcon(), mw.simulatorView.Build()),
		container.NewTabItemWithIcon("OBS & Stream Deck", theme.VisibilityIcon(), mw.overlaysView.Build()),
	)

	rootContent := container.NewBorder(headerBar, transportPanel, nil, nil, mw.mainTabs)
	tooltipLayer := RegisterTooltipLayer(mw.Window.Canvas())
	mw.Window.SetContent(container.NewStack(rootContent, tooltipLayer))
}

func (mw *MainWindow) updateHeader() {
	if mw.cfg.AcceptingRequests {
		mw.statusBadge.SetText("🟢 Accepting Requests")
		mw.acceptReqBtn.SetText("Close Requests")
	} else {
		mw.statusBadge.SetText("🔴 Requests Closed")
		mw.acceptReqBtn.SetText("Accept Requests")
	}
}

func (mw *MainWindow) isPaused() bool {
	return mw.cuedPaused.Load() || (mw.player != nil && mw.player.IsPaused())
}

func (mw *MainWindow) isPlaying() bool {
	if mw.isPaused() {
		return false
	}
	return mw.playMode.Load() || (mw.player != nil && mw.player.IsPlaying())
}

func (mw *MainWindow) cueInitialTrackPaused() {
	if mw.player.IsPlaying() || mw.queueMgr.CurrentTrack() != nil {
		return
	}
	next, _ := mw.queueMgr.NextTrack()
	if next == nil {
		return
	}
	mw.queueMgr.SetCurrentTrack(next)
	mw.voteSkip.Reset(next.ID)
	mw.cuedPaused.Store(true)
}

func (mw *MainWindow) applyBackupTracks(rawTracks []*media.Track, saveCache bool) int {
	playable, bad := media.PartitionPlaylistTracks(rawTracks)
	if len(bad) > 0 && mw.unplayableStore != nil {
		mw.unplayableStore.RecordBatch(bad)
	}
	if saveCache {
		_ = media.SaveBackupPlaylistCache(playable)
	}
	mw.queueMgr.SetBackupPlaylist(playable, mw.cfg.ShuffleBackup)
	if !mw.player.IsPlaying() {
		curr := mw.queueMgr.CurrentTrack()
		if curr == nil {
			mw.cueInitialTrackPaused()
		} else if mw.cuedPaused.Load() && curr.IsBackup {
			if mw.cfg.IsVideoBlacklisted(curr.ID, curr.WebpageURL) || !mw.queueMgr.HasBackupTrack(curr.ID) {
				mw.queueMgr.DiscardCurrentTrack()
				mw.cuedPaused.Store(false)
				mw.cueInitialTrackPaused()
			}
		}
	}
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
	return len(playable)
}

func (mw *MainWindow) initBackupPlaylist() {
	if mw.playlistDB != nil {
		dbTracks, err := mw.playlistDB.LoadActiveBackupTracks()
		if err == nil && len(dbTracks) > 0 {
			mw.applyBackupTracks(dbTracks, false)
			return
		}
	}
	cached, err := media.LoadBackupPlaylistCache()
	if err == nil && len(cached) > 0 {
		mw.applyBackupTracks(cached, false)
	}
}

// mergeBackupTrackSlices appends tracks from incoming that do not already exist in existing.
func mergeBackupTrackSlices(existing, incoming []*media.Track) []*media.Track {
	seen := make(map[string]struct{}, len(existing))
	out := make([]*media.Track, 0, len(existing)+len(incoming))
	for _, t := range existing {
		if t == nil {
			continue
		}
		if t.ID != "" {
			seen[t.ID] = struct{}{}
		}
		if t.WebpageURL != "" {
			seen[t.WebpageURL] = struct{}{}
		}
		out = append(out, t)
	}
	for _, t := range incoming {
		if t == nil {
			continue
		}
		if t.ID != "" {
			if _, ok := seen[t.ID]; ok {
				continue
			}
			seen[t.ID] = struct{}{}
		}
		if t.WebpageURL != "" {
			if _, ok := seen[t.WebpageURL]; ok {
				continue
			}
			seen[t.WebpageURL] = struct{}{}
		}
		out = append(out, t)
	}
	return out
}

// ImportBackupPlaylist performs a one-time import of tracks from rawURL into the persistent
// backup playlist DB without storing the URL or re-fetching on startup.
func (mw *MainWindow) ImportBackupPlaylist(rawURL string, onDone func(added int, total int, err error)) {
	plURL := strings.TrimSpace(rawURL)
	if plURL == "" {
		if onDone != nil {
			onDone(0, 0, errors.New("enter a YouTube or YouTube Music playlist URL to import"))
		}
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		tracks, fetchErr := mw.resolver.FetchPlaylist(ctx, plURL)
		cancel()

		fyne.Do(func() {
			if fetchErr != nil {
				if onDone != nil {
					onDone(0, 0, fetchErr)
				}
				return
			}
			playable, bad := media.PartitionPlaylistTracks(tracks)
			if len(bad) > 0 && mw.unplayableStore != nil {
				mw.unplayableStore.RecordBatch(bad)
			}

			hadExisting := mw.queueMgr.Snapshot().TotalBackupCount > 0
			var added int
			var active []*media.Track

			if mw.playlistDB != nil {
				var dbErr error
				added, _, dbErr = mw.playlistDB.ImportTracks(playable, false)
				if dbErr == nil {
					if dbActive, err := mw.playlistDB.LoadActiveBackupTracks(); err == nil {
						active = dbActive
					}
				}
				if active == nil {
					active = playable
				}
			} else {
				existing := mw.queueMgr.Snapshot().BackupQueue
				active = mergeBackupTrackSlices(existing, playable)
				added = len(active) - len(existing)
			}

			if hadExisting {
				_ = media.SaveBackupPlaylistCache(active)
				appended := 0
				for _, t := range active {
					if t == nil || (mw.cfg != nil && mw.cfg.IsVideoBlacklisted(t.ID, t.WebpageURL)) {
						continue
					}
					if !mw.queueMgr.HasBackupTrack(t.ID) {
						cp := *t
						mw.queueMgr.AddBackupTrack(&cp)
						appended++
					}
				}
				if appended > 0 {
					mw.updateTransportUI()
					mw.refreshViews()
					if mw.wsServer != nil {
						mw.wsServer.BroadcastState()
					}
				}
				if onDone != nil {
					onDone(added, mw.queueMgr.Snapshot().TotalBackupCount, nil)
				}
				return
			}

			count := mw.applyBackupTracks(active, true)
			if onDone != nil {
				onDone(added, count, nil)
			}
		})
	}()
}

// ClearBackupPlaylist removes all tracks from the backup playlist DB, cache, and active queue.
func (mw *MainWindow) ClearBackupPlaylist() error {
	if mw.playlistDB != nil {
		if err := mw.playlistDB.ClearAll(); err != nil {
			return err
		}
	}
	_ = media.SaveBackupPlaylistCache(nil)
	mw.queueMgr.SetBackupPlaylist(nil, false)
	if curr := mw.queueMgr.CurrentTrack(); curr != nil && curr.IsBackup && mw.cuedPaused.Swap(false) {
		mw.queueMgr.DiscardCurrentTrack()
	}
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
	return nil
}

func (mw *MainWindow) resumeOrPlay() {
	switch {
	case mw.cuedPaused.Load():
		curr := mw.queueMgr.CurrentTrack()
		mw.cuedPaused.Store(false)
		if curr != nil && curr.IsBackup && mw.cfg.RequestsCutIn && !mw.stopAfterCurrent.Load() && mw.queueMgr.Snapshot().TotalRequestCount > 0 {
			mw.queueMgr.DiscardCurrentTrack()
			mw.playNext(true)
			return
		}
		if curr != nil {
			mw.startStreamingTrack(curr)
			return
		}
		mw.playNext(false)
	case mw.player.IsPaused():
		mw.playMode.Store(true)
		mw.player.Resume()
		mw.updateTransportUI()
		mw.refreshViews()
	case !mw.player.IsPlaying():
		mw.playNext(false)
	}
}

func (mw *MainWindow) pausePlaybackInternal() {
	mw.playMode.Store(false)
	if mw.player != nil && mw.player.IsPlaying() {
		mw.player.Pause()
	} else {
		mw.playGen.Add(1)
		if mw.curCancel != nil {
			mw.curCancel()
			mw.curCancel = nil
		}
		if mw.queueMgr.CurrentTrack() != nil {
			mw.cuedPaused.Store(true)
		}
	}
	mw.updateTransportUI()
	mw.refreshViews()
}

func (mw *MainWindow) togglePlayPause() {
	if mw.isPlaying() {
		mw.pausePlaybackInternal()
	} else {
		mw.resumeOrPlay()
	}
}

func (mw *MainWindow) setStopAfterCurrent(enabled bool) {
	mw.stopAfterCurrent.Store(enabled)
	mw.updateTransportUI()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

func (mw *MainWindow) stopPlaybackInternal() {
	mw.playMode.Store(false)
	mw.stopAfterCurrent.Store(false)
	mw.playGen.Add(1)
	if mw.curCancel != nil {
		mw.curCancel()
		mw.curCancel = nil
	}
	wasCued := mw.cuedPaused.Swap(false)
	mw.player.Stop()
	if wasCued {
		mw.queueMgr.DiscardCurrentTrack()
	} else {
		mw.queueMgr.SetCurrentTrack(nil)
	}
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

func (mw *MainWindow) updateTransportUI() {
	mw.transportMu.Lock()
	defer mw.transportMu.Unlock()

	curr := mw.queueMgr.CurrentTrack()
	if mw.saveBackupBtn != nil {
		if curr == nil || mw.queueMgr.HasBackupTrack(curr.ID) {
			mw.saveBackupBtn.Disable()
		} else {
			mw.saveBackupBtn.Enable()
		}
	}

	if mw.stopAfterBtn != nil {
		if mw.stopAfterCurrent.Load() {
			mw.stopAfterBtn.SetText("Stopping After")
			mw.stopAfterBtn.Importance = widget.WarningImportance
			mw.stopAfterBtn.SetTooltip("Armed: playback will stop when this song ends (click to cancel)")
		} else {
			mw.stopAfterBtn.SetText("After Song")
			mw.stopAfterBtn.Importance = widget.MediumImportance
			mw.stopAfterBtn.SetTooltip("Stop playing after this song ends")
		}
		mw.stopAfterBtn.Refresh()
	}

	if curr == nil {
		mw.nowTitleLbl.SetText("No track playing")
		mw.nowSubLbl.SetText("Queue is empty")
		mw.progressSlide.SetValue(0)
		mw.timeLbl.SetText("00:00 / 00:00")
		mw.playPauseBtn.SetIcon(theme.MediaPlayIcon())
		mw.playPauseBtn.SetTooltip("Play")
		return
	}

	mw.nowTitleLbl.SetText(curr.Title)
	var subText string
	if curr.IsBackup {
		if curr.DiscoveredBy != "" {
			subText = fmt.Sprintf("%s • Discovered by @%s", curr.Artist, strings.TrimPrefix(curr.DiscoveredBy, "@"))
		} else {
			subText = curr.Artist + " • Backup Playlist"
		}
	} else {
		requester := curr.Requester
		if requester == "" {
			requester = "Backup Playlist"
		}
		subText = fmt.Sprintf("%s • Requested by @%s", curr.Artist, strings.TrimPrefix(requester, "@"))
	}
	if mw.isPaused() {
		subText += " (Paused)"
	}
	if mw.stopAfterCurrent.Load() {
		subText += " • Stopping after this song"
	}
	mw.nowSubLbl.SetText(subText)

	if mw.isPlaying() {
		mw.playPauseBtn.SetIcon(theme.MediaPauseIcon())
		mw.playPauseBtn.SetTooltip("Pause")
	} else {
		mw.playPauseBtn.SetIcon(theme.MediaPlayIcon())
		mw.playPauseBtn.SetTooltip("Play")
	}

	elapsed := mw.player.Elapsed()
	total := curr.Duration
	if total > 0 {
		pct := float64(elapsed) / float64(total) * 100.0
		if pct > 100 {
			pct = 100
		}
		mw.progressSlide.SetValue(pct)
	}
	if elapsed > 3*time.Second {
		mw.consecutiveErrors.Store(0)
	}
	mw.timeLbl.SetText(fmt.Sprintf("%s / %s", media.FormatTime(elapsed), curr.DurationString()))
}

func (mw *MainWindow) playNext(forceInterrupt bool) {
	next, interrupt := mw.queueMgr.NextTrack()
	if next == nil {
		mw.playMode.Store(false)
		mw.stopAfterCurrent.Store(false)
		mw.cuedPaused.Store(false)
		if mw.curCancel != nil {
			mw.curCancel()
			mw.curCancel = nil
		}
		mw.player.Stop()
		mw.queueMgr.SetCurrentTrack(nil)
		mw.updateTransportUI()
		mw.refreshViews()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
		return
	}

	if !forceInterrupt && !interrupt && mw.player.IsPlaying() {
		return // Keep playing current track
	}

	mw.cuedPaused.Store(false)
	mw.startStreamingTrack(next)
}

func (mw *MainWindow) startStreamingTrack(next *media.Track) {
	if next == nil {
		return
	}
	mw.playMode.Store(true)
	mw.cuedPaused.Store(false)
	if mw.curCancel != nil {
		mw.curCancel()
		mw.curCancel = nil
	}
	mw.player.Stop()

	if mw.queueMgr.CurrentTrack() != next {
		mw.queueMgr.SetCurrentTrack(next)
	}
	mw.voteSkip.Reset(next.ID)
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}

	currentGen := mw.playGen.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	mw.curCancel = cancel

	go func(ctx context.Context, cancel context.CancelFunc, currentGen uint64) {
		// Delay between videos if configured
		if mw.cfg.DelayBetweenVideos > 0 {
			select {
			case <-time.After(time.Duration(mw.cfg.DelayBetweenVideos) * time.Second):
			case <-ctx.Done():
				return
			}
		}

		onFinish := func(streamErr error) {
			if streamErr != nil {
				played := mw.player.Elapsed()
				decoded := mw.player.DecodedDuration()
				log.Printf("Playback stream error for %s (%s) after %s played / %s decoded: %v",
					next.Title, next.ID, media.FormatTime(played), media.FormatTime(decoded), streamErr)
				midStream := played >= 2*time.Second || decoded >= 5*time.Second
				mw.handleTrackFailure(currentGen, next, ctx, streamErr, midStream)
				return
			}
			fyne.Do(func() {
				mw.onTrackFinished(currentGen, next)
			})
		}

		if next.StreamURL != "" {
			if mw.playGen.Load() != currentGen {
				cancel()
				return
			}
			if err := mw.player.PlayStream(ctx, next.StreamURL, onFinish); err != nil {
				log.Printf("PlayStream error: %v", err)
				mw.handleTrackFailure(currentGen, next, ctx, err, false)
			}
			return
		}

		streamReader, err := mw.resolver.OpenAudioStream(ctx, next.ID)
		if err != nil {
			log.Printf("Failed to open audio stream for %s (%s): %v", next.Title, next.ID, err)
			mw.handleTrackFailure(currentGen, next, ctx, err, false)
			return
		}

		if mw.playGen.Load() != currentGen {
			_ = streamReader.Close()
			cancel()
			return
		}

		if err := mw.player.PlayReader(ctx, streamReader, onFinish); err != nil {
			log.Printf("PlayReader error: %v", err)
			mw.handleTrackFailure(currentGen, next, ctx, err, false)
		}
	}(ctx, cancel, currentGen)
}

func isTransientStreamError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	transientPatterns := []string{
		"wsarecv",
		"connection was forcibly closed",
		"connection reset",
		"broken pipe",
		"i/o timeout",
		"unexpected eof",
		"context deadline exceeded",
		"client.timeout",
		"tls handshake timeout",
		"connection refused",
		"no such host",
		"network is unreachable",
		"http2:",
		"stream error:",
		"status code: 403",
		"http 403",
		"status code: 429",
		"http 429",
		"status code: 500",
		"status code: 502",
		"status code: 503",
		"status code: 504",
		"http 500",
		"http 502",
		"http 503",
		"http 504",
		"rate limit",
		"too many requests",
	}
	for _, pat := range transientPatterns {
		if strings.Contains(msg, pat) {
			return true
		}
	}
	return false
}

func (mw *MainWindow) onTrackFinished(currentGen uint64, _ *media.Track) {
	if mw.playGen.Load() != currentGen {
		return
	}
	mw.consecutiveErrors.Store(0)
	stoppedAfter := mw.stopAfterCurrent.Swap(false)
	if !stoppedAfter && mw.cfg.Autoplay {
		mw.playNext(false)
		return
	}
	mw.playMode.Store(false)
	mw.player.Stop()
	mw.queueMgr.SetCurrentTrack(nil)
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

func (mw *MainWindow) handleTrackFailure(currentGen uint64, track *media.Track, ctx context.Context, err error, midStream bool) {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return
	}
	fyne.Do(func() {
		if mw.playGen.Load() != currentGen {
			return
		}
		if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
			return
		}
		if !midStream && !isTransientStreamError(err) {
			if mw.unplayableStore != nil && track != nil {
				mw.unplayableStore.Record(track, media.FormatPlaybackErrorReason(err))
			}
			if track != nil && track.IsBackup && track.ID != "" {
				mw.queueMgr.RemoveBackupTrack(track.ID)
			}
		} else if midStream && track != nil {
			log.Printf("Track %s (%s) interrupted mid-stream (%v); keeping in backup playlist instead of marking unplayable", track.Title, track.ID, err)
		}
		mw.queueMgr.DiscardCurrentTrack()
		errs := mw.consecutiveErrors.Add(1)
		stoppedAfter := mw.stopAfterCurrent.Swap(false)
		if stoppedAfter || errs >= 5 || !mw.cfg.Autoplay {
			mw.playMode.Store(false)
			mw.player.Stop()
			mw.updateTransportUI()
			mw.refreshViews()
			if mw.wsServer != nil {
				mw.wsServer.BroadcastState()
			}
			return
		}
		mw.updateTransportUI()
		mw.refreshViews()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
		delay := 300 * time.Millisecond
		if testing.Testing() {
			delay = 10 * time.Millisecond
		}
		go func() {
			time.Sleep(delay)
			fyne.Do(func() {
				if mw.playGen.Load() == currentGen {
					mw.playNext(false)
				}
			})
		}()
	})
}

func (mw *MainWindow) skipCurrent() {
	mw.consecutiveErrors.Store(0)
	mw.playGen.Add(1)
	if mw.curCancel != nil {
		mw.curCancel()
		mw.curCancel = nil
	}
	if mw.cuedPaused.Swap(false) {
		mw.queueMgr.DiscardCurrentTrack()
	}
	mw.player.Stop()
	mw.playNext(true)
}

func (mw *MainWindow) refreshViews() {
	if mw.playerView != nil {
		mw.playerView.Refresh()
	}
	if mw.overlaysView != nil {
		mw.overlaysView.Refresh()
	}
}

func (mw *MainWindow) startTicker() {
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-mw.tickerDone:
				return
			case <-ticker.C:
				fyne.Do(func() {
					if mw.player.IsPlaying() {
						mw.updateTransportUI()
					}
				})
				if mw.wsServer != nil && mw.player.IsPlaying() {
					mw.wsServer.BroadcastState()
				}
			}
		}
	}()

	// Dedicated 25 fps real-time FFT spectrum broadcaster for connected WebSocket overlays.
	go func() {
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		wasPlaying := false
		for {
			select {
			case <-mw.tickerDone:
				return
			case <-ticker.C:
				if mw.wsServer == nil || mw.player == nil || mw.wsServer.WSClientCount() == 0 {
					wasPlaying = false
					continue
				}
				playing := mw.player.IsPlaying()
				if playing {
					mw.wsServer.BroadcastSpectrum(mw.player.SpectrumBands())
					wasPlaying = true
				} else if wasPlaying {
					// Send one zeroed frame so overlay bars settle cleanly on pause/stop.
					mw.wsServer.BroadcastSpectrum(make([]float32, audio.SpectrumBandCount))
					wasPlaying = false
				}
			}
		}
	}()
}

// Close shuts down background tickers and resources.
func (mw *MainWindow) Close() {
	select {
	case <-mw.tickerDone:
	default:
		close(mw.tickerDone)
	}
	if mw.wsServer != nil {
		_ = mw.wsServer.Stop()
	}
	if mw.player != nil {
		_ = mw.player.Close()
	}
	if mw.twitchClient != nil {
		mw.twitchClient.Disconnect()
	}
	if mw.playlistDB != nil {
		_ = mw.playlistDB.Close()
	}
}

// SaveTrackToBackup adds a track to the persistent SQLite backup playlist and active queue.
// If the track does not already exist in the backup playlist, the original viewer requester is
// preserved as DiscoveredBy so they receive credit whenever it plays from the backlog.
func (mw *MainWindow) SaveTrackToBackup(track *media.Track) error {
	if track == nil {
		return nil
	}
	if mw.queueMgr.HasBackupTrack(track.ID) {
		return nil
	}

	cp := *track
	if cp.DiscoveredBy == "" && !track.IsBackup {
		req := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(track.Requester), "@"))
		if req != "" && !strings.EqualFold(req, "Backup Playlist") {
			cp.DiscoveredBy = req
		}
	}
	cp.IsBackup = true
	cp.Requester = "Backup Playlist"

	if mw.playlistDB != nil {
		if err := mw.playlistDB.AddTrack(&cp); err != nil {
			return err
		}
	}
	mw.queueMgr.AddBackupTrack(&cp)
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
	return nil
}

// RemoveTrackFromBackup removes a track from the SQLite database, queue manager, and cache.
func (mw *MainWindow) RemoveTrackFromBackup(idOrURL string) error {
	if mw.playlistDB != nil {
		_ = mw.playlistDB.RemoveTrack(idOrURL)
	}
	mw.queueMgr.RemoveBackupTrack(idOrURL)
	_ = media.RemoveTrackFromBackupCache(idOrURL)
	if curr := mw.queueMgr.CurrentTrack(); curr != nil && curr.IsBackup && (curr.ID == idOrURL || curr.WebpageURL == idOrURL) {
		if mw.cuedPaused.Swap(false) {
			mw.queueMgr.DiscardCurrentTrack()
			mw.cueInitialTrackPaused()
		}
	}
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
	return nil
}

// SetYouTubeSessionProvider attaches the YouTube Music session provider to the Connections UI.
func (mw *MainWindow) SetYouTubeSessionProvider(p ytauth.SessionProvider) {
	if mw.connectionsView != nil {
		mw.connectionsView.SetYouTubeSessionProvider(p)
	}
}

// ShowAndRun displays the window and starts the Fyne event loop.
func (mw *MainWindow) ShowAndRun() {
	mw.startTicker()
	mw.Window.ShowAndRun()
}

// ============================================================================
// ws.Controller Implementation
// ============================================================================

// SnapshotState returns the full current playback and queue state for WebSocket/HTTP clients.
func (mw *MainWindow) SnapshotState() ws.StateSnapshot {
	snap := mw.queueMgr.Snapshot()
	cur := snap.CurrentTrack
	var durSec float64
	if cur != nil {
		durSec = cur.Duration.Seconds()
	}
	var isMuted bool
	if mw.player != nil {
		isMuted = mw.player.Volume() == 0
	}

	var elapsedSec float64
	if mw.player != nil {
		elapsedSec = mw.player.Elapsed().Seconds()
	}

	var isPlaying, isPaused bool
	mw.cfgMu.RLock()
	vol := mw.cfg.Volume
	accepting := mw.cfg.AcceptingRequests
	mw.cfgMu.RUnlock()
	if mw.player != nil {
		vol = mw.player.Volume()
	}
	isPlaying = mw.isPlaying()
	isPaused = mw.isPaused()

	return ws.StateSnapshot{
		Playing:           isPlaying,
		Paused:            isPaused,
		StopAfterCurrent:  mw.stopAfterCurrent.Load(),
		Volume:            vol,
		Muted:             isMuted,
		AcceptingRequests: accepting,
		QueueLength:       len(snap.RequestQueue),
		BackupLength:      len(snap.BackupQueue),
		ElapsedSec:        elapsedSec,
		DurationSec:       durSec,
		CurrentTrack:      cur,
	}
}

// PlayPauseToggle toggles between playing and paused playback state.
func (mw *MainWindow) PlayPauseToggle() {
	fyne.DoAndWait(func() {
		mw.togglePlayPause()
	})
}

// Play resumes playback or starts the next track.
func (mw *MainWindow) Play() {
	fyne.DoAndWait(func() {
		mw.resumeOrPlay()
	})
}

// Pause pauses currently playing audio.
func (mw *MainWindow) Pause() {
	fyne.DoAndWait(func() {
		if mw.isPlaying() {
			mw.pausePlaybackInternal()
		}
	})
}

// StopPlayback stops playback and clears the currently loaded track.
func (mw *MainWindow) StopPlayback() {
	fyne.DoAndWait(func() {
		mw.stopPlaybackInternal()
	})
}

// SetStopAfterCurrent sets or toggles whether playback stops automatically after the current song ends.
func (mw *MainWindow) SetStopAfterCurrent(enabled *bool, toggle bool) {
	fyne.DoAndWait(func() {
		target := mw.stopAfterCurrent.Load()
		if toggle {
			target = !target
		} else if enabled != nil {
			target = *enabled
		}
		mw.setStopAfterCurrent(target)
	})
}

// Skip stops the current track and advances to the next requested or backup track.
func (mw *MainWindow) Skip() {
	fyne.DoAndWait(func() {
		mw.skipCurrent()
	})
}

// AdjustVolume sets volume explicitly, applies a relative delta, or toggles mute.
func (mw *MainWindow) AdjustVolume(volume *float32, delta *float32, muteToggle bool) {
	fyne.DoAndWait(func() {
		curVol := mw.player.Volume()
		if muteToggle {
			if curVol > 0 {
				mw.lastVol = curVol
				mw.player.SetVolume(0)
				mw.cfgMu.Lock()
				mw.cfg.Volume = 0
				mw.cfgMu.Unlock()
				if mw.volumeSlide != nil {
					mw.volumeSlide.SetValue(0)
				}
				if mw.muteBtn != nil {
					mw.muteBtn.SetIcon(theme.VolumeMuteIcon())
					mw.muteBtn.SetTooltip("Unmute")
				}
			} else {
				target := mw.lastVol
				if target <= 0 {
					target = 0.8
				}
				mw.player.SetVolume(target)
				mw.cfgMu.Lock()
				mw.cfg.Volume = target
				mw.cfgMu.Unlock()
				if mw.volumeSlide != nil {
					mw.volumeSlide.SetValue(float64(target * 100))
				}
				if mw.muteBtn != nil {
					mw.muteBtn.SetIcon(theme.VolumeUpIcon())
					mw.muteBtn.SetTooltip("Mute")
				}
			}
			_ = mw.cfg.Save()
			return
		}

		targetVol := curVol
		if volume != nil {
			targetVol = *volume
		} else if delta != nil {
			targetVol += *delta
		}
		if targetVol < 0 {
			targetVol = 0
		}
		if targetVol > 1 {
			targetVol = 1
		}

		mw.player.SetVolume(targetVol)
		mw.cfgMu.Lock()
		mw.cfg.Volume = targetVol
		mw.cfgMu.Unlock()
		if targetVol > 0 {
			mw.lastVol = targetVol
		}
		if mw.volumeSlide != nil {
			mw.volumeSlide.SetValue(float64(targetVol * 100))
		}
		if mw.muteBtn != nil {
			if targetVol == 0 {
				mw.muteBtn.SetIcon(theme.VolumeMuteIcon())
				mw.muteBtn.SetTooltip("Unmute")
			} else {
				mw.muteBtn.SetIcon(theme.VolumeUpIcon())
				mw.muteBtn.SetTooltip("Mute")
			}
		}
		_ = mw.cfg.Save()
	})
}

// SetAcceptingRequests updates whether new viewer song requests are accepted.
func (mw *MainWindow) SetAcceptingRequests(enabled *bool, toggle bool) {
	fyne.DoAndWait(func() {
		mw.cfgMu.Lock()
		if toggle {
			mw.cfg.AcceptingRequests = !mw.cfg.AcceptingRequests
		} else if enabled != nil {
			mw.cfg.AcceptingRequests = *enabled
		}
		mw.cfgMu.Unlock()
		_ = mw.cfg.Save()
		mw.updateHeader()
		if mw.settingsView != nil {
			mw.settingsView.Refresh()
		}
	})
}

// ClearQueue removes all viewer song requests from the active queue.
func (mw *MainWindow) ClearQueue() {
	fyne.DoAndWait(func() {
		mw.queueMgr.ClearRequests()
		mw.refreshViews()
		mw.updateTransportUI()
	})
}
