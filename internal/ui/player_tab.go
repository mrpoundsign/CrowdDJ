package ui

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/storage"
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

	// View Mode: "queue", "history", or "unplayable"
	viewMode string

	// Top Bar controls
	queueModeBtn      *widget.Button
	historyModeBtn    *widget.Button
	unplayableModeBtn *widget.Button
	reloadBackupBtn   *widget.Button
	addLocalBackupBtn *widget.Button
	approveCheck      *widget.Check
	helpBtn           *TooltipButton

	// Quick Add Media Input
	addEntry     *ScrollFriendlyEntry
	addBtn       *widget.Button
	addStatusLbl *widget.Label

	// Main list content
	contentBox      *fyne.Container
	scrollContainer *container.Scroll

	// Backup playlist type-ahead search & pagination
	backupSearchEntry    *ScrollFriendlyEntry
	backupSearchClearBtn *TooltipButton
	backupListBox        *fyne.Container
	backupFilter         string
	showMoreBackup       bool

	onTrackChanged      func()
	unplayableStore     *media.UnplayableStore
	onReloadBackup      func(onDone func(count int, err error))
	onPlayTrack         func(*media.Track)
	onBlacklistChanged  func()
	onSaveToBackup      func(*media.Track) error
	onRemoveBackupTrack func(string) error
	isPausedFn          func() bool
	refreshMu           sync.Mutex
}

// SetUnplayableStore sets the unplayable tracks store reference.
func (v *PlayerTabView) SetUnplayableStore(s *media.UnplayableStore) {
	v.unplayableStore = s
}

// SetOnReloadBackup sets the callback to reload the backup playlist.
func (v *PlayerTabView) SetOnReloadBackup(fn func(onDone func(count int, err error))) {
	v.onReloadBackup = fn
}

// SetOnPlayTrack sets the callback to play a specific track immediately.
func (v *PlayerTabView) SetOnPlayTrack(fn func(*media.Track)) {
	v.onPlayTrack = fn
}

// SetOnBlacklistChanged sets the callback invoked when the blacklist changes.
func (v *PlayerTabView) SetOnBlacklistChanged(fn func()) {
	v.onBlacklistChanged = fn
}

// SetOnSaveToBackup sets the callback to save a track to the backup playlist.
func (v *PlayerTabView) SetOnSaveToBackup(fn func(*media.Track) error) {
	v.onSaveToBackup = fn
}

// SetOnRemoveBackupTrack sets the callback to remove a track from the backup playlist.
func (v *PlayerTabView) SetOnRemoveBackupTrack(fn func(string) error) {
	v.onRemoveBackupTrack = fn
}

// SetIsPausedFunc sets the provider for checking if playback is paused or cued paused.
func (v *PlayerTabView) SetIsPausedFunc(fn func() bool) {
	v.isPausedFn = fn
}

