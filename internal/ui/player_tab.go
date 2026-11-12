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

// PlayerTabView hosts the unified Queue and History interface matching the reference design.
type PlayerTabView struct {
	window   fyne.Window
	cfg      *config.Config
	queueMgr *queue.Manager
	player   *audio.StreamPlayer
	resolver media.Resolver

	// View Mode: "queue" or "history"
	viewMode string

	// Top Bar controls
	queueModeBtn   *widget.Button
	historyModeBtn *widget.Button
	approveCheck   *widget.Check
	helpBtn        *widget.Button

	// Quick Add Media Input
	addEntry     *ScrollFriendlyEntry
	addBtn       *widget.Button
	addStatusLbl *widget.Label

	// Main list content
	contentBox      *fyne.Container
	scrollContainer *container.Scroll

	// Backup playlist display pagination
	showMoreBackup bool

	onTrackChanged func()
}

// NewPlayerTabView creates a new unified player tab view.
func NewPlayerTabView(w fyne.Window, cfg *config.Config, qm *queue.Manager, p *audio.StreamPlayer, res media.Resolver, onTrackChanged func()) *PlayerTabView {
	return &PlayerTabView{
		window:         w,
		cfg:            cfg,
		queueMgr:       qm,
		player:         p,
		resolver:       res,
		viewMode:       "queue",
		showMoreBackup: false,
		onTrackChanged: onTrackChanged,
	}
}

// Build creates the Fyne canvas object for the Player tab.
func (v *PlayerTabView) Build() fyne.CanvasObject {
	// 1. Top Navigation Bar: [Queue] [History] on left, [Approve requests first (?)] on right
	v.queueModeBtn = widget.NewButton("Queue", func() {
		v.viewMode = "queue"
		v.updateModeButtons()
		v.Refresh()
	})
	v.historyModeBtn = widget.NewButton("History", func() {
		v.viewMode = "history"
		v.updateModeButtons()
		v.Refresh()
	})
	v.updateModeButtons()

	modeBox := container.NewHBox(v.queueModeBtn, v.historyModeBtn)

	v.approveCheck = widget.NewCheck("Approve requests first", func(b bool) {
		v.cfg.ApproveRequestsFirst = b
		_ = v.cfg.Save()
		v.Refresh()
	})
	v.approveCheck.SetChecked(v.cfg.ApproveRequestsFirst)

	v.helpBtn = widget.NewButtonWithIcon("", theme.HelpIcon(), func() {
		dialog.ShowInformation(
			"Approve requests first",
			"When enabled, incoming requests wait for you or a mod before joining the active queue.",
			v.window,
		)
	})

	rightControls := container.NewHBox(v.approveCheck, v.helpBtn)
	topBar := container.NewBorder(nil, nil, modeBox, rightControls)

	// 2. Add Media Input Bar: [Paste a YouTube link or video ID] [+ Add media]
	v.addEntry = NewScrollEntry()
	v.addEntry.SetPlaceHolder("Paste a YouTube link or video ID")
	v.addEntry.OnSubmitted = func(_ string) {
		v.handleAddSong(false)
	}

	v.addBtn = widget.NewButtonWithIcon("Add media", theme.ContentAddIcon(), func() {
		v.handleAddSong(false)
	})
	v.addBtn.Importance = widget.HighImportance

	v.addStatusLbl = widget.NewLabel("")

	inputRow := container.NewBorder(nil, nil, nil, v.addBtn, v.addEntry)

	headerBlock := container.NewVBox(
		topBar,
		inputRow,
		v.addStatusLbl,
		widget.NewSeparator(),
	)

	// 3. Scrollable Content Area
	v.contentBox = container.NewVBox()
	v.scrollContainer = container.NewVScroll(v.contentBox)
	AttachParentScroll(v.addEntry, v.scrollContainer)

	v.Refresh()

	return container.NewBorder(headerBlock, nil, nil, nil, v.scrollContainer)
}

func (v *PlayerTabView) updateModeButtons() {
	if v.viewMode == "queue" {
		v.queueModeBtn.Importance = widget.HighImportance
		v.historyModeBtn.Importance = widget.MediumImportance
	} else {
		v.queueModeBtn.Importance = widget.MediumImportance
		v.historyModeBtn.Importance = widget.HighImportance
	}
	v.queueModeBtn.Refresh()
	v.historyModeBtn.Refresh()
}

