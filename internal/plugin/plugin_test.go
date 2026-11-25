package plugin

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type stubResolver struct{}

func (stubResolver) Resolve(_ context.Context, query string) (*media.Track, error) {
	return &media.Track{
		ID:         "vid-1234567",
		Title:      "Resolved: " + query,
		Artist:     "Test Artist",
		Duration:   3 * time.Minute,
		WebpageURL: "https://youtube.com/watch?v=vid-1234567",
	}, nil
}
func (stubResolver) GetAudioStreamURL(context.Context, string) (string, error) { return "", nil }
func (stubResolver) OpenAudioStream(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (stubResolver) FetchPlaylist(context.Context, string) ([]*media.Track, error) {
	return nil, nil
}

func TestCrowdDJPluginManifestUIAndDucking(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Volume = 0.8
	p := NewCrowdDJPlugin(cfg, nil, stubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	man := p.Manifest()
	require.Equal(t, PluginUUID, man.GetUuid())
	require.Contains(t, man.GetRequiredCapabilities(), "ui.v1")
	require.Contains(t, man.GetRequiredCapabilities(), "overlay.routes.v1")
	require.True(t, man.GetPermissions().GetUiViews())
	require.True(t, man.GetPermissions().GetReadEvents())
	require.True(t, man.GetPermissions().GetOverlayBroadcast())
	require.Len(t, man.GetViews(), 1)
	require.Equal(t, pluginv1.ViewPlacement_VIEW_PLACEMENT_MAIN_TAB, man.GetViews()[0].GetPlacement())
	require.Contains(t, man.GetRequiredCapabilities(), "bot.actions.v1")
	require.GreaterOrEqual(t, len(man.GetActions()), 10)
	byID := make(map[string]*pluginv1.ActionDescriptor, len(man.GetActions()))
	for _, act := range man.GetActions() {
		byID[act.GetId()] = act
	}
	require.Contains(t, byID, "play_pause")
	require.True(t, byID["play_pause"].GetHideTitle())
	require.True(t, strings.HasPrefix(byID["play_pause"].GetDefaultImage(), "data:image/svg+xml;utf8,"))
	require.Contains(t, byID, "volume")
	require.ElementsMatch(t, []string{"Keypad", "Encoder"}, byID["volume"].GetControllers())

	// RenderView puts now-meta (thumbnail + title/requester) in Center of tr-controls-row so titles don't crush to '...'
	snap, err := p.RenderView("player")
	require.NoError(t, err)
	require.Equal(t, "player", snap.GetViewId())
	rootBorder := snap.GetRoot().GetBorder()
	require.NotNil(t, rootBorder)
	trPad := rootBorder.GetBottom().GetPadded()
	trBox := trPad.GetContent().GetVbox()
	trControls := trBox.GetChildren()[2].GetBorder()
	require.Equal(t, "now-meta", trControls.GetCenter().GetId())
	require.Equal(t, "tr-right", trControls.GetRight().GetId())

	// v1.0.0 RunAction controls toggle requests and volume cleanly
	initialReq := p.cfg.AcceptingRequests
	resp, err := p.RunAction(&pluginv1.RunActionRequest{ActionId: "toggle_requests"})
	require.NoError(t, err)
	require.True(t, resp.GetContinueChain())
	require.Equal(t, !initialReq, p.cfg.AcceptingRequests)
	_, err = p.RunAction(&pluginv1.RunActionRequest{ActionId: "toggle_requests"})
	require.NoError(t, err)

	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "volume_set",
		Args: &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{
			"volume": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "40"}},
		}},
	})
	require.NoError(t, err)
	require.InDelta(t, float64(0.4), float64(p.player.Volume()), 0.02)
	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "volume_set",
		Args: &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{
			"volume": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "80"}},
		}},
	})
	require.NoError(t, err)

	// Unified "volume" action supports Encoder deltas & mute_toggle
	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "volume",
		Args: &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{
			"delta": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "-0.15"}},
		}},
	})
	require.NoError(t, err)
	require.InDelta(t, float64(0.65), float64(p.player.Volume()), 0.02)
	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "volume",
		Args: &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{
			"mute_toggle": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "true"}},
		}},
	})
	require.NoError(t, err)
	require.InDelta(t, float64(0.0), float64(p.player.Volume()), 0.01)
	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "volume",
		Args: &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{
			"mute_toggle": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "true"}},
		}},
	})
	require.NoError(t, err)
	require.InDelta(t, float64(0.65), float64(p.player.Volume()), 0.02)
	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "volume_set",
		Args: &pluginv1.ActionArgs{Args: map[string]*pluginv1.ActionValue{
			"volume": {Kind: &pluginv1.ActionValue_StringVal{StringVal: "80"}},
		}},
	})
	require.NoError(t, err)

	// Chat !sr command adds requested track cleanly
	require.NoError(t, p.OnEvent(&pluginv1.StreamEvent{
		Platform: "twitch",
		Kind:     "message",
		UserName: "viewer1",
		Text:     "!sr synthwave mix",
	}))
	qSnap := p.queueMgr.Snapshot()
	require.Len(t, qSnap.RequestQueue, 1)
	require.Equal(t, "viewer1", qSnap.RequestQueue[0].Requester)

	// TTS Lifecycle ducks volume down to 25% of 0.8 (0.2) and restores cleanly
	require.InDelta(t, float64(0.8), float64(p.player.Volume()), 0.01)
	require.NoError(t, p.OnTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{Id: "utt-1", Finished: false}))
	require.InDelta(t, float64(0.2), float64(p.player.Volume()), 0.01)
	require.NoError(t, p.OnTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{Id: "utt-1", Finished: true}))
	require.InDelta(t, float64(0.8), float64(p.player.Volume()), 0.01)

	// Slider UIEvent updates volume
	batch, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:      "player",
		NodeId:      "vol-slider",
		Kind:        pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		NumberValue: 50,
	})
	require.NoError(t, err)
	require.NotNil(t, batch)
	require.InDelta(t, float64(0.5), float64(p.player.Volume()), 0.01)

	// GetOverlayAsset serves HTML for index.html
	ct, body, found, err := p.GetOverlayAsset("index.html")
	require.NoError(t, err)
	require.True(t, found)
	require.Contains(t, ct, "text/html")
	require.Contains(t, string(body), "now_playing")
}

