package plugin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk/ui"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

// RenderView returns the full declarative Fyne UI tree for CrowdDJ's embedded TownCrier tab.
func (p *CrowdDJPlugin) RenderView(viewID string) (*pluginv1.UISnapshot, error) {
	p.uiMu.Lock()
	rev := p.revision
	if rev == 0 {
		rev = 1
		p.revision = 1
	}
	p.uiMu.Unlock()
	return p.buildSnapshot(viewID, rev), nil
}

func (p *CrowdDJPlugin) pushFullSnapshot() error {
	p.mu.RLock()
	h := p.host
	p.mu.RUnlock()
	if h == nil {
		return nil
	}
	p.uiMu.Lock()
	p.revision++
	snap := p.buildSnapshot("player", p.revision)
	err := h.SendUISnapshot(snap)
	p.uiMu.Unlock()
	p.pushActionVisuals()
	return err
}

func (p *CrowdDJPlugin) pushOrReturnPatch(ops ...*pluginv1.UIPatchOp) *pluginv1.UIPatchBatch {
	p.mu.RLock()
	h := p.host
	p.mu.RUnlock()

	p.uiMu.Lock()
	base := p.revision
	p.revision++
	next := p.revision
	batch := ui.PatchBatch("player", base, next, ops...)
	if h != nil {
		_ = h.SendUIPatch(batch)
		p.uiMu.Unlock()
		return nil
	}
	p.uiMu.Unlock()
	return batch
}

