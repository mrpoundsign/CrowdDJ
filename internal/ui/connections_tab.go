package ui

import (
	"context"
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/mrpoundsign/CrowdDJ/internal/audio"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/deps"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
)

// ConnectionsTabView configures Audio Output Device routing, Dependencies, and Twitch chat integration.
type ConnectionsTabView struct {
	window       fyne.Window
	cfg          *config.Config
	player       *audio.StreamPlayer
	twitchClient *platform.TwitchClient

	// Audio Device
	deviceSelect    *widget.Select
	deviceRefreshBtn *widget.Button
	testDeviceBtn   *widget.Button
	deviceMap       map[string]string

	// Dependencies (yt-dlp & ffmpeg)
	depsStatusLbl   *widget.Label
	installDepsBtn  *widget.Button
	depsProgressBar *widget.ProgressBar
	depsProgressBox *fyne.Container

	// Twitch
	twitchStatusLbl  *widget.Label
	channelEntry     *widget.Entry
	quickConnectBtn  *widget.Button
	oauthUserEntry   *widget.Entry
	oauthTokenEntry  *widget.Entry
	oauthConnectBtn  *widget.Button
	chatReplyCheck   *widget.Check
	chatReplyHint    *widget.Label
	rewardTitleEntry *widget.Entry
	rewardHint       *widget.Label

	onSave func()
}

// NewConnectionsTabView creates a new connections view.
func NewConnectionsTabView(w fyne.Window, cfg *config.Config, p *audio.StreamPlayer, tc *platform.TwitchClient, onSave func()) *ConnectionsTabView {
	return &ConnectionsTabView{
		window:       w,
		cfg:          cfg,
		player:       p,
		twitchClient: tc,
		deviceMap:    make(map[string]string),
		onSave:       onSave,
	}
}

