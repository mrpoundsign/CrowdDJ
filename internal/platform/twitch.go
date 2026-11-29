package platform

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gempir/go-twitch-irc/v4"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
)

const (
	defaultTwitchRetryBaseDelay = 2 * time.Second
	defaultTwitchRetryMaxDelay  = 60 * time.Second
)

// TwitchClient manages the live Twitch IRC connection and OAuth manager.
type TwitchClient struct {
	mu             sync.Mutex
	cfg            *config.Config
	processor      *CommandProcessor
	oauthMgr       *OAuthManager
	client         *twitch.Client
	channel        string
	running        bool
	connected      bool
	cancel         context.CancelFunc
	runID          uint64
	ircAddress     string
	baseRetryDelay time.Duration
	maxRetryDelay  time.Duration
	statusFn       func(status string, connected bool)
	onAction       func(result CommandResult)
}

// NewTwitchClient creates a Twitch chat client with system keyring OAuth persistence.
func NewTwitchClient(cfg *config.Config, proc *CommandProcessor, onAction func(result CommandResult)) *TwitchClient {
	var store secrets.Store
	if testing.Testing() {
		store = secrets.NewMemoryStore()
	} else {
		store = secrets.NewKeyringStore(secrets.ServiceName)
	}
	oauthMgr := NewOAuthManager(cfg.Twitch.ClientID, store)
	return &TwitchClient{
		cfg:       cfg,
		processor: proc,
		oauthMgr:  oauthMgr,
		onAction:  onAction,
	}
}

// OAuth returns the Twitch OAuthManager.
func (t *TwitchClient) OAuth() *OAuthManager {
	return t.oauthMgr
}

// SetStatusCallback registers a callback for UI connection status updates.
func (t *TwitchClient) SetStatusCallback(fn func(status string, connected bool)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.statusFn = fn
}

func (t *TwitchClient) reportStatusForRun(runID uint64, status string, connected bool) {
	t.mu.Lock()
	if t.runID != runID {
		t.mu.Unlock()
		return
	}
	t.connected = connected
	fn := t.statusFn
	t.mu.Unlock()
	if fn != nil {
		fn(status, connected)
	}
}

// IsConnected reports whether the Twitch client is actively connected.
func (t *TwitchClient) IsConnected() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.connected
}

// IsRunning reports whether the Twitch client connection supervisor is active.
func (t *TwitchClient) IsRunning() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running
}

// HasOAuth reports whether OAuth credentials are stored in the OS keyring.
func (t *TwitchClient) HasOAuth() bool {
	if t.oauthMgr == nil {
		return false
	}
	return t.oauthMgr.HasToken()
}

func (t *TwitchClient) buildIRCClient(ctx context.Context, forceRefresh bool) (client *twitch.Client, authenticated bool, err error) {
	if t.oauthMgr != nil && t.oauthMgr.HasToken() {
		var tok string
		var tokErr error
		if forceRefresh {
			tok, tokErr = t.oauthMgr.ForceRefreshAccessToken(ctx)
		} else {
			tok, tokErr = t.oauthMgr.GetValidAccessToken(ctx)
		}

		_, login, _ := t.oauthMgr.StoredUser()
		if login == "" {
			login = t.cfg.Twitch.BotUser
		}

		switch {
		case tokErr == nil && tok != "" && login != "":
			client = twitch.NewClient(login, "oauth:"+strings.TrimPrefix(tok, "oauth:"))
			authenticated = true
		case tokErr != nil && t.oauthMgr.HasToken():
			return nil, false, tokErr
		default:
			log.Printf("[Twitch] OAuth credentials unavailable or revoked (%v); connecting in Read-Only IRC mode", tokErr)
			client = twitch.NewAnonymousClient()
		}
	} else {
		client = twitch.NewAnonymousClient()
	}

	t.mu.Lock()
	ircAddr := t.ircAddress
	t.mu.Unlock()
	if ircAddr != "" {
		client.IrcAddress = ircAddr
		client.TLS = false
	}

	return client, authenticated, nil
}

