package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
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

// SettingsTabView provides the complete StreamElements MediaRequest settings configuration UI.
type SettingsTabView struct {
	window   fyne.Window
	cfg      *config.Config
	queueMgr *queue.Manager
	player   *audio.StreamPlayer
	resolver media.Resolver

	// General
	acceptingCheck *widget.Check
	requestModeRad *widget.RadioGroup
	approveCheck   *widget.Check

	// Queue & Limits
	queueLimitEntry   *ScrollFriendlyEntry
	maxDurMinEntry    *ScrollFriendlyEntry
	maxDurSecEntry    *ScrollFriendlyEntry
	maxFreePerUserEnt *ScrollFriendlyEntry
	maxPaidPerUserEnt *ScrollFriendlyEntry

	// Backup Playlist
	backupUrlEntry   *ScrollFriendlyEntry
	backupLoadBtn    *widget.Button
	backupClearBtn   *widget.Button
	backupStatusLbl  *widget.Label
	backupShuffleChk *widget.Check
	requestsCutInChk *widget.Check

	// Chat & Loyalty
	loyaltyCostEntry *ScrollFriendlyEntry
	subDiscountEntry *ScrollFriendlyEntry
	minUserLevelSel  *ScrollFriendlySelect
	exemptLevelSel   *ScrollFriendlySelect
	skipVotingCheck  *widget.Check
	votesReqEntry    *ScrollFriendlyEntry

	// Player
	autoplayCheck    *widget.Check
	delayVideosEnt   *ScrollFriendlyEntry
	deviceSelect         *ScrollFriendlySelect
	deviceRefreshBtn     *TooltipButton
	deviceMap            map[string]string // friendly name -> device ID hex
	suppressDeviceChange bool

	// Content Filters
	limitToMusicChk *widget.Check
	autoFilterSel   *ScrollFriendlySelect
	streamLocEntry  *ScrollFriendlyEntry
	blacklistEntry  *ScrollFriendlyEntry
	blacklistBox    *fyne.Container
	bannedTagEntry  *ScrollFriendlyEntry
	bannedTagsBox   *fyne.Container

	// Banned Users
	bannedUsersBox *fyne.Container

	saveBtn        *widget.Button
	onSave         func()
	onImportBackup func(url string, onDone func(added int, total int, err error))
	onClearBackup  func() error
	refreshMu      sync.Mutex
}

// SetOnImportBackup sets the callback to perform a one-time backup playlist import from settings.
func (v *SettingsTabView) SetOnImportBackup(fn func(url string, onDone func(added int, total int, err error))) {
	v.onImportBackup = fn
}

// SetOnClearBackup sets the callback to clear the backup playlist database and queue.
func (v *SettingsTabView) SetOnClearBackup(fn func() error) {
	v.onClearBackup = fn
}

// NewSettingsTabView creates a new settings tab view.
func NewSettingsTabView(w fyne.Window, cfg *config.Config, qm *queue.Manager, p *audio.StreamPlayer, res media.Resolver, onSave func()) *SettingsTabView {
	return &SettingsTabView{
		window:    w,
		cfg:       cfg,
		queueMgr:  qm,
		player:    p,
		resolver:  res,
		deviceMap: make(map[string]string),
		onSave:    onSave,
	}
}