func (v *PlayerTabView) getUnplayableStore() *media.UnplayableStore {
	if v.unplayableStore == nil {
		v.unplayableStore = media.NewUnplayableStore()
	}
	return v.unplayableStore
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
	// 1. Top Navigation Bar: [Queue] [History] [Unplayable] on left, [Approve requests first (?)] on right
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
	v.unplayableModeBtn = widget.NewButton("Unplayable", func() {
		v.viewMode = "unplayable"
		v.updateModeButtons()
		v.Refresh()
	})
	v.updateModeButtons()

	modeBox := container.NewHBox(v.queueModeBtn, v.historyModeBtn, v.unplayableModeBtn)

	v.reloadBackupBtn = widget.NewButtonWithIcon("Reload", theme.ViewRefreshIcon(), func() {
		v.triggerReloadBackup()
	})
	v.addLocalBackupBtn = widget.NewButtonWithIcon("+ Local File", theme.FolderOpenIcon(), func() {
		v.openLocalFileDialog()
	})

	v.approveCheck = widget.NewCheck("Approve requests first", func(b bool) {
		v.cfg.ApproveRequestsFirst = b
		_ = v.cfg.Save()
		v.Refresh()
	})
	v.approveCheck.SetChecked(v.cfg.ApproveRequestsFirst)

	v.helpBtn = NewTooltipIconButton(theme.HelpIcon(), "About request approval", func() {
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

	// Persistent backup playlist type-ahead filter controls (kept outside rebuilt list rows so focus never drops)
	v.backupSearchEntry = NewScrollEntry()
	v.backupSearchEntry.SetPlaceHolder("Filter backup playlist by title, artist, or discoverer...")
	v.backupSearchEntry.OnChanged = func(text string) {
		v.backupFilter = text
		v.refreshBackupList()
	}
	v.backupSearchClearBtn = NewTooltipIconButton(theme.CancelIcon(), "Clear search", func() {
		v.backupSearchEntry.SetText("")
	})
	v.backupListBox = container.NewVBox()
	AttachParentScroll(v.backupSearchEntry, v.scrollContainer)

	v.Refresh()

	return container.NewBorder(headerBlock, nil, nil, nil, v.scrollContainer)
}

func (v *PlayerTabView) updateModeButtons() {
	if v.queueModeBtn == nil || v.historyModeBtn == nil || v.unplayableModeBtn == nil {
		return
	}
	count := v.getUnplayableStore().Count()
	if count == 0 {
		v.unplayableModeBtn.SetText("Unplayable")
	} else {
		v.unplayableModeBtn.SetText(fmt.Sprintf("Unplayable (%d)", count))
	}

	if v.viewMode == "queue" {
		v.queueModeBtn.Importance = widget.HighImportance
	} else {
		v.queueModeBtn.Importance = widget.MediumImportance
	}

	if v.viewMode == "history" {
		v.historyModeBtn.Importance = widget.HighImportance
	} else {
		v.historyModeBtn.Importance = widget.MediumImportance
	}

	if v.viewMode == "unplayable" {
		v.unplayableModeBtn.Importance = widget.HighImportance
	} else if count > 0 {
		v.unplayableModeBtn.Importance = widget.WarningImportance
	} else {
		v.unplayableModeBtn.Importance = widget.MediumImportance
	}

	v.queueModeBtn.Refresh()
	v.historyModeBtn.Refresh()
	v.unplayableModeBtn.Refresh()
}

func (v *PlayerTabView) handleAddSong(isBackup bool) {
	query := strings.TrimSpace(v.addEntry.Text)
	if query == "" {
		v.addStatusLbl.SetText("Please enter a YouTube link or search keywords.")
		return
	}

	limitToMusic := true
	if v.cfg != nil {
		limitToMusic = v.cfg.LimitToMusic
	}

	v.addBtn.Disable()
	v.addStatusLbl.SetText("Resolving track via zero-auth YouTube...")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()

		track, err := v.resolver.Resolve(media.WithLimitToMusic(ctx, limitToMusic), query)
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

			pos := v.queueMgr.AddStreamerRequest(track)
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Added %q to Requests Queue at position #%d.", track.Title, pos))
			v.addEntry.SetText("")
			v.Refresh()

			if v.queueMgr.CurrentTrack() == nil && v.onTrackChanged != nil {
				v.onTrackChanged()
			}
		})
	}()
}

func (v *PlayerTabView) openLocalFileDialog() {
	fd := dialog.NewFileOpen(func(uc fyne.URIReadCloser, err error) {
		if err != nil {
			v.addStatusLbl.SetText(fmt.Sprintf("Failed to open file: %v", err))
			return
		}
		if uc == nil {
			return
		}
		defer uc.Close()

		path := uc.URI().Path()
		if len(path) > 2 && (path[0] == '/' || path[0] == '\\') && path[2] == ':' {
			path = path[1:]
		}

		track, err := media.NewLocalTrack(path)
		if err != nil {
			v.addStatusLbl.SetText(fmt.Sprintf("Error loading audio file: %v", err))
			dialog.ShowError(err, v.window)
			return
		}

		if v.onSaveToBackup != nil {
			if err := v.onSaveToBackup(track); err != nil {
				v.addStatusLbl.SetText(fmt.Sprintf("Failed to save audio file to backup: %v", err))
				dialog.ShowError(err, v.window)
				return
			}
		} else {
			v.queueMgr.AddBackupTrack(track)
		}

		v.addStatusLbl.SetText(fmt.Sprintf("✓ Added %q to Backup Playlist.", track.Title))
		v.Refresh()
	}, v.window)

	fd.SetFilter(storage.NewExtensionFileFilter([]string{".webm", ".opus", ".ogg", ".wav"}))
	fd.Show()
}