// Connect starts listening to the specified channel.
// If OAuth tokens are stored in the system keyring, connects as the authenticated user;
// otherwise connects in Anonymous (Read-Only) mode.
func (t *TwitchClient) Connect(ctx context.Context, channel string) error {
	t.Disconnect()

	cleanChan := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(channel), "#"))
	if cleanChan == "" {
		return errors.New("channel name cannot be empty")
	}

	runCtx, cancel := context.WithCancel(ctx)

	t.mu.Lock()
	t.runID++
	myRunID := t.runID
	t.channel = cleanChan
	t.running = true
	t.cancel = cancel
	t.mu.Unlock()

	go t.runLoop(runCtx, myRunID, cleanChan)

	return nil
}

func (t *TwitchClient) runLoop(runCtx context.Context, runID uint64, cleanChan string) {
	defer func() {
		t.mu.Lock()
		if t.runID == runID {
			t.running = false
			t.connected = false
			t.client = nil
			t.cancel = nil
		}
		t.mu.Unlock()
	}()

	t.mu.Lock()
	baseDelay := t.baseRetryDelay
	maxDelay := t.maxRetryDelay
	t.mu.Unlock()
	if baseDelay <= 0 {
		baseDelay = defaultTwitchRetryBaseDelay
	}
	if maxDelay <= 0 {
		maxDelay = defaultTwitchRetryMaxDelay
	}
	if maxDelay < baseDelay {
		maxDelay = baseDelay
	}

	delay := baseDelay
	forceRefresh := false
	attempt := 0

	for runCtx.Err() == nil {
		attempt++
		if attempt == 1 {
			t.reportStatusForRun(runID, fmt.Sprintf("Connecting to #%s...", cleanChan), false)
		} else {
			t.reportStatusForRun(runID, fmt.Sprintf("Reconnecting to #%s...", cleanChan), false)
		}

		tokCtx, tokCancel := context.WithTimeout(runCtx, 15*time.Second)
		client, authenticated, err := t.buildIRCClient(tokCtx, forceRefresh)
		tokCancel()
		forceRefresh = false

		if err != nil {
			log.Printf("[Twitch] Failed to prepare IRC connection for #%s: %v (retrying in %s)", cleanChan, err, delay)
			t.reportStatusForRun(runID, fmt.Sprintf("Disconnected: %v — reconnecting in %s...", err, delay.Round(time.Second)), false)
			select {
			case <-runCtx.Done():
				return
			case <-time.After(delay):
			}
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
			continue
		}

		var didConnect atomic.Bool

		client.OnConnect(func() {
			didConnect.Store(true)
			mode := "Read-Only IRC"
			if authenticated {
				mode = "OAuth Authenticated"
			}
			t.reportStatusForRun(runID, fmt.Sprintf("Connected to #%s (%s)", cleanChan, mode), true)
			log.Printf("[Twitch] Connected to #%s (%s)", cleanChan, mode)
		})

		client.OnReconnectMessage(func(_ twitch.ReconnectMessage) {
			log.Printf("[Twitch] Server requested RECONNECT for #%s", cleanChan)
			if authenticated && t.oauthMgr != nil {
				refCtx, refCancel := context.WithTimeout(runCtx, 15*time.Second)
				tok, tokErr := t.oauthMgr.GetValidAccessToken(refCtx)
				refCancel()
				if tokErr == nil && tok != "" {
					client.SetIRCToken("oauth:" + strings.TrimPrefix(tok, "oauth:"))
				} else if tokErr != nil {
					log.Printf("[Twitch] Failed to refresh OAuth token on RECONNECT for #%s: %v", cleanChan, tokErr)
				}
			}
		})

		client.OnNoticeMessage(func(msg twitch.NoticeMessage) {
			log.Printf("[Twitch] NOTICE (%s/%s): %s", msg.Channel, msg.MsgID, msg.Message)
		})

		client.OnPrivateMessage(func(message twitch.PrivateMessage) {
			roles := extractRoles(message.User.Badges)
			isRedemption := false

			// Check if message is a Channel Points Custom Reward
			if rewardID, ok := message.Tags["custom-reward-id"]; ok && rewardID != "" {
				isRedemption = true
			}

			go func() {
				msgCtx, cancel := context.WithTimeout(runCtx, 15*time.Second)
				defer cancel()

				res := t.processor.ProcessMessage(msgCtx, message.User.Name, roles, message.Message, isRedemption)
				if res.Handled {
					log.Printf("[Twitch] %s (%s): %s", message.User.Name, res.Command, res.Reply)
					if res.Reply != "" && t.cfg.Twitch.ReplyInChat && authenticated && t.HasOAuth() {
						client.Say(cleanChan, res.Reply)
					}
					if t.onAction != nil {
						t.onAction(res)
					}
				}
			}()
		})

		t.mu.Lock()
		if t.runID != runID {
			t.mu.Unlock()
			return
		}
		t.client = client
		t.mu.Unlock()

		client.Join(cleanChan)
		err = client.Connect()

		t.mu.Lock()
		if t.client == client {
			t.client = nil
		}
		if t.runID == runID {
			t.connected = false
		}
		t.mu.Unlock()

		if runCtx.Err() != nil || errors.Is(err, twitch.ErrClientDisconnected) {
			log.Printf("[Twitch] Disconnected from #%s", cleanChan)
			return
		}

		if didConnect.Load() {
			delay = baseDelay
		}

		if errors.Is(err, twitch.ErrLoginAuthenticationFailed) {
			forceRefresh = true
			log.Printf("[Twitch] Login authentication failed for #%s (%v); refreshing OAuth token and reconnecting in %s", cleanChan, err, delay)
		} else {
			log.Printf("[Twitch] Disconnected from #%s: %v (reconnecting in %s)", cleanChan, err, delay)
		}

		t.reportStatusForRun(runID, fmt.Sprintf("Disconnected: %v — reconnecting in %s...", err, delay.Round(time.Second)), false)

		select {
		case <-runCtx.Done():
			return
		case <-time.After(delay):
		}

		delay *= 2
		if delay > maxDelay {
			delay = maxDelay
		}
	}
}

