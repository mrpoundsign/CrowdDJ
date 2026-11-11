package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
)

// PlayerTabView hosts the Quick Add bar and tabbed queue views (Requests, Backup Playlist, Approvals, History).
type PlayerTabView struct {
	window   fyne.Window
	cfg      *config.Config
	queueMgr *queue.Manager
	player   *audio.StreamPlayer
	resolver media.Resolver

	// Quick Add
	addEntry    *widget.Entry
	addReqBtn   *widget.Button
	addBackBtn  *widget.Button
	addStatusLbl *widget.Label

	// Queue Containers
	reqListContainer  *fyne.Container
	backListContainer *fyne.Container
	apprListContainer *fyne.Container
	histListContainer *fyne.Container

	// Subtabs
	queueTabs *container.AppTabs
	reqTab    *container.TabItem
	backTab   *container.TabItem
	apprTab   *container.TabItem
	histTab   *container.TabItem

	onTrackChanged func()
}

// NewPlayerTabView creates the Player tab view.
func NewPlayerTabView(w fyne.Window, cfg *config.Config, qm *queue.Manager, p *audio.StreamPlayer, res media.Resolver, onTrackChanged func()) *PlayerTabView {
	v := &PlayerTabView{
		window:         w,
		cfg:            cfg,
		queueMgr:       qm,
		player:         p,
		resolver:       res,
		onTrackChanged: onTrackChanged,
	}
	return v
}

// Build creates the Fyne canvas object for the Player tab.
func (v *PlayerTabView) Build() fyne.CanvasObject {
	// 1. Quick Add Bar
	v.addEntry = widget.NewEntry()
	v.addEntry.SetPlaceHolder("Enter YouTube URL, video ID, or song search keywords (e.g. Queen Bohemian Rhapsody)...")
	v.addStatusLbl = widget.NewLabel("")

	v.addReqBtn = widget.NewButtonWithIcon("Add Request", theme.ContentAddIcon(), func() {
		v.handleAddSong(false)
	})
	v.addReqBtn.Importance = widget.HighImportance

	v.addBackBtn = widget.NewButtonWithIcon("Add to Backup", theme.MediaMusicIcon(), func() {
		v.handleAddSong(true)
	})

	v.addEntry.OnSubmitted = func(_ string) {
		v.handleAddSong(false)
	}

	addButtons := container.NewHBox(v.addReqBtn, v.addBackBtn)
	addRow := container.NewBorder(nil, nil, nil, addButtons, v.addEntry)
	quickAddCard := container.NewVBox(
		widget.NewLabelWithStyle("Manual Add Song (Streamer / Mod Quick Add)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		addRow,
		v.addStatusLbl,
	)

	// 2. Queue lists containers
	v.reqListContainer = container.NewVBox()
	v.backListContainer = container.NewVBox()
	v.apprListContainer = container.NewVBox()
	v.histListContainer = container.NewVBox()

	reqScroll := container.NewVScroll(v.reqListContainer)
	backScroll := container.NewVScroll(v.backListContainer)
	apprScroll := container.NewVScroll(v.apprListContainer)
	histScroll := container.NewVScroll(v.histListContainer)

	v.reqTab = container.NewTabItem("Requests (0)", reqScroll)
	v.backTab = container.NewTabItem("Backup Playlist (0)", backScroll)
	v.apprTab = container.NewTabItem("Approval Queue (0)", apprScroll)
	v.histTab = container.NewTabItem("History (0)", histScroll)

	v.queueTabs = container.NewAppTabs(v.reqTab, v.backTab, v.apprTab, v.histTab)
	v.queueTabs.SetTabLocation(container.TabLocationTop)

	v.Refresh()

	return container.NewBorder(quickAddCard, nil, nil, nil, v.queueTabs)
}

func (v *PlayerTabView) handleAddSong(isBackup bool) {
	query := strings.TrimSpace(v.addEntry.Text)
	if query == "" {
		v.addStatusLbl.SetText("Please enter a YouTube link or search keywords.")
		return
	}

	v.addReqBtn.Disable()
	v.addBackBtn.Disable()
	v.addStatusLbl.SetText("Resolving track via zero-auth YouTube...")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()

		track, err := v.resolver.Resolve(ctx, query)
		fyne.Do(func() {
			v.addReqBtn.Enable()
			v.addBackBtn.Enable()

			if err != nil {
				v.addStatusLbl.SetText(fmt.Sprintf("Failed to resolve track: %v", err))
				dialog.ShowError(err, v.window)
				return
			}

			if isBackup {
				v.queueMgr.AddBackupTrack(track)
				v.addStatusLbl.SetText(fmt.Sprintf("✓ Added %q to Backup Playlist.", track.Title))
				v.addEntry.SetText("")
				v.Refresh()
				return
			}

			track.Requester = "Streamer"
			track.RequesterRole = config.UserLevelBroadcaster
			track.Paid = true // Streamer added tracks bypass limits/approvals

			pos, _, addErr := v.queueMgr.AddRequest(track, []string{config.UserLevelBroadcaster})
			if addErr != nil {
				v.addStatusLbl.SetText(fmt.Sprintf("Error adding to queue: %v", addErr))
				return
			}

			v.addStatusLbl.SetText(fmt.Sprintf("✓ Added %q to Requests Queue at position #%d.", track.Title, pos))
			v.addEntry.SetText("")
			v.Refresh()

			if v.queueMgr.CurrentTrack() == nil {
				if v.onTrackChanged != nil {
					v.onTrackChanged()
				}
			}
		})
	}()
}