// Refresh re-renders the unified content according to the active mode (Queue, History, or Unplayable).
func (v *PlayerTabView) Refresh() {
	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()

	if v.contentBox == nil {
		return
	}

	v.updateModeButtons()
	v.contentBox.Objects = nil
	snap := v.queueMgr.Snapshot()

	if v.viewMode == "history" {
		v.renderHistoryView(snap)
	} else if v.viewMode == "unplayable" {
		v.renderUnplayableView()
	} else {
		v.renderQueueView(snap)
	}

	v.contentBox.Refresh()
}

// stripedRow wraps a list row with alternating subtle background shading and consistent padding.
func stripedRow(index int, content fyne.CanvasObject) fyne.CanvasObject {
	padded := container.New(layout.NewCustomPaddedLayout(4, 4, 6, 6), content)
	if index%2 == 1 {
		bg := canvas.NewRectangle(color.NRGBA{R: 128, G: 128, B: 128, A: 22})
		bg.CornerRadius = 4
		return container.NewStack(bg, padded)
	}
	return padded
}

func buildDiscoveredByMap(backup []*media.Track) map[string]string {
	m := make(map[string]string)
	for _, t := range backup {
		if t != nil && t.ID != "" && t.DiscoveredBy != "" {
			m[t.ID] = strings.TrimPrefix(t.DiscoveredBy, "@")
		}
	}
	return m
}

func resolveDiscoveredBy(track *media.Track, discoveredMap map[string]string) string {
	if track == nil {
		return ""
	}
	if d := strings.TrimPrefix(strings.TrimSpace(track.DiscoveredBy), "@"); d != "" {
		return d
	}
	if discoveredMap != nil && track.ID != "" {
		return discoveredMap[track.ID]
	}
	return ""
}

