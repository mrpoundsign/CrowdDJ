package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk/ui"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

// PluginUUID is CrowdDJ's canonical TownCrier plugin identifier.
const PluginUUID = "com.github.mrpoundsign.crowddj"

// PluginVersion is CrowdDJ's TownCrier plugin manifest version, kept in sync
// with plugin.json and overridable at build time via -ldflags.
var PluginVersion = "0.4.1"

// TownCrier Bot Automation custom trigger IDs emitted by CrowdDJ.
const (
	TriggerStopAfterCurrentTriggered = "crowddj_stop_after_current_triggered"
	TriggerStopAfterCurrentChanged   = "crowddj_stop_after_current_changed"
	TriggerTrackStarted              = "crowddj_track_started"
	TriggerTrackEnded                = "crowddj_track_ended"
	TriggerPlaybackStopped           = "crowddj_playback_stopped"
)

// CrowdDJPlugin exposes CrowdDJ's music request queue, playback engine, TTS ducking,
// OBS Now Playing overlay, and Declarative Fyne UI inside TownCrier.
type CrowdDJPlugin struct {
	pluginsdk.BasePlugin

	mu   sync.RWMutex
	host *pluginsdk.Host

	cfg             *config.Config
	ytProvider      ytauth.SessionProvider
	resolver        media.Resolver
	player          *audio.StreamPlayer
	queueMgr        *queue.Manager
	voteSkip        *queue.VoteSkip
	processor       *platform.CommandProcessor
	playlistDB      *media.PlaylistDB
	unplayableStore *media.UnplayableStore

	deviceNames []string
	deviceMap   map[string]string // display name -> hex ID

	// Playback & UI state
	playMu            sync.Mutex
	cuedPaused        atomic.Bool
	stopAfterCurrent  atomic.Bool
	playMode          atomic.Bool
	playGen           atomic.Uint64
	consecutiveErrors atomic.Int32
	curCancel         context.CancelFunc

	viewMode           string // "queue" | "history" | "unplayable"
	activeTab          string // "tab-player" | "tab-settings" | "tab-overlay"
	addStatus          string
	quickAddText       string
	importPlaylistURL  string
	confirmClearBackup bool
	backupFilter       string
	showMoreBackup     bool
	lastOverlayKey     string

	uiMu          sync.Mutex
	revision      uint64
	visualMu      sync.Mutex
	lastVisualSig map[string]string

	// TTS & Mic audio ducking
	ttsMu          sync.Mutex
	saveDuckMu     sync.Mutex
	activeTTS      map[string]struct{}
	duckEnabled    bool
	duckPercent    float64 // 0..100 (% of userVolume while TTS is speaking)
	micActive      bool
	micDuckEnabled bool
	micDuckPercent float64 // 0..100 (% of userVolume while mic activity is detected)
	userVolume     float32
	muted          bool
	lastUnmuted    float32
	rampGen        atomic.Uint64

	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewCrowdDJPlugin constructs a CrowdDJ TownCrier plugin instance.
func NewCrowdDJPlugin(cfg *config.Config, yt ytauth.SessionProvider, res media.Resolver) *CrowdDJPlugin {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	userVol := cfg.Volume
	if userVol < 0 {
		userVol = 0
	}
	if userVol > 1 {
		userVol = 1
	}
	lastUnmuted := userVol
	if lastUnmuted <= 0 {
		lastUnmuted = 0.8
	}

	qm := queue.NewManager(cfg)
	vs := queue.NewVoteSkip()
	proc := platform.NewCommandProcessor(cfg, qm, vs, res)

	return &CrowdDJPlugin{
		cfg:            cfg,
		ytProvider:     yt,
		resolver:       res,
		queueMgr:       qm,
		voteSkip:       vs,
		processor:      proc,
		deviceMap:      make(map[string]string),
		viewMode:       "queue",
		activeTab:      "tab-player",
		revision:       1,
		activeTTS:      make(map[string]struct{}),
		duckEnabled:    true,
		duckPercent:    25,
		micDuckEnabled: true,
		micDuckPercent: 25,
		userVolume:     userVol,
		muted:          userVol == 0,
		lastUnmuted:    lastUnmuted,
		stopCh:         make(chan struct{}),
	}
}

// Manifest declares CrowdDJ's capabilities, permissions, settings schema, and main tab view.
func (p *CrowdDJPlugin) Manifest() *pluginv1.Manifest {
	p.mu.Lock()
	deviceNames, _ := p.refreshDeviceChoicesLocked()
	selectedDev := p.resolveSelectedDeviceLabelLocked()
	p.mu.Unlock()

	ytStatus := "Not signed in (using zero-auth resolver)"
	if p.ytProvider != nil && p.ytProvider.Status().SignedIn {
		ytStatus = "Signed in via YouTube Music WebView"
	}

	devOpts := make([]*pluginv1.SelectOption, 0, len(deviceNames))
	for _, name := range deviceNames {
		devOpts = append(devOpts, &pluginv1.SelectOption{Label: name, Value: name})
	}

	return &pluginv1.Manifest{
		Uuid:                 PluginUUID,
		Name:                 "CrowdDJ",
		Version:              strings.TrimPrefix(PluginVersion, "v"),
		Author:               "mrpoundsign",
		Description:          "Stream song requests, backup playlists, YouTube Music playback, TTS & mic audio ducking, and OBS Now Playing overlay.",
		ApiVersion:           &pluginv1.ProtocolVersion{Major: 1, Minor: 1, Patch: 0, MinHostMinor: 1},
		RequiredCapabilities: []string{"core.v1", "events.v1", "ui.v1", "overlay.v1", "overlay.routes.v1", "overlay.widgets.v1", "bot.actions.v1"},
		SubscribedEvents:     []string{"message", "redemption", "tts_lifecycle", "mic_activity"},
		Permissions: &pluginv1.Permissions{
			ReadEvents:       true,
			OverlayBroadcast: true,
			UiViews:          true,
		},
		Actions: []*pluginv1.ActionDescriptor{
			{
				Id: "play_pause", Name: "Play / Pause", Category: "CrowdDJ",
				Description:  "Toggle playback or start the next queued/backup track.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Play", DefaultColor: "#64748B", HideTitle: true,
				DefaultImage: defaultActionSVG("play_pause"),
			},
			{
				Id: "skip", Name: "Skip Song", Category: "CrowdDJ",
				Description:  "Skip the currently playing song.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Skip", DefaultColor: "#06B6D4", HideTitle: true,
				DefaultImage: defaultActionSVG("skip"),
			},
			{
				Id: "toggle_requests", Name: "Toggle Requests", Category: "CrowdDJ",
				Description:  "Open or close incoming viewer song requests.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Requests", DefaultColor: "#10B981", HideTitle: true,
				DefaultImage: defaultActionSVG("toggle_requests"),
			},
			{
				Id: "volume", Name: "Volume Control", Category: "CrowdDJ",
				Description:  "Adjust CrowdDJ music volume (Encoder dial or Keypad step/mute).",
				Controllers:  []string{"Keypad", "Encoder"},
				DefaultTitle: "80%", DefaultColor: "#06B6D4", HideTitle: true,
				DefaultImage: defaultActionSVG("volume"),
			},
			{
				Id: "stop", Name: "Stop Playback", Category: "CrowdDJ",
				Description:  "Stop CrowdDJ music playback and clear the current track.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Stop", DefaultColor: "#EF4444", HideTitle: true,
				DefaultImage: defaultActionSVG("stop"),
			},
			{
				Id: "stop_after_current", Name: "Stop After Current Song", Category: "CrowdDJ",
				Description:  "Toggle, enable, or disable stopping playback automatically when the current song finishes.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Stop After", DefaultColor: "#F59E0B", HideTitle: true,
				DefaultImage: defaultActionSVG("stop_after_current"),
				ParamsSchema: []*pluginv1.SettingField{
					{
						Key:     "mode",
						Label:   "Mode",
						Type:    pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT,
						Section: "Parameters",
						Options: []*pluginv1.SelectOption{
							{Label: "Toggle", Value: "toggle"},
							{Label: "Enable (Stop After Current Song)", Value: "enable"},
							{Label: "Disable (Cancel Stop After Current)", Value: "disable"},
						},
						DefaultValue: pluginsdk.SetSettingString(nil, "v", "toggle").GetValues()["v"],
					},
				},
			},
			{
				Id: "save_backup", Name: "Save to Backup", Category: "CrowdDJ",
				Description:  "Save the active song to your backup playlist.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Save", DefaultColor: "#F59E0B", HideTitle: true,
				DefaultImage: defaultActionSVG("save_backup"),
			},
			{
				Id: "mute_toggle", Name: "Toggle Music Mute", Category: "CrowdDJ",
				Description:  "Mute or unmute CrowdDJ audio output.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Mute", DefaultColor: "#F43F5E", HideTitle: true,
				DefaultImage: defaultActionSVG("mute_toggle"),
			},
			{
				Id: "volume_up", Name: "Volume Up (+5%)", Category: "CrowdDJ",
				Description:  "Increase CrowdDJ music volume by 5%.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Vol +", DefaultColor: "#06B6D4", HideTitle: true,
				DefaultImage: defaultActionSVG("volume_up"),
			},
			{
				Id: "volume_down", Name: "Volume Down (-5%)", Category: "CrowdDJ",
				Description:  "Decrease CrowdDJ music volume by 5%.",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Vol -", DefaultColor: "#06B6D4", HideTitle: true,
				DefaultImage: defaultActionSVG("volume_down"),
			},
			{
				Id: "volume_set", Name: "Set Music Volume (0-100)", Category: "CrowdDJ",
				Description:  "Set CrowdDJ volume to args.volume (0-100%).",
				Controllers:  []string{"Keypad"},
				DefaultTitle: "Set Vol", DefaultColor: "#06B6D4", HideTitle: true,
				DefaultImage: defaultActionSVG("volume"),
			},
		},
		Triggers: []*pluginv1.TriggerDescriptor{
			{
				Id:          TriggerStopAfterCurrentTriggered,
				Name:        "Stopped After Current Song",
				Category:    "CrowdDJ",
				Description: "Fires when CrowdDJ finishes (or stops) the current song and halts playback because Stop After Current Song was armed.",
			},
			{
				Id:          TriggerStopAfterCurrentChanged,
				Name:        "Stop After Current Changed",
				Category:    "CrowdDJ",
				Description: "Fires whenever Stop After Current Song is armed or disarmed (args.enabled).",
			},
			{
				Id:          TriggerTrackStarted,
				Name:        "Track Started",
				Category:    "CrowdDJ",
				Description: "Fires when CrowdDJ begins playing a song.",
			},
			{
				Id:          TriggerTrackEnded,
				Name:        "Track Ended",
				Category:    "CrowdDJ",
				Description: "Fires when a song finishes naturally (args.stoppedAfterCurrent indicates whether playback stopped afterward).",
			},
			{
				Id:          TriggerPlaybackStopped,
				Name:        "Playback Stopped",
				Category:    "CrowdDJ",
				Description: "Fires when CrowdDJ playback stops (manual, stop_after_current, queue_empty, autoplay_off, or error).",
			},
		},
		Views: []*pluginv1.ViewDescriptor{
			{
				Id:        "player",
				Title:     "CrowdDJ",
				IconName:  "music",
				Placement: pluginv1.ViewPlacement_VIEW_PLACEMENT_MAIN_TAB,
			},
		},
		OverlayWidgets: []*pluginv1.OverlayWidgetDescriptor{
			{
				Id:                "now_playing",
				Name:              "CrowdDJ — Now Playing",
				Description:       "Glassmorphic song request card with live audio spectrum, progress bar, and vinyl fallback.",
				IconName:          "music",
				EntryAsset:        "now_playing.html",
				DefaultX:          2,
				DefaultY:          82,
				DefaultW:          28,
				DefaultH:          15,
				MinW:              16,
				MinH:              8,
				SupportsHostTheme: true,
				StyleSchema: []*pluginv1.SettingField{
					{
						Key:     "display_mode",
						Label:   "Visibility Mode",
						Type:    pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT,
						Section: "Appearance",
						Options: []*pluginv1.SelectOption{
							{Label: "While Playing (Hide When Paused/Stopped)", Value: "While Playing"},
							{Label: "While Playing or Paused (Hide When Stopped)", Value: "While Playing or Paused"},
							{Label: "Always Visible (Show Even When Stopped)", Value: "Always Visible"},
							{Label: "On Track Change (10s)", Value: "On Track Change (10s)"},
						},
						DefaultValue: pluginsdk.SetSettingString(nil, "v", "While Playing").GetValues()["v"],
					},
					{
						Key:     "position",
						Label:   "Standalone Position",
						Type:    pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT,
						Section: "Appearance",
						Help:    "Used when adding CrowdDJ's standalone URL in OBS. Unified Canvas (/overlay) controls placement directly.",
						Options: []*pluginv1.SelectOption{
							{Label: "Bottom-Left", Value: "Bottom-Left"},
							{Label: "Bottom-Center", Value: "Bottom-Center"},
							{Label: "Bottom-Right", Value: "Bottom-Right"},
							{Label: "Top-Left", Value: "Top-Left"},
							{Label: "Top-Center", Value: "Top-Center"},
							{Label: "Top-Right", Value: "Top-Right"},
						},
						DefaultValue: pluginsdk.SetSettingString(nil, "v", "Bottom-Left").GetValues()["v"],
					},
					{
						Key:          "accent_color",
						Label:        "Accent Color",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR,
						Section:      "Colors & Glass",
						DefaultValue: pluginsdk.SetSettingString(nil, "v", "#6C5CE7").GetValues()["v"],
					},
					{
						Key:          "bg_color",
						Label:        "Card Background Color",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_COLOR,
						Section:      "Colors & Glass",
						DefaultValue: pluginsdk.SetSettingString(nil, "v", "#121218").GetValues()["v"],
					},
					{
						Key:          "bg_opacity",
						Label:        "Background Opacity (%)",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER,
						Section:      "Colors & Glass",
						MinValue:     0,
						MaxValue:     100,
						Step:         5,
						DefaultValue: pluginsdk.SetSettingNumber(nil, "v", 90).GetValues()["v"],
					},
					{
						Key:          "card_radius",
						Label:        "Corner Radius (px)",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER,
						Section:      "Colors & Glass",
						MinValue:     0,
						MaxValue:     28,
						Step:         1,
						DefaultValue: pluginsdk.SetSettingNumber(nil, "v", 18).GetValues()["v"],
					},
					{
						Key:          "scale",
						Label:        "Widget Scale (%)",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER,
						Section:      "Colors & Glass",
						MinValue:     50,
						MaxValue:     200,
						Step:         5,
						DefaultValue: pluginsdk.SetSettingNumber(nil, "v", 100).GetValues()["v"],
					},
					{
						Key:          "show_thumbnail",
						Label:        "Show Album Art / Spinning Vinyl",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL,
						Section:      "Elements",
						DefaultValue: pluginsdk.SetSettingBool(nil, "v", true).GetValues()["v"],
					},
					{
						Key:          "show_requester",
						Label:        "Show Requester / Discovery Pill",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL,
						Section:      "Elements",
						DefaultValue: pluginsdk.SetSettingBool(nil, "v", true).GetValues()["v"],
					},
					{
						Key:          "show_progress",
						Label:        "Show Progress Bar & Timestamps",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL,
						Section:      "Elements",
						DefaultValue: pluginsdk.SetSettingBool(nil, "v", true).GetValues()["v"],
					},
					{
						Key:          "show_spectrum",
						Label:        "Show Live Audio Spectrum Bars",
						Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL,
						Section:      "Elements",
						DefaultValue: pluginsdk.SetSettingBool(nil, "v", true).GetValues()["v"],
					},
				},
			},
		},
		GlobalSettingsSchema: []*pluginv1.SettingField{
			{
				Key:          "enable_tts_ducking",
				Label:        "Duck Music During TownCrier TTS",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL,
				Section:      "Audio & Ducking",
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_BoolVal{BoolVal: true}},
			},
			{
				Key:          "duck_percent",
				Label:        "Music Volume While TTS Speaks (%)",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER,
				Section:      "Audio & Ducking",
				MinValue:     0,
				MaxValue:     100,
				Step:         5,
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_NumberVal{NumberVal: 25}},
				Help:         "Percentage of current music volume (0-100) while TownCrier is speaking.",
			},
			{
				Key:          "enable_mic_ducking",
				Label:        "Duck Music During Mic Activity",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BOOL,
				Section:      "Audio & Ducking",
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_BoolVal{BoolVal: true}},
			},
			{
				Key:          "mic_duck_percent",
				Label:        "Music Volume While Speaking on Mic (%)",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_NUMBER,
				Section:      "Audio & Ducking",
				MinValue:     0,
				MaxValue:     100,
				Step:         5,
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_NumberVal{NumberVal: 25}},
				Help:         "Percentage of current music volume (0-100) while speaking into your microphone (uses TownCrier Settings → Audio & Devices → Input).",
			},
			{
				Key:          "audio_device",
				Label:        "Music Output Device",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT,
				Section:      "Audio & Ducking",
				Options:      devOpts,
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_StringVal{StringVal: selectedDev}},
			},
			{
				Key:          "test_audio_device",
				Label:        "Test Output Device",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON,
				Section:      "Audio & Ducking",
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_ButtonVal{ButtonVal: &pluginv1.ButtonValue{Label: "Play Test Chime"}}},
			},
			{
				Key:          "yt_status",
				Label:        "YouTube Music Session",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_INFO,
				Section:      "YouTube Music",
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_InfoVal{InfoVal: &pluginv1.InfoValue{Text: ytStatus}}},
			},
			{
				Key:          "yt_signin",
				Label:        "Sign In to YouTube Music",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON,
				Section:      "YouTube Music",
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_ButtonVal{ButtonVal: &pluginv1.ButtonValue{Label: "Sign In to YouTube Music"}}},
			},
			{
				Key:          "yt_signout",
				Label:        "Sign Out of YouTube Music",
				Type:         pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON,
				Section:      "YouTube Music",
				DefaultValue: &pluginv1.SettingValue{Kind: &pluginv1.SettingValue_ButtonVal{ButtonVal: &pluginv1.ButtonValue{Label: "Sign Out"}}},
			},
		},
	}
}

