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
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
)

// ConnectionsTabView configures Audio Output Device routing and Twitch chat integration.
type ConnectionsTabView struct {
	window       fyne.Window
	cfg          *config.Config
	player       *audio.StreamPlayer
	twitchClient *platform.TwitchClient

	// Audio Device
	deviceSelect         *widget.Select
	deviceRefreshBtn     *TooltipButton
	testDeviceBtn        *widget.Button
	deviceMap            map[string]string
	suppressDeviceChange bool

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

	// YouTube Music (Premium)
	ytProvider   ytauth.SessionProvider
	ytStatusLbl  *widget.Label
	ytSignInBtn  *widget.Button
	ytRefreshBtn *widget.Button
	ytSignOutBtn *widget.Button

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

// SetYouTubeSessionProvider attaches the platform YouTube Music session provider to the Connections tab.
func (v *ConnectionsTabView) SetYouTubeSessionProvider(p ytauth.SessionProvider) {
	v.ytProvider = p
	if v.ytStatusLbl != nil {
		v.syncYouTubeAuthState()
	}
}

// Build creates the Fyne canvas object for Connections.
func (v *ConnectionsTabView) Build() fyne.CanvasObject {
	// 1. Audio Output Device Card
	v.deviceSelect = widget.NewSelect([]string{"Default Audio Device"}, func(s string) {
		if v.suppressDeviceChange {
			return
		}
		idHex := v.deviceMap[s]
		v.cfg.AudioDeviceName = s
		v.cfg.AudioDeviceID = idHex
		_ = v.player.SwitchDevice(idHex)
		_ = v.cfg.Save()
	})

	v.deviceRefreshBtn = NewTooltipIconButton(theme.ViewRefreshIcon(), "Refresh audio devices", func() {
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

	// 2. Twitch Integration Card
	v.twitchStatusLbl = widget.NewLabel("⚪ Twitch: Disconnected")
	v.channelEntry = NewScrollEntry()
	v.channelEntry.SetPlaceHolder("Enter Twitch channel name (e.g. mrpoundsign)...")
	v.channelEntry.SetText(v.cfg.Twitch.Channel)
	v.channelEntry.OnChanged = func(s string) {
		v.cfg.Twitch.Channel = strings.TrimSpace(strings.TrimPrefix(s, "#"))
		_ = v.cfg.Save()
	}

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
				v.syncOAuthStatePreserveStatus(true)
				return
			}

			if status == "" || status == "Disconnected" {
				v.syncOAuthState()
				return
			}

			prefix := "🔴 "
			if strings.Contains(strings.ToLower(status), "connecting") {
				prefix = "🟡 "
			}
			v.twitchStatusLbl.SetText(prefix + status)
			v.syncOAuthStatePreserveStatus(true)
			if v.twitchClient.IsRunning() {
				v.quickConnectBtn.SetText("Disconnect Chat")
			}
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

	// 3. YouTube Music (Premium) Card
	v.ytStatusLbl = widget.NewLabel("⚪ YouTube Music: Not signed in (using free ~160 kbps Opus)")
	v.ytSignInBtn = widget.NewButtonWithIcon("Sign In to YouTube", theme.LoginIcon(), v.runYouTubeSignIn)
	v.ytSignInBtn.Importance = widget.HighImportance
	v.ytRefreshBtn = widget.NewButtonWithIcon("Refresh Session", theme.ViewRefreshIcon(), v.runYouTubeRefresh)
	v.ytSignOutBtn = widget.NewButtonWithIcon("Sign Out", theme.LogoutIcon(), v.runYouTubeSignOut)
	v.syncYouTubeAuthState()

	ytControls := container.NewHBox(v.ytSignInBtn, v.ytRefreshBtn, v.ytSignOutBtn)
	ytDesc := widget.NewLabelWithStyle("Sign in to unlock 256 kbps Premium streams, age-restricted tracks, and private or personalized YouTube Music playlists (e.g. My Supermix, Liked Music) while keeping cookies fresh via hidden background refresh.", fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	ytDesc.Wrapping = fyne.TextWrapWord
	ytBox := container.NewVBox(
		v.ytStatusLbl,
		ytDesc,
		ytControls,
	)
	ytCard := widget.NewCard("YouTube Music (Premium)", "Optional account login for higher-bitrate streams, private playlists & age-restricted tracks", ytBox)

	content := container.NewVBox(
		audioCard,
		ytCard,
		twitchCard,
	)

	return container.NewVScroll(content)
}

func (v *ConnectionsTabView) refreshDevices() {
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

func (v *ConnectionsTabView) syncYouTubeAuthState() {
	if v.ytStatusLbl == nil {
		return
	}
	if v.ytProvider == nil {
		v.ytStatusLbl.SetText("⚪ YouTube Music: Session provider unavailable")
		v.ytSignInBtn.Disable()
		v.ytRefreshBtn.Disable()
		v.ytSignOutBtn.Disable()
		return
	}
	st := v.ytProvider.Status()
	if !st.Supported {
		if st.SignedIn {
			v.ytStatusLbl.SetText("🟢 YouTube Music: Signed in (keyring cookies)")
			v.ytSignOutBtn.Enable()
		} else {
			v.ytStatusLbl.SetText("⚪ YouTube Music: " + st.PlatformNote)
			v.ytSignOutBtn.Disable()
		}
		v.ytSignInBtn.Disable()
		v.ytRefreshBtn.Disable()
		return
	}
	v.ytSignInBtn.Enable()
	if st.SignedIn {
		ref := "just now"
		if !st.LastRefreshed.IsZero() {
			ref = st.LastRefreshed.Local().Format("Jan 2 15:04")
		}
		v.ytStatusLbl.SetText(fmt.Sprintf("🟢 YouTube Music: Signed in (refreshed %s)", ref))
		v.ytRefreshBtn.Enable()
		v.ytSignOutBtn.Enable()
	} else {
		v.ytStatusLbl.SetText("⚪ YouTube Music: Not signed in (using free ~160 kbps Opus)")
		v.ytRefreshBtn.Disable()
		v.ytSignOutBtn.Disable()
	}
}

func (v *ConnectionsTabView) runYouTubeSignIn() {
	if v.ytProvider == nil {
		return
	}
	v.ytSignInBtn.Disable()
	v.ytStatusLbl.SetText("🟡 Opening YouTube sign-in window...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err := v.ytProvider.SignIn(ctx)
		fyne.Do(func() {
			v.syncYouTubeAuthState()
			if err != nil {
				dialog.ShowError(err, v.window)
			}
		})
	}()
}

func (v *ConnectionsTabView) runYouTubeRefresh() {
	if v.ytProvider == nil {
		return
	}
	v.ytRefreshBtn.Disable()
	v.ytStatusLbl.SetText("🟡 Refreshing YouTube session in background...")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := v.ytProvider.Refresh(ctx)
		fyne.Do(func() {
			v.syncYouTubeAuthState()
			if err != nil {
				dialog.ShowError(err, v.window)
			}
		})
	}()
}

func (v *ConnectionsTabView) runYouTubeSignOut() {
	if v.ytProvider == nil {
		return
	}
	if err := v.ytProvider.SignOut(context.Background()); err != nil {
		dialog.ShowError(err, v.window)
	}
	v.syncYouTubeAuthState()
}

func (v *ConnectionsTabView) handleQuickConnect() {
	if v.twitchClient.IsConnected() || v.twitchClient.IsRunning() {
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
					if v.channelEntry != nil {
						if typed := strings.TrimSpace(strings.TrimPrefix(v.channelEntry.Text, "#")); typed != "" {
							v.cfg.Twitch.Channel = typed
						}
					}
					if v.cfg.Twitch.Channel == "" && login != "" {
						v.cfg.Twitch.Channel = login
						v.channelEntry.SetText(login)
					}
					v.cfg.Twitch.ReplyInChat = true
					if v.chatReplyCheck != nil {
						v.chatReplyCheck.SetChecked(true)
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
	v.syncOAuthStatePreserveStatus(false)
}

func (v *ConnectionsTabView) syncOAuthStatePreserveStatus(preserveStatus bool) {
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

	if v.quickConnectBtn != nil && !v.twitchClient.IsConnected() && !v.twitchClient.IsRunning() {
		if hasOAuth {
			v.quickConnectBtn.SetText("Connect Chat")
		} else {
			v.quickConnectBtn.SetText("Quick Connect (Anonymous IRC)")
		}
	}

	if v.channelEntry != nil && strings.TrimSpace(v.channelEntry.Text) == "" && strings.TrimSpace(v.cfg.Twitch.Channel) == "" && login != "" {
		v.channelEntry.SetText(login)
		v.cfg.Twitch.Channel = login
		_ = v.cfg.Save()
	}

	if v.twitchStatusLbl != nil && !preserveStatus && !v.twitchClient.IsConnected() {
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