func (v *PlayerTabView) renderQueueView(snap queue.QueueSnapshot) {
	discoveredMap := buildDiscoveredByMap(snap.BackupQueue)

	// A. Pending Approvals section (if enabled and non-empty)
	if v.cfg.ApproveRequestsFirst && len(snap.ApprovalQueue) > 0 {
		apprHeader := widget.NewLabelWithStyle(fmt.Sprintf("PENDING APPROVAL (%d)", len(snap.ApprovalQueue)), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		v.contentBox.Add(apprHeader)

		for i, t := range snap.ApprovalQueue {
			track := t
			thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
			titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			subText := fmt.Sprintf("%s • %s • Requested by @%s", track.Artist, track.DurationString(), strings.TrimPrefix(track.Requester, "@"))
			if disc := resolveDiscoveredBy(track, discoveredMap); disc != "" {
				subText += fmt.Sprintf(" • Discovered by @%s", disc)
			}
			subLbl := widget.NewLabel(subText)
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
			v.contentBox.Add(stripedRow(i, row))
		}
		v.contentBox.Add(widget.NewSeparator())
	}

	// B. UP NEXT Section
	upNextHeader := container.NewBorder(
		nil, nil,
		widget.NewLabelWithStyle("UP NEXT", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		NewTooltipIconButton(theme.MoreVerticalIcon(), "Queue options", func() {
			v.showQueueOptionsMenu()
		}),
	)
	v.contentBox.Add(upNextHeader)

	if len(snap.RequestQueue) == 0 {
		isPaused := v.isPausedFn != nil && v.isPausedFn()
		var msg string
		if len(snap.BackupQueue) > 0 {
			if isPaused || snap.CurrentTrack == nil {
				msg = "Your queue is empty. Your backup playlist is loaded and paused — press Play to start. Requests jump in ahead of it."
			} else {
				msg = "Your queue is empty, so your backup playlist is playing. Requests jump in ahead of it."
			}
		} else {
			msg = "Your queue is empty. Configure a backup playlist in Settings or add media above."
		}

		emptyCard := widget.NewCard("", "", container.NewHBox(
			widget.NewIcon(theme.MediaMusicIcon()),
			widget.NewLabel(msg),
		))
		v.contentBox.Add(emptyCard)
	} else {
		for i, t := range snap.RequestQueue {
			idx := i + 1
			track := t
			posLbl := widget.NewLabelWithStyle(fmt.Sprintf("#%d", idx), fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
			thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
			leftBox := container.NewHBox(posLbl, thumb)

			titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			subText := fmt.Sprintf("%s • %s • Requested by @%s", track.Artist, track.DurationString(), strings.TrimPrefix(track.Requester, "@"))
			if disc := resolveDiscoveredBy(track, discoveredMap); disc != "" {
				subText += fmt.Sprintf(" • Discovered by @%s", disc)
			}
			subLbl := widget.NewLabel(subText)
			infoBox := container.NewVBox(titleLbl, subLbl)

			playNowBtn := NewTooltipIconButton(theme.MediaPlayIcon(), "Play now", func() {
				if _, err := v.queueMgr.RemoveRequest(track.ID); err == nil {
					if v.onPlayTrack != nil {
						v.onPlayTrack(track)
					} else {
						v.queueMgr.SetCurrentTrack(track)
						if v.onTrackChanged != nil {
							v.onTrackChanged()
						}
					}
					v.Refresh()
				}
			})

			saveBtn := NewTooltipIconButton(theme.DocumentSaveIcon(), "Save to Backup Playlist", func() {
				if v.onSaveToBackup != nil {
					if err := v.onSaveToBackup(track); err != nil {
						v.addStatusLbl.SetText(fmt.Sprintf("Failed to save to backup: %v", err))
					} else {
						v.addStatusLbl.SetText(fmt.Sprintf("✓ Saved %q to Backup Playlist.", track.Title))
					}
				}
			})

			bumpBtn := NewTooltipIconButton(theme.MoveUpIcon(), "Move to top of Up Next", func() {
				_ = v.queueMgr.BumpToTop(track.ID)
				v.Refresh()
			})

			remBtn := NewTooltipIconButton(theme.DeleteIcon(), "Remove from queue", func() {
				_, _ = v.queueMgr.RemoveRequest(track.ID)
				v.Refresh()
			})

			actions := container.NewHBox(playNowBtn, saveBtn, bumpBtn, remBtn)
			row := container.NewBorder(nil, nil, leftBox, actions, infoBox)
			v.contentBox.Add(stripedRow(i, row))
		}
	}

	v.contentBox.Add(widget.NewSeparator())

	if unplayableCount := v.getUnplayableStore().Count(); unplayableCount > 0 {
		warnIcon := widget.NewIcon(theme.WarningIcon())
		warnLbl := widget.NewLabel(fmt.Sprintf("%d song(s) could not be played (e.g. region or availability issues).", unplayableCount))
		reviewBtn := widget.NewButton("Review & Remove", func() {
			v.viewMode = "unplayable"
			v.Refresh()
		})
		warnBar := container.NewBorder(nil, nil, container.NewHBox(warnIcon, warnLbl), reviewBtn)
		v.contentBox.Add(warnBar)
	}

	// C. THEN FROM YOUR BACKUP PLAYLIST Section
	backupTitle := "THEN FROM YOUR BACKUP PLAYLIST"
	if len(snap.BackupQueue) > 0 {
		backupTitle = fmt.Sprintf("THEN FROM YOUR BACKUP PLAYLIST (%d)", len(snap.BackupQueue))
	}
	backupHeader := container.NewBorder(nil, nil, widget.NewLabelWithStyle(backupTitle, fyne.TextAlignLeading, fyne.TextStyle{Bold: true}), container.NewHBox(v.addLocalBackupBtn, v.reloadBackupBtn))
	v.contentBox.Add(backupHeader)

	if len(snap.BackupQueue) == 0 {
		emptyBackupLbl := widget.NewLabelWithStyle("No backup playlist loaded. Set a YouTube or YouTube Music playlist in Settings.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
		v.contentBox.Add(emptyBackupLbl)
		return
	}

	if v.backupSearchEntry != nil {
		searchRow := container.NewBorder(nil, nil, widget.NewIcon(theme.SearchIcon()), v.backupSearchClearBtn, v.backupSearchEntry)
		v.contentBox.Add(searchRow)
	}

	if v.backupListBox == nil {
		v.backupListBox = container.NewVBox()
	}
	v.renderBackupListLocked(snap)
	v.contentBox.Add(v.backupListBox)
}

// filterBackupTracks returns tracks from backup starting at startIdx that match all
// whitespace-separated query terms (case-insensitive against title, artist, or discoverer).
func filterBackupTracks(backup []*media.Track, startIdx int, query string) []*media.Track {
	total := len(backup)
	if total == 0 {
		return nil
	}
	if startIdx < 0 || startIdx >= total {
		startIdx = 0
	}

	rawTerms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	terms := make([]string, 0, len(rawTerms))
	for _, t := range rawTerms {
		t = strings.TrimPrefix(t, "@")
		if t != "" {
			terms = append(terms, t)
		}
	}

	matches := make([]*media.Track, 0, total)
	for i := 0; i < total; i++ {
		tr := backup[(startIdx+i)%total]
		if tr == nil {
			continue
		}
		if len(terms) == 0 {
			matches = append(matches, tr)
			continue
		}
		haystack := strings.ToLower(tr.Title + " " + tr.Artist + " " + strings.TrimPrefix(tr.DiscoveredBy, "@"))
		allMatch := true
		for _, term := range terms {
			if !strings.Contains(haystack, term) {
				allMatch = false
				break
			}
		}
		if allMatch {
			matches = append(matches, tr)
		}
	}
	return matches
}

func (v *PlayerTabView) refreshBackupList() {
	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()

	if v.backupListBox == nil || v.viewMode != "queue" {
		return
	}
	snap := v.queueMgr.Snapshot()
	v.renderBackupListLocked(snap)
}

func (v *PlayerTabView) renderBackupListLocked(snap queue.QueueSnapshot) {
	if v.backupListBox == nil {
		return
	}
	v.backupListBox.Objects = nil

	if len(snap.BackupQueue) == 0 {
		v.backupListBox.Refresh()
		return
	}

	filterQuery := strings.TrimSpace(v.backupFilter)
	filtered := filterBackupTracks(snap.BackupQueue, snap.BackupIndex, filterQuery)

	if filterQuery != "" {
		if len(filtered) == 0 {
			v.backupListBox.Add(widget.NewLabelWithStyle(
				fmt.Sprintf("No backup songs matching %q.", filterQuery),
				fyne.TextAlignLeading,
				fyne.TextStyle{Italic: true},
			))
			v.backupListBox.Refresh()
			return
		}
		v.backupListBox.Add(widget.NewLabelWithStyle(
			fmt.Sprintf("Found %d matching song(s)", len(filtered)),
			fyne.TextAlignLeading,
			fyne.TextStyle{Italic: true},
		))
	}

	displayLimit := 5
	if filterQuery != "" {
		displayLimit = 25
		if v.showMoreBackup {
			displayLimit = 100
		}
	} else if v.showMoreBackup {
		displayLimit = 25
	}

	for i := 0; i < len(filtered) && i < displayLimit; i++ {
		track := filtered[i]

		thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
		leftBox := thumb

		titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		artistOrReq := track.Artist
		if artistOrReq == "" {
			artistOrReq = track.Requester
		}
		if track.DiscoveredBy != "" {
			if artistOrReq != "" {
				artistOrReq = fmt.Sprintf("%s • Discovered by @%s", artistOrReq, strings.TrimPrefix(track.DiscoveredBy, "@"))
			} else {
				artistOrReq = fmt.Sprintf("Discovered by @%s", strings.TrimPrefix(track.DiscoveredBy, "@"))
			}
		}
		subLbl := widget.NewLabel(artistOrReq)
		infoBox := container.NewVBox(titleLbl, subLbl)

		// Play immediately from backup playlist
		playNowBtn := NewTooltipIconButton(theme.MediaPlayIcon(), "Play now", func() {
			copyTrack := *track
			if v.onPlayTrack != nil {
				v.onPlayTrack(&copyTrack)
			} else {
				v.queueMgr.SetCurrentTrack(&copyTrack)
				if v.onTrackChanged != nil {
					v.onTrackChanged()
				}
			}
			v.Refresh()
		})

		// "+" icon to add this backup song straight to the UP NEXT requests queue
		addUpNextBtn := NewTooltipIconButton(theme.ContentAddIcon(), "Add to Up Next", func() {
			copyTrack := *track
			copyTrack.Requester = "Streamer"
			pos := v.queueMgr.AddStreamerRequest(&copyTrack)
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Jumped %q into Up Next queue (#%d).", track.Title, pos))
			v.Refresh()
		})

		remBackupBtn := NewTooltipIconButton(theme.DeleteIcon(), "Remove from Backup Playlist", func() {
			target := track.ID
			if target == "" {
				target = track.WebpageURL
			}
			if target == "" {
				target = track.StreamURL
			}
			if v.onRemoveBackupTrack != nil {
				_ = v.onRemoveBackupTrack(target)
			} else {
				v.queueMgr.RemoveBackupTrack(target)
			}
			v.addStatusLbl.SetText(fmt.Sprintf("Removed %q from Backup Playlist.", track.Title))
			v.Refresh()
		})

		actions := container.NewHBox(playNowBtn, addUpNextBtn, remBackupBtn)
		row := container.NewBorder(nil, nil, leftBox, actions, infoBox)
		v.backupListBox.Add(stripedRow(i, row))
	}

	collapseThreshold := 5
	if filterQuery != "" {
		collapseThreshold = 25
	}
	if len(filtered) > collapseThreshold {
		moreBtnText := "Show more"
		if v.showMoreBackup {
			moreBtnText = "Show less"
		}
		showMoreBtn := widget.NewButton(moreBtnText, func() {
			v.showMoreBackup = !v.showMoreBackup
			v.refreshBackupList()
		})
		v.backupListBox.Add(container.NewCenter(showMoreBtn))
	}
	v.backupListBox.Refresh()
}

func (v *PlayerTabView) renderHistoryView(snap queue.QueueSnapshot) {
	histHeader := widget.NewLabelWithStyle("PLAYED HISTORY", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	v.contentBox.Add(histHeader)

	if len(snap.History) == 0 {
		v.contentBox.Add(widget.NewLabelWithStyle("No previously played songs yet.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
		return
	}

	discoveredMap := buildDiscoveredByMap(snap.BackupQueue)
	for i, t := range snap.History {
		track := t
		thumb := NewThumbnailImage(track.ThumbnailURL, 48, 36)
		titleLbl := widget.NewLabelWithStyle(track.Title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
		var credit string
		disc := resolveDiscoveredBy(track, discoveredMap)
		if track.IsBackup {
			if disc != "" {
				credit = fmt.Sprintf("Discovered by @%s", disc)
			} else {
				credit = "Backup Playlist"
			}
		} else {
			requester := track.Requester
			if requester == "" {
				requester = "Backup Playlist"
			}
			credit = fmt.Sprintf("Requested by @%s", strings.TrimPrefix(requester, "@"))
			if disc != "" {
				credit += fmt.Sprintf(" • Discovered by @%s", disc)
			}
		}
		subLbl := widget.NewLabel(fmt.Sprintf("%s • %s • %s", track.Artist, track.DurationString(), credit))
		infoBox := container.NewVBox(titleLbl, subLbl)

		requeueBtn := widget.NewButtonWithIcon("Re-queue", theme.MediaReplayIcon(), func() {
			copyTrack := *track
			copyTrack.Requester = "Streamer"
			pos := v.queueMgr.AddStreamerRequest(&copyTrack)
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Re-queued %q to Up Next (#%d).", track.Title, pos))
			v.Refresh()
		})

		saveBackupBtn := widget.NewButtonWithIcon("Save to Backup", theme.DocumentSaveIcon(), func() {
			if v.onSaveToBackup != nil {
				if err := v.onSaveToBackup(track); err != nil {
					v.addStatusLbl.SetText(fmt.Sprintf("Failed to save to backup: %v", err))
				} else {
					v.addStatusLbl.SetText(fmt.Sprintf("✓ Saved %q to Backup Playlist.", track.Title))
				}
			}
		})

		actions := container.NewHBox(saveBackupBtn, requeueBtn)
		row := container.NewBorder(nil, nil, thumb, actions, infoBox)
		v.contentBox.Add(stripedRow(i, row))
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

func (v *PlayerTabView) triggerReloadBackup() {
	if v.reloadBackupBtn != nil {
		v.reloadBackupBtn.Disable()
	}
	v.addStatusLbl.SetText("Reloading backup playlist...")

	if v.onReloadBackup != nil {
		v.onReloadBackup(func(count int, err error) {
			fyne.Do(func() {
				if v.reloadBackupBtn != nil {
					v.reloadBackupBtn.Enable()
				}
				if err != nil {
					v.addStatusLbl.SetText(fmt.Sprintf("Failed to reload backup playlist: %v", err))
				} else {
					v.addStatusLbl.SetText(fmt.Sprintf("✓ Reloaded backup playlist (%d songs).", count))
				}
				v.Refresh()
			})
		})
		return
	}

	// Standalone fallback
	urls := v.cfg.AllBackupPlaylistURLs()
	if len(urls) == 0 {
		cached, err := media.LoadBackupPlaylistCache()
		if err == nil && len(cached) > 0 {
			merged := mergeBackupTrackSlices(v.queueMgr.Snapshot().BackupQueue, cached)
			v.queueMgr.SetBackupPlaylist(merged, v.cfg.ShuffleBackup)
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Loaded %d cached backup songs.", len(merged)))
		} else {
			v.addStatusLbl.SetText("No backup playlist URL configured — set a YouTube or YouTube Music playlist in Settings.")
		}
		if v.reloadBackupBtn != nil {
			v.reloadBackupBtn.Enable()
		}
		v.Refresh()
		return
	}

	go func() {
		var allTracks []*media.Track
		var lastErr error
		anySuccess := false
		for _, url := range urls {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			tracks, err := v.resolver.FetchPlaylist(ctx, url)
			cancel()
			if err != nil {
				lastErr = err
				continue
			}
			anySuccess = true
			allTracks = append(allTracks, tracks...)
		}
		fyne.Do(func() {
			if v.reloadBackupBtn != nil {
				v.reloadBackupBtn.Enable()
			}
			if !anySuccess && lastErr != nil {
				v.addStatusLbl.SetText(fmt.Sprintf("Failed to reload backup playlist: %v", lastErr))
				v.Refresh()
				return
			}
			playable, bad := media.PartitionPlaylistTracks(allTracks)
			if len(bad) > 0 {
				v.getUnplayableStore().RecordBatch(bad)
			}
			merged := mergeBackupTrackSlices(v.queueMgr.Snapshot().BackupQueue, playable)
			_ = media.SaveBackupPlaylistCache(merged)
			v.queueMgr.SetBackupPlaylist(merged, v.cfg.ShuffleBackup)
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Reloaded backup playlist (%d songs).", len(merged)))
			v.Refresh()
		})
	}()
}

func (v *PlayerTabView) renderUnplayableView() {
	store := v.getUnplayableStore()
	items := store.List()

	headerLbl := widget.NewLabelWithStyle(fmt.Sprintf("UNPLAYABLE SONGS (%d)", len(items)), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	var headerRow fyne.CanvasObject
	if len(items) > 0 {
		requeueAllBtn := widget.NewButtonWithIcon("Re-queue All", theme.MediaReplayIcon(), func() {
			requeued := 0
			for _, it := range items {
				if v.queueMgr != nil && (it.ID != "" || it.WebpageURL != "") {
					req := &media.Track{
						ID:           it.ID,
						Title:        it.Title,
						Artist:       it.Artist,
						ThumbnailURL: it.ThumbnailURL,
						WebpageURL:   it.WebpageURL,
						Requester:    it.Requester,
						AddedAt:      time.Now(),
					}
					if req.Requester == "" {
						req.Requester = "Streamer"
					}
					_ = v.queueMgr.AddStreamerRequest(req)
					requeued++
				}
			}
			store.Clear()
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Re-queued %d track(s) from unplayable list.", requeued))
			v.Refresh()
		})
		copyBtn := widget.NewButtonWithIcon("Copy List", theme.ContentCopyIcon(), func() {
			text := store.FormatPlainTextList()
			if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
				app.Clipboard().SetContent(text)
			}
			v.addStatusLbl.SetText("✓ Copied unplayable songs list to clipboard.")
		})
		clearBtn := widget.NewButtonWithIcon("Clear All", theme.DeleteIcon(), func() {
			store.Clear()
			v.addStatusLbl.SetText("Cleared unplayable songs list.")
			v.Refresh()
		})
		headerRow = container.NewBorder(nil, nil, headerLbl, container.NewHBox(requeueAllBtn, copyBtn, clearBtn))
	} else {
		headerRow = headerLbl
	}
	v.contentBox.Add(headerRow)

	subLbl := widget.NewLabel("Songs that failed to play (e.g. region restrictions, unavailable, deleted, or private videos) are listed here so you can remove them from your YouTube playlist and click Reload, or remove/block them below.")
	subLbl.Wrapping = fyne.TextWrapWord
	v.contentBox.Add(subLbl)
	v.contentBox.Add(widget.NewSeparator())

	if len(items) == 0 {
		v.contentBox.Add(widget.NewLabelWithStyle("No unplayable songs recorded.", fyne.TextAlignCenter, fyne.TextStyle{Italic: true}))
		return
	}

	for i, item := range items {
		it := item
		thumb := NewThumbnailImage(it.ThumbnailURL, 48, 36)

		title := it.Title
		if title == "" {
			title = it.ID
		}
		titleLbl := widget.NewLabelWithStyle(title, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

		source := "Queue"
		if it.IsBackup {
			source = "Backup Playlist"
		} else if it.Requester != "" {
			source = "@" + it.Requester
		}

		metaParts := make([]string, 0, 3)
		if it.Artist != "" {
			metaParts = append(metaParts, it.Artist)
		}
		metaParts = append(metaParts, source)
		if it.ID != "" {
			metaParts = append(metaParts, it.ID)
		}
		metaLbl := widget.NewLabel(strings.Join(metaParts, " • "))

		reasonText := fmt.Sprintf("Reason: %s", it.Reason)
		if it.FailCount > 1 {
			reasonText += fmt.Sprintf(" (Failed x%d)", it.FailCount)
		}
		reasonLbl := widget.NewLabel(reasonText)
		reasonLbl.Wrapping = fyne.TextWrapWord

		infoBox := container.NewVBox(titleLbl, metaLbl, reasonLbl)

		copyURLBtn := NewTooltipIconButton(theme.ContentCopyIcon(), "Copy YouTube URL", func() {
			webURL := it.WebpageURL
			if webURL == "" && it.ID != "" {
				webURL = "https://www.youtube.com/watch?v=" + it.ID
			}
			if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
				app.Clipboard().SetContent(webURL)
			}
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Copied URL for %q to clipboard.", title))
		})

		restoreBtn := widget.NewButtonWithIcon("Re-queue", theme.MediaReplayIcon(), func() {
			if v.queueMgr != nil && (it.ID != "" || it.WebpageURL != "") {
				req := &media.Track{
					ID:           it.ID,
					Title:        it.Title,
					Artist:       it.Artist,
					ThumbnailURL: it.ThumbnailURL,
					WebpageURL:   it.WebpageURL,
					Requester:    it.Requester,
					AddedAt:      time.Now(),
				}
				if req.Requester == "" {
					req.Requester = "Streamer"
				}
				_ = v.queueMgr.AddStreamerRequest(req)
			}
			if it.ID != "" {
				store.Remove(it.ID)
			} else if it.WebpageURL != "" {
				store.Remove(it.WebpageURL)
			}
			v.addStatusLbl.SetText(fmt.Sprintf("✓ Re-queued %q.", title))
			v.Refresh()
		})

		blockBtn := widget.NewButtonWithIcon("Block", theme.CancelIcon(), func() {
			target := it.ID
			if target == "" {
				target = it.WebpageURL
			}
			if target != "" && !v.cfg.IsVideoBlacklisted(it.ID, it.WebpageURL) {
				v.cfg.VideoBlacklist = append(v.cfg.VideoBlacklist, target)
				_ = v.cfg.Save()
			}
			if v.onRemoveBackupTrack != nil && target != "" {
				_ = v.onRemoveBackupTrack(target)
			} else {
				if it.ID != "" {
					v.queueMgr.RemoveBackupTrack(it.ID)
					_ = media.RemoveTrackFromBackupCache(it.ID)
				} else if it.WebpageURL != "" {
					v.queueMgr.RemoveBackupTrack(it.WebpageURL)
					_ = media.RemoveTrackFromBackupCache(it.WebpageURL)
				}
			}
			if it.ID != "" {
				store.Remove(it.ID)
			} else if it.WebpageURL != "" {
				store.Remove(it.WebpageURL)
			}
			if v.onBlacklistChanged != nil {
				v.onBlacklistChanged()
			}
			v.addStatusLbl.SetText(fmt.Sprintf("Blocked and removed %q.", title))
			v.Refresh()
		})

		removeBtn := widget.NewButtonWithIcon("Remove", theme.DeleteIcon(), func() {
			target := it.ID
			if target == "" {
				target = it.WebpageURL
			}
			if v.onRemoveBackupTrack != nil && target != "" {
				_ = v.onRemoveBackupTrack(target)
			} else {
				if it.ID != "" {
					v.queueMgr.RemoveBackupTrack(it.ID)
					_ = media.RemoveTrackFromBackupCache(it.ID)
				} else if it.WebpageURL != "" {
					v.queueMgr.RemoveBackupTrack(it.WebpageURL)
					_ = media.RemoveTrackFromBackupCache(it.WebpageURL)
				}
			}
			if it.ID != "" {
				store.Remove(it.ID)
			} else if it.WebpageURL != "" {
				store.Remove(it.WebpageURL)
			}
			v.addStatusLbl.SetText(fmt.Sprintf("Removed %q from unplayable list.", title))
			v.Refresh()
		})

		actions := container.NewHBox(copyURLBtn, restoreBtn, blockBtn, removeBtn)
		row := container.NewBorder(nil, nil, thumb, actions, infoBox)
		v.contentBox.Add(stripedRow(i, row))
	}
}