func enumerateDeviceChoices() ([]string, map[string]string) {
	names := []string{"Default Audio Device"}
	mapping := map[string]string{"Default Audio Device": ""}
	devs, err := audio.EnumeratePlaybackDevices()
	if err == nil {
		for _, d := range devs {
			if strings.TrimSpace(d.Name) == "" {
				continue
			}
			label := d.Name
			if d.IsDefault {
				label += " (System Default)"
			}
			if _, exists := mapping[label]; !exists {
				names = append(names, label)
				mapping[label] = d.ID
			}
		}
	}
	return names, mapping
}

func (p *CrowdDJPlugin) refreshDeviceChoicesLocked() ([]string, map[string]string) {
	names, mapping := enumerateDeviceChoices()
	p.deviceNames = append([]string(nil), names...)
	p.deviceMap = make(map[string]string, len(mapping))
	maps.Copy(p.deviceMap, mapping)
	namesCopy := append([]string(nil), p.deviceNames...)
	mapCopy := make(map[string]string, len(p.deviceMap))
	maps.Copy(mapCopy, p.deviceMap)
	return namesCopy, mapCopy
}

func (p *CrowdDJPlugin) lookupDeviceIDLocked(devName string) (string, string, bool) {
	target := strings.TrimSpace(devName)
	if target == "" {
		return "", "", false
	}
	if id, ok := p.deviceMap[target]; ok {
		return target, id, true
	}
	strippedTarget := strings.TrimSuffix(target, " (System Default)")
	for _, label := range p.deviceNames {
		if strings.EqualFold(label, target) || strings.EqualFold(strings.TrimSuffix(label, " (System Default)"), strippedTarget) {
			return label, p.deviceMap[label], true
		}
	}
	return "", "", false
}