// Disconnect stops the Twitch IRC client.
func (t *TwitchClient) Disconnect() {
	t.mu.Lock()
	t.runID++
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	if t.client != nil {
		_ = t.client.Disconnect()
		t.client = nil
	}
	t.running = false
	t.connected = false
	fn := t.statusFn
	t.mu.Unlock()

	if fn != nil {
		fn("Disconnected", false)
	}
}

// SendMessage sends a message to chat if OAuth is authenticated.
func (t *TwitchClient) SendMessage(msg string) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.connected || t.client == nil {
		return errors.New("twitch not connected")
	}
	if !t.oauthMgr.HasToken() {
		return errors.New("cannot send chat message: anonymous read-only mode active")
	}
	t.client.Say(t.channel, msg)
	return nil
}

func extractRoles(badges map[string]int) []string {
	var roles []string
	if _, ok := badges["broadcaster"]; ok {
		roles = append(roles, config.UserLevelBroadcaster)
	}
	if _, ok := badges["moderator"]; ok {
		roles = append(roles, config.UserLevelModerator)
	}
	if _, ok := badges["vip"]; ok {
		roles = append(roles, config.UserLevelVIP)
	}
	if _, ok := badges["subscriber"]; ok {
		roles = append(roles, config.UserLevelSubscriber)
	}
	if len(roles) == 0 {
		roles = append(roles, config.UserLevelEveryone)
	}
	return roles
}

// HandleChannelPointRedemption allows feeding Twitch EventSub WebSocket redemptions.
func (t *TwitchClient) HandleChannelPointRedemption(ctx context.Context, username, rewardTitle, userInput string) {
	cleanTitle := strings.TrimSpace(t.cfg.Twitch.RewardTitle)
	if cleanTitle != "" && !strings.EqualFold(cleanTitle, strings.TrimSpace(rewardTitle)) {
		return // Not the configured song request reward
	}

	res := t.processor.ProcessMessage(ctx, username, []string{config.UserLevelEveryone}, userInput, true)
	if res.Handled {
		if res.Reply != "" && t.cfg.Twitch.ReplyInChat && t.HasOAuth() {
			_ = t.SendMessage(res.Reply)
		}
		if t.onAction != nil {
			t.onAction(res)
		}
	}
}

// Simulator provides a local test harness for simulating chat messages.
type Simulator struct {
	processor *CommandProcessor
	onAction  func(result CommandResult)
}

// NewSimulator creates a local chat simulator.
func NewSimulator(proc *CommandProcessor, onAction func(result CommandResult)) *Simulator {
	return &Simulator{
		processor: proc,
		onAction:  onAction,
	}
}

// Send simulates an inbound chat message.
func (s *Simulator) Send(username, role, text string) CommandResult {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	roles := []string{role}
	res := s.processor.ProcessMessage(ctx, username, roles, text, false)
	if res.Handled && s.onAction != nil {
		s.onAction(res)
	}
	return res
}