// Refresh re-renders the contents of all queue tabs.
func (v *PlayerTabView) Refresh() {
	snap := v.queueMgr.Snapshot()

	// 1. Update tab titles
	v.reqTab.Text = fmt.Sprintf("Requests (%d)", len(snap.RequestQueue))
	v.backTab.Text = fmt.Sprintf("Backup Playlist (%d)", len(snap.BackupQueue))
	v.apprTab.Text = fmt.Sprintf("Approval Queue (%d)", len(snap.ApprovalQueue))
	v.histTab.Text = fmt.Sprintf("History (%d)", len(snap.History))
	if v.queueTabs != nil {
		v.queueTabs.Refresh()
	}

	// 2. Render Request Queue
	v.reqListContainer.Objects = nil
	if len(snap.RequestQueue) == 0 {
		v.reqListContainer.Add(widget.NewLabelWithStyle("No songs currently in the request queue. Viewers can request with !sr in chat.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
	} else {
		for i, t := range snap.RequestQueue {
			idx := i + 1
			track := t
			posLbl := widget.NewLabelWithStyle(fmt.Sprintf("#%d", idx), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
			titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			subLbl := widget.NewLabel(fmt.Sprintf("%s • %s • Requested by @%s", track.Artist, track.DurationString(), track.Requester))
			infoBox := container.NewVBox(titleLbl, subLbl)

			playNowBtn := widget.NewButtonWithIcon("Play Now", theme.MediaPlayIcon(), func() {
				if _, err := v.queueMgr.RemoveRequest(track.ID); err == nil {
					v.queueMgr.SetCurrentTrack(track)
					if v.onTrackChanged != nil {
						v.onTrackChanged()
					}
					v.Refresh()
				}
			})

			bumpBtn := widget.NewButtonWithIcon("Top", theme.MoveUpIcon(), func() {
				_ = v.queueMgr.BumpToTop(track.ID)
				v.Refresh()
			})

			remBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				_, _ = v.queueMgr.RemoveRequest(track.ID)
				v.Refresh()
			})

			banBtn := widget.NewButtonWithIcon("Ban", theme.CancelIcon(), func() {
				dialog.ShowConfirm("Ban Requester", fmt.Sprintf("Ban @%s from requesting songs?", track.Requester), func(confirm bool) {
					if confirm {
						v.cfg.BannedUsers = append(v.cfg.BannedUsers, track.Requester)
						_ = v.cfg.Save()
						_, _ = v.queueMgr.RemoveRequest(track.ID)
						v.Refresh()
					}
				}, v.window)
			})

			actions := container.NewHBox(playNowBtn, bumpBtn, remBtn, banBtn)
			row := container.NewBorder(nil, nil, posLbl, actions, infoBox)
			v.reqListContainer.Add(row)
			v.reqListContainer.Add(widget.NewSeparator())
		}
	}

	// 3. Render Backup Playlist
	v.backListContainer.Objects = nil
	if len(snap.BackupQueue) == 0 {
		v.backListContainer.Add(widget.NewLabelWithStyle("No backup playlist loaded. Set a public YouTube playlist in Settings.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
	} else {
		shuffleBtn := widget.NewButtonWithIcon("Shuffle Backup Playlist", theme.ViewRefreshIcon(), func() {
			v.queueMgr.ShuffleBackup()
			v.Refresh()
		})
		v.backListContainer.Add(container.NewHBox(shuffleBtn, widget.NewLabel(fmt.Sprintf("Playing track #%d of %d", snap.BackupIndex+1, len(snap.BackupQueue)))))
		v.backListContainer.Add(widget.NewSeparator())

		for i, t := range snap.BackupQueue {
			idx := i + 1
			track := t
			prefix := fmt.Sprintf("%d.", idx)
			if i == snap.BackupIndex {
				prefix = "▶ " + prefix
			}
			posLbl := widget.NewLabelWithStyle(prefix, fyne.TextAlignCenter, fyne.TextStyle{Bold: i == snap.BackupIndex})
			titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: i == snap.BackupIndex})
			subLbl := widget.NewLabel(fmt.Sprintf("%s • %s", track.Artist, track.DurationString()))
			infoBox := container.NewVBox(titleLbl, subLbl)

			playBtn := widget.NewButtonWithIcon("Play", theme.MediaPlayIcon(), func() {
				v.queueMgr.SetCurrentTrack(track)
				if v.onTrackChanged != nil {
					v.onTrackChanged()
				}
				v.Refresh()
			})

			row := container.NewBorder(nil, nil, posLbl, playBtn, infoBox)
			v.backListContainer.Add(row)
			v.backListContainer.Add(widget.NewSeparator())
		}
	}

	// 4. Render Approval Queue
	v.apprListContainer.Objects = nil
	if len(snap.ApprovalQueue) == 0 {
		v.apprListContainer.Add(widget.NewLabelWithStyle("No pending requests awaiting approval.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
	} else {
		for _, t := range snap.ApprovalQueue {
			track := t
			titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			subLbl := widget.NewLabel(fmt.Sprintf("%s • %s • Requested by @%s", track.Artist, track.DurationString(), track.Requester))
			infoBox := container.NewVBox(titleLbl, subLbl)

			appBtn := widget.NewButtonWithIcon("Approve", theme.ConfirmIcon(), func() {
				_, _ = v.queueMgr.Approve(track.ID)
				v.Refresh()
				if v.queueMgr.CurrentTrack() == nil && v.onTrackChanged != nil {
					v.onTrackChanged()
				}
			})
			appBtn.Importance = widget.HighImportance

			rejBtn := widget.NewButtonWithIcon("Reject", theme.CancelIcon(), func() {
				_, _ = v.queueMgr.Reject(track.ID)
				v.Refresh()
			})

			banBtn := widget.NewButtonWithIcon("Ban", theme.ErrorIcon(), func() {
				v.cfg.BannedUsers = append(v.cfg.BannedUsers, track.Requester)
				_ = v.cfg.Save()
				_, _ = v.queueMgr.Reject(track.ID)
				v.Refresh()
			})

			actions := container.NewHBox(appBtn, rejBtn, banBtn)
			row := container.NewBorder(nil, nil, nil, actions, infoBox)
			v.apprListContainer.Add(row)
			v.apprListContainer.Add(widget.NewSeparator())
		}
	}

	// 5. Render History
	v.histListContainer.Objects = nil
	if len(snap.History) == 0 {
		v.histListContainer.Add(widget.NewLabelWithStyle("No previously played songs yet.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
	} else {
		for _, t := range snap.History {
			track := t
			titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{})
			subLbl := widget.NewLabel(fmt.Sprintf("%s • %s", track.Artist, track.DurationString()))
			infoBox := container.NewVBox(titleLbl, subLbl)

			requeueBtn := widget.NewButtonWithIcon("Re-queue", theme.MediaReplayIcon(), func() {
				copyTrack := *track
				copyTrack.IsBackup = false
				copyTrack.Requester = "Streamer"
				copyTrack.Paid = true
				_, _, _ = v.queueMgr.AddRequest(&copyTrack, []string{config.UserLevelBroadcaster})
				v.Refresh()
			})

			row := container.NewBorder(nil, nil, nil, requeueBtn, infoBox)
			v.histListContainer.Add(row)
			v.histListContainer.Add(widget.NewSeparator())
		}
	}

	v.reqListContainer.Refresh()
	v.backListContainer.Refresh()
	v.apprListContainer.Refresh()
	v.histListContainer.Refresh()
}