func (p *CrowdDJPlugin) resolveSelectedDeviceLabelLocked() string {
	if len(p.deviceNames) == 0 {
		p.refreshDeviceChoicesLocked()
	}
	if p.cfg == nil {
		return "Default Audio Device"
	}
	if p.cfg.AudioDeviceID != "" {
		for _, label := range p.deviceNames {
			devID := p.deviceMap[label]
			if devID != "" && audio.MatchHexDeviceIDStrings(devID, p.cfg.AudioDeviceID) {
				return label
			}
		}
	}
	if p.cfg.AudioDeviceID == "" {
		return "Default Audio Device"
	}
	if canonical, _, ok := p.lookupDeviceIDLocked(p.cfg.AudioDeviceName); ok {
		return canonical
	}
	return "Default Audio Device"
}

func (p *CrowdDJPlugin) selectAudioDevice(devName string, syncHost bool) error {
	p.mu.Lock()
	if len(p.deviceNames) == 0 {
		p.refreshDeviceChoicesLocked()
	}
	canonicalLabel, devID, ok := p.lookupDeviceIDLocked(devName)
	if !ok {
		p.refreshDeviceChoicesLocked()
		canonicalLabel, devID, ok = p.lookupDeviceIDLocked(devName)
	}
	if !ok {
		p.mu.Unlock()
		return fmt.Errorf("audio device %q not found", devName)
	}
	changed := p.cfg.AudioDeviceID != devID || p.cfg.AudioDeviceName != canonicalLabel
	idChanged := p.cfg.AudioDeviceID != devID
	p.cfg.AudioDeviceID = devID
	p.cfg.AudioDeviceName = canonicalLabel
	pl := p.player
	p.mu.Unlock()

	if changed {
		_ = p.cfg.Save()
	}
	var switchErr error
	if idChanged && pl != nil {
		switchErr = pl.SwitchDevice(devID)
	}
	if syncHost {
		p.persistPluginGlobalSettingsAsync()
	}
	return switchErr
}

// Init initializes CrowdDJ's audio player, SQLite backup DB, backup playlist, and background tickers.
func (p *CrowdDJPlugin) Init(h *pluginsdk.Host) error {
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()

	pl, err := audio.NewStreamPlayer(p.cfg.AudioDeviceID)
	if err != nil {
		log.Printf("CrowdDJ plugin warning: audio device init failed (%v), falling back to default", err)
		pl, _ = audio.NewStreamPlayer("")
	}
	if pl != nil {
		pl.SetVolume(p.effectiveVolume())
	}

	db, dbErr := media.OpenPlaylistDB()
	if dbErr != nil {
		log.Printf("CrowdDJ plugin warning: failed opening playlist DB: %v", dbErr)
	}

	p.mu.Lock()
	p.player = pl
	p.playlistDB = db
	p.unplayableStore = media.NewUnplayableStore()
	p.mu.Unlock()

	if h != nil {
		if gs, gsErr := h.GetGlobalSettings(); gsErr == nil && gs != nil {
			p.applyGlobalSettings(gs)
		}
		h.Logf("CrowdDJ plugin initialized")
	}

	p.initBackupPlaylist()
	p.startProgressTicker()
	p.startSpectrumTicker()
	p.pushActionVisuals()
	return nil
}

// Shutdown cleanly halts playback, tickers, and the SQLite playlist handle.
func (p *CrowdDJPlugin) Shutdown() error {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	p.playGen.Add(1)

	p.mu.Lock()
	if p.curCancel != nil {
		p.curCancel()
		p.curCancel = nil
	}
	pl := p.player
	db := p.playlistDB
	p.player = nil
	p.playlistDB = nil
	p.mu.Unlock()

	if pl != nil {
		_ = pl.Close()
	}
	if db != nil {
		_ = db.Close()
	}
	return nil
}

// OnGlobalSettings applies updated host settings (ducking toggles/percents, audio device).
func (p *CrowdDJPlugin) OnGlobalSettings(settings *pluginv1.SettingsMap) error {
	p.applyGlobalSettings(settings)
	_ = p.pushFullSnapshot()
	return nil
}

