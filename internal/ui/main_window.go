package ui

import (
	"context"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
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

	// Header
	statusBadge   *widget.Label
	acceptReqBtn  *widget.Button

	// Transport Bar (Bottom)
	nowTitleLbl   *widget.Label
	nowSubLbl     *widget.Label
	progressSlide *widget.Slider
	timeLbl       *widget.Label
	playPauseBtn  *widget.Button
	skipBtn       *widget.Button
	stopBtn       *widget.Button
	volumeSlide   *widget.Slider
	muteBtn       *widget.Button
	lastVol       float32

	// Tabs
	mainTabs        *container.AppTabs
	playerView      *PlayerTabView
	settingsView    *SettingsTabView
	connectionsView *ConnectionsTabView
	simulatorView   *SimulatorTabView
	overlaysView    *OverlaysTabView

	curCancel         context.CancelFunc
	playGen           uint64
	tickerDone        chan struct{}
	consecutiveErrors int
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

	mw := &MainWindow{
		App:        a,
		Window:     w,
		cfg:        cfg,
		queueMgr:   qm,
		voteSkip:   vs,
		player:     p,
		resolver:   res,
		processor:  proc,
		lastVol:    cfg.Volume,
		tickerDone: make(chan struct{}),
	}
	mw.wsServer = ws.NewServer(cfg, mw)

	// Action dispatcher for Twitch and Simulator
	onAction := func(res platform.CommandResult) {
		fyne.Do(func() {
			switch res.Action {
			case platform.ActionPlay:
				mw.playNext(true)
			case platform.ActionSkip:
				mw.skipCurrent()
			case platform.ActionPause:
				mw.player.Pause()
				mw.updateTransportUI()
			case platform.ActionResume:
				mw.player.Resume()
				mw.updateTransportUI()
			case platform.ActionVolume:
				mw.player.SetVolume(res.VolumeTarget)
				mw.volumeSlide.SetValue(float64(res.VolumeTarget * 100))
			}
			mw.refreshViews()
			if mw.wsServer != nil {
				mw.wsServer.BroadcastState()
			}
		})
	}

	mw.twitchClient = platform.NewTwitchClient(cfg, proc, onAction)
	mw.simulator = platform.NewSimulator(proc, onAction)

	// 1. Auto-load backup playlist if configured before building UI
	mw.initBackupPlaylist()

	mw.buildUI()

	// 2. Auto-start local control & OBS overlay server if enabled
	if mw.cfg.WebServer.Enabled && !mw.wsServer.IsRunning() {
		if err := mw.wsServer.Start(); err != nil {
			log.Printf("Warning: failed to start local web server: %v", err)
		}
	}

	// 3. Auto-connect Twitch if authorized or channel configured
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

	mw.playPauseBtn = widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() {
		if mw.player.IsPlaying() {
			mw.player.Pause()
		} else if mw.player.IsPaused() {
			mw.player.Resume()
		} else {
			mw.playNext(false)
		}
		mw.updateTransportUI()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	})

	mw.skipBtn = widget.NewButtonWithIcon("", theme.MediaFastForwardIcon(), func() {
		mw.skipCurrent()
	})

	mw.stopBtn = widget.NewButtonWithIcon("", theme.MediaStopIcon(), func() {
		mw.player.Stop()
		mw.queueMgr.SetCurrentTrack(nil)
		mw.updateTransportUI()
		mw.refreshViews()
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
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

	mw.muteBtn = widget.NewButtonWithIcon("", theme.VolumeUpIcon(), func() {
		if mw.player.Volume() > 0 {
			mw.lastVol = mw.player.Volume()
			mw.player.SetVolume(0)
			mw.volumeSlide.SetValue(0)
			mw.muteBtn.SetIcon(theme.VolumeMuteIcon())
		} else {
			if mw.lastVol <= 0 {
				mw.lastVol = 0.8
			}
			mw.player.SetVolume(mw.lastVol)
			mw.volumeSlide.SetValue(float64(mw.lastVol * 100))
			mw.muteBtn.SetIcon(theme.VolumeUpIcon())
		}
		if mw.wsServer != nil {
			mw.wsServer.BroadcastState()
		}
	})

	transportControls := container.NewHBox(mw.playPauseBtn, mw.skipBtn, mw.stopBtn)
	volBox := container.NewBorder(nil, nil, mw.muteBtn, nil, container.NewHBox(widget.NewLabel("Vol:"), mw.volumeSlide))
	scrubRow := container.NewBorder(nil, nil, nil, mw.timeLbl, mw.progressSlide)

	leftMeta := container.NewVBox(mw.nowTitleLbl, mw.nowSubLbl)
	transportBar := container.NewVBox(
		widget.NewSeparator(),
		scrubRow,
		container.NewBorder(nil, nil, leftMeta, volBox, container.NewCenter(transportControls)),
	)

	// 3. Tab Views
	mw.playerView = NewPlayerTabView(mw.Window, mw.cfg, mw.queueMgr, mw.player, mw.resolver, func() {
		mw.playNext(false)
	})
	mw.settingsView = NewSettingsTabView(mw.Window, mw.cfg, mw.queueMgr, mw.player, mw.resolver, func() {
		mw.updateHeader()
		mw.playerView.Refresh()
	})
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

	mw.Window.SetContent(container.NewBorder(headerBar, transportBar, nil, nil, mw.mainTabs))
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

func (mw *MainWindow) updateTransportUI() {
	curr := mw.queueMgr.CurrentTrack()
	if curr == nil {
		mw.nowTitleLbl.SetText("No track playing")
		mw.nowSubLbl.SetText("Queue is empty")
		mw.progressSlide.SetValue(0)
		mw.timeLbl.SetText("00:00 / 00:00")
		mw.playPauseBtn.SetIcon(theme.MediaPlayIcon())
		return
	}

	mw.nowTitleLbl.SetText(curr.Title)
	requester := curr.Requester
	if requester == "" || curr.IsBackup {
		requester = "Backup Playlist"
	}
	mw.nowSubLbl.SetText(fmt.Sprintf("%s • Requested by @%s", curr.Artist, requester))

	if mw.player.IsPlaying() {
		mw.playPauseBtn.SetIcon(theme.MediaPauseIcon())
	} else {
		mw.playPauseBtn.SetIcon(theme.MediaPlayIcon())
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
		mw.consecutiveErrors = 0
	}
	mw.timeLbl.SetText(fmt.Sprintf("%s / %s", media.FormatTime(elapsed), curr.DurationString()))
}

func (mw *MainWindow) playNext(forceInterrupt bool) {
	next, interrupt := mw.queueMgr.NextTrack()
	if next == nil {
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

	mw.player.Stop()
	mw.queueMgr.SetCurrentTrack(next)
	mw.voteSkip.Reset(next.ID)
	mw.updateTransportUI()
	mw.refreshViews()
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}

	mw.playGen++
	currentGen := mw.playGen

	go func() {
		// Delay between videos if configured
		if mw.cfg.DelayBetweenVideos > 0 {
			time.Sleep(time.Duration(mw.cfg.DelayBetweenVideos) * time.Second)
		}

		ctx, cancel := context.WithCancel(context.Background())
		mw.curCancel = cancel

		onFinish := func(streamErr error) {
			fyne.Do(func() {
				if mw.playGen != currentGen {
					return
				}
				if streamErr != nil {
					log.Printf("Playback error for %s (%s): %v", next.Title, next.ID, streamErr)
					mw.consecutiveErrors++
					if mw.consecutiveErrors >= 3 {
						log.Printf("Stopping playback: %d consecutive playback errors to prevent skip loop.", mw.consecutiveErrors)
						mw.player.Stop()
						mw.queueMgr.SetCurrentTrack(nil)
						mw.updateTransportUI()
						mw.refreshViews()
						if mw.wsServer != nil {
							mw.wsServer.BroadcastState()
						}
						return
					}
					time.Sleep(1 * time.Second)
				} else {
					mw.consecutiveErrors = 0
				}

				if mw.cfg.Autoplay {
					mw.playNext(false)
				} else {
					mw.player.Stop()
					mw.queueMgr.SetCurrentTrack(nil)
					mw.updateTransportUI()
					mw.refreshViews()
					if mw.wsServer != nil {
						mw.wsServer.BroadcastState()
					}
				}
			})
		}

		if next.StreamURL != "" {
			if mw.playGen != currentGen {
				cancel()
				return
			}
			if err := mw.player.PlayStream(ctx, next.StreamURL, onFinish); err != nil {
				log.Printf("PlayStream error: %v", err)
			}
			return
		}

		streamReader, err := mw.resolver.OpenAudioStream(ctx, next.ID)
		if err != nil {
			log.Printf("Failed to open audio stream for %s (%s): %v", next.Title, next.ID, err)
			time.Sleep(1 * time.Second)
			fyne.Do(func() {
				if mw.playGen == currentGen {
					mw.consecutiveErrors++
					if mw.consecutiveErrors >= 3 {
						log.Printf("Stopping playback: %d consecutive track open errors.", mw.consecutiveErrors)
						mw.player.Stop()
						mw.queueMgr.SetCurrentTrack(nil)
						mw.updateTransportUI()
						mw.refreshViews()
						if mw.wsServer != nil {
							mw.wsServer.BroadcastState()
						}
						return
					}
					mw.playNext(false)
				}
			})
			return
		}

		if mw.playGen != currentGen {
			_ = streamReader.Close()
			cancel()
			return
		}

		if err := mw.player.PlayReader(ctx, streamReader, onFinish); err != nil {
			log.Printf("PlayReader error: %v", err)
		}
	}()
}

func (mw *MainWindow) skipCurrent() {
	mw.consecutiveErrors = 0
	mw.player.Stop()
	mw.playNext(true)
}

func (mw *MainWindow) initBackupPlaylist() {
	// 1. Try to load cached playlist immediately from disk
	cached, err := media.LoadBackupPlaylistCache()
	if err == nil && len(cached) > 0 {
		mw.queueMgr.SetBackupPlaylist(cached, mw.cfg.ShuffleBackup)
		if mw.playerView != nil {
			mw.playerView.Refresh()
		}
	}

	playlistURL := strings.TrimSpace(mw.cfg.BackupPlaylistURL)
	if playlistURL == "" {
		return
	}

	// 2. Fetch fresh tracks from YouTube in background to stay in sync
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		tracks, fetchErr := mw.resolver.FetchPlaylist(ctx, playlistURL)
		if fetchErr == nil && len(tracks) > 0 {
			_ = media.SaveBackupPlaylistCache(tracks)
			mw.queueMgr.SetBackupPlaylist(tracks, mw.cfg.ShuffleBackup)
			fyne.Do(func() {
				if mw.playerView != nil {
					mw.playerView.Refresh()
				}
			})
		}
	}()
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
	var vol float32 = mw.cfg.Volume
	if mw.player != nil {
		isPlaying = mw.player.IsPlaying()
		isPaused = mw.player.IsPaused()
		vol = mw.player.Volume()
	}

	return ws.StateSnapshot{
		Playing:           isPlaying,
		Paused:            isPaused,
		Volume:            vol,
		Muted:             isMuted,
		AcceptingRequests: mw.cfg.AcceptingRequests,
		QueueLength:       len(snap.RequestQueue),
		BackupLength:      len(snap.BackupQueue),
		ElapsedSec:        elapsedSec,
		DurationSec:       durSec,
		CurrentTrack:      cur,
	}
}

// PlayPauseToggle toggles between playing and paused playback state.
func (mw *MainWindow) PlayPauseToggle() {
	fyne.Do(func() {
		if mw.player.IsPlaying() {
			mw.player.Pause()
		} else if mw.player.IsPaused() {
			mw.player.Resume()
		} else {
			mw.playNext(false)
		}
		mw.updateTransportUI()
		mw.refreshViews()
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

// Play resumes playback or starts the next track.
func (mw *MainWindow) Play() {
	fyne.Do(func() {
		if mw.player.IsPaused() {
			mw.player.Resume()
		} else if !mw.player.IsPlaying() {
			mw.playNext(false)
		}
		mw.updateTransportUI()
		mw.refreshViews()
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

// Pause pauses currently playing audio.
func (mw *MainWindow) Pause() {
	fyne.Do(func() {
		if mw.player.IsPlaying() {
			mw.player.Pause()
			mw.updateTransportUI()
			mw.refreshViews()
		}
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

// StopPlayback stops playback and clears the currently loaded track.
func (mw *MainWindow) StopPlayback() {
	fyne.Do(func() {
		mw.player.Stop()
		mw.queueMgr.SetCurrentTrack(nil)
		mw.updateTransportUI()
		mw.refreshViews()
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

// Skip stops the current track and advances to the next requested or backup track.
func (mw *MainWindow) Skip() {
	fyne.Do(func() {
		mw.skipCurrent()
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

// AdjustVolume sets volume explicitly, applies a relative delta, or toggles mute.
func (mw *MainWindow) AdjustVolume(volume *float32, delta *float32, muteToggle bool) {
	fyne.Do(func() {
		curVol := mw.player.Volume()
		if muteToggle {
			if curVol > 0 {
				mw.lastVol = curVol
				mw.player.SetVolume(0)
				mw.cfg.Volume = 0
				if mw.volumeSlide != nil {
					mw.volumeSlide.SetValue(0)
				}
				if mw.muteBtn != nil {
					mw.muteBtn.SetIcon(theme.VolumeMuteIcon())
				}
			} else {
				target := mw.lastVol
				if target <= 0 {
					target = 0.8
				}
				mw.player.SetVolume(target)
				mw.cfg.Volume = target
				if mw.volumeSlide != nil {
					mw.volumeSlide.SetValue(float64(target * 100))
				}
				if mw.muteBtn != nil {
					mw.muteBtn.SetIcon(theme.VolumeUpIcon())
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
		mw.cfg.Volume = targetVol
		if targetVol > 0 {
			mw.lastVol = targetVol
		}
		if mw.volumeSlide != nil {
			mw.volumeSlide.SetValue(float64(targetVol * 100))
		}
		if mw.muteBtn != nil {
			if targetVol == 0 {
				mw.muteBtn.SetIcon(theme.VolumeMuteIcon())
			} else {
				mw.muteBtn.SetIcon(theme.VolumeUpIcon())
			}
		}
		_ = mw.cfg.Save()
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

// SetAcceptingRequests updates whether new viewer song requests are accepted.
func (mw *MainWindow) SetAcceptingRequests(enabled *bool, toggle bool) {
	fyne.Do(func() {
		if toggle {
			mw.cfg.AcceptingRequests = !mw.cfg.AcceptingRequests
		} else if enabled != nil {
			mw.cfg.AcceptingRequests = *enabled
		}
		_ = mw.cfg.Save()
		mw.updateHeader()
		if mw.settingsView != nil {
			mw.settingsView.Refresh()
		}
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}

// ClearQueue removes all viewer song requests from the active queue.
func (mw *MainWindow) ClearQueue() {
	fyne.Do(func() {
		mw.queueMgr.ClearRequests()
		mw.refreshViews()
		mw.updateTransportUI()
	})
	if mw.wsServer != nil {
		mw.wsServer.BroadcastState()
	}
}
