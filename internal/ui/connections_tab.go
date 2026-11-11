package ui

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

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
	deviceSelect     *widget.Select
	deviceRefreshBtn *widget.Button
	testDeviceBtn    *widget.Button
	deviceMap        map[string]string

	// Dependencies (yt-dlp & ffmpeg)
	depsStatusLbl   *widget.Label
	installDepsBtn  *widget.Button
	depsProgressBar *widget.ProgressBar
	depsProgressBox *fyne.Container

	// Twitch
	twitchStatusLbl  *widget.Label
	userBadgeLbl     *widget.Label
	channelEntry     *ScrollFriendlyEntry
	quickConnectBtn  *widget.Button
	deviceAuthBtn    *widget.Button
	disconnectBtn    *widget.Button
	chatReplyCheck   *widget.Check
	chatReplyHint    *widget.Label
	rewardTitleEntry *ScrollFriendlyEntry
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

	v.testDeviceBtn = widget.NewButtonWithIcon("Test Audio Output", theme.MediaPlayIcon(), func() {
		if err := v.player.PlayTestChime(); err != nil {
			dialog.ShowError(err, v.window)
		}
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
	v.channelEntry = NewScrollEntry()
	v.channelEntry.SetPlaceHolder("Enter Twitch channel name (e.g. mrpoundsign)...")
	v.channelEntry.SetText(v.cfg.Twitch.Channel)

	v.quickConnectBtn = widget.NewButtonWithIcon("Quick Connect (Anonymous IRC)", theme.LoginIcon(), func() {
		v.handleQuickConnect()
	})

	if v.cfg.Twitch.ClientID == "" {
		v.cfg.Twitch.ClientID = config.DefaultTwitchClientID
	}

	v.deviceAuthBtn = widget.NewButtonWithIcon("Authorize Twitch Account (Device Code Flow)", theme.AccountIcon(), func() {
		v.handleDeviceCodeAuth()
	})
	v.deviceAuthBtn.Importance = widget.HighImportance

	v.disconnectBtn = widget.NewButtonWithIcon("Disconnect OAuth", theme.CancelIcon(), func() {
		v.cfg.Twitch.BotUser = ""
		_ = v.cfg.Save()
		if v.twitchClient.OAuth() != nil {
			_ = v.twitchClient.OAuth().ClearTokens()
		}
		v.twitchClient.Disconnect()
		v.syncOAuthState()
		v.twitchStatusLbl.SetText("⚪ Twitch: Disconnected")
	})

	// Gated Features
	v.chatReplyCheck = widget.NewCheck("Send chat confirmations (!sr reply, now playing alerts)", func(b bool) {
		v.cfg.Twitch.ReplyInChat = b
		_ = v.cfg.Save()
	})
	v.chatReplyCheck.SetChecked(v.cfg.Twitch.ReplyInChat)

	v.chatReplyHint = widget.NewLabelWithStyle("🔒 Chat replies require Twitch OAuth. Click Authorize above to enable.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})

	v.rewardTitleEntry = NewScrollEntry()
	v.rewardTitleEntry.SetPlaceHolder("Custom Reward title (e.g. Song Request)...")
	v.rewardTitleEntry.SetText(v.cfg.Twitch.RewardTitle)
	v.rewardTitleEntry.OnChanged = func(s string) {
		v.cfg.Twitch.RewardTitle = s
		_ = v.cfg.Save()
	}

	v.rewardHint = widget.NewLabelWithStyle("🔒 Channel Points song redemptions require Twitch OAuth.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})

	v.userBadgeLbl = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	v.twitchClient.SetStatusCallback(func(status string, connected bool) {
		fyne.Do(func() {
			if connected {
				v.twitchStatusLbl.SetText("🟢 " + status)
				v.quickConnectBtn.SetText("Disconnect Chat")
			} else {
				v.twitchStatusLbl.SetText("⚪ " + status)
				v.quickConnectBtn.SetText("Quick Connect (Anonymous IRC)")
			}
			v.syncOAuthState()
		})
	})

	v.syncOAuthState()

	oauthControls := container.NewHBox(v.deviceAuthBtn, v.disconnectBtn)

	twitchBox := container.NewVBox(
		v.twitchStatusLbl,
		widget.NewLabel("Channel Name:"),
		v.channelEntry,
		v.quickConnectBtn,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("Twitch Broadcaster / Bot Authorization (Device Code Flow)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		v.userBadgeLbl,
		oauthControls,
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

func (v *ConnectionsTabView) handleDeviceCodeAuth() {
	cID := strings.TrimSpace(v.cfg.Twitch.ClientID)
	if cID == "" {
		cID = config.DefaultTwitchClientID
	}
	v.cfg.Twitch.ClientID = cID
	_ = v.cfg.Save()

	oauthMgr := v.twitchClient.OAuth()
	oauthMgr.SetClientID(cID)

	v.deviceAuthBtn.Disable()
	v.twitchStatusLbl.SetText("Requesting Twitch device code...")

	go func() {
		reqCtx, reqCancel := context.WithTimeout(context.Background(), 15*time.Second)
		dResp, err := oauthMgr.RequestDeviceCode(reqCtx, nil)
		reqCancel()

		if err != nil {
			fyne.Do(func() {
				v.deviceAuthBtn.Enable()
				v.twitchStatusLbl.SetText(fmt.Sprintf("OAuth error: %v", err))
				dialog.ShowError(fmt.Errorf("failed to request Twitch device code: %w", err), v.window)
			})
			return
		}

		pollCtx, pollCancel := context.WithTimeout(context.Background(), time.Duration(dResp.ExpiresIn)*time.Second)

		fyne.Do(func() {
			v.deviceAuthBtn.Enable()

			codeLabel := widget.NewLabelWithStyle(dResp.UserCode, fyne.TextAlignCenter, fyne.TextStyle{Bold: true, Monospace: true})
			waitLabel := widget.NewLabelWithStyle("⏳ Waiting for authorization in browser...", fyne.TextAlignCenter, fyne.TextStyle{Italic: true})

			verifyURL := dResp.VerificationURI
			if verifyURL == "" {
				verifyURL = "https://www.twitch.tv/activate"
			}

			openBtn := widget.NewButtonWithIcon("Copy Code & Open twitch.tv/activate", theme.ContentCopyIcon(), func() {
				if app := fyne.CurrentApp(); app != nil && app.Clipboard() != nil {
					app.Clipboard().SetContent(dResp.UserCode)
				}
				if parsed, parseErr := url.Parse(verifyURL); parseErr == nil {
					_ = fyne.CurrentApp().OpenURL(parsed)
				}
				waitLabel.SetText("✓ Code copied! Paste it on twitch.tv/activate and click Authorize.")
			})
			openBtn.Importance = widget.HighImportance

			content := container.NewVBox(
				widget.NewLabel("1. Click below to copy your activation code and open Twitch:"),
				codeLabel,
				openBtn,
				widget.NewSeparator(),
				waitLabel,
			)

			var modal dialog.Dialog
			cancelBtn := widget.NewButton("Cancel", func() {
				pollCancel()
				if modal != nil {
					modal.Hide()
				}
				v.twitchStatusLbl.SetText("Twitch OAuth cancelled.")
			})

			modal = dialog.NewCustomWithoutButtons("Authorize CrowdDJ on Twitch", container.NewVBox(content, cancelBtn), v.window)
			modal.Show()

			// Background polling routine (saves tokens directly into OS Keyring)
			go func() {
				defer pollCancel()
				_, pollErr := oauthMgr.PollToken(pollCtx, dResp.DeviceCode, dResp.Interval)
				fyne.Do(func() {
					if modal != nil {
						modal.Hide()
					}
					if pollErr != nil {
						if !strings.Contains(pollErr.Error(), "canceled") {
							v.twitchStatusLbl.SetText(fmt.Sprintf("Twitch OAuth failed: %v", pollErr))
							dialog.ShowError(fmt.Errorf("twitch authorization failed: %w", pollErr), v.window)
						}
						return
					}

					_, login, _ := oauthMgr.StoredUser()
					v.cfg.Twitch.BotUser = login
					if v.cfg.Twitch.Channel == "" && login != "" {
						v.cfg.Twitch.Channel = login
						v.channelEntry.SetText(login)
					}
					_ = v.cfg.Save()

					_ = v.twitchClient.Connect(context.Background(), v.cfg.Twitch.Channel)
					v.syncOAuthState()

					dialog.ShowInformation("Twitch Connected", fmt.Sprintf("Successfully authorized as @%s! Credentials saved to OS Keyring.", login), v.window)
				})
			}()
		})
	}()
}

func (v *ConnectionsTabView) syncOAuthState() {
	hasOAuth := v.twitchClient.HasOAuth()
	_, login, displayName := v.twitchClient.OAuth().StoredUser()
	if login == "" && v.cfg.Twitch.BotUser != "" {
		login = v.cfg.Twitch.BotUser
	}

	if v.userBadgeLbl != nil {
		if hasOAuth && login != "" {
			name := login
			if displayName != "" {
				name = displayName
			}
			v.userBadgeLbl.SetText(fmt.Sprintf("✓ Account linked: @%s (stored in OS Keyring)", name))
		} else {
			v.userBadgeLbl.SetText("⚪ No account linked yet. Click below to authorize.")
		}
	}

	if v.deviceAuthBtn != nil {
		if hasOAuth {
			v.deviceAuthBtn.SetText("Re-authorize Account")
			v.deviceAuthBtn.Importance = widget.MediumImportance
		} else {
			v.deviceAuthBtn.SetText("Authorize Twitch Account (Device Code Flow)")
			v.deviceAuthBtn.Importance = widget.HighImportance
		}
		v.deviceAuthBtn.Refresh()
	}

	if v.channelEntry != nil && strings.TrimSpace(v.channelEntry.Text) == "" && login != "" {
		v.channelEntry.SetText(login)
		v.cfg.Twitch.Channel = login
		_ = v.cfg.Save()
	}

	if v.twitchStatusLbl != nil && !v.twitchClient.IsConnected() {
		if hasOAuth && login != "" {
			v.twitchStatusLbl.SetText(fmt.Sprintf("⚪ Twitch: Disconnected (Authorized as @%s)", login))
		} else {
			v.twitchStatusLbl.SetText("⚪ Twitch: Disconnected")
		}
	}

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

	if v.disconnectBtn != nil {
		if hasOAuth {
			v.disconnectBtn.Enable()
		} else {
			v.disconnectBtn.Disable()
		}
	}
}