func (p *CrowdDJPlugin) applyGlobalSettings(settings *pluginv1.SettingsMap) {
	if settings == nil {
		return
	}
	duckOn := pluginsdk.GetSettingBool(settings, "enable_tts_ducking", true)
	duckPct := min(max(pluginsdk.GetSettingNumber(settings, "duck_percent", 25), 0), 100)
	micDuckOn := pluginsdk.GetSettingBool(settings, "enable_mic_ducking", true)
	micDuckPct := min(max(pluginsdk.GetSettingNumber(settings, "mic_duck_percent", 25), 0), 100)

	p.ttsMu.Lock()
	p.duckEnabled = duckOn
	p.duckPercent = duckPct
	p.micDuckEnabled = micDuckOn
	p.micDuckPercent = micDuckPct
	p.ttsMu.Unlock()

	p.applyEffectiveVolumeImmediate()

	if devName := strings.TrimSpace(pluginsdk.GetSettingString(settings, "audio_device", "")); devName != "" {
		_ = p.selectAudioDevice(devName, false)
	}
}

// OnConfigAction handles YouTube Music WebView sign-in/sign-out and audio test actions from Settings -> Plugins.
func (p *CrowdDJPlugin) OnConfigAction(actionKey string, settings *pluginv1.SettingsMap) error {
	p.mu.RLock()
	h := p.host
	yt := p.ytProvider
	pl := p.player
	p.mu.RUnlock()

	switch actionKey {
	case "test_audio_device":
		if pl == nil {
			return errors.New("audio player is not initialized")
		}
		return pl.PlayTestChime()

	case "yt_signin":
		if yt == nil || !yt.Status().Supported {
			return errors.New("YouTube Music WebView sign-in is not supported on this platform")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := yt.SignIn(ctx); err != nil {
			return err
		}
		updated := pluginsdk.SetSettingInfo(settings, "yt_status", "Signed in via YouTube Music WebView", false)
		if h != nil {
			_ = h.SaveGlobalSettings(updated)
		}
		return p.pushFullSnapshot()

	case "yt_signout":
		if yt != nil {
			_ = yt.SignOut(context.Background())
		}
		updated := pluginsdk.SetSettingInfo(settings, "yt_status", "Not signed in (using zero-auth resolver)", false)
		if h != nil {
			_ = h.SaveGlobalSettings(updated)
		}
		return p.pushFullSnapshot()

	default:
		return fmt.Errorf("unknown CrowdDJ config action %q", actionKey)
	}
}

// RunAction executes CrowdDJ v1.0.0 plugin actions triggered by TownCrier's Bot engine, Stream Deck, or PoundControl.
func (p *CrowdDJPlugin) RunAction(req *pluginv1.RunActionRequest) (*pluginv1.RunActionResponse, error) {
	if req == nil {
		return &pluginv1.RunActionResponse{ContinueChain: true}, nil
	}
	actionID := strings.ToLower(strings.TrimSpace(req.GetActionId()))
	switch actionID {
	case "play_pause", "play", "pause":
		p.togglePlayPause()
	case "skip", "next":
		p.skipCurrent()
	case "stop":
		p.stopPlayback()
	case "stop_after_current", "stop_after_song", "toggle_stop_after_current":
		target := !p.stopAfterCurrent.Load()
		mode := strings.ToLower(strings.TrimSpace(pluginsdk.GetArgString(req.GetArgs(), "mode", "")))
		switch mode {
		case "enable", "on", "true", "1":
			target = true
		case "disable", "off", "false", "0", "cancel":
			target = false
		case "toggle":
			target = !p.stopAfterCurrent.Load()
		default:
			if b, ok := parseActionBool(req.GetArgs(), "enabled"); ok {
				target = b
			}
		}
		p.setStopAfterCurrent(target)
		return &pluginv1.RunActionResponse{
			ContinueChain: true,
			UpdatedArgs:   pluginsdk.SetArgBool(req.GetArgs(), "stopAfterCurrent", target),
		}, nil
	case "toggle_requests":
		p.cfg.AcceptingRequests = !p.cfg.AcceptingRequests
		_ = p.cfg.Save()
		_ = p.pushFullSnapshot()
	case "save_backup":
		if curr := p.queueMgr.CurrentTrack(); curr != nil {
			if err := p.saveTrackToBackup(curr); err != nil {
				return &pluginv1.RunActionResponse{
					ContinueChain: false,
					Error:         &pluginv1.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INTERNAL, Message: err.Error()},
				}, nil
			}
			p.setStatus(fmt.Sprintf("Saved %q to Backup Playlist", curr.Title))
			_ = p.pushFullSnapshot()
		}
	case "mute_toggle", "mute":
		p.toggleMuteAction()
	case "volume_up":
		p.adjustVolumeDelta(0.05)
	case "volume_down":
		p.adjustVolumeDelta(-0.05)
	case "volume_set":
		if pct, ok := parseActionVolume(req.GetArgs(), "volume"); ok {
			p.setUserVolume(pct, true)
			_ = p.pushFullSnapshot()
		}
	case "volume":
		if muteReq, ok := parseActionBool(req.GetArgs(), "mute_toggle"); ok && muteReq {
			p.toggleMuteAction()
		} else if delta, hasDelta := parseActionFloat(req.GetArgs(), "delta"); hasDelta {
			if math.Abs(delta) > 1.5 {
				delta /= 100.0
			}
			p.adjustVolumeDelta(float32(delta))
		} else if pct, hasVol := parseActionVolume(req.GetArgs(), "volume"); hasVol {
			p.setUserVolume(pct, true)
			_ = p.pushFullSnapshot()
		} else {
			p.toggleMuteAction()
		}
	default:
		return &pluginv1.RunActionResponse{
			ContinueChain: false,
			Error:         &pluginv1.APIError{Code: pluginv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, Message: fmt.Sprintf("unknown CrowdDJ action %q", actionID)},
		}, nil
	}
	return &pluginv1.RunActionResponse{ContinueChain: true, UpdatedArgs: req.GetArgs()}, nil
}

func (p *CrowdDJPlugin) toggleMuteAction() {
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
}

func (p *CrowdDJPlugin) adjustVolumeDelta(delta float32) {
	p.ttsMu.Lock()
	next := p.userVolume + delta
	p.ttsMu.Unlock()
	if next > 1 {
		next = 1
	}
	if next < 0 {
		next = 0
	}
	p.setUserVolume(next, true)
	_ = p.pushFullSnapshot()
}