// Build constructs the settings form layout matching the reference screenshots.
func (v *SettingsTabView) Build() fyne.CanvasObject {
	v.deviceMap = make(map[string]string)

	// 1. Requests Header & Mode
	v.acceptingCheck = widget.NewCheck("Accepting requests", func(b bool) {
		v.cfg.AcceptingRequests = b
		v.autoSave()
	})
	v.acceptingCheck.SetChecked(v.cfg.AcceptingRequests)

	v.requestModeRad = widget.NewRadioGroup([]string{
		"Free (In chat with !sr)",
		"With a tip / Channel Points",
		"Both",
	}, func(s string) {
		switch {
		case strings.HasPrefix(s, "Free"):
			v.cfg.RequestMode = config.RequestModeFree
		case strings.HasPrefix(s, "With a tip"):
			v.cfg.RequestMode = config.RequestModePoints
		default:
			v.cfg.RequestMode = config.RequestModeBoth
		}
		v.autoSave()
	})
	switch v.cfg.RequestMode {
	case config.RequestModePoints:
		v.requestModeRad.SetSelected("With a tip / Channel Points")
	case config.RequestModeBoth:
		v.requestModeRad.SetSelected("Both")
	default:
		v.requestModeRad.SetSelected("Free (In chat with !sr)")
	}

	v.approveCheck = widget.NewCheck("Approve requests first (Requests wait for you or a mod before joining queue)", func(b bool) {
		v.cfg.ApproveRequestsFirst = b
		v.autoSave()
	})
	v.approveCheck.SetChecked(v.cfg.ApproveRequestsFirst)

	requestsCard := widget.NewCard("Requests", "How viewers can request, and whether you check each request first", container.NewVBox(
		v.acceptingCheck,
		v.requestModeRad,
		v.approveCheck,
	))

	// 2. Queue and Limits
	v.queueLimitEntry = NewScrollEntry()
	v.queueLimitEntry.SetText(strconv.Itoa(v.cfg.QueueLimit))

	v.maxDurMinEntry = NewScrollEntry()
	v.maxDurMinEntry.SetText(strconv.Itoa(v.cfg.MaxFreeDurationMinutes))

	v.maxDurSecEntry = NewScrollEntry()
	v.maxDurSecEntry.SetText(strconv.Itoa(v.cfg.MaxFreeDurationSeconds))

	v.maxFreePerUserEnt = NewScrollEntry()
	v.maxFreePerUserEnt.SetText(strconv.Itoa(v.cfg.MaxFreeRequestsPerUser))

	v.maxPaidPerUserEnt = NewScrollEntry()
	v.maxPaidPerUserEnt.SetText(strconv.Itoa(v.cfg.MaxPaidRequestsPerUser))

	limitsForm := widget.NewForm(
		widget.NewFormItem("Queue limit (songs):", v.queueLimitEntry),
		widget.NewFormItem("Max duration (Minutes):", v.maxDurMinEntry),
		widget.NewFormItem("Max duration (Seconds):", v.maxDurSecEntry),
		widget.NewFormItem("Max free requests per user:", v.maxFreePerUserEnt),
		widget.NewFormItem("Max paid requests per user:", v.maxPaidPerUserEnt),
	)
	limitsCard := widget.NewCard("Queue and limits", "How long the queue can get, how long a request can run, and how many each viewer gets", limitsForm)

	// 3. Backup Playlist
	v.backupUrlEntry = NewScrollEntry()
	v.backupUrlEntry.SetPlaceHolder("Paste a YouTube or YouTube Music playlist URL to import once...")
	v.backupUrlEntry.OnSubmitted = func(_ string) {
		v.loadBackupPlaylist()
	}

	v.backupStatusLbl = widget.NewLabel("")

	v.backupLoadBtn = widget.NewButtonWithIcon("Import Playlist", theme.ContentAddIcon(), func() {
		v.loadBackupPlaylist()
	})
	v.backupLoadBtn.Importance = widget.HighImportance

	v.backupClearBtn = widget.NewButtonWithIcon("Clear Backup Playlist", theme.DeleteIcon(), func() {
		v.confirmAndClearBackupPlaylist()
	})
	v.backupClearBtn.Importance = widget.DangerImportance

	v.backupShuffleChk = widget.NewCheck("Shuffle (Pick backup songs in random order)", func(b bool) {
		v.cfg.ShuffleBackup = b
		v.autoSave()
	})
	v.backupShuffleChk.SetChecked(v.cfg.ShuffleBackup)

	v.requestsCutInChk = widget.NewCheck("Requests cut in (Skip backup list mid-track upon incoming request)", func(b bool) {
		v.cfg.RequestsCutIn = b
		v.autoSave()
	})
	v.requestsCutInChk.SetChecked(v.cfg.RequestsCutIn)

	backupDescLbl := widget.NewLabel("Import songs once from a YouTube or YouTube Music playlist into your local backlog database. Playlist URLs are not saved or re-synced on startup.")
	backupDescLbl.Wrapping = fyne.TextWrapWord

	backupBox := container.NewVBox(
		backupDescLbl,
		v.backupUrlEntry,
		container.NewHBox(v.backupLoadBtn, v.backupClearBtn),
		v.backupStatusLbl,
		widget.NewSeparator(),
		v.backupShuffleChk,
		v.requestsCutInChk,
	)
	backupCard := widget.NewCard("Backup playlist", "Plays when the queue is empty, so the stream is never silent", backupBox)

	// 4. Chat and Loyalty
	v.loyaltyCostEntry = NewScrollEntry()
	v.loyaltyCostEntry.SetText(strconv.Itoa(v.cfg.LoyaltyCost))

	v.subDiscountEntry = NewScrollEntry()
	v.subDiscountEntry.SetText(strconv.Itoa(v.cfg.SubscriberDiscount))

	roles := []string{
		config.UserLevelEveryone,
		config.UserLevelRegular,
		config.UserLevelSubscriber,
		config.UserLevelVIP,
		config.UserLevelModerator,
		config.UserLevelBroadcaster,
	}

	v.minUserLevelSel = NewScrollSelect(roles, func(s string) {
		v.cfg.MinimumUserLevel = s
		v.autoSave()
	})
	v.minUserLevelSel.SetSelected(v.cfg.MinimumUserLevel)

	v.exemptLevelSel = NewScrollSelect(roles[2:], func(s string) {
		v.cfg.ExemptUserLevel = s
		v.autoSave()
	})
	v.exemptLevelSel.SetSelected(v.cfg.ExemptUserLevel)

	v.skipVotingCheck = widget.NewCheck("Enable skip voting (Viewers can vote in chat to skip the current song)", func(b bool) {
		v.cfg.EnableSkipVoting = b
		v.autoSave()
	})
	v.skipVotingCheck.SetChecked(v.cfg.EnableSkipVoting)

	v.votesReqEntry = NewScrollEntry()
	v.votesReqEntry.SetText(strconv.Itoa(v.cfg.VotesRequired))

	loyaltyForm := widget.NewForm(
		widget.NewFormItem("Loyalty points cost:", v.loyaltyCostEntry),
		widget.NewFormItem("Subscriber discount (%):", v.subDiscountEntry),
		widget.NewFormItem("Minimum user level:", v.minUserLevelSel),
		widget.NewFormItem("Exempt user level:", v.exemptLevelSel),
		widget.NewFormItem("Skip voting:", v.skipVotingCheck),
		widget.NewFormItem("Votes required:", v.votesReqEntry),
	)
	loyaltyCard := widget.NewCard("Chat and loyalty", "Who can use !sr in chat, what it costs, and skip voting", loyaltyForm)

	// 5. Player Settings (Device Selection!)
	v.autoplayCheck = widget.NewCheck("Autoplay media", func(b bool) {
		v.cfg.Autoplay = b
		v.autoSave()
	})
	v.autoplayCheck.SetChecked(v.cfg.Autoplay)

	v.delayVideosEnt = NewScrollEntry()
	v.delayVideosEnt.SetText(strconv.Itoa(v.cfg.DelayBetweenVideos))

	v.deviceSelect = NewScrollSelect([]string{"Default Audio Device"}, func(s string) {
		if v.suppressDeviceChange {
			return
		}
		idHex := v.deviceMap[s]
		v.cfg.AudioDeviceName = s
		v.cfg.AudioDeviceID = idHex
		_ = v.player.SwitchDevice(idHex)
		v.autoSave()
	})

	v.deviceRefreshBtn = NewTooltipIconButton(theme.ViewRefreshIcon(), "Refresh audio devices", func() {
		v.refreshAudioDevices()
	})

	deviceTestBtn := widget.NewButtonWithIcon("Test", theme.MediaPlayIcon(), func() {
		if err := v.player.PlayTestChime(); err != nil {
			dialog.ShowError(err, v.window)
		}
	})

	deviceRow := container.NewBorder(nil, nil, nil, container.NewHBox(v.deviceRefreshBtn, deviceTestBtn), v.deviceSelect)
	v.refreshAudioDevices()

	playerForm := widget.NewForm(
		widget.NewFormItem("Autoplay media:", v.autoplayCheck),
		widget.NewFormItem("Delay between videos (seconds):", v.delayVideosEnt),
		widget.NewFormItem("Sound Output Device:", deviceRow),
	)
	playerCard := widget.NewCard("Player", "How the player moves from one song to the next and audio routing", playerForm)

	// 6. Content Filters
	v.limitToMusicChk = widget.NewCheck("Limit to music (Only videos in YouTube's Music category can be requested)", func(b bool) {
		v.cfg.LimitToMusic = b
		v.autoSave()
	})
	v.limitToMusicChk.SetChecked(v.cfg.LimitToMusic)

	v.autoFilterSel = NewScrollSelect([]string{
		config.AutoFilterOff,
		config.AutoFilterLow + " (65%+ rating, 5k+ views)",
		config.AutoFilterMedium + " (25k+ views)",
		config.AutoFilterHigh + " (100k+ views)",
	}, func(s string) {
		switch {
		case strings.HasPrefix(s, config.AutoFilterOff):
			v.cfg.AutoFilter = config.AutoFilterOff
		case strings.HasPrefix(s, config.AutoFilterMedium):
			v.cfg.AutoFilter = config.AutoFilterMedium
		case strings.HasPrefix(s, config.AutoFilterHigh):
			v.cfg.AutoFilter = config.AutoFilterHigh
		default:
			v.cfg.AutoFilter = config.AutoFilterLow
		}
		v.autoSave()
	})
	switch v.cfg.AutoFilter {
	case config.AutoFilterOff:
		v.autoFilterSel.SetSelected(config.AutoFilterOff)
	case config.AutoFilterMedium:
		v.autoFilterSel.SetSelected(config.AutoFilterMedium + " (25k+ views)")
	case config.AutoFilterHigh:
		v.autoFilterSel.SetSelected(config.AutoFilterHigh + " (100k+ views)")
	default:
		v.autoFilterSel.SetSelected(config.AutoFilterLow + " (65%+ rating, 5k+ views)")
	}

	v.streamLocEntry = NewScrollEntry()
	v.streamLocEntry.SetPlaceHolder("Type country code (e.g. US, Any)")
	v.streamLocEntry.SetText(v.cfg.StreamLocation)

	// Video Blacklist UI
	v.blacklistEntry = NewScrollEntry()
	v.blacklistEntry.SetPlaceHolder("Enter YouTube URL or Video ID and click Add...")
	v.blacklistBox = container.NewVBox()
	v.refreshBlacklistBox()

	addBlacklistBtn := widget.NewButtonWithIcon("Add Blacklist", theme.ContentAddIcon(), func() {
		text := strings.TrimSpace(v.blacklistEntry.Text)
		if text != "" {
			v.cfg.VideoBlacklist = append(v.cfg.VideoBlacklist, text)
			v.blacklistEntry.SetText("")
			v.refreshBlacklistBox()
			v.autoSave()
		}
	})
	blacklistInput := container.NewBorder(nil, nil, nil, addBlacklistBtn, v.blacklistEntry)

	// Banned Tags UI
	v.bannedTagEntry = NewScrollEntry()
	v.bannedTagEntry.SetPlaceHolder("Enter tag (e.g. 4chan, troll) and click Add...")
	v.bannedTagsBox = container.NewVBox()
	v.refreshBannedTagsBox()

	addTagBtn := widget.NewButtonWithIcon("Add Tag", theme.ContentAddIcon(), func() {
		tag := strings.TrimSpace(v.bannedTagEntry.Text)
		if tag != "" {
			v.cfg.BannedTags = append(v.cfg.BannedTags, tag)
			v.bannedTagEntry.SetText("")
			v.refreshBannedTagsBox()
			v.autoSave()
		}
	})
	tagInput := container.NewBorder(nil, nil, nil, addTagBtn, v.bannedTagEntry)

	filtersBox := container.NewVBox(
		v.limitToMusicChk,
		widget.NewLabel("Auto Filter:"),
		v.autoFilterSel,
		widget.NewLabel("Stream Location:"),
		v.streamLocEntry,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Video Blacklist", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		blacklistInput,
		v.blacklistBox,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Banned Tags", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		tagInput,
		v.bannedTagsBox,
	)
	filtersCard := widget.NewCard("Content filters", "What viewers can request. Filtered requests never reach your queue", filtersBox)

	// 7. Banned Users
	v.bannedUsersBox = container.NewVBox()
	v.refreshBannedUsersBox()
	bannedCard := widget.NewCard("Banned users", "Ban someone from a row on the Player tab. Remove them here to unban", v.bannedUsersBox)

	// 8. Updates & Version
	versionLbl := widget.NewLabel("Current Version: v" + AppVersion)
	updateStatusLbl := widget.NewLabel("")
	checkOnStartupChk := widget.NewCheck("Check for updates automatically on startup", func(b bool) {
		v.cfg.Update.CheckOnStartup = b
		v.autoSave()
	})
	checkOnStartupChk.SetChecked(v.cfg.Update.CheckOnStartup)

	checkNowBtn := widget.NewButtonWithIcon("Check for Updates Now", theme.ViewRefreshIcon(), func() {
		TriggerManualUpdateCheck(v.window, v.cfg, func(msg string) {
			updateStatusLbl.SetText(msg)
		})
	})
	updatesBox := container.NewVBox(
		versionLbl,
		checkOnStartupChk,
		container.NewHBox(checkNowBtn, updateStatusLbl),
	)
	updatesCard := widget.NewCard("Updates & Version", "Self-updating and GitHub Releases version check", updatesBox)

	// Save Button
	v.saveBtn = widget.NewButtonWithIcon("Save All Settings", theme.DocumentSaveIcon(), func() {
		v.applyEntriesToConfig()
		if err := v.cfg.Save(); err != nil {
			dialog.ShowError(err, v.window)
		} else {
			dialog.ShowInformation("Saved", "Settings successfully saved to disk.", v.window)
			if v.onSave != nil {
				v.onSave()
			}
		}
	})
	v.saveBtn.Importance = widget.HighImportance

	content := container.NewVBox(
		requestsCard,
		limitsCard,
		backupCard,
		loyaltyCard,
		playerCard,
		filtersCard,
		bannedCard,
		updatesCard,
		v.saveBtn,
	)

	scroll := container.NewVScroll(content)
	AttachParentScroll(content, scroll)
	return scroll
}