// Build creates the Fyne canvas object for Connections.
func (v *ConnectionsTabView) Build() fyne.CanvasObject {
	// 1. Audio Output Device Card
	v.deviceSelect = widget.NewSelect([]string{"Default Audio Device"}, func(s string) {
		idHex := v.deviceMap[s]
		v.cfg.AudioDeviceName = s
		v.cfg.AudioDeviceID = idHex
		_ = v.player.SwitchDevice(idHex)
		_ = v.cfg.Save()
	})

	v.deviceRefreshBtn = widget.NewButtonWithIcon("", theme.ViewRefreshIcon(), func() {
		v.refreshDevices()
	})

	v.testDeviceBtn = widget.NewButtonWithIcon("Test Device (Chime)", theme.MediaPlayIcon(), func() {
		// Toggle volume or status
		dialog.ShowInformation("Audio Test", fmt.Sprintf("Active Audio Device: %s\nID: %s", v.cfg.AudioDeviceName, v.cfg.AudioDeviceID), v.window)
	})

	devRow := container.NewBorder(nil, nil, nil, v.deviceRefreshBtn, v.deviceSelect)
	v.refreshDevices()

	audioCard := widget.NewCard("Sound Output Device", "Route stream song requests to a specific virtual cable (OBS) or headset", container.NewVBox(
		devRow,
		container.NewHBox(v.testDeviceBtn),
	))

	// 2. Dependencies Card (yt-dlp & FFmpeg)
	v.depsStatusLbl = widget.NewLabel("")
	v.depsProgressBar = widget.NewProgressBar()
	v.depsProgressBar.SetValue(0)
	v.depsProgressBox = container.NewVBox(v.depsProgressBar)
	v.depsProgressBox.Hide()

	v.installDepsBtn = widget.NewButtonWithIcon("Download & Install Dependencies", theme.DownloadIcon(), func() {
		v.downloadDependencies()
	})

	v.updateDepsStatus()

	depsCard := widget.NewCard("Media Engines (Zero-Auth YT & Audio Decoder)", "Required for zero-auth YouTube streaming and search without API keys", container.NewVBox(
		v.depsStatusLbl,
		container.NewHBox(v.installDepsBtn),
		v.depsProgressBox,
	))

	// 3. Twitch Integration Card
	v.twitchStatusLbl = widget.NewLabel("⚪ Twitch: Disconnected")
	v.channelEntry = widget.NewEntry()
	v.channelEntry.SetPlaceHolder("Enter Twitch channel name (e.g. mrpoundsign)...")
	v.channelEntry.SetText(v.cfg.Twitch.Channel)

	v.quickConnectBtn = widget.NewButtonWithIcon("Quick Connect (Anonymous IRC)", theme.LoginIcon(), func() {
		v.handleQuickConnect()
	})

	// Broadcaster / Bot OAuth
	v.oauthUserEntry = widget.NewEntry()
	v.oauthUserEntry.SetPlaceHolder("Bot account username (optional)...")
	v.oauthTokenEntry = widget.NewPasswordEntry()
	v.oauthTokenEntry.SetPlaceHolder("OAuth Token (oauth:xxxx)...")

	v.oauthConnectBtn = widget.NewButtonWithIcon("Connect Broadcaster / Bot Mode", theme.AccountIcon(), func() {
		v.handleOAuthConnect()
	})

	// Gated Features
	v.chatReplyCheck = widget.NewCheck("Send chat confirmations (!sr reply, now playing alerts)", func(b bool) {
		v.cfg.Twitch.ReplyInChat = b
		_ = v.cfg.Save()
	})
	v.chatReplyCheck.SetChecked(v.cfg.Twitch.ReplyInChat)

	v.chatReplyHint = widget.NewLabelWithStyle("🔒 Chat replies require Twitch OAuth. Connect with OAuth to enable.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})

	v.rewardTitleEntry = widget.NewEntry()
	v.rewardTitleEntry.SetPlaceHolder("Custom Reward title (e.g. Song Request)...")
	v.rewardTitleEntry.SetText(v.cfg.Twitch.RewardTitle)

	v.rewardHint = widget.NewLabelWithStyle("🔒 Channel Points song redemptions require Twitch OAuth.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})

	v.twitchClient.SetStatusCallback(func(status string, connected bool) {
		fyne.Do(func() {
			if connected {
				v.twitchStatusLbl.SetText("🟢 " + status)
				v.quickConnectBtn.SetText("Disconnect")
			} else {
				v.twitchStatusLbl.SetText("⚪ " + status)
				v.quickConnectBtn.SetText("Quick Connect (Anonymous IRC)")
			}
			v.syncOAuthState()
		})
	})

	v.syncOAuthState()

	twitchBox := container.NewVBox(
		v.twitchStatusLbl,
		widget.NewLabel("Channel Name:"),
		v.channelEntry,
		v.quickConnectBtn,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Twitch Broadcaster / Bot OAuth (Unlocks Chat Replies & Channel Points)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewForm(
			widget.NewFormItem("Bot Username:", v.oauthUserEntry),
			widget.NewFormItem("OAuth Token:", v.oauthTokenEntry),
		),
		v.oauthConnectBtn,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("OAuth Features", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		v.chatReplyCheck,
		v.chatReplyHint,
		widget.NewLabel("Twitch Channel Points Reward Title:"),
		v.rewardTitleEntry,
		v.rewardHint,
	)
	twitchCard := widget.NewCard("Twitch Integration", "Read chat commands (!sr) and accept Channel Points song redemptions", twitchBox)

	content := container.NewVBox(
		audioCard,
		depsCard,
		twitchCard,
	)

	return container.NewVScroll(content)
}

func (v *ConnectionsTabView) refreshDevices() {
	devices, err := audio.EnumeratePlaybackDevices()
	if err != nil {
		return
	}

	names := make([]string, 0, len(devices))
	v.deviceMap = make(map[string]string)

	selectedName := ""
	for _, d := range devices {
		names = append(names, d.Name)
		v.deviceMap[d.Name] = d.ID
		if d.ID == v.cfg.AudioDeviceID || (v.cfg.AudioDeviceID == "" && d.IsDefault) {
			selectedName = d.Name
		}
	}

	if len(names) == 0 {
		names = []string{"Default Audio Device"}
		selectedName = "Default Audio Device"
	}

	if v.deviceSelect != nil {
		v.deviceSelect.Options = names
		if selectedName != "" {
			v.deviceSelect.SetSelected(selectedName)
		} else if len(names) > 0 {
			v.deviceSelect.SetSelected(names[0])
		}
		v.deviceSelect.Refresh()
	}
}

func (v *ConnectionsTabView) updateDepsStatus() {
	st := deps.CheckStatus()
	var b strings.Builder
	if st.YtDlpFound {
		b.WriteString("✓ yt-dlp: Found (" + st.YtDlpPath + ")\n")
	} else {
		b.WriteString("⚠ yt-dlp: Not Found\n")
	}

	if st.FFmpegFound {
		b.WriteString("✓ FFmpeg: Found (" + st.FFmpegPath + ")")
	} else {
		b.WriteString("⚠ FFmpeg: Not Found")
	}

	if v.depsStatusLbl != nil {
		v.depsStatusLbl.SetText(b.String())
	}
}

func (v *ConnectionsTabView) downloadDependencies() {
	v.installDepsBtn.Disable()
	v.depsProgressBox.Show()
	v.depsProgressBar.SetValue(0)

	go func() {
		ctx := context.Background()
		var downloadErr error

		st := deps.CheckStatus()
		if !st.YtDlpFound {
			_, err := deps.DownloadYtDlp(ctx, func(msg string, pct float64) {
				fyne.Do(func() {
					v.depsStatusLbl.SetText("yt-dlp: " + msg)
					v.depsProgressBar.SetValue(pct * 0.5)
				})
			})
			if err != nil {
				downloadErr = err
			}
		}

		if downloadErr == nil && !st.FFmpegFound {
			_, err := deps.DownloadFFmpeg(ctx, func(msg string, pct float64) {
				fyne.Do(func() {
					v.depsStatusLbl.SetText("FFmpeg: " + msg)
					v.depsProgressBar.SetValue(0.5 + pct*0.5)
				})
			})
			if err != nil {
				downloadErr = err
			}
		}

		fyne.Do(func() {
			v.installDepsBtn.Enable()
			v.depsProgressBox.Hide()
			if downloadErr != nil {
				dialog.ShowError(downloadErr, v.window)
			} else {
				dialog.ShowInformation("Dependencies Ready", "yt-dlp and FFmpeg are installed and ready!", v.window)
			}
			v.updateDepsStatus()
		})
	}()
}

func (v *ConnectionsTabView) handleQuickConnect() {
	if v.twitchClient.IsConnected() {
		v.twitchClient.Disconnect()
		return
	}

	channel := strings.TrimSpace(v.channelEntry.Text)
	if channel == "" {
		dialog.ShowInformation("Twitch Channel Required", "Please enter a Twitch channel name to connect.", v.window)
		return
	}

	v.cfg.Twitch.Channel = channel
	v.cfg.Twitch.Enabled = true
	_ = v.cfg.Save()

	ctx := context.Background()
	_ = v.twitchClient.Connect(ctx, channel)
}

func (v *ConnectionsTabView) handleOAuthConnect() {
	channel := strings.TrimSpace(v.channelEntry.Text)
	user := strings.TrimSpace(v.oauthUserEntry.Text)
	token := strings.TrimSpace(v.oauthTokenEntry.Text)

	if channel == "" || user == "" || token == "" {
		dialog.ShowInformation("Credentials Required", "Please fill in Channel, Bot Username, and OAuth Token.", v.window)
		return
	}

	v.cfg.Twitch.Channel = channel
	v.cfg.Twitch.Enabled = true
	_ = v.cfg.Save()

	v.twitchClient.SetOAuth(user, token)
	ctx := context.Background()
	_ = v.twitchClient.Connect(ctx, channel)
	v.syncOAuthState()
}

func (v *ConnectionsTabView) syncOAuthState() {
	hasOAuth := v.twitchClient.HasOAuth()

	if v.chatReplyCheck != nil {
		if hasOAuth {
			v.chatReplyCheck.Enable()
			v.chatReplyHint.Hide()
		} else {
			v.chatReplyCheck.Disable()
			v.chatReplyHint.Show()
		}
	}

	if v.rewardTitleEntry != nil {
		if hasOAuth {
			v.rewardTitleEntry.Enable()
			v.rewardHint.Hide()
		} else {
			v.rewardTitleEntry.Disable()
			v.rewardHint.Show()
		}
	}
}