func (p *CrowdDJPlugin) buildSnapshot(viewID string, rev uint64) *pluginv1.UISnapshot {
	if viewID == "" {
		viewID = "player"
	}
	p.mu.RLock()
	mode := p.viewMode
	tabID := p.activeTab
	statusText := p.addStatus
	quickAdd := p.quickAddText
	backupFilter := p.backupFilter
	showMore := p.showMoreBackup
	pl := p.player
	us := p.unplayableStore
	p.mu.RUnlock()

	p.ttsMu.Lock()
	userVol := p.userVolume
	muted := p.muted
	duckOn := p.duckEnabled
	duckPct := p.duckPercent
	micDuckOn := p.micDuckEnabled
	micDuckPct := p.micDuckPercent
	p.ttsMu.Unlock()

	snap := p.queueMgr.Snapshot()
	stopAfter := p.stopAfterCurrent.Load()

	// 1. Header bar
	reqBadge := ui.Badge("req-badge", "Accepting Requests", pluginv1.SemanticTone_TONE_SUCCESS)
	reqToggleLbl := "Close Requests"
	if !p.cfg.AcceptingRequests {
		reqBadge = ui.Badge("req-badge", "Requests Closed", pluginv1.SemanticTone_TONE_DANGER)
		reqToggleLbl = "Accept Requests"
	}
	headerBar := ui.Padded("hdr-pad", ui.HBox("hdr-row",
		reqBadge,
		ui.Text("hdr-title", "CrowdDJ", ui.WithBold(), ui.WithTone(pluginv1.SemanticTone_TONE_ACCENT)),
		ui.Spacer("hdr-sp"),
		ui.Button("toggle-requests", reqToggleLbl, ui.WithIcon("record")),
	))

	// 2. Sticky bottom transport bar
	curr := snap.CurrentTrack
	nowThumbURL := ""
	nowTitle := "No track playing"
	nowSub := "Queue is empty"
	var progressVal float64
	elapsedStr := "00:00"
	durStr := "00:00"
	saveDisabled := true

	if curr != nil {
		nowThumbURL = curr.ThumbnailURL
		nowTitle = curr.Title
		discoveredMap := buildDiscoveredByMap(snap.BackupQueue)
		credit := formatTrackCredit(curr)
		if !curr.IsBackup && strings.TrimPrefix(strings.TrimSpace(curr.DiscoveredBy), "@") == "" {
			if disc := resolveDiscoveredBy(curr, discoveredMap); disc != "" {
				credit += " • Discovered by @" + disc
			}
		}
		if artist := strings.TrimSpace(curr.Artist); artist != "" {
			nowSub = fmt.Sprintf("%s • %s", artist, credit)
		} else {
			nowSub = credit
		}
		if p.isPaused() {
			nowSub += " (Paused)"
		}
		if stopAfter {
			nowSub += " • Stopping after this song"
		}
		durStr = curr.DurationString()
		var elapsed time.Duration
		if pl != nil {
			elapsed = pl.Elapsed()
		}
		elapsedStr = media.FormatTime(elapsed)
		if curr.Duration > 0 {
			progressVal = min(float64(elapsed)/float64(curr.Duration), 1.0)
		}
		saveDisabled = p.queueMgr.HasBackupTrack(curr.ID)
	}

	var thumbNode *pluginv1.UINode
	if nowThumbURL != "" {
		thumbNode = ui.ImageURL("now-thumb", nowThumbURL, 48, 36)
	} else {
		thumbNode = ui.ImageIcon("now-thumb", "music", 36, 36)
	}

	playLabel := "Play"
	playIcon := "play"
	if p.isPlaying() {
		playLabel = "Pause"
		playIcon = "pause"
	}

	muteIcon := "volume"
	muteTip := "Mute"
	if muted {
		muteIcon = "mute"
		muteTip = "Unmute"
	}

	stopAfterLabel := "Stop After"
	stopAfterImp := pluginv1.ButtonImportance_BUTTON_IMPORTANCE_MEDIUM
	stopAfterTip := "Stop playing after this song ends"
	if stopAfter {
		stopAfterLabel = "Stopping After"
		stopAfterImp = pluginv1.ButtonImportance_BUTTON_IMPORTANCE_WARNING
		stopAfterTip = "Armed: playback will stop when this song ends (click to cancel)"
	}

	transportBar := ui.Padded("tr-pad", ui.VBox("tr-box",
		ui.Separator("tr-sep"),
		ui.Border("tr-prog-row", nil, nil, nil,
			ui.Text("now-time", elapsedStr+" / "+durStr, ui.WithMonospace(), ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)),
			ui.Progress("now-progress", progressVal),
		),
		ui.Border("tr-controls-row", nil, nil,
			nil,
			ui.HBox("tr-right",
				ui.HBox("vol-box",
					ui.Button("mute-btn", "", ui.WithIcon(muteIcon), ui.WithTooltip(muteTip)),
					ui.Text("vol-lbl", fmt.Sprintf("%d%%", int(userVol*100+0.5)), ui.WithMonospace()),
					ui.Slider("vol-slider", 0, 100, 1, float64(userVol*100)),
				),
				ui.HBox("tr-btns",
					ui.Button("play-pause", playLabel, ui.WithIcon(playIcon), ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
					ui.Button("skip-btn", "Skip", ui.WithIcon("skip")),
					ui.Button("stop-btn", "Stop", ui.WithIcon("stop")),
					ui.Button("stop-after-btn", stopAfterLabel, ui.WithIcon("stop"), ui.WithImportance(stopAfterImp), ui.WithTooltip(stopAfterTip)),
					ui.Button("save-backup-btn", "Save Backup", ui.WithIcon("save"), ui.WithButtonDisabled(saveDisabled)),
				),
			),
			ui.Border("now-meta", nil, nil,
				thumbNode,
				nil,
				ui.VBox("now-titles",
					ui.Text("now-title", nowTitle, ui.WithBold(), ui.WithTruncate()),
					ui.Text("now-sub", nowSub, ui.WithTone(pluginv1.SemanticTone_TONE_MUTED), ui.WithTruncate()),
				),
			),
		),
	))

	// 3. Player inner tab body
	unplayableCount := 0
	if us != nil {
		unplayableCount = us.Count()
	}
	unpLabel := "Unplayable"
	if unplayableCount > 0 {
		unpLabel = fmt.Sprintf("Unplayable (%d)", unplayableCount)
	}

	qImp := pluginv1.ButtonImportance_BUTTON_IMPORTANCE_MEDIUM
	hImp := pluginv1.ButtonImportance_BUTTON_IMPORTANCE_MEDIUM
	uImp := pluginv1.ButtonImportance_BUTTON_IMPORTANCE_MEDIUM
	switch mode {
	case "history":
		hImp = pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH
	case "unplayable":
		uImp = pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH
	default:
		qImp = pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH
		if unplayableCount > 0 {
			uImp = pluginv1.ButtonImportance_BUTTON_IMPORTANCE_WARNING
		}
	}

	modeRow := ui.Border("mode-bar", nil, nil,
		ui.HBox("mode-btns",
			ui.Button("mode-queue", "Queue", ui.WithImportance(qImp)),
			ui.Button("mode-history", "History", ui.WithImportance(hImp)),
			ui.Button("mode-unplayable", unpLabel, ui.WithImportance(uImp)),
		),
		ui.Checkbox("approve-check", "Approve requests first", p.cfg.ApproveRequestsFirst),
		nil,
	)

	addRow := ui.Border("add-row", nil, nil, nil,
		ui.Button("quick-add-btn", "Add Media", ui.WithIcon("add"), ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
		ui.TextInput("quick-add-input", ui.WithPlaceholder("Paste a YouTube link, video ID, or search keywords"), ui.WithValue(quickAdd)),
	)

	var bodyNodes []*pluginv1.UINode
	switch mode {
	case "history":
		bodyNodes = append(bodyNodes, p.buildHistorySection(snap))
	case "unplayable":
		bodyNodes = append(bodyNodes, p.buildUnplayableSection())
	default:
		bodyNodes = append(bodyNodes, p.buildQueueSection(snap, backupFilter, showMore)...)
	}

	playerContent := ui.Border("player-border",
		ui.VBox("player-top",
			modeRow,
			addRow,
			ui.Text("add-status", statusText, ui.WithTone(pluginv1.SemanticTone_TONE_ACCENT)),
			ui.Separator("player-sep"),
		),
		nil, nil, nil,
		ui.Scroll("player-scroll", ui.VBox("player-body", bodyNodes...), ui.WithScrollMinSize(320, 220)),
	)

	// 4. Settings inner tab
	p.mu.Lock()
	importURL := p.importPlaylistURL
	confirmClear := p.confirmClearBackup
	if len(p.deviceNames) == 0 {
		p.refreshDeviceChoicesLocked()
	}
	devNames := append([]string(nil), p.deviceNames...)
	selectedDev := p.resolveSelectedDeviceLabelLocked()
	p.mu.Unlock()

	ytStatusText := "Not signed in (zero-auth YouTube playback)"
	if p.ytProvider != nil && p.ytProvider.Status().SignedIn {
		ytStatusText = "Signed in to YouTube Music"
	}

	clearLabel := "Clear Backup Playlist"
	clearImp := pluginv1.ButtonImportance_BUTTON_IMPORTANCE_MEDIUM
	if confirmClear {
		clearLabel = "Click Again to Confirm Clear"
		clearImp = pluginv1.ButtonImportance_BUTTON_IMPORTANCE_DANGER
	}

	settingsContent := ui.Scroll("settings-scroll", ui.VBox("settings-body",
		ui.Card("set-card-rules", "Request Rules", "", ui.VBox("set-rules-box",
			ui.Checkbox("set-accepting", "Accepting Song Requests", p.cfg.AcceptingRequests),
			ui.Checkbox("set-approve", "Approve Requests First", p.cfg.ApproveRequestsFirst),
			ui.Checkbox("set-music-only", "Limit to Music Category", p.cfg.LimitToMusic),
			ui.Checkbox("set-cut-in", "Viewer Requests Cut In Ahead of Backup", p.cfg.RequestsCutIn),
			ui.Checkbox("set-shuffle", "Shuffle Backup Playlist", p.cfg.ShuffleBackup),
		)),
		ui.Card("set-card-audio", "Audio Output Device", "Route CrowdDJ music to a specific virtual cable (OBS), headset, or system default.", ui.VBox("set-audio-box",
			ui.Border("set-audio-row", nil, nil, nil,
				ui.HBox("set-audio-btns",
					ui.Button("set-audio-refresh", "Refresh", ui.WithIcon("refresh"), ui.WithTooltip("Refresh audio output devices")),
					ui.Button("set-audio-test", "Test", ui.WithIcon("play"), ui.WithTooltip("Play test chime on selected output device")),
				),
				ui.Select("set-audio-device", devNames, selectedDev),
			),
		)),
		ui.Card("set-card-duck", "TownCrier Audio Ducking", "Automatically lower music when TownCrier speaks chat or detects microphone activity.", ui.VBox("set-duck-box",
			ui.Checkbox("set-duck-on", "Duck Music During TTS", duckOn),
			ui.Text("set-duck-lbl", fmt.Sprintf("TTS Ducked Volume: %.0f%%", duckPct)),
			ui.Slider("set-duck-slider", 0, 100, 5, duckPct),
			ui.Separator("set-duck-sep"),
			ui.Checkbox("set-mic-duck-on", "Duck Music During Mic Activity", micDuckOn),
			ui.Text("set-mic-duck-lbl", fmt.Sprintf("Mic Ducked Volume: %.0f%%", micDuckPct)),
			ui.Slider("set-mic-duck-slider", 0, 100, 5, micDuckPct),
			ui.Text("set-mic-duck-hint", "Mic device, voice threshold, and release delay are configured in TownCrier → Settings → Audio & Devices → Input.", ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)),
		)),
		ui.Card("set-card-backup", "Backup Playlist", "One-time import from YouTube or YouTube Music into your local backlog (URLs are not saved or re-synced).", ui.VBox("set-bkp-box",
			ui.Border("set-bkp-row", nil, nil, nil,
				ui.Button("set-bkp-import", "Import Playlist", ui.WithIcon("add"), ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
				ui.TextInput("set-bkp-url", ui.WithPlaceholder("https://music.youtube.com/playlist?list=..."), ui.WithValue(importURL)),
			),
			ui.HBox("set-bkp-actions",
				ui.Button("set-bkp-clear", clearLabel, ui.WithIcon("delete"), ui.WithImportance(clearImp)),
			),
		)),
		ui.Card("set-card-yt", "YouTube Music Account", ytStatusText, ui.HBox("set-yt-btns",
			ui.Button("yt-signin-btn", "Sign In to YouTube Music", ui.WithIcon("account"), ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
			ui.Button("yt-signout-btn", "Sign Out", ui.WithIcon("close")),
		)),
	))

	// 5. OBS Overlay inner tab
	overlayContent := ui.Scroll("overlay-scroll", ui.VBox("overlay-body",
		ui.Card("ov-card", "OBS Browser Source Overlays", "Integrated with TownCrier Unified Canvas (/overlay) and Style Designer (/overlay/designer) via overlay.widgets.v1.", ui.VBox("ov-box",
			ui.Markdown("ov-md", "**Unified Canvas & Live Style Designer (Recommended):**\nOpen TownCrier → **Settings** → **OBS Overlays & External Control** → **Customize Overlay Style** (or **Plugin OBS Overlays**) to drag/resize **CrowdDJ — Now Playing** on `/overlay` and customize colors, opacity, radius, spectrum bars, and Custom CSS live.\n\n**Standalone Browser Source URL (default `127.0.0.1:8765`):**\n\n`http://127.0.0.1:8765/plugins/"+PluginUUID+"/overlay/now_playing.html?widget=now_playing`"),
			ui.HBox("ov-btns",
				ui.Button("test-overlay", "Send Test Now-Playing Alert", ui.WithIcon("overlay"), ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
			),
		)),
	))

	tabs := ui.Tabs("crowddj-tabs", tabID,
		ui.Tab("tab-player", "Player", "music", playerContent),
		ui.Tab("tab-settings", "Settings", "settings", settingsContent),
		ui.Tab("tab-overlay", "OBS Overlay", "overlay", overlayContent),
	)

	root := ui.Border("crowddj-root", headerBar, transportBar, nil, nil, tabs)
	return ui.Snapshot(viewID, rev, root)
}

func buildDiscoveredByMap(backup []*media.Track) map[string]string {
	m := make(map[string]string)
	for _, t := range backup {
		if t != nil && t.ID != "" && t.DiscoveredBy != "" {
			if d := strings.TrimPrefix(strings.TrimSpace(t.DiscoveredBy), "@"); d != "" {
				m[t.ID] = d
			}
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

func (p *CrowdDJPlugin) buildQueueSection(snap queue.QueueSnapshot, backupFilter string, showMore bool) []*pluginv1.UINode {
	var out []*pluginv1.UINode
	discoveredMap := buildDiscoveredByMap(snap.BackupQueue)

	// Pending Approval section
	if p.cfg.ApproveRequestsFirst && len(snap.ApprovalQueue) > 0 {
		var rows []*pluginv1.VirtualListRow
		for _, t := range snap.ApprovalQueue {
			if t == nil {
				continue
			}
			var thumb *pluginv1.UINode
			if t.ThumbnailURL != "" {
				thumb = ui.ImageURL("ap-th-"+t.ID, t.ThumbnailURL, 44, 33)
			} else {
				thumb = ui.ImageIcon("ap-th-"+t.ID, "music", 32, 32)
			}
			subText := fmt.Sprintf("%s • %s • Requested by @%s", t.Artist, t.DurationString(), strings.TrimPrefix(t.Requester, "@"))
			if disc := resolveDiscoveredBy(t, discoveredMap); disc != "" {
				subText += " • Discovered by @" + disc
			}
			rows = append(rows, ui.ListRow("ap-"+t.ID, ui.Border("ap-row-"+t.ID, nil, nil,
				thumb,
				ui.HBox("ap-act-"+t.ID,
					ui.Button("act:appr-ok:"+t.ID, "Approve", ui.WithIcon("check"), ui.WithImportance(pluginv1.ButtonImportance_BUTTON_IMPORTANCE_HIGH)),
					ui.Button("act:appr-no:"+t.ID, "Reject", ui.WithIcon("cancel")),
				),
				ui.VBox("ap-info-"+t.ID,
					ui.Text("ap-t-"+t.ID, t.Title, ui.WithBold(), ui.WithTruncate()),
					ui.Text("ap-s-"+t.ID, subText, ui.WithTone(pluginv1.SemanticTone_TONE_MUTED), ui.WithTruncate()),
				),
			)))
		}
		out = append(out,
			ui.Text("appr-hdr", fmt.Sprintf("PENDING APPROVAL (%d)", len(snap.ApprovalQueue)), ui.WithBold(), ui.WithTone(pluginv1.SemanticTone_TONE_WARNING)),
			ui.VirtualList("appr-list", rows, ui.WithListMinHeight(minFloat32(float32(len(rows)*84), 252))),
			ui.Separator("appr-sep"),
		)
	}

	// Up Next Queue section
	out = append(out, ui.Border("upnext-hdr", nil, nil,
		ui.Text("upnext-lbl", fmt.Sprintf("UP NEXT (%d)", len(snap.RequestQueue)), ui.WithBold()),
		ui.Button("clear-queue-btn", "Clear Queue", ui.WithIcon("clear")),
		nil,
	))

	if len(snap.RequestQueue) == 0 {
		out = append(out, ui.EmptyState("upnext-empty", "Request queue is empty", "Viewers can use !sr <song> in chat, or add media above.", "music", "", ""))
	} else {
		var rows []*pluginv1.VirtualListRow
		for i, t := range snap.RequestQueue {
			if t == nil {
				continue
			}
			var thumb *pluginv1.UINode
			if t.ThumbnailURL != "" {
				thumb = ui.ImageURL("rq-th-"+t.ID, t.ThumbnailURL, 44, 33)
			} else {
				thumb = ui.ImageIcon("rq-th-"+t.ID, "music", 32, 32)
			}
			subText := fmt.Sprintf("%s • %s • Requested by @%s", t.Artist, t.DurationString(), strings.TrimPrefix(t.Requester, "@"))
			if disc := resolveDiscoveredBy(t, discoveredMap); disc != "" {
				subText += " • Discovered by @" + disc
			}
			rows = append(rows, ui.ListRow("rq-"+t.ID, ui.Border("rq-row-"+t.ID, nil, nil,
				ui.HBox("rq-l-"+t.ID,
					ui.Text("rq-idx-"+t.ID, fmt.Sprintf("#%d", i+1), ui.WithBold()),
					thumb,
				),
				ui.HBox("rq-act-"+t.ID,
					ui.Button("act:req-play:"+t.ID, "", ui.WithIcon("play"), ui.WithTooltip("Play Now")),
					ui.Button("act:req-bump:"+t.ID, "", ui.WithIcon("up"), ui.WithTooltip("Bump to Top")),
					ui.Button("act:req-save:"+t.ID, "", ui.WithIcon("save"), ui.WithTooltip("Save to Backup")),
					ui.Button("act:req-del:"+t.ID, "", ui.WithIcon("delete"), ui.WithTooltip("Remove")),
				),
				ui.VBox("rq-info-"+t.ID,
					ui.Text("rq-t-"+t.ID, t.Title, ui.WithBold(), ui.WithTruncate()),
					ui.Text("rq-s-"+t.ID, subText, ui.WithTone(pluginv1.SemanticTone_TONE_MUTED), ui.WithTruncate()),
				),
			)))
		}
		out = append(out, ui.VirtualList("upnext-list", rows, ui.WithListMinHeight(minFloat32(float32(len(rows)*84), 252))))
	}

	// Backup Playlist section
	out = append(out,
		ui.Separator("bkp-sep"),
		ui.Text("bkp-lbl", fmt.Sprintf("BACKUP PLAYLIST (%d)", len(snap.BackupQueue)), ui.WithBold()),
	)
	if len(snap.BackupQueue) == 0 {
		out = append(out, ui.Text("bkp-empty", "No backup songs yet. Import a YouTube playlist in Settings.", ui.WithItalic(), ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)))
		return out
	}

	out = append(out,
		ui.Border("bkp-search-row", nil, nil, nil,
			ui.Button("backup-clear", "Clear", ui.WithIcon("close")),
			ui.TextInput("backup-search", ui.WithPlaceholder("Filter backup playlist by title, artist, or discoverer..."), ui.WithValue(backupFilter), ui.WithDebounce(150)),
		),
		p.buildBackupResultsNode(snap, backupFilter, showMore),
	)
	return out
}

func (p *CrowdDJPlugin) buildBackupResultsNode(snap queue.QueueSnapshot, backupFilter string, showMore bool) *pluginv1.UINode {
	filtered := filterBackupTracks(snap.BackupQueue, snap.BackupIndex, backupFilter)
	trimmedFilter := strings.TrimSpace(backupFilter)
	limit := 15
	if showMore || trimmedFilter != "" {
		limit = 50
	}
	var bkpRows []*pluginv1.VirtualListRow
	for i := 0; i < len(filtered) && i < limit; i++ {
		t := filtered[i]
		var thumb *pluginv1.UINode
		if t.ThumbnailURL != "" {
			thumb = ui.ImageURL("bk-th-"+t.ID, t.ThumbnailURL, 44, 33)
		} else {
			thumb = ui.ImageIcon("bk-th-"+t.ID, "music", 32, 32)
		}
		sub := strings.TrimSpace(t.Artist)
		if sub == "" {
			sub = strings.TrimSpace(t.Requester)
		}
		if disc := strings.TrimPrefix(strings.TrimSpace(t.DiscoveredBy), "@"); disc != "" {
			if sub != "" {
				sub += " • Discovered by @" + disc
			} else {
				sub = "Discovered by @" + disc
			}
		}
		bkpRows = append(bkpRows, ui.ListRow("bk-"+t.ID, ui.Border("bk-row-"+t.ID, nil, nil,
			thumb,
			ui.HBox("bk-act-"+t.ID,
				ui.Button("act:bkp-play:"+t.ID, "", ui.WithIcon("play"), ui.WithTooltip("Play Now")),
				ui.Button("act:bkp-up:"+t.ID, "", ui.WithIcon("add"), ui.WithTooltip("Add to Up Next")),
				ui.Button("act:bkp-del:"+t.ID, "", ui.WithIcon("delete"), ui.WithTooltip("Remove from Backup")),
			),
			ui.VBox("bk-info-"+t.ID,
				ui.Text("bk-t-"+t.ID, t.Title, ui.WithBold(), ui.WithTruncate()),
				ui.Text("bk-s-"+t.ID, sub, ui.WithTone(pluginv1.SemanticTone_TONE_MUTED), ui.WithTruncate()),
			),
		)))
	}

	var children []*pluginv1.UINode
	if trimmedFilter != "" && len(filtered) > 0 {
		children = append(children, ui.Text("bkp-match-count", fmt.Sprintf("Found %d matching song(s)", len(filtered)), ui.WithItalic(), ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)))
	}
	if len(bkpRows) == 0 {
		children = append(children, ui.Text("bkp-no-match", fmt.Sprintf("No backup tracks match %q.", backupFilter), ui.WithItalic(), ui.WithTone(pluginv1.SemanticTone_TONE_MUTED)))
	} else {
		children = append(children, ui.VirtualList("backup-list", bkpRows, ui.WithListMinHeight(minFloat32(float32(len(bkpRows)*84), 340))))
	}
	if len(filtered) > 15 {
		moreLbl := "Show More"
		if showMore {
			moreLbl = "Show Less"
		}
		children = append(children, ui.Button("backup-toggle-more", moreLbl))
	}
	return ui.VBox("backup-results", children...)
}

func (p *CrowdDJPlugin) buildHistorySection(snap queue.QueueSnapshot) *pluginv1.UINode {
	if len(snap.History) == 0 {
		return ui.EmptyState("hist-empty", "No played history yet", "Songs will appear here after playback.", "history", "", "")
	}
	discoveredMap := buildDiscoveredByMap(snap.BackupQueue)
	var rows []*pluginv1.VirtualListRow
	for i, t := range snap.History {
		if t == nil {
			continue
		}
		credit := formatTrackCredit(t)
		if disc := resolveDiscoveredBy(t, discoveredMap); disc != "" && strings.TrimPrefix(strings.TrimSpace(t.DiscoveredBy), "@") == "" {
			if t.IsBackup {
				credit = "Discovered by @" + disc
			} else {
				credit += " • Discovered by @" + disc
			}
		}
		rows = append(rows, ui.ListRow(fmt.Sprintf("h-%d-%s", i, t.ID), ui.Border(fmt.Sprintf("h-row-%d", i), nil, nil, nil,
			ui.Button("act:hist-req:"+t.ID, "Re-queue", ui.WithIcon("add")),
			ui.VBox(fmt.Sprintf("h-info-%d", i),
				ui.Text(fmt.Sprintf("h-t-%d", i), t.Title, ui.WithBold(), ui.WithTruncate()),
				ui.Text(fmt.Sprintf("h-s-%d", i), fmt.Sprintf("%s • %s • %s", t.Artist, t.DurationString(), credit), ui.WithTone(pluginv1.SemanticTone_TONE_MUTED), ui.WithTruncate()),
			),
		)))
	}
	return ui.VirtualList("history-list", rows, ui.WithListMinHeight(260))
}

func (p *CrowdDJPlugin) buildUnplayableSection() *pluginv1.UINode {
	p.mu.RLock()
	us := p.unplayableStore
	p.mu.RUnlock()
	if us == nil || us.Count() == 0 {
		return ui.EmptyState("unp-empty", "No unplayable tracks", "Failed tracks will appear here for review.", "check", "", "")
	}
	items := us.List()
	var rows []*pluginv1.VirtualListRow
	for _, it := range items {
		rows = append(rows, ui.ListRow("u-"+it.ID, ui.Border("u-row-"+it.ID, nil, nil, nil,
			ui.Button("act:unp-del:"+it.ID, "Dismiss", ui.WithIcon("delete")),
			ui.VBox("u-info-"+it.ID,
				ui.Text("u-t-"+it.ID, it.Title, ui.WithBold(), ui.WithTruncate()),
				ui.Text("u-s-"+it.ID, it.Reason, ui.WithTone(pluginv1.SemanticTone_TONE_WARNING)),
			),
		)))
	}
	return ui.VirtualList("unplayable-list", rows, ui.WithListMinHeight(260))
}

// OnUIEvent handles button clicks, slider changes, text inputs, and tab changes from TownCrier.
func (p *CrowdDJPlugin) OnUIEvent(ev *pluginv1.UIEvent) (*pluginv1.UIPatchBatch, error) {
	if ev == nil {
		return nil, nil
	}
	nodeID := ev.GetNodeId()
	if nodeID != "set-bkp-clear" {
		p.mu.Lock()
		p.confirmClearBackup = false
		p.mu.Unlock()
	}

	// Per-row dynamic actions
	if rest, ok := strings.CutPrefix(nodeID, "act:"); ok {
		return nil, p.handleRowAction(rest)
	}

	switch nodeID {
	case "crowddj-tabs":
		if ev.GetKind() == pluginv1.UIEventKind_UI_EVENT_KIND_TAB_SELECTED && ev.GetStringValue() != "" {
			p.mu.Lock()
			p.activeTab = ev.GetStringValue()
			p.mu.Unlock()
		}
		return nil, nil

	case "play-pause":
		p.togglePlayPause()
	case "skip-btn":
		p.skipCurrent()
	case "stop-btn":
		p.stopPlayback()
	case "stop-after-btn":
		p.setStopAfterCurrent(!p.stopAfterCurrent.Load())
	case "save-backup-btn":
		if curr := p.queueMgr.CurrentTrack(); curr != nil {
			if err := p.saveTrackToBackup(curr); err != nil {
				p.setStatus("Failed saving to backup: " + err.Error())
			} else {
				p.setStatus(fmt.Sprintf("Saved %q to Backup Playlist", curr.Title))
			}
			_ = p.pushFullSnapshot()
		}

	case "mute-btn":
		p.ttsMu.Lock()
		isMuted := p.muted || p.userVolume == 0
		prev := p.lastUnmuted
		p.ttsMu.Unlock()
		if prev <= 0 {
			prev = 0.8
		}
		if isMuted {
			p.setUserVolume(prev, true)
		} else {
			p.setUserVolume(0, true)
		}
		_ = p.pushFullSnapshot()

	case "vol-slider":
		vol := float32(ev.GetNumberValue() / 100.0)
		p.setUserVolume(vol, true)
		return p.pushOrReturnPatch(
			ui.SetText("vol-lbl", fmt.Sprintf("%d%%", int(vol*100+0.5))),
		), nil

	case "toggle-requests", "set-accepting":
		prev := p.cfg.AcceptingRequests
		if nodeID == "set-accepting" {
			p.cfg.AcceptingRequests = ev.GetBoolValue()
		} else {
			p.cfg.AcceptingRequests = !p.cfg.AcceptingRequests
		}
		_ = p.cfg.Save()
		_ = p.pushFullSnapshot()
		if p.cfg.AcceptingRequests != prev {
			p.emitRequestsToggledTrigger()
		}

	case "approve-check", "set-approve":
		p.cfg.ApproveRequestsFirst = ev.GetBoolValue()
		_ = p.cfg.Save()
		_ = p.pushFullSnapshot()

	case "set-music-only":
		p.cfg.LimitToMusic = ev.GetBoolValue()
		_ = p.cfg.Save()

	case "set-cut-in":
		p.cfg.RequestsCutIn = ev.GetBoolValue()
		_ = p.cfg.Save()

	case "set-shuffle":
		p.cfg.ShuffleBackup = ev.GetBoolValue()
		_ = p.cfg.Save()

	case "set-audio-device":
		choice := ev.GetStringValue()
		if err := p.selectAudioDevice(choice, true); err != nil {
			return p.pushOrReturnPatch(ui.Toast("Failed to switch audio device: "+err.Error(), pluginv1.SemanticTone_TONE_DANGER)), nil
		}
		return p.pushOrReturnPatch(ui.Toast("Audio output set to "+choice, pluginv1.SemanticTone_TONE_SUCCESS)), nil

	case "set-audio-refresh":
		p.mu.Lock()
		names, _ := p.refreshDeviceChoicesLocked()
		selected := p.resolveSelectedDeviceLabelLocked()
		p.mu.Unlock()
		return p.pushOrReturnPatch(
			ui.SetOptions("set-audio-device", names),
			ui.SetValue("set-audio-device", selected),
			ui.Toast("Refreshed audio output devices", pluginv1.SemanticTone_TONE_ACCENT),
		), nil

	case "set-audio-test":
		p.mu.RLock()
		pl := p.player
		p.mu.RUnlock()
		if pl == nil {
			return p.pushOrReturnPatch(ui.Toast("Audio player is not initialized", pluginv1.SemanticTone_TONE_DANGER)), nil
		}
		if err := pl.PlayTestChime(); err != nil {
			return p.pushOrReturnPatch(ui.Toast("Failed to play test chime: "+err.Error(), pluginv1.SemanticTone_TONE_DANGER)), nil
		}
		return p.pushOrReturnPatch(ui.Toast("Playing test chime...", pluginv1.SemanticTone_TONE_ACCENT)), nil

	case "set-duck-on":
		p.ttsMu.Lock()
		p.duckEnabled = ev.GetBoolValue()
		p.ttsMu.Unlock()
		p.applyEffectiveVolumeImmediate()
		p.persistDuckingSettingsAsync()

	case "set-duck-slider":
		pct := min(max(ev.GetNumberValue(), 0), 100)
		p.ttsMu.Lock()
		p.duckPercent = pct
		p.ttsMu.Unlock()
		p.applyEffectiveVolumeImmediate()
		p.persistDuckingSettingsAsync()
		return p.pushOrReturnPatch(ui.SetText("set-duck-lbl", fmt.Sprintf("TTS Ducked Volume: %.0f%%", pct))), nil

	case "set-mic-duck-on":
		p.ttsMu.Lock()
		p.micDuckEnabled = ev.GetBoolValue()
		p.ttsMu.Unlock()
		p.applyEffectiveVolumeImmediate()
		p.persistDuckingSettingsAsync()

	case "set-mic-duck-slider":
		pct := min(max(ev.GetNumberValue(), 0), 100)
		p.ttsMu.Lock()
		p.micDuckPercent = pct
		p.ttsMu.Unlock()
		p.applyEffectiveVolumeImmediate()
		p.persistDuckingSettingsAsync()
		return p.pushOrReturnPatch(ui.SetText("set-mic-duck-lbl", fmt.Sprintf("Mic Ducked Volume: %.0f%%", pct))), nil

	case "set-bkp-url":
		p.mu.Lock()
		p.confirmClearBackup = false
		if ev.GetKind() == pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE || ev.GetKind() == pluginv1.UIEventKind_UI_EVENT_KIND_SUBMIT {
			p.importPlaylistURL = strings.TrimSpace(ev.GetStringValue())
		}
		url := p.importPlaylistURL
		p.mu.Unlock()
		if ev.GetKind() == pluginv1.UIEventKind_UI_EVENT_KIND_SUBMIT {
			p.importBackupPlaylistAsync(url)
		}

	case "set-bkp-import":
		p.mu.Lock()
		p.confirmClearBackup = false
		url := p.importPlaylistURL
		p.mu.Unlock()
		p.importBackupPlaylistAsync(url)

	case "set-bkp-clear":
		p.mu.Lock()
		armed := p.confirmClearBackup
		if !armed {
			p.confirmClearBackup = true
			p.mu.Unlock()
			_ = p.pushFullSnapshot()
			return nil, nil
		}
		p.mu.Unlock()
		p.clearBackupPlaylist()

	case "yt-signin-btn":
		go func() {
			_ = p.OnConfigAction("yt_signin", nil)
		}()
	case "yt-signout-btn":
		go func() {
			_ = p.OnConfigAction("yt_signout", nil)
		}()

	case "mode-queue":
		p.mu.Lock()
		p.viewMode = "queue"
		p.mu.Unlock()
		_ = p.pushFullSnapshot()
	case "mode-history":
		p.mu.Lock()
		p.viewMode = "history"
		p.mu.Unlock()
		_ = p.pushFullSnapshot()
	case "mode-unplayable":
		p.mu.Lock()
		p.viewMode = "unplayable"
		p.mu.Unlock()
		_ = p.pushFullSnapshot()

	case "quick-add-input":
		p.mu.Lock()
		p.quickAddText = ev.GetStringValue()
		p.mu.Unlock()
		if ev.GetKind() == pluginv1.UIEventKind_UI_EVENT_KIND_SUBMIT {
			p.handleQuickAddAsync()
		}
	case "quick-add-btn":
		p.handleQuickAddAsync()

	case "backup-search":
		p.mu.Lock()
		p.backupFilter = ev.GetStringValue()
		mode := p.viewMode
		filter := p.backupFilter
		showMore := p.showMoreBackup
		p.mu.Unlock()
		if mode == "queue" {
			snap := p.queueMgr.Snapshot()
			if len(snap.BackupQueue) > 0 {
				return p.pushOrReturnPatch(ui.ReplaceNode("backup-results", p.buildBackupResultsNode(snap, filter, showMore))), nil
			}
		}
	case "backup-clear":
		p.mu.Lock()
		p.backupFilter = ""
		mode := p.viewMode
		showMore := p.showMoreBackup
		p.mu.Unlock()
		if mode == "queue" {
			snap := p.queueMgr.Snapshot()
			if len(snap.BackupQueue) > 0 {
				return p.pushOrReturnPatch(
					ui.SetForceValue("backup-search", ""),
					ui.ReplaceNode("backup-results", p.buildBackupResultsNode(snap, "", showMore)),
				), nil
			}
		}
	case "backup-toggle-more":
		p.mu.Lock()
		p.showMoreBackup = !p.showMoreBackup
		mode := p.viewMode
		filter := p.backupFilter
		showMore := p.showMoreBackup
		p.mu.Unlock()
		if mode == "queue" {
			snap := p.queueMgr.Snapshot()
			if len(snap.BackupQueue) > 0 {
				return p.pushOrReturnPatch(ui.ReplaceNode("backup-results", p.buildBackupResultsNode(snap, filter, showMore))), nil
			}
		}

	case "clear-queue-btn":
		p.queueMgr.ClearRequests()
		p.setStatus("Cleared requests queue")
		_ = p.pushFullSnapshot()

	case "test-overlay":
		p.mu.RLock()
		h := p.host
		p.mu.RUnlock()
		if h != nil {
			testTrack := &media.Track{
				ID:        fmt.Sprintf("test-%d", time.Now().UnixMilli()),
				Title:     "CrowdDJ Test Track - Synthwave Mix",
				Artist:    "Mr. Poundsign",
				Duration:  3*time.Minute + 45*time.Second,
				Requester: "@StreamTester",
			}
			_ = h.OverlayBroadcast("now_playing", p.marshalOverlayState(true, false, testTrack, 42, 3))
		}
	}

	return nil, nil
}

func (p *CrowdDJPlugin) handleRowAction(cmd string) error {
	parts := strings.SplitN(cmd, ":", 2)
	if len(parts) != 2 {
		return nil
	}
	action, id := parts[0], parts[1]
	snap := p.queueMgr.Snapshot()

	switch action {
	case "appr-ok":
		if tr, err := p.queueMgr.Approve(id); err == nil && tr != nil {
			after := p.queueMgr.Snapshot()
			p.emitTrigger(TriggerRequestApproved, tr, map[string]any{
				"queuePosition": after.TotalRequestCount,
			})
		}
		_ = p.pushFullSnapshot()
		if p.queueMgr.CurrentTrack() == nil {
			p.playNext(false)
		}
	case "appr-no":
		if tr, err := p.queueMgr.Reject(id); err == nil && tr != nil {
			p.emitTrigger(TriggerRequestDenied, tr, nil)
		}
		_ = p.pushFullSnapshot()
	case "req-play":
		if tr, err := p.queueMgr.RemoveRequest(id); err == nil && tr != nil {
			p.startStreamingTrack(tr)
		}
	case "req-bump":
		_ = p.queueMgr.BumpToTop(id)
		_ = p.pushFullSnapshot()
	case "req-save":
		for _, t := range snap.RequestQueue {
			if t != nil && t.ID == id {
				_ = p.saveTrackToBackup(t)
				p.setStatus(fmt.Sprintf("Saved %q to Backup Playlist", t.Title))
				break
			}
		}
		_ = p.pushFullSnapshot()
	case "req-del":
		if tr, err := p.queueMgr.RemoveRequest(id); err == nil && tr != nil {
			p.emitTrigger(TriggerRequestRemoved, tr, map[string]any{
				"removedBy": "Streamer",
				"reason":    "streamer",
			})
		}
		_ = p.pushFullSnapshot()
	case "bkp-play":
		for _, t := range snap.BackupQueue {
			if t != nil && t.ID == id {
				cp := *t
				p.startStreamingTrack(&cp)
				break
			}
		}
	case "bkp-up":
		for _, t := range snap.BackupQueue {
			if t != nil && t.ID == id {
				cp := *t
				cp.Requester = "Streamer"
				p.queueMgr.AddStreamerRequest(&cp)
				p.setStatus(fmt.Sprintf("Added %q to Up Next", cp.Title))
				_ = p.pushFullSnapshot()
				break
			}
		}
	case "bkp-del":
		p.mu.RLock()
		db := p.playlistDB
		p.mu.RUnlock()
		if db != nil {
			_ = db.RemoveTrack(id)
		}
		p.queueMgr.RemoveBackupTrack(id)
		_ = p.pushFullSnapshot()
	case "hist-req":
		for _, t := range snap.History {
			if t != nil && t.ID == id {
				cp := *t
				cp.Requester = "Streamer"
				p.queueMgr.AddStreamerRequest(&cp)
				_ = p.pushFullSnapshot()
				break
			}
		}
	case "unp-del":
		p.mu.RLock()
		us := p.unplayableStore
		p.mu.RUnlock()
		if us != nil {
			us.Remove(id)
		}
		_ = p.pushFullSnapshot()
	}
	return nil
}

func (p *CrowdDJPlugin) handleQuickAddAsync() {
	p.mu.RLock()
	query := strings.TrimSpace(p.quickAddText)
	res := p.resolver
	p.mu.RUnlock()
	if query == "" {
		p.setStatus("Enter a YouTube link or search query.")
		_ = p.pushFullSnapshot()
		return
	}
	if res == nil {
		p.setStatus("Media resolver unavailable.")
		_ = p.pushFullSnapshot()
		return
	}

	p.setStatus("Resolving " + query + "...")
	_ = p.pushFullSnapshot()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		track, err := res.Resolve(media.WithLimitToMusic(ctx, p.cfg.LimitToMusic), query)
		if err != nil {
			p.setStatus("Resolve failed: " + err.Error())
			_ = p.pushFullSnapshot()
			return
		}
		track.Requester = "Streamer"
		track.RequesterRole = config.UserLevelBroadcaster
		track.Paid = true
		track.RequestQuery = query
		pos := p.queueMgr.AddStreamerRequest(track)
		p.mu.Lock()
		p.quickAddText = ""
		p.addStatus = fmt.Sprintf("Added %q (#%d)", track.Title, pos)
		p.mu.Unlock()
		_ = p.pushFullSnapshot()
		extra := map[string]any{
			"source":        "ui",
			"paid":          true,
			"status":        "queued",
			"outcome":       "queued",
			"success":       true,
			"queuePosition": pos,
			"query":         query,
		}
		p.emitTrigger(TriggerSongRequest, track, extra)
		p.emitTrigger(TriggerSongRequested, track, extra)
		if p.queueMgr.CurrentTrack() == nil {
			p.playNext(false)
		}
	}()
}

func (p *CrowdDJPlugin) setStatus(msg string) {
	p.mu.Lock()
	p.addStatus = msg
	p.mu.Unlock()
}

func filterBackupTracks(backup []*media.Track, startIdx int, query string) []*media.Track {
	total := len(backup)
	if total == 0 {
		return nil
	}
	if startIdx < 0 || startIdx >= total {
		startIdx = 0
	}
	var terms []string
	for t := range strings.FieldsSeq(strings.ToLower(strings.TrimSpace(query))) {
		t = strings.TrimPrefix(t, "@")
		if t != "" {
			terms = append(terms, t)
		}
	}
	out := make([]*media.Track, 0, total)
	for i := range total {
		tr := backup[(startIdx+i)%total]
		if tr == nil {
			continue
		}
		if len(terms) == 0 {
			out = append(out, tr)
			continue
		}
		hay := strings.ToLower(tr.Title + " " + tr.Artist + " " + strings.TrimPrefix(tr.DiscoveredBy, "@"))
		ok := true
		for _, term := range terms {
			if !strings.Contains(hay, term) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, tr)
		}
	}
	return out
}

func minFloat32(a, b float32) float32 {
	if a < b {
		return a
	}
	return b
}