func parseActionFloat(args *pluginv1.ActionArgs, key string) (float64, bool) {
	if args == nil || args.GetArgs() == nil {
		return 0, false
	}
	v := args.GetArgs()[key]
	if v == nil {
		return 0, false
	}
	switch k := v.Kind.(type) {
	case *pluginv1.ActionValue_DoubleVal:
		return k.DoubleVal, true
	case *pluginv1.ActionValue_IntVal:
		return float64(k.IntVal), true
	case *pluginv1.ActionValue_StringVal:
		s := strings.TrimSpace(k.StringVal)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func parseActionVolume(args *pluginv1.ActionArgs, key string) (float32, bool) {
	v, ok := parseActionFloat(args, key)
	if !ok {
		return 0, false
	}
	if v > 1.5 {
		v /= 100.0
	}
	return float32(min(max(v, 0), 1)), true
}

func parseActionBool(args *pluginv1.ActionArgs, key string) (bool, bool) {
	if args == nil || args.GetArgs() == nil {
		return false, false
	}
	v := args.GetArgs()[key]
	if v == nil {
		return false, false
	}
	switch k := v.Kind.(type) {
	case *pluginv1.ActionValue_BoolVal:
		return k.BoolVal, true
	case *pluginv1.ActionValue_StringVal:
		b, err := strconv.ParseBool(strings.TrimSpace(k.StringVal))
		return b, err == nil
	case *pluginv1.ActionValue_IntVal:
		return k.IntVal != 0, true
	default:
		return false, false
	}
}

// OnEvent routes TownCrier Twitch/YouTube/Kick/TikTok chat & redemption events into CrowdDJ's CommandProcessor.
func (p *CrowdDJPlugin) OnEvent(ev *pluginv1.StreamEvent) error {
	if ev == nil {
		return nil
	}
	kind := strings.ToLower(strings.TrimSpace(ev.GetKind()))
	if kind != "message" && kind != "redemption" {
		return nil
	}

	isRedemption := kind == "redemption"
	if isRedemption && p.cfg.Twitch.RewardOnly && strings.TrimSpace(p.cfg.Twitch.RewardTitle) != "" {
		if !strings.EqualFold(strings.TrimSpace(ev.GetRewardTitle()), strings.TrimSpace(p.cfg.Twitch.RewardTitle)) {
			return nil
		}
	}

	text := strings.TrimSpace(ev.GetText())
	if text == "" {
		return nil
	}
	user := strings.TrimSpace(ev.GetUserName())
	if user == "" {
		user = strings.TrimSpace(ev.GetDisplayName())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	res := p.processor.ProcessMessage(ctx, user, ev.GetRoles(), text, isRedemption)
	if !res.Handled {
		return nil
	}

	if res.Reply != "" {
		p.mu.RLock()
		h := p.host
		p.mu.RUnlock()
		if h != nil {
			h.Logf("[Chat %s] %s", res.Command, res.Reply)
		}
	}

	switch res.Action {
	case platform.ActionPlay:
		if !p.isPaused() && (!p.stopAfterCurrent.Load() || p.queueMgr.CurrentTrack() == nil) {
			p.playNext(true)
		} else {
			_ = p.pushFullSnapshot()
		}
	case platform.ActionAdd, platform.ActionClear:
		_ = p.pushFullSnapshot()
	case platform.ActionSkip:
		p.skipCurrent()
	case platform.ActionPause:
		p.pausePlayback()
	case platform.ActionResume:
		p.resumeOrPlay()
	case platform.ActionStopAfterCurrent:
		target := !p.stopAfterCurrent.Load()
		if res.StopAfterCurrent != nil {
			target = *res.StopAfterCurrent
		}
		p.setStopAfterCurrent(target)
	case platform.ActionVolume:
		p.setUserVolume(res.VolumeTarget, false)
		_ = p.pushFullSnapshot()
	default:
		_ = p.pushFullSnapshot()
	}
	return nil
}

// OnTTSLifecycle smoothly ducks CrowdDJ playback while TownCrier TTS audio is speaking.
func (p *CrowdDJPlugin) OnTTSLifecycle(ev *pluginv1.TTSSpeechLifecycleEvent) error {
	if ev == nil {
		return nil
	}
	id := strings.TrimSpace(ev.GetId())
	if id == "" {
		id = "_default"
	}

	p.ttsMu.Lock()
	prevFactor := p.effectiveDuckFactorLocked()
	if ev.GetFinished() {
		delete(p.activeTTS, id)
	} else {
		p.activeTTS[id] = struct{}{}
	}
	nextFactor := p.effectiveDuckFactorLocked()
	p.ttsMu.Unlock()

	if nextFactor < prevFactor {
		p.rampToEffectiveVolume(120*time.Millisecond, 6)
	} else if nextFactor > prevFactor {
		p.rampToEffectiveVolume(240*time.Millisecond, 8)
	}
	return nil
}

// OnMicActivity smoothly ducks CrowdDJ playback while TownCrier detects microphone activity.
func (p *CrowdDJPlugin) OnMicActivity(ev *pluginv1.MicActivityEvent) error {
	if ev == nil {
		return nil
	}
	p.ttsMu.Lock()
	prevFactor := p.effectiveDuckFactorLocked()
	p.micActive = ev.GetActive()
	nextFactor := p.effectiveDuckFactorLocked()
	p.ttsMu.Unlock()

	if nextFactor < prevFactor {
		p.rampToEffectiveVolume(120*time.Millisecond, 6)
	} else if nextFactor > prevFactor {
		p.rampToEffectiveVolume(240*time.Millisecond, 8)
	}
	return nil
}

func (p *CrowdDJPlugin) effectiveDuckFactorLocked() float64 {
	factor := 1.0
	if p.duckEnabled && len(p.activeTTS) > 0 {
		factor = min(factor, p.duckPercent/100.0)
	}
	if p.micDuckEnabled && p.micActive {
		factor = min(factor, p.micDuckPercent/100.0)
	}
	return factor
}

func (p *CrowdDJPlugin) persistDuckingSettingsAsync() {
	p.persistPluginGlobalSettingsAsync()
}

func (p *CrowdDJPlugin) persistPluginGlobalSettingsAsync() {
	p.mu.RLock()
	h := p.host
	p.mu.RUnlock()
	if h == nil {
		return
	}
	go func() {
		p.saveDuckMu.Lock()
		defer p.saveDuckMu.Unlock()

		gs, _ := h.GetGlobalSettings()
		p.ttsMu.Lock()
		duckOn := p.duckEnabled
		duckPct := p.duckPercent
		micDuckOn := p.micDuckEnabled
		micDuckPct := p.micDuckPercent
		p.ttsMu.Unlock()

		p.mu.Lock()
		selectedDev := p.resolveSelectedDeviceLabelLocked()
		p.mu.Unlock()

		gs = pluginsdk.SetSettingBool(gs, "enable_tts_ducking", duckOn)
		gs = pluginsdk.SetSettingNumber(gs, "duck_percent", duckPct)
		gs = pluginsdk.SetSettingBool(gs, "enable_mic_ducking", micDuckOn)
		gs = pluginsdk.SetSettingNumber(gs, "mic_duck_percent", micDuckPct)
		gs = pluginsdk.SetSettingString(gs, "audio_device", selectedDev)
		_ = h.SaveGlobalSettings(gs)
	}()
}

func (p *CrowdDJPlugin) effectiveVolume() float32 {
	p.ttsMu.Lock()
	base := p.userVolume
	factor := p.effectiveDuckFactorLocked()
	muted := p.muted
	p.ttsMu.Unlock()

	if muted || base <= 0 {
		return 0
	}
	return base * float32(factor)
}

func (p *CrowdDJPlugin) applyEffectiveVolumeImmediate() {
	p.rampGen.Add(1)
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()
	if pl != nil {
		pl.SetVolume(p.effectiveVolume())
	}
}

func (p *CrowdDJPlugin) rampToEffectiveVolume(duration time.Duration, steps int) {
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()
	if pl == nil || steps <= 1 || testing.Testing() {
		p.applyEffectiveVolumeImmediate()
		return
	}
	gen := p.rampGen.Add(1)
	startVol := pl.Volume()
	targetVol := p.effectiveVolume()
	stepDur := duration / time.Duration(steps)

	go func() {
		for i := 1; i <= steps; i++ {
			if p.rampGen.Load() != gen {
				return
			}
			select {
			case <-p.stopCh:
				return
			case <-time.After(stepDur):
			}
			if p.rampGen.Load() != gen {
				return
			}
			alpha := float32(i) / float32(steps)
			vol := startVol + (targetVol-startVol)*alpha
			pl.SetVolume(vol)
		}
	}()
}

func (p *CrowdDJPlugin) setUserVolume(vol float32, fromUI bool) {
	if vol < 0 {
		vol = 0
	}
	if vol > 1 {
		vol = 1
	}

	p.ttsMu.Lock()
	p.userVolume = vol
	p.muted = vol == 0
	if vol > 0 {
		p.lastUnmuted = vol
	}
	p.ttsMu.Unlock()

	p.cfg.Volume = vol
	_ = p.cfg.Save()
	p.applyEffectiveVolumeImmediate()
	p.pushActionVisuals()

	if !fromUI {
		p.broadcastOverlayIfNeeded(true)
	}
}

func (p *CrowdDJPlugin) isPaused() bool {
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()
	return p.cuedPaused.Load() || (pl != nil && pl.IsPaused())
}

func (p *CrowdDJPlugin) isAudioStreaming() bool {
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()
	return pl != nil && pl.IsPlaying() && !p.cuedPaused.Load()
}

func (p *CrowdDJPlugin) isPlaying() bool {
	if p.isPaused() {
		return false
	}
	return p.playMode.Load() || p.isAudioStreaming()
}

func (p *CrowdDJPlugin) cueInitialTrackPaused() {
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()
	if (pl != nil && pl.IsPlaying()) || p.queueMgr.CurrentTrack() != nil {
		return
	}
	next, _ := p.queueMgr.NextTrack()
	if next == nil {
		return
	}
	p.queueMgr.SetCurrentTrack(next)
	p.voteSkip.Reset(next.ID)
	p.cuedPaused.Store(true)
}

func (p *CrowdDJPlugin) applyBackupTracks(rawTracks []*media.Track, saveCache bool) int {
	playable, bad := media.PartitionPlaylistTracks(rawTracks)
	p.mu.RLock()
	us := p.unplayableStore
	pl := p.player
	p.mu.RUnlock()

	if len(bad) > 0 && us != nil {
		us.RecordBatch(bad)
	}
	if saveCache {
		_ = media.SaveBackupPlaylistCache(playable)
	}
	p.queueMgr.SetBackupPlaylist(playable, p.cfg.ShuffleBackup)
	if pl == nil || !pl.IsPlaying() {
		curr := p.queueMgr.CurrentTrack()
		if curr == nil {
			p.cueInitialTrackPaused()
		} else if p.cuedPaused.Load() && curr.IsBackup {
			if p.cfg.IsVideoBlacklisted(curr.ID, curr.WebpageURL) || !p.queueMgr.HasBackupTrack(curr.ID) {
				p.queueMgr.DiscardCurrentTrack()
				p.cuedPaused.Store(false)
				p.cueInitialTrackPaused()
			}
		}
	}
	p.broadcastOverlayIfNeeded(true)
	_ = p.pushFullSnapshot()
	return len(playable)
}

func (p *CrowdDJPlugin) initBackupPlaylist() {
	p.mu.RLock()
	db := p.playlistDB
	p.mu.RUnlock()

	if db != nil {
		if dbTracks, err := db.LoadActiveBackupTracks(); err == nil && len(dbTracks) > 0 {
			p.applyBackupTracks(dbTracks, false)
			return
		}
	}
	if cached, err := media.LoadBackupPlaylistCache(); err == nil && len(cached) > 0 {
		p.applyBackupTracks(cached, false)
	}
}

func (p *CrowdDJPlugin) importBackupPlaylistAsync(rawURL string) {
	plURL := strings.TrimSpace(rawURL)
	if plURL == "" {
		p.setStatus("Enter a YouTube or YouTube Music playlist URL to import.")
		_ = p.pushFullSnapshot()
		return
	}

	p.mu.RLock()
	res := p.resolver
	db := p.playlistDB
	us := p.unplayableStore
	p.mu.RUnlock()
	if res == nil {
		p.setStatus("Playlist resolver unavailable")
		_ = p.pushFullSnapshot()
		return
	}

	p.setStatus("Importing playlist...")
	_ = p.pushFullSnapshot()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		tracks, err := res.FetchPlaylist(ctx, plURL)
		cancel()
		if err != nil {
			p.setStatus("Playlist import failed: " + err.Error())
			_ = p.pushFullSnapshot()
			return
		}

		playable, bad := media.PartitionPlaylistTracks(tracks)
		if len(bad) > 0 && us != nil {
			us.RecordBatch(bad)
		}

		hadExisting := p.queueMgr.Snapshot().TotalBackupCount > 0
		var added int
		var active []*media.Track

		if db != nil {
			var dbErr error
			added, _, dbErr = db.ImportTracks(playable, false)
			if dbErr == nil {
				if dbActive, loadErr := db.LoadActiveBackupTracks(); loadErr == nil {
					active = dbActive
				}
			}
			if active == nil {
				active = playable
			}
		} else {
			active = playable
			for _, t := range playable {
				if t != nil && !p.queueMgr.HasBackupTrack(t.ID) {
					added++
				}
			}
		}

		p.mu.Lock()
		p.importPlaylistURL = ""
		p.mu.Unlock()

		var total int
		if hadExisting {
			for _, t := range active {
				if t == nil || (p.cfg != nil && p.cfg.IsVideoBlacklisted(t.ID, t.WebpageURL)) {
					continue
				}
				if !p.queueMgr.HasBackupTrack(t.ID) {
					cp := *t
					p.queueMgr.AddBackupTrack(&cp)
				}
			}
			_ = media.SaveBackupPlaylistCache(p.queueMgr.Snapshot().BackupQueue)
			total = p.queueMgr.Snapshot().TotalBackupCount
		} else {
			total = p.applyBackupTracks(active, true)
		}

		if added > 0 {
			p.setStatus(fmt.Sprintf("Imported %d new song(s) (%d total in Backup Playlist)", added, total))
		} else {
			p.setStatus(fmt.Sprintf("All songs already in Backup Playlist (%d total)", total))
		}
		p.broadcastOverlayIfNeeded(true)
		_ = p.pushFullSnapshot()
	}()
}

func (p *CrowdDJPlugin) clearBackupPlaylist() {
	p.mu.Lock()
	db := p.playlistDB
	p.confirmClearBackup = false
	p.mu.Unlock()

	if db != nil {
		if err := db.ClearAll(); err != nil {
			p.setStatus("Failed to clear Backup Playlist: " + err.Error())
			_ = p.pushFullSnapshot()
			return
		}
	}
	_ = media.SaveBackupPlaylistCache(nil)
	p.queueMgr.SetBackupPlaylist(nil, false)
	if curr := p.queueMgr.CurrentTrack(); curr != nil && curr.IsBackup && p.cuedPaused.Swap(false) {
		p.queueMgr.DiscardCurrentTrack()
	}
	p.setStatus("Backup Playlist cleared.")
	p.broadcastOverlayIfNeeded(true)
	_ = p.pushFullSnapshot()
}

func (p *CrowdDJPlugin) pausePlayback() {
	p.playMu.Lock()
	p.playMode.Store(false)
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()
	if pl != nil && pl.IsPlaying() {
		pl.Pause()
	} else if p.queueMgr.CurrentTrack() != nil {
		p.playGen.Add(1)
		p.mu.Lock()
		if p.curCancel != nil {
			p.curCancel()
			p.curCancel = nil
		}
		p.mu.Unlock()
		p.cuedPaused.Store(true)
	}
	p.playMu.Unlock()

	p.broadcastOverlayIfNeeded(true)
	_ = p.pushFullSnapshot()
}

func (p *CrowdDJPlugin) togglePlayPause() {
	p.playMu.Lock()
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()
	if (pl != nil && pl.IsPlaying()) || p.playMode.Load() {
		p.playMode.Store(false)
		if pl != nil && pl.IsPlaying() {
			pl.Pause()
		} else {
			p.playGen.Add(1)
			p.mu.Lock()
			if p.curCancel != nil {
				p.curCancel()
				p.curCancel = nil
			}
			p.mu.Unlock()
			if p.queueMgr.CurrentTrack() != nil {
				p.cuedPaused.Store(true)
			}
		}
		p.playMu.Unlock()
		p.broadcastOverlayIfNeeded(true)
		_ = p.pushFullSnapshot()
		return
	}
	p.playMu.Unlock()
	p.resumeOrPlay()
}

func (p *CrowdDJPlugin) resumeOrPlay() {
	p.playMu.Lock()
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()

	if p.cuedPaused.Load() {
		curr := p.queueMgr.CurrentTrack()
		p.cuedPaused.Store(false)
		shouldCutIn := curr != nil && curr.IsBackup && p.cfg.RequestsCutIn && !p.stopAfterCurrent.Load() && p.queueMgr.Snapshot().TotalRequestCount > 0
		if shouldCutIn {
			p.queueMgr.DiscardCurrentTrack()
			p.playMu.Unlock()
			p.playNext(true)
			return
		}
		if curr != nil {
			p.playMu.Unlock()
			p.startStreamingTrack(curr)
			return
		}
		p.playMu.Unlock()
		p.playNext(false)
		return
	}
	if pl != nil && pl.IsPaused() {
		p.playMode.Store(true)
		pl.Resume()
		p.playMu.Unlock()
		p.broadcastOverlayIfNeeded(true)
		_ = p.pushFullSnapshot()
		return
	}
	alreadyPlaying := pl != nil && pl.IsPlaying()
	p.playMu.Unlock()
	if !alreadyPlaying {
		p.playNext(false)
	}
}

func (p *CrowdDJPlugin) emitTrigger(triggerID string, track *media.Track, extra map[string]any) {
	p.mu.RLock()
	h := p.host
	p.mu.RUnlock()
	if h == nil {
		return
	}
	args := map[string]any{
		"queueLength": p.queueMgr.Snapshot().TotalRequestCount,
	}
	if track != nil {
		requester := strings.TrimPrefix(strings.TrimSpace(track.Requester), "@")
		if requester == "" || track.IsBackup {
			requester = "Backup Playlist"
		}
		args["trackId"] = track.ID
		args["title"] = track.Title
		args["artist"] = track.Artist
		args["requester"] = requester
		args["isBackup"] = track.IsBackup
		args["durationSec"] = int64(track.Duration.Seconds())
	}
	maps.Copy(args, extra)
	_ = h.EmitTrigger(triggerID, pluginsdk.ActionArgsFromMap(args))
}

func (p *CrowdDJPlugin) setStopAfterCurrent(enabled bool) {
	prev := p.stopAfterCurrent.Swap(enabled)
	if enabled {
		p.setStatus("Playback will stop after the current song ends")
	} else if prev {
		p.setStatus("Canceled stop after current song")
	}
	_ = p.pushFullSnapshot()
	if prev != enabled {
		p.emitTrigger(TriggerStopAfterCurrentChanged, p.queueMgr.CurrentTrack(), map[string]any{"enabled": enabled})
	}
}

func (p *CrowdDJPlugin) stopPlayback() {
	p.playMu.Lock()
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()

	prevTrack := p.queueMgr.CurrentTrack()
	wasActive := p.playMode.Load() || (pl != nil && (pl.IsPlaying() || pl.IsPaused())) || p.cuedPaused.Load() || prevTrack != nil
	wasArmed := p.stopAfterCurrent.Swap(false)

	p.playMode.Store(false)
	p.playGen.Add(1)
	p.mu.Lock()
	if p.curCancel != nil {
		p.curCancel()
		p.curCancel = nil
	}
	p.mu.Unlock()

	wasCued := p.cuedPaused.Swap(false)
	if pl != nil {
		pl.Stop()
	}
	if wasCued {
		p.queueMgr.DiscardCurrentTrack()
	} else {
		p.queueMgr.SetCurrentTrack(nil)
	}
	p.playMu.Unlock()

	p.broadcastOverlayIfNeeded(true)
	_ = p.pushFullSnapshot()
	if wasArmed {
		p.emitTrigger(TriggerStopAfterCurrentChanged, prevTrack, map[string]any{"enabled": false})
	}
	if wasActive {
		p.emitTrigger(TriggerPlaybackStopped, prevTrack, map[string]any{"reason": "manual"})
	}
}

func (p *CrowdDJPlugin) skipCurrent() {
	p.playMu.Lock()
	p.consecutiveErrors.Store(0)
	p.playGen.Add(1)
	p.mu.Lock()
	if p.curCancel != nil {
		p.curCancel()
		p.curCancel = nil
	}
	pl := p.player
	p.mu.Unlock()

	if p.cuedPaused.Swap(false) {
		p.queueMgr.DiscardCurrentTrack()
	}
	if pl != nil {
		pl.Stop()
	}
	p.playMu.Unlock()
	p.playNext(true)
}

func (p *CrowdDJPlugin) playNext(forceInterrupt bool) {
	p.playMu.Lock()
	next, interrupt := p.queueMgr.NextTrack()
	p.mu.RLock()
	pl := p.player
	p.mu.RUnlock()

	if next == nil {
		prevTrack := p.queueMgr.CurrentTrack()
		wasActive := p.playMode.Load() || prevTrack != nil
		wasArmed := p.stopAfterCurrent.Swap(false)

		p.playMode.Store(false)
		p.cuedPaused.Store(false)
		p.playGen.Add(1)
		p.mu.Lock()
		if p.curCancel != nil {
			p.curCancel()
			p.curCancel = nil
		}
		p.mu.Unlock()
		if pl != nil {
			pl.Stop()
		}
		p.queueMgr.SetCurrentTrack(nil)
		p.playMu.Unlock()

		p.broadcastOverlayIfNeeded(true)
		_ = p.pushFullSnapshot()
		if wasArmed {
			p.emitTrigger(TriggerStopAfterCurrentChanged, prevTrack, map[string]any{"enabled": false})
		}
		if wasActive {
			p.emitTrigger(TriggerPlaybackStopped, prevTrack, map[string]any{"reason": "queue_empty"})
		}
		return
	}
	if !forceInterrupt && !interrupt && pl != nil && pl.IsPlaying() {
		p.playMu.Unlock()
		return
	}
	p.cuedPaused.Store(false)
	p.playMu.Unlock()
	p.startStreamingTrack(next)
}

func (p *CrowdDJPlugin) startStreamingTrack(next *media.Track) {
	if next == nil {
		return
	}
	p.playMu.Lock()
	p.playMode.Store(true)
	p.cuedPaused.Store(false)
	currentGen := p.playGen.Add(1)
	p.mu.Lock()
	if p.curCancel != nil {
		p.curCancel()
		p.curCancel = nil
	}
	pl := p.player
	res := p.resolver
	var ctx context.Context
	var cancel context.CancelFunc
	if pl != nil {
		ctx, cancel = context.WithCancel(context.Background())
		p.curCancel = cancel
	}
	p.mu.Unlock()

	if pl != nil {
		pl.Stop()
	}
	if p.queueMgr.CurrentTrack() != next {
		p.queueMgr.SetCurrentTrack(next)
	}
	p.voteSkip.Reset(next.ID)
	p.playMu.Unlock()

	p.broadcastOverlayIfNeeded(true)
	_ = p.pushFullSnapshot()

	if pl == nil {
		return
	}

	onStarted := func() {
		p.playMu.Lock()
		valid := p.playGen.Load() == currentGen && ctx.Err() == nil
		p.playMu.Unlock()
		if !valid {
			return
		}
		p.emitTrigger(TriggerTrackStarted, next, nil)
		p.broadcastOverlayIfNeeded(true)
		p.pushActionVisuals()
	}

	go func() {
		if p.cfg.DelayBetweenVideos > 0 {
			select {
			case <-time.After(time.Duration(p.cfg.DelayBetweenVideos) * time.Second):
			case <-ctx.Done():
				return
			}
		}

		onFinish := func(streamErr error) {
			if streamErr != nil {
				if ctx.Err() != nil || errors.Is(streamErr, context.Canceled) {
					return
				}
				p.handleTrackFailure(currentGen, next, ctx, streamErr)
				return
			}
			p.onTrackFinished(currentGen, next)
		}

		if next.StreamURL != "" {
			p.playMu.Lock()
			stale := p.playGen.Load() != currentGen
			p.playMu.Unlock()
			if stale {
				cancel()
				return
			}
			if err := pl.PlayStreamWithCallbacks(ctx, next.StreamURL, onStarted, onFinish); err != nil {
				p.handleTrackFailure(currentGen, next, ctx, err)
			} else {
				p.pushActionVisuals()
			}
			return
		}
		if res == nil {
			p.handleTrackFailure(currentGen, next, ctx, errors.New("resolver unavailable"))
			return
		}
		rc, err := res.OpenAudioStream(ctx, next.ID)
		if err != nil {
			p.handleTrackFailure(currentGen, next, ctx, err)
			return
		}
		p.playMu.Lock()
		stale := p.playGen.Load() != currentGen
		p.playMu.Unlock()
		if stale {
			_ = rc.Close()
			cancel()
			return
		}
		if err := pl.PlayReaderWithCallbacks(ctx, rc, onStarted, onFinish); err != nil {
			p.handleTrackFailure(currentGen, next, ctx, err)
		} else {
			p.pushActionVisuals()
		}
	}()
}

func (p *CrowdDJPlugin) onTrackFinished(currentGen uint64, finished *media.Track) {
	p.playMu.Lock()
	if p.playGen.Load() != currentGen {
		p.playMu.Unlock()
		return
	}
	p.consecutiveErrors.Store(0)
	stoppedAfter := p.stopAfterCurrent.Swap(false)
	autoplay := p.cfg.Autoplay
	shouldStop := stoppedAfter || !autoplay
	if shouldStop {
		p.playMode.Store(false)
		p.playGen.Add(1)
		p.mu.Lock()
		if p.curCancel != nil {
			p.curCancel()
			p.curCancel = nil
		}
		pl := p.player
		p.mu.Unlock()
		if pl != nil {
			pl.Stop()
		}
		p.queueMgr.SetCurrentTrack(nil)
	}
	p.playMu.Unlock()

	p.emitTrigger(TriggerTrackEnded, finished, map[string]any{"stoppedAfterCurrent": stoppedAfter})

	if stoppedAfter {
		if finished != nil {
			p.setStatus(fmt.Sprintf("Stopped after %q", finished.Title))
		}
		p.broadcastOverlayIfNeeded(true)
		_ = p.pushFullSnapshot()
		p.emitTrigger(TriggerStopAfterCurrentChanged, finished, map[string]any{"enabled": false})
		p.emitTrigger(TriggerStopAfterCurrentTriggered, finished, map[string]any{"reason": "stop_after_current"})
		p.emitTrigger(TriggerPlaybackStopped, finished, map[string]any{"reason": "stop_after_current"})
		return
	}

	if autoplay {
		p.playNext(false)
		return
	}

	p.broadcastOverlayIfNeeded(true)
	_ = p.pushFullSnapshot()
	p.emitTrigger(TriggerPlaybackStopped, finished, map[string]any{"reason": "autoplay_off"})
}

func (p *CrowdDJPlugin) handleTrackFailure(currentGen uint64, track *media.Track, ctx context.Context, err error) {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return
	}

	p.playMu.Lock()
	if p.playGen.Load() != currentGen {
		p.playMu.Unlock()
		return
	}
	p.mu.RLock()
	us := p.unplayableStore
	pl := p.player
	p.mu.RUnlock()

	if us != nil && track != nil {
		us.Record(track, media.FormatPlaybackErrorReason(err))
	}
	if track != nil && track.IsBackup && track.ID != "" {
		p.queueMgr.RemoveBackupTrack(track.ID)
	}
	p.queueMgr.DiscardCurrentTrack()
	errs := p.consecutiveErrors.Add(1)
	stoppedAfter := p.stopAfterCurrent.Swap(false)
	shouldStop := stoppedAfter || errs >= 5 || !p.cfg.Autoplay
	if shouldStop {
		p.playMode.Store(false)
		p.playGen.Add(1)
		p.mu.Lock()
		if p.curCancel != nil {
			p.curCancel()
			p.curCancel = nil
		}
		p.mu.Unlock()
		if pl != nil {
			pl.Stop()
		}
	}
	p.playMu.Unlock()

	if shouldStop {
		p.broadcastOverlayIfNeeded(true)
		_ = p.pushFullSnapshot()
		if stoppedAfter {
			p.emitTrigger(TriggerStopAfterCurrentChanged, track, map[string]any{"enabled": false})
			p.emitTrigger(TriggerStopAfterCurrentTriggered, track, map[string]any{"reason": "stop_after_current"})
			p.emitTrigger(TriggerPlaybackStopped, track, map[string]any{"reason": "stop_after_current"})
		} else {
			reason := "autoplay_off"
			if errs >= 5 {
				reason = "error"
			}
			p.emitTrigger(TriggerPlaybackStopped, track, map[string]any{"reason": reason})
		}
		return
	}

	p.broadcastOverlayIfNeeded(true)
	_ = p.pushFullSnapshot()
	time.Sleep(300 * time.Millisecond)

	p.playMu.Lock()
	stillCurrent := p.playGen.Load() == currentGen
	p.playMu.Unlock()
	if stillCurrent {
		p.playNext(false)
	}
}

func (p *CrowdDJPlugin) saveTrackToBackup(track *media.Track) error {
	if track == nil || p.queueMgr.HasBackupTrack(track.ID) {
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

	p.mu.RLock()
	db := p.playlistDB
	p.mu.RUnlock()
	if db != nil {
		if err := db.AddTrack(&cp); err != nil {
			return err
		}
	}
	p.queueMgr.AddBackupTrack(&cp)
	return nil
}

func (p *CrowdDJPlugin) startProgressTicker() {
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-p.stopCh:
				return
			case <-ticker.C:
				p.tickProgressAndOverlay()
			}
		}
	}()
}

