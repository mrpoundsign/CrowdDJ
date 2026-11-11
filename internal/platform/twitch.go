package platform

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/gempir/go-twitch-irc/v4"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

// TwitchClient manages the live Twitch IRC connection.
type TwitchClient struct {
	mu        sync.Mutex
	cfg       *config.Config
	processor *CommandProcessor
	client    *twitch.Client
	channel   string
	running   bool
	connected bool
	statusFn  func(status string, connected bool)
	onAction  func(result CommandResult)

	// OAuth credentials if connected via Broadcaster/Bot mode
	botUser string
	oauthToken string
}

// NewTwitchClient creates a Twitch chat client.
func NewTwitchClient(cfg *config.Config, proc *CommandProcessor, onAction func(result CommandResult)) *TwitchClient {
	return &TwitchClient{
		cfg:       cfg,
		processor: proc,
		onAction:  onAction,
	}
}

// SetStatusCallback registers a callback for UI connection status updates.
func (t *TwitchClient) SetStatusCallback(fn func(status string, connected bool)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.statusFn = fn
}

func (t *TwitchClient) reportStatus(status string, connected bool) {
	t.mu.Lock()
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

// HasOAuth reports whether Broadcaster/Bot OAuth credentials are set.
func (t *TwitchClient) HasOAuth() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.oauthToken != ""
}

// SetOAuth sets the OAuth credentials.
func (t *TwitchClient) SetOAuth(botUser, token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.botUser = botUser
	t.oauthToken = strings.TrimPrefix(token, "oauth:")
}

// Connect starts listening to the specified channel.
// If botUser and token are empty, connects in Anonymous (Read-Only) mode.
func (t *TwitchClient) Connect(ctx context.Context, channel string) error {
	t.Disconnect()

	cleanChan := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(channel), "#"))
	if cleanChan == "" {
		return fmt.Errorf("channel name cannot be empty")
	}

	t.mu.Lock()
	t.channel = cleanChan
	t.running = true

	var client *twitch.Client
	if t.oauthToken != "" && t.botUser != "" {
		client = twitch.NewClient(t.botUser, "oauth:"+t.oauthToken)
	} else {
		client = twitch.NewAnonymousClient()
	}
	t.client = client
	t.mu.Unlock()

	client.OnConnect(func() {
		t.reportStatus(fmt.Sprintf("Connected to #%s", cleanChan), true)
		log.Printf("[Twitch] Connected to #%s", cleanChan)
	})

	client.OnPrivateMessage(func(message twitch.PrivateMessage) {
		roles := extractRoles(message.User.Badges)
		isRedemption := false

		// Check if message is a Channel Points Custom Reward
		if rewardID, ok := message.Tags["custom-reward-id"]; ok && rewardID != "" {
			isRedemption = true
		}

		res := t.processor.ProcessMessage(ctx, message.User.Name, roles, message.Message, isRedemption)
		if res.Handled {
			if res.Reply != "" && t.cfg.Twitch.ReplyInChat && t.HasOAuth() {
				client.Say(cleanChan, res.Reply)
			}
			if t.onAction != nil {
				t.onAction(res)
			}
		}
	})

	client.Join(cleanChan)

	go func() {
		t.reportStatus(fmt.Sprintf("Connecting to #%s...", cleanChan), false)
		if err := client.Connect(); err != nil {
			t.reportStatus(fmt.Sprintf("Disconnected: %v", err), false)
		}
	}()

	return nil
}

// Disconnect stops the Twitch IRC client.
func (t *TwitchClient) Disconnect() {
	t.mu.Lock()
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
		return fmt.Errorf("twitch not connected")
	}
	if t.oauthToken == "" {
		return fmt.Errorf("cannot send chat message: anonymous read-only mode active")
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