func (v *PlayerTabView) handleAddSong(isBackup bool) {
	query := strings.TrimSpace(v.addEntry.Text)
	if query == "" {
		v.addStatusLbl.SetText("Please enter a YouTube link or search keywords.")
		return
	}

	v.addBtn.Disable()
	v.addStatusLbl.SetText("Resolving track via zero-auth YouTube...")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()

		track, err := v.resolver.Resolve(ctx, query)
		fyne.Do(func() {
			v.addBtn.Enable()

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

			if v.queueMgr.CurrentTrack() == nil && v.onTrackChanged != nil {
				v.onTrackChanged()
			}
		})
	}()
}

// Refresh re-renders the unified content according to the active mode (Queue vs History).
func (v *PlayerTabView) Refresh() {
	if v.contentBox == nil {
		return
	}

	v.contentBox.Objects = nil
	snap := v.queueMgr.Snapshot()

	if v.viewMode == "history" {
		v.renderHistoryView(snap)
	} else {
		v.renderQueueView(snap)
	}

	v.contentBox.Refresh()
}

func (v *PlayerTabView) renderQueueView(snap queue.QueueSnapshot) {
	// A. Pending Approvals section (if enabled and non-empty)
	if v.cfg.ApproveRequestsFirst && len(snap.ApprovalQueue) > 0 {
		apprHeader := widget.NewLabelWithStyle(fmt.Sprintf("PENDING APPROVAL (%d)", len(snap.ApprovalQueue)), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		v.contentBox.Add(apprHeader)

		for _, t := range snap.ApprovalQueue {
			track := t
			thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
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
			row := container.NewBorder(nil, nil, thumb, actions, infoBox)
			v.contentBox.Add(row)
		}
		v.contentBox.Add(widget.NewSeparator())
	}

	// B. UP NEXT Section
	upNextHeader := container.NewBorder(
		nil, nil,
		widget.NewLabelWithStyle("UP NEXT", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewButtonWithIcon("", theme.MoreVerticalIcon(), func() {
			v.showQueueOptionsMenu()
		}),
	)
	v.contentBox.Add(upNextHeader)

	if len(snap.RequestQueue) == 0 {
		// Empty queue banner matching screenshot
		emptyCard := widget.NewCard("", "", container.NewHBox(
			widget.NewIcon(theme.MediaMusicIcon()),
			widget.NewLabel("Your queue is empty, so your backup playlist is playing. Requests jump in ahead of it."),
		))
		v.contentBox.Add(emptyCard)
	} else {
		for i, t := range snap.RequestQueue {
			idx := i + 1
			track := t
			dotsLbl := widget.NewLabelWithStyle(fmt.Sprintf("⋮⋮ #%d", idx), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
			thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
			leftBox := container.NewHBox(dotsLbl, thumb)

			titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			subLbl := widget.NewLabel(fmt.Sprintf("%s • %s • Requested by @%s", track.Artist, track.DurationString(), track.Requester))
			infoBox := container.NewVBox(titleLbl, subLbl)

			playNowBtn := widget.NewButtonWithIcon("", theme.MediaPlayIcon(), func() {
				if _, err := v.queueMgr.RemoveRequest(track.ID); err == nil {
					v.queueMgr.SetCurrentTrack(track)
					if v.onTrackChanged != nil {
						v.onTrackChanged()
					}
					v.Refresh()
				}
			})

			bumpBtn := widget.NewButtonWithIcon("", theme.MoveUpIcon(), func() {
				_ = v.queueMgr.BumpToTop(track.ID)
				v.Refresh()
			})

			remBtn := widget.NewButtonWithIcon("", theme.DeleteIcon(), func() {
				_, _ = v.queueMgr.RemoveRequest(track.ID)
				v.Refresh()
			})

			actions := container.NewHBox(playNowBtn, bumpBtn, remBtn)
			row := container.NewBorder(nil, nil, leftBox, actions, infoBox)
			v.contentBox.Add(row)
		}
	}

	v.contentBox.Add(widget.NewSeparator())

	// C. THEN FROM YOUR BACKUP PLAYLIST Section
	backupHeader := widget.NewLabelWithStyle("THEN FROM YOUR BACKUP PLAYLIST", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.contentBox.Add(backupHeader)

	if len(snap.BackupQueue) == 0 {
		emptyBackupLbl := widget.NewLabelWithStyle("No backup playlist loaded. Set a public YouTube playlist in Settings.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
		v.contentBox.Add(emptyBackupLbl)
		return
	}

	// Calculate tracks to display starting from BackupIndex
	totalBackup := len(snap.BackupQueue)
	displayLimit := 5
	if v.showMoreBackup {
		displayLimit = 25
	}

	count := 0
	for i := 0; i < totalBackup && count < displayLimit; i++ {
		curIdx := (snap.BackupIndex + i) % totalBackup
		track := snap.BackupQueue[curIdx]
		count++

		dotsLbl := widget.NewLabelWithStyle("⋮⋮", fyne.TextAlignCenter, fyne.TextStyle{})
		thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
		leftBox := container.NewHBox(dotsLbl, thumb)

		titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		artistOrReq := track.Artist
		if artistOrReq == "" {
			artistOrReq = track.Requester
		}
		subLbl := widget.NewLabel(artistOrReq)
		infoBox := container.NewVBox(titleLbl, subLbl)

		// "+" icon to add this backup song straight to the UP NEXT requests queue
		addUpNextBtn := widget.NewButtonWithIcon("", theme.ContentAddIcon(), func() {
			copyTrack := *track
			copyTrack.IsBackup = false
			copyTrack.Requester = "Streamer"
			copyTrack.Paid = true
			_, _, _ = v.queueMgr.AddRequest(&copyTrack, []string{config.UserLevelBroadcaster})
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Jumped %q into Up Next queue.", track.Title))
			v.Refresh()
		})

		row := container.NewBorder(nil, nil, leftBox, addUpNextBtn, infoBox)
		v.contentBox.Add(row)
	}

	if totalBackup > 5 {
		moreBtnText := "Show more"
		if v.showMoreBackup {
			moreBtnText = "Show less"
		}
		showMoreBtn := widget.NewButton(moreBtnText, func() {
			v.showMoreBackup = !v.showMoreBackup
			v.Refresh()
		})
		v.contentBox.Add(container.NewCenter(showMoreBtn))
	}
}

func (v *PlayerTabView) renderHistoryView(snap queue.QueueSnapshot) {
	histHeader := widget.NewLabelWithStyle("PLAYED HISTORY", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.contentBox.Add(histHeader)

	if len(snap.History) == 0 {
		v.contentBox.Add(widget.NewLabelWithStyle("No previously played songs yet.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
		return
	}

	for _, t := range snap.History {
		track := t
		thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
		titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		requester := track.Requester
		if requester == "" || track.IsBackup {
			requester = "Backup Playlist"
		}
		subLbl := widget.NewLabel(fmt.Sprintf("%s • %s • Requested by @%s", track.Artist, track.DurationString(), requester))
		infoBox := container.NewVBox(titleLbl, subLbl)

		requeueBtn := widget.NewButtonWithIcon("Re-queue", theme.MediaReplayIcon(), func() {
			copyTrack := *track
			copyTrack.IsBackup = false
			copyTrack.Requester = "Streamer"
			copyTrack.Paid = true
			_, _, _ = v.queueMgr.AddRequest(&copyTrack, []string{config.UserLevelBroadcaster})
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Re-queued %q to Up Next.", track.Title))
			v.Refresh()
		})

		row := container.NewBorder(nil, nil, thumb, requeueBtn, infoBox)
		v.contentBox.Add(row)
		v.contentBox.Add(widget.NewSeparator())
	}
}

func (v *PlayerTabView) showQueueOptionsMenu() {
	dialog.ShowConfirm("Clear Requests Queue", "Are you sure you want to clear all viewer song requests?", func(confirm bool) {
		if confirm {
			v.queueMgr.ClearRequests()
			v.Refresh()
		}
	}, v.window)
}