func TestCrowdDJPlayModeVisualConsistency(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	p := NewCrowdDJPlugin(cfg, nil, stubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	track := &media.Track{
		ID:       "track-abc",
		Title:    "Between Songs Mix",
		Artist:   "DJ Test",
		Duration: 3 * time.Minute,
	}
	p.queueMgr.SetCurrentTrack(track)
	p.playMode.Store(true)

	findPlayPause := func() *pluginv1.ActionVisualState {
		for _, st := range p.computeActionVisuals() {
			if st.GetActionId() == "play_pause" {
				return st
			}
		}
		return nil
	}

	// During track transition (pl.IsPlaying() == false, playMode == true), play_pause stays PLAYING with song title.
	stPlaying := findPlayPause()
	require.NotNil(t, stPlaying)
	require.Equal(t, "Playing", stPlaying.GetTitle())
	require.Equal(t, "Between Songs M…", stPlaying.GetSubtitle())
	require.Equal(t, "#22C55E", stPlaying.GetColor())

	// Pausing mid-transition switches play_pause to Paused.
	p.togglePlayPause()
	require.False(t, p.playMode.Load())
	stPaused := findPlayPause()
	require.NotNil(t, stPaused)
	require.Equal(t, "Paused", stPaused.GetTitle())
	require.Equal(t, "Between Songs M…", stPaused.GetSubtitle())
	require.Equal(t, "#F59E0B", stPaused.GetColor())

	// Stopping clears playMode and returns play_pause to Play / Idle.
	p.stopPlayback()
	stStopped := findPlayPause()
	require.NotNil(t, stStopped)
	require.Equal(t, "Play", stStopped.GetTitle())
	require.Equal(t, "Idle", stStopped.GetSubtitle())
	require.Equal(t, "#64748B", stStopped.GetColor())
}