func (p *CrowdDJPlugin) startSpectrumTicker() {
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		wasPlaying := false
		for {
			select {
			case <-p.stopCh:
				return
			case <-ticker.C:
				p.mu.RLock()
				h := p.host
				pl := p.player
				p.mu.RUnlock()
				if h == nil {
					continue
				}
				playing := p.isAudioStreaming()
				if playing {
					wasPlaying = true
					raw, _ := json.Marshal(struct {
						Bands []float32 `json:"bands"`
					}{Bands: pl.SpectrumBands()})
					_ = h.OverlayBroadcast("spectrum", string(raw))
				} else if wasPlaying {
					wasPlaying = false
					_ = h.OverlayBroadcast("spectrum", `{"bands":[]}`)
				}
			}
		}
	}()
}

func (p *CrowdDJPlugin) tickProgressAndOverlay() {
	p.mu.RLock()
	h := p.host
	pl := p.player
	p.mu.RUnlock()
	if pl == nil {
		return
	}

	curr := p.queueMgr.CurrentTrack()
	streaming := p.isAudioStreaming()
	if curr != nil {
		elapsed := pl.Elapsed()
		if elapsed > 3*time.Second {
			p.consecutiveErrors.Store(0)
		}
		if streaming && h != nil {
			var pct float64
			if curr.Duration > 0 {
				pct = min(float64(elapsed)/float64(curr.Duration), 1.0)
			}
			timeStr := fmt.Sprintf("%s / %s", media.FormatTime(elapsed), curr.DurationString())

			p.uiMu.Lock()
			base := p.revision
			p.revision++
			next := p.revision
			_ = h.SendUIPatch(ui.PatchBatch(
				"player",
				base,
				next,
				ui.SetProgress("now-progress", pct),
				ui.SetText("now-time", timeStr),
			))
			p.uiMu.Unlock()
		}
	}

	p.broadcastOverlayIfNeeded(p.isPlaying())
	p.pushActionVisuals()
}

func (p *CrowdDJPlugin) broadcastOverlayIfNeeded(forceOrPlaying bool) {
	p.mu.RLock()
	h := p.host
	pl := p.player
	lastKey := p.lastOverlayKey
	p.mu.RUnlock()
	if h == nil {
		return
	}

	snap := p.queueMgr.Snapshot()
	curr := snap.CurrentTrack
	var elapsedSec float64
	if pl != nil {
		elapsedSec = pl.Elapsed().Seconds()
	}
	playing := p.isPlaying()
	paused := p.isPaused()

	title := ""
	if curr != nil {
		title = curr.ID + "|" + curr.Title
	}
	curKey := fmt.Sprintf("%t|%t|%s|%.0f|%d", playing, paused, title, elapsedSec, len(snap.RequestQueue))
	if !forceOrPlaying && curKey == lastKey {
		return
	}

	p.mu.Lock()
	p.lastOverlayKey = curKey
	p.mu.Unlock()

	payload := p.marshalOverlayState(playing, paused, curr, elapsedSec, len(snap.RequestQueue))
	_ = h.OverlayBroadcast("now_playing", payload)
}