func (v *SettingsTabView) refreshAudioDevices() {
	devices, err := audio.EnumeratePlaybackDevices()
	if err != nil {
		return
	}

	names := []string{"Default Audio Device"}
	v.deviceMap = map[string]string{"Default Audio Device": ""}

	selectedName := ""
	if v.cfg.AudioDeviceID == "" {
		selectedName = "Default Audio Device"
	}
	for _, d := range devices {
		if strings.TrimSpace(d.Name) == "" {
			continue
		}
		if _, exists := v.deviceMap[d.Name]; !exists {
			names = append(names, d.Name)
			v.deviceMap[d.Name] = d.ID
		}
		if selectedName == "" && audio.MatchHexDeviceIDStrings(d.ID, v.cfg.AudioDeviceID) {
			selectedName = d.Name
		}
	}

	if selectedName == "" {
		selectedName = "Default Audio Device"
	}

	if v.deviceSelect != nil {
		v.suppressDeviceChange = true
		v.deviceSelect.Options = names
		v.deviceSelect.SetSelected(selectedName)
		v.deviceSelect.Refresh()
		v.suppressDeviceChange = false
	}
}

func (v *SettingsTabView) refreshBlacklistBox() {
	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()
	v.refreshBlacklistBoxLocked()
}

func (v *SettingsTabView) refreshBlacklistBoxLocked() {
	if v.blacklistBox == nil {
		return
	}
	v.blacklistBox.Objects = nil
	if len(v.cfg.VideoBlacklist) == 0 {
		v.blacklistBox.Add(widget.NewLabelWithStyle("No blacklisted videos.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}))
	} else {
		for i, item := range v.cfg.VideoBlacklist {
			idx := i
			val := item
			lbl := widget.NewLabel(val)
			delBtn := NewTooltipIconButton(theme.DeleteIcon(), "Remove from blacklisted videos", func() {
				v.cfg.VideoBlacklist = append(v.cfg.VideoBlacklist[:idx], v.cfg.VideoBlacklist[idx+1:]...)
				v.refreshBlacklistBox()
				v.autoSave()
			})
			row := container.NewBorder(nil, nil, nil, delBtn, lbl)
			v.blacklistBox.Add(row)
		}
	}
	v.blacklistBox.Refresh()
}

func (v *SettingsTabView) refreshBannedTagsBox() {
	if v.bannedTagsBox == nil {
		return
	}
	v.bannedTagsBox.Objects = nil
	if len(v.cfg.BannedTags) == 0 {
		v.bannedTagsBox.Add(widget.NewLabelWithStyle("No banned tags.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}))
	} else {
		for i, item := range v.cfg.BannedTags {
			idx := i
			val := item
			lbl := widget.NewLabel("#" + val)
			delBtn := NewTooltipIconButton(theme.DeleteIcon(), "Remove banned tag", func() {
				v.cfg.BannedTags = append(v.cfg.BannedTags[:idx], v.cfg.BannedTags[idx+1:]...)
				v.refreshBannedTagsBox()
				v.autoSave()
			})
			row := container.NewBorder(nil, nil, nil, delBtn, lbl)
			v.bannedTagsBox.Add(row)
		}
	}
	v.bannedTagsBox.Refresh()
}

func (v *SettingsTabView) refreshBannedUsersBox() {
	if v.bannedUsersBox == nil {
		return
	}
	v.bannedUsersBox.Objects = nil
	if len(v.cfg.BannedUsers) == 0 {
		v.bannedUsersBox.Add(widget.NewLabelWithStyle("No banned users.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true}))
	} else {
		for i, u := range v.cfg.BannedUsers {
			idx := i
			user := u
			lbl := widget.NewLabel("@" + user)
			unbanBtn := widget.NewButtonWithIcon("Unban", theme.CancelIcon(), func() {
				v.cfg.BannedUsers = append(v.cfg.BannedUsers[:idx], v.cfg.BannedUsers[idx+1:]...)
				v.refreshBannedUsersBox()
				v.autoSave()
			})
			row := container.NewBorder(nil, nil, nil, unbanBtn, lbl)
			v.bannedUsersBox.Add(row)
		}
	}
	v.bannedUsersBox.Refresh()
}

func (v *SettingsTabView) loadBackupPlaylist() {
	url := strings.TrimSpace(v.backupUrlEntry.Text)
	if url == "" {
		v.backupStatusLbl.SetText("Enter a YouTube or YouTube Music playlist URL to import.")
		return
	}

	v.backupLoadBtn.Disable()
	if v.backupClearBtn != nil {
		v.backupClearBtn.Disable()
	}
	v.backupStatusLbl.SetText("Importing playlist...")

	if v.onImportBackup != nil {
		v.onImportBackup(url, func(added int, total int, err error) {
			fyne.Do(func() {
				v.backupLoadBtn.Enable()
				if v.backupClearBtn != nil {
					v.backupClearBtn.Enable()
				}
				if err != nil {
					v.backupStatusLbl.SetText(fmt.Sprintf("Failed to import playlist: %v", err))
					dialog.ShowError(err, v.window)
					return
				}
				v.backupUrlEntry.SetText("")
				if added > 0 {
					v.backupStatusLbl.SetText(fmt.Sprintf("✓ Imported %d new song(s) (%d total in Backup Playlist).", added, total))
				} else {
					v.backupStatusLbl.SetText(fmt.Sprintf("✓ All songs already in Backup Playlist (%d total).", total))
				}
				if v.onSave != nil {
					v.onSave()
				}
			})
		})
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		tracks, err := v.resolver.FetchPlaylist(ctx, url)
		fyne.Do(func() {
			v.backupLoadBtn.Enable()
			if v.backupClearBtn != nil {
				v.backupClearBtn.Enable()
			}
			if err != nil {
				v.backupStatusLbl.SetText(fmt.Sprintf("Failed to fetch playlist: %v", err))
				dialog.ShowError(err, v.window)
				return
			}
			playable, bad := media.PartitionPlaylistTracks(tracks)
			if len(bad) > 0 {
				store := media.NewUnplayableStore()
				store.RecordBatch(bad)
			}
			existing := v.queueMgr.Snapshot().BackupQueue
			merged := mergeBackupTrackSlices(existing, playable)
			added := len(merged) - len(existing)
			v.queueMgr.SetBackupPlaylist(merged, v.cfg.ShuffleBackup)
			_ = media.SaveBackupPlaylistCache(merged)
			v.backupUrlEntry.SetText("")
			if added > 0 {
				v.backupStatusLbl.SetText(fmt.Sprintf("✓ Imported %d new song(s) (%d total in Backup Playlist).", added, len(merged)))
			} else {
				v.backupStatusLbl.SetText(fmt.Sprintf("✓ All songs already in Backup Playlist (%d total).", len(merged)))
			}
			if v.onSave != nil {
				v.onSave()
			}
		})
	}()
}

func (v *SettingsTabView) confirmAndClearBackupPlaylist() {
	clearNow := func() {
		if v.onClearBackup != nil {
			if err := v.onClearBackup(); err != nil {
				v.backupStatusLbl.SetText(fmt.Sprintf("Failed to clear backup playlist: %v", err))
				dialog.ShowError(err, v.window)
				return
			}
		} else {
			_ = media.SaveBackupPlaylistCache(nil)
			v.queueMgr.SetBackupPlaylist(nil, false)
		}
		v.backupStatusLbl.SetText("✓ Backup Playlist cleared.")
		if v.onSave != nil {
			v.onSave()
		}
	}

	if v.window == nil {
		clearNow()
		return
	}
	dialog.ShowConfirm(
		"Clear Backup Playlist",
		"Remove all songs from your local Backup Playlist backlog database? You can import another playlist anytime.",
		func(ok bool) {
			if ok {
				clearNow()
			}
		},
		v.window,
	)
}

func (v *SettingsTabView) applyEntriesToConfig() {
	if v.queueLimitEntry != nil && v.queueLimitEntry.Text != "" {
		if val, err := strconv.Atoi(v.queueLimitEntry.Text); err == nil && val >= 0 {
			v.cfg.QueueLimit = val
		}
	}
	if v.maxDurMinEntry != nil && v.maxDurMinEntry.Text != "" {
		if val, err := strconv.Atoi(v.maxDurMinEntry.Text); err == nil && val >= 0 {
			v.cfg.MaxFreeDurationMinutes = val
		}
	}
	if v.maxDurSecEntry != nil && v.maxDurSecEntry.Text != "" {
		if val, err := strconv.Atoi(v.maxDurSecEntry.Text); err == nil && val >= 0 && val < 60 {
			v.cfg.MaxFreeDurationSeconds = val
		}
	}
	if v.maxFreePerUserEnt != nil && v.maxFreePerUserEnt.Text != "" {
		if val, err := strconv.Atoi(v.maxFreePerUserEnt.Text); err == nil && val >= 0 {
			v.cfg.MaxFreeRequestsPerUser = val
		}
	}
	if v.maxPaidPerUserEnt != nil && v.maxPaidPerUserEnt.Text != "" {
		if val, err := strconv.Atoi(v.maxPaidPerUserEnt.Text); err == nil && val >= 0 {
			v.cfg.MaxPaidRequestsPerUser = val
		}
	}
	if v.loyaltyCostEntry != nil && v.loyaltyCostEntry.Text != "" {
		if val, err := strconv.Atoi(v.loyaltyCostEntry.Text); err == nil && val >= 0 {
			v.cfg.LoyaltyCost = val
		}
	}
	if v.subDiscountEntry != nil && v.subDiscountEntry.Text != "" {
		if val, err := strconv.Atoi(v.subDiscountEntry.Text); err == nil && val >= 0 {
			v.cfg.SubscriberDiscount = val
		}
	}
	if v.votesReqEntry != nil && v.votesReqEntry.Text != "" {
		if val, err := strconv.Atoi(v.votesReqEntry.Text); err == nil && val >= 1 {
			v.cfg.VotesRequired = val
		}
	}
	if v.delayVideosEnt != nil && v.delayVideosEnt.Text != "" {
		if val, err := strconv.Atoi(v.delayVideosEnt.Text); err == nil && val >= 0 {
			v.cfg.DelayBetweenVideos = val
		}
	}
	if v.streamLocEntry != nil {
		v.cfg.StreamLocation = strings.TrimSpace(v.streamLocEntry.Text)
	}
}

func (v *SettingsTabView) autoSave() {
	v.applyEntriesToConfig()
	_ = v.cfg.Save()
	if v.onSave != nil {
		v.onSave()
	}
}

// Refresh synchronizes settings tab controls with the current configuration values.
func (v *SettingsTabView) Refresh() {
	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()

	if v.acceptingCheck != nil {
		v.acceptingCheck.SetChecked(v.cfg.AcceptingRequests)
	}
	v.refreshBlacklistBoxLocked()
}
