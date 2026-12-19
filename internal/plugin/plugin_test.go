package plugin

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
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

type blockingStubResolver struct {
	stubResolver
}

func (blockingStubResolver) OpenAudioStream(ctx context.Context, _ string) (io.ReadCloser, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type waveBlockingReader struct {
	ctx    context.Context
	hdr    []byte
	pos    int
	closed chan struct{}
	once   sync.Once
}

func newWaveBlockingReader(ctx context.Context) *waveBlockingReader {
	// 1.5s of 48kHz stereo 16-bit PCM silence (exceeds PlayReader's 1.0s prebuffer cushion)
	pcmLen := 48000 * 2 * 2 * 3 / 2
	totalDataLen := uint32(10 * 1024 * 1024)
	buf := make([]byte, 44+pcmLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], 36+totalDataLen)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 2)
	binary.LittleEndian.PutUint32(buf[24:28], 48000)
	binary.LittleEndian.PutUint32(buf[28:32], 48000*2*2)
	binary.LittleEndian.PutUint16(buf[32:34], 4)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], totalDataLen)
	return &waveBlockingReader{
		ctx:    ctx,
		hdr:    buf,
		closed: make(chan struct{}),
	}
}

func (r *waveBlockingReader) Read(p []byte) (int, error) {
	if r.pos < len(r.hdr) {
		n := copy(p, r.hdr[r.pos:])
		r.pos += n
		return n, nil
	}
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	case <-r.closed:
		return 0, io.EOF
	}
}

func (r *waveBlockingReader) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

type waveBlockingStubResolver struct {
	stubResolver
}

func (waveBlockingStubResolver) OpenAudioStream(ctx context.Context, _ string) (io.ReadCloser, error) {
	return newWaveBlockingReader(ctx), nil
}

type failingStreamStubResolver struct {
	stubResolver
}

func (failingStreamStubResolver) OpenAudioStream(_ context.Context, _ string) (io.ReadCloser, error) {
	return nil, errors.New("stream open failed")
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
	require.Equal(t, uint32(1), man.GetApiVersion().GetMinor())
	require.Equal(t, uint32(1), man.GetApiVersion().GetMinHostMinor())
	require.Contains(t, man.GetRequiredCapabilities(), "ui.v1")
	require.Contains(t, man.GetRequiredCapabilities(), "overlay.routes.v1")
	require.Contains(t, man.GetRequiredCapabilities(), "overlay.widgets.v1")
	require.Len(t, man.GetOverlayWidgets(), 1)
	ow := man.GetOverlayWidgets()[0]
	require.Equal(t, "now_playing", ow.GetId())
	require.Equal(t, "now_playing.html", ow.GetEntryAsset())
	require.True(t, ow.GetSupportsHostTheme())
	styleFields := make(map[string]*pluginv1.SettingField, len(ow.GetStyleSchema()))
	for _, f := range ow.GetStyleSchema() {
		styleFields[f.GetKey()] = f
	}
	require.Contains(t, styleFields, "accent_color")
	require.Contains(t, styleFields, "bg_opacity")
	require.Equal(t, float64(100), styleFields["bg_opacity"].GetMaxValue())
	require.Contains(t, styleFields, "show_spectrum")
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

	// Passive OnEvent does NOT intercept chat messages or redemptions in plugin mode (TownCrier owns stream chat).
	require.NoError(t, p.OnEvent(&pluginv1.StreamEvent{
		Platform: "twitch",
		Kind:     "message",
		UserName: "viewer1",
		Text:     "!sr synthwave mix",
	}))
	require.Empty(t, p.queueMgr.Snapshot().RequestQueue)

	// TownCrier invokes CrowdDJ via RunAction("request_song")
	reqResp, err := p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "request_song",
		Args: pluginsdk.ActionArgsFromMap(map[string]any{
			"platform": "twitch",
			"user":     "viewer1",
			"rawInput": "synthwave mix",
		}),
	})
	require.NoError(t, err)
	require.True(t, reqResp.GetContinueChain())
	require.Equal(t, "queued", reqResp.GetUpdatedArgs().GetArgs()["status"].GetStringVal())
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

	// GetOverlayAsset serves rich embedded HTML for both index.html and now_playing.html,
	// and OnOverlayStyleChanged persists Designer updates.
	for _, assetName := range []string{"index.html", "now_playing.html"} {
		ct, body, found, err := p.GetOverlayAsset(assetName)
		require.NoError(t, err)
		require.True(t, found)
		require.Contains(t, ct, "text/html")
		require.Contains(t, string(body), "/overlay/assets/sdk.js")
		require.Contains(t, string(body), "TownCrierOverlay.connect")
		require.Contains(t, string(body), "data-tc-host-theme")
	}

	styleVals := pluginsdk.SetSettingString(nil, "accent_color", "#22D3EE")
	styleVals = pluginsdk.SetSettingNumber(styleVals, "bg_opacity", 75)
	styleVals = pluginsdk.SetSettingNumber(styleVals, "scale", 125)
	styleVals = pluginsdk.SetSettingString(styleVals, "display_mode", "Always Visible")
	styleVals = pluginsdk.SetSettingString(styleVals, "position", "Top-Right")
	styleVals = pluginsdk.SetSettingBool(styleVals, "show_thumbnail", false)
	styleVals = pluginsdk.SetSettingBool(styleVals, "show_requester", false)
	styleVals = pluginsdk.SetSettingBool(styleVals, "show_progress", false)
	require.NoError(t, p.OnOverlayStyleChanged(&pluginv1.OnOverlayStyleChangedRequest{
		WidgetId:     "now_playing",
		Values:       styleVals,
		CustomCss:    ".card { opacity: 0.88; }",
		UseHostTheme: true,
	}))
	require.Equal(t, "#22D3EE", p.cfg.WebServer.OverlayAccentColor)
	require.Equal(t, 75, p.cfg.WebServer.OverlayBgOpacity)
	require.Equal(t, 125, p.cfg.WebServer.OverlayScale)
	require.Equal(t, "Always Visible", p.cfg.WebServer.OverlayDisplayMode)
	require.Equal(t, "Top-Right", p.cfg.WebServer.OverlayPosition)
	require.False(t, p.cfg.WebServer.OverlayShowThumbnail)
	require.False(t, p.cfg.WebServer.OverlayShowRequester)
	require.False(t, p.cfg.WebServer.OverlayShowProgress)
	require.Equal(t, ".card { opacity: 0.88; }", p.cfg.WebServer.OverlayCustomCSS)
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

func findUINode(root *pluginv1.UINode, id string) *pluginv1.UINode {
	if root == nil {
		return nil
	}
	if root.GetId() == id {
		return root
	}
	switch k := root.Kind.(type) {
	case *pluginv1.UINode_Vbox:
		for _, ch := range k.Vbox.GetChildren() {
			if found := findUINode(ch, id); found != nil {
				return found
			}
		}
	case *pluginv1.UINode_Hbox:
		for _, ch := range k.Hbox.GetChildren() {
			if found := findUINode(ch, id); found != nil {
				return found
			}
		}
	case *pluginv1.UINode_Border:
		for _, ch := range []*pluginv1.UINode{k.Border.GetTop(), k.Border.GetBottom(), k.Border.GetLeft(), k.Border.GetRight(), k.Border.GetCenter()} {
			if found := findUINode(ch, id); found != nil {
				return found
			}
		}
	case *pluginv1.UINode_Scroll:
		return findUINode(k.Scroll.GetContent(), id)
	case *pluginv1.UINode_Tabs:
		for _, tab := range k.Tabs.GetTabs() {
			if found := findUINode(tab.GetContent(), id); found != nil {
				return found
			}
		}
	case *pluginv1.UINode_Card:
		return findUINode(k.Card.GetContent(), id)
	case *pluginv1.UINode_Padded:
		return findUINode(k.Padded.GetContent(), id)
	case *pluginv1.UINode_VirtualList:
		for _, row := range k.VirtualList.GetRows() {
			if found := findUINode(row.GetContent(), id); found != nil {
				return found
			}
		}
	}
	return nil
}

func TestCrowdDJPluginBackupSearchPatchAndDiscoveredByDisplay(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.ShuffleBackup = false
	p := NewCrowdDJPlugin(cfg, nil, stubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	backup := []*media.Track{
		{
			ID:           "trk-1",
			Title:        "Ava of Death",
			Artist:       "Eleine - Topic",
			Duration:     4 * time.Minute,
			IsBackup:     true,
			Requester:    "Backup Playlist",
			DiscoveredBy: "@dark_3rd_dimension",
		},
		{
			ID:           "trk-2",
			Title:        "No Discoverer Track",
			Artist:       "Other Artist",
			Duration:     3 * time.Minute,
			IsBackup:     true,
			Requester:    "Backup Playlist",
		},
	}
	p.queueMgr.SetBackupPlaylist(backup, false)

	// Literal "discovered by" must NOT match tracks whose title/artist/username don't contain those words.
	require.Empty(t, filterBackupTracks(backup, 0, "discovered by"))

	// Searching by discoverer username returns an incremental ReplaceSubtree patch on "backup-results".
	batch, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:      "player",
		NodeId:      "backup-search",
		Kind:        pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		StringValue: "dark_3rd",
	})
	require.NoError(t, err)
	require.NotNil(t, batch)
	require.Len(t, batch.GetOps(), 1)
	rep := batch.GetOps()[0].GetReplaceSubtree()
	require.NotNil(t, rep)
	require.Equal(t, "backup-results", rep.GetTargetId())

	listNode := findUINode(rep.GetNode(), "backup-list")
	require.NotNil(t, listNode)
	vl := listNode.GetVirtualList()
	require.NotNil(t, vl)
	require.Len(t, vl.GetRows(), 1)
	require.GreaterOrEqual(t, vl.GetMinHeight(), float32(84))

	subNode := findUINode(vl.GetRows()[0].GetContent(), "bk-s-trk-1")
	require.NotNil(t, subNode)
	require.True(t, subNode.GetText().GetTruncate())
	require.Equal(t, "Eleine - Topic • Discovered by @dark_3rd_dimension", subNode.GetText().GetText())

	// Clearing search resets backup-search with ForceValue and replaces backup-results with all tracks.
	clearBatch, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId: "player",
		NodeId: "backup-clear",
		Kind:   pluginv1.UIEventKind_UI_EVENT_KIND_CLICK,
	})
	require.NoError(t, err)
	require.NotNil(t, clearBatch)
	require.Len(t, clearBatch.GetOps(), 2)
	sp := clearBatch.GetOps()[0].GetSetProps()
	require.NotNil(t, sp)
	require.Equal(t, "backup-search", sp.GetTargetId())
	require.True(t, sp.GetForceValue())
	require.Equal(t, "", sp.GetValue())
	clearRep := clearBatch.GetOps()[1].GetReplaceSubtree()
	require.NotNil(t, clearRep)
	require.Equal(t, "backup-results", clearRep.GetTargetId())
	require.Len(t, findUINode(clearRep.GetNode(), "backup-list").GetVirtualList().GetRows(), 2)

	// Up Next and History rows also display DiscoveredBy from backup playlist cross-reference.
	p.queueMgr.AddStreamerRequest(&media.Track{
		ID:        "trk-1",
		Title:     "Ava of Death",
		Artist:    "Eleine - Topic",
		Duration:  4 * time.Minute,
		Requester: "viewer2",
	})
	p.queueMgr.SetCurrentTrack(&media.Track{
		ID:        "trk-1",
		Title:     "Ava of Death",
		Artist:    "Eleine - Topic",
		Duration:  4 * time.Minute,
		Requester: "Backup Playlist",
		IsBackup:  true,
	})
	p.queueMgr.SetCurrentTrack(nil)

	snap, err := p.RenderView("player")
	require.NoError(t, err)
	upNextSub := findUINode(snap.GetRoot(), "rq-s-trk-1")
	require.NotNil(t, upNextSub)
	require.Contains(t, upNextSub.GetText().GetText(), "Requested by @viewer2")
	require.Contains(t, upNextSub.GetText().GetText(), "Discovered by @dark_3rd_dimension")

	_, err = p.OnUIEvent(&pluginv1.UIEvent{ViewId: "player", NodeId: "mode-history", Kind: pluginv1.UIEventKind_UI_EVENT_KIND_CLICK})
	require.NoError(t, err)
	histSnap, err := p.RenderView("player")
	require.NoError(t, err)
	histSub := findUINode(histSnap.GetRoot(), "h-s-0")
	require.NotNil(t, histSub)
	require.Contains(t, histSub.GetText().GetText(), "Discovered by @dark_3rd_dimension")
}

type trackingPlaylistResolver struct {
	stubResolver
	fetches int
	tracks  []*media.Track
}

func (r *trackingPlaylistResolver) FetchPlaylist(_ context.Context, _ string) ([]*media.Track, error) {
	r.fetches++
	out := make([]*media.Track, 0, len(r.tracks))
	for _, tr := range r.tracks {
		cp := *tr
		out = append(out, &cp)
	}
	return out, nil
}

func TestCrowdDJPluginNoStartupFetchAndOneTimeImport(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.ShuffleBackup = false
	res := &trackingPlaylistResolver{
		tracks: []*media.Track{
			{
				ID:         "yt_one",
				Title:      "First Imported Song",
				Artist:     "Artist One",
				Duration:   3 * time.Minute,
				WebpageURL: "https://www.youtube.com/watch?v=yt_one",
			},
			{
				ID:         "yt_two",
				Title:      "Second Imported Song",
				Artist:     "Artist Two",
				Duration:   4 * time.Minute,
				WebpageURL: "https://www.youtube.com/watch?v=yt_two",
			},
		},
	}

	p := NewCrowdDJPlugin(cfg, nil, res)
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	// 1. Init must never fetch playlists on startup, and player view has no reload-backup button.
	require.Equal(t, 0, res.fetches)
	snap, err := p.RenderView("player")
	require.NoError(t, err)
	require.Nil(t, findUINode(snap.GetRoot(), "reload-backup"))
	require.NotNil(t, findUINode(snap.GetRoot(), "set-bkp-import"))
	require.NotNil(t, findUINode(snap.GetRoot(), "set-bkp-clear"))

	// 2. Typing URL + clicking Import Playlist fetches once, populates DB + queue, and clears input.
	_, err = p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:      "player",
		NodeId:      "set-bkp-url",
		Kind:        pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		StringValue: "https://music.youtube.com/playlist?list=PLTEST",
	})
	require.NoError(t, err)
	_, err = p.OnUIEvent(&pluginv1.UIEvent{
		ViewId: "player",
		NodeId: "set-bkp-import",
		Kind:   pluginv1.UIEventKind_UI_EVENT_KIND_CLICK,
	})
	require.NoError(t, err)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p.queueMgr.Snapshot().TotalBackupCount == 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	require.Equal(t, 2, p.queueMgr.Snapshot().TotalBackupCount)
	require.Equal(t, 1, res.fetches)

	p.mu.RLock()
	require.Empty(t, p.importPlaylistURL)
	p.mu.RUnlock()

	// 3. Two-step Clear Backup Playlist: first click arms confirmation, second click clears DB + queue.
	_, err = p.OnUIEvent(&pluginv1.UIEvent{
		ViewId: "player",
		NodeId: "set-bkp-clear",
		Kind:   pluginv1.UIEventKind_UI_EVENT_KIND_CLICK,
	})
	require.NoError(t, err)
	require.Equal(t, 2, p.queueMgr.Snapshot().TotalBackupCount)
	armedSnap, err := p.RenderView("player")
	require.NoError(t, err)
	clearBtn := findUINode(armedSnap.GetRoot(), "set-bkp-clear")
	require.NotNil(t, clearBtn)
	require.Contains(t, clearBtn.GetButton().GetLabel(), "Confirm")

	_, err = p.OnUIEvent(&pluginv1.UIEvent{
		ViewId: "player",
		NodeId: "set-bkp-clear",
		Kind:   pluginv1.UIEventKind_UI_EVENT_KIND_CLICK,
	})
	require.NoError(t, err)
	require.Equal(t, 0, p.queueMgr.Snapshot().TotalBackupCount)
	dbCount, err := p.playlistDB.CountActive()
	require.NoError(t, err)
	require.Zero(t, dbCount)
}

func TestCrowdDJPluginMicActivityDucking(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Volume = 0.8
	p := NewCrowdDJPlugin(cfg, nil, stubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	man := p.Manifest()
	require.Contains(t, man.GetSubscribedEvents(), "mic_activity")
	require.Contains(t, man.GetSubscribedEvents(), "tts_lifecycle")
	require.NotContains(t, man.GetSubscribedEvents(), "message")
	require.NotContains(t, man.GetSubscribedEvents(), "redemption")
	schemaKeys := make(map[string]*pluginv1.SettingField, len(man.GetGlobalSettingsSchema()))
	for _, f := range man.GetGlobalSettingsSchema() {
		schemaKeys[f.GetKey()] = f
	}
	require.Contains(t, schemaKeys, "enable_mic_ducking")
	require.Contains(t, schemaKeys, "mic_duck_percent")

	// Mic activity ducks volume to default 25% (0.2) and restores to 0.8.
	require.InDelta(t, 0.8, float64(p.player.Volume()), 0.01)
	require.NoError(t, p.OnMicActivity(&pluginv1.MicActivityEvent{Active: true, LevelDb: -20}))
	require.InDelta(t, 0.2, float64(p.player.Volume()), 0.01)
	require.NoError(t, p.OnMicActivity(&pluginv1.MicActivityEvent{Active: false, LevelDb: -50}))
	require.InDelta(t, 0.8, float64(p.player.Volume()), 0.01)

	// Simultaneous TTS (20%) + Mic (40%) takes the lower target (20%), then 40% when TTS ends, then 100%.
	gs := pluginsdk.SetSettingBool(nil, "enable_tts_ducking", true)
	gs = pluginsdk.SetSettingNumber(gs, "duck_percent", 20)
	gs = pluginsdk.SetSettingBool(gs, "enable_mic_ducking", true)
	gs = pluginsdk.SetSettingNumber(gs, "mic_duck_percent", 40)
	require.NoError(t, p.OnGlobalSettings(gs))

	require.NoError(t, p.OnTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{Id: "utt-1", Finished: false}))
	require.InDelta(t, 0.16, float64(p.player.Volume()), 0.01)

	require.NoError(t, p.OnMicActivity(&pluginv1.MicActivityEvent{Active: true, LevelDb: -18}))
	require.InDelta(t, 0.16, float64(p.player.Volume()), 0.01)

	require.NoError(t, p.OnTTSLifecycle(&pluginv1.TTSSpeechLifecycleEvent{Id: "utt-1", Finished: true}))
	require.InDelta(t, 0.32, float64(p.player.Volume()), 0.01)

	// Disabling enable_mic_ducking via OnGlobalSettings immediately restores volume while mic is still active.
	gsDisabled := pluginsdk.SetSettingBool(gs, "enable_mic_ducking", false)
	require.NoError(t, p.OnGlobalSettings(gsDisabled))
	require.InDelta(t, 0.8, float64(p.player.Volume()), 0.01)

	// Re-enabling and adjusting mic duck percent via UI events updates volume and returns label patch.
	_, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:    "player",
		NodeId:    "set-mic-duck-on",
		Kind:      pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		BoolValue: true,
	})
	require.NoError(t, err)
	require.InDelta(t, 0.32, float64(p.player.Volume()), 0.01)

	patch, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:      "player",
		NodeId:      "set-mic-duck-slider",
		Kind:        pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		NumberValue: 50,
	})
	require.NoError(t, err)
	require.NotNil(t, patch)
	require.InDelta(t, 0.4, float64(p.player.Volume()), 0.01)

	_, err = p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:    "player",
		NodeId:    "set-mic-duck-on",
		Kind:      pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		BoolValue: false,
	})
	require.NoError(t, err)
	require.InDelta(t, 0.8, float64(p.player.Volume()), 0.01)
}

func TestCrowdDJPluginAudioDeviceSelectionAndSync(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	p := NewCrowdDJPlugin(cfg, nil, stubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	man := p.Manifest()
	schemaByKey := make(map[string]*pluginv1.SettingField, len(man.GetGlobalSettingsSchema()))
	for _, f := range man.GetGlobalSettingsSchema() {
		schemaByKey[f.GetKey()] = f
	}
	require.Contains(t, schemaByKey, "audio_device")
	require.Contains(t, schemaByKey, "test_audio_device")
	require.Equal(t, pluginv1.SettingFieldType_SETTING_FIELD_TYPE_BUTTON, schemaByKey["test_audio_device"].GetType())

	snap, err := p.RenderView("player")
	require.NoError(t, err)
	require.NotNil(t, findUINode(snap.GetRoot(), "set-card-audio"))
	selNode := findUINode(snap.GetRoot(), "set-audio-device")
	require.NotNil(t, selNode)
	require.NotNil(t, findUINode(snap.GetRoot(), "set-audio-refresh"))
	require.NotNil(t, findUINode(snap.GetRoot(), "set-audio-test"))
	require.Equal(t, "Default Audio Device", selNode.GetSelect().GetSelected())
	require.Contains(t, selNode.GetSelect().GetOptions(), "Headphones (Virtual)")

	// Select a specific playback device from the Settings tab UI.
	patch, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:      "player",
		NodeId:      "set-audio-device",
		Kind:        pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		StringValue: "Headphones (Virtual)",
	})
	require.NoError(t, err)
	require.NotNil(t, patch)
	require.Equal(t, "mock-headphones", p.cfg.AudioDeviceID)
	require.Equal(t, "Headphones (Virtual)", p.cfg.AudioDeviceName)

	// Refresh devices returns an options + selected value patch.
	refreshPatch, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId: "player",
		NodeId: "set-audio-refresh",
		Kind:   pluginv1.UIEventKind_UI_EVENT_KIND_CLICK,
	})
	require.NoError(t, err)
	require.NotNil(t, refreshPatch)
	require.GreaterOrEqual(t, len(refreshPatch.GetOps()), 2)

	// Trigger test chime from both in-tab UI and TownCrier plugin settings action.
	testPatch, err := p.OnUIEvent(&pluginv1.UIEvent{
		ViewId: "player",
		NodeId: "set-audio-test",
		Kind:   pluginv1.UIEventKind_UI_EVENT_KIND_CLICK,
	})
	require.NoError(t, err)
	require.NotNil(t, testPatch)
	require.NoError(t, p.OnConfigAction("test_audio_device", nil))

	// Switch back to Default Audio Device via UI.
	_, err = p.OnUIEvent(&pluginv1.UIEvent{
		ViewId:      "player",
		NodeId:      "set-audio-device",
		Kind:        pluginv1.UIEventKind_UI_EVENT_KIND_CHANGE,
		StringValue: "Default Audio Device",
	})
	require.NoError(t, err)
	require.Equal(t, "", p.cfg.AudioDeviceID)
	require.Equal(t, "Default Audio Device", p.cfg.AudioDeviceName)

	// OnGlobalSettings updates device selection and supports matching with or without "(System Default)".
	gs := pluginsdk.SetSettingString(nil, "audio_device", "Headphones (Virtual)")
	require.NoError(t, p.OnGlobalSettings(gs))
	require.Equal(t, "mock-headphones", p.cfg.AudioDeviceID)

	gsDefault := pluginsdk.SetSettingString(nil, "audio_device", "Default Audio Device (System Default)")
	require.NoError(t, p.OnGlobalSettings(gsDefault))
	require.Equal(t, "default", p.cfg.AudioDeviceID)

	gsReset := pluginsdk.SetSettingString(nil, "audio_device", "Default Audio Device")
	require.NoError(t, p.OnGlobalSettings(gsReset))
	require.Equal(t, "", p.cfg.AudioDeviceID)
}

func TestCrowdDJPluginManifestVersionMatchesPluginJSON(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	raw, err := os.ReadFile("../../plugin.json")
	require.NoError(t, err)

	var disk struct {
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(raw, &disk))
	require.NotEmpty(t, disk.Version)

	p := NewCrowdDJPlugin(config.DefaultConfig(), nil, stubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	require.Equal(t, disk.Version, p.Manifest().GetVersion())
}

func TestCrowdDJPluginStopAfterCurrentActionAndUI(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	p := NewCrowdDJPlugin(cfg, nil, stubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	man := p.Manifest()
	var stopAfterAction *pluginv1.ActionDescriptor
	for _, act := range man.GetActions() {
		if act.GetId() == "stop_after_current" {
			stopAfterAction = act
			break
		}
	}
	require.NotNil(t, stopAfterAction)
	require.True(t, stopAfterAction.GetHideTitle())
	require.True(t, strings.HasPrefix(stopAfterAction.GetDefaultImage(), "data:image/svg+xml;utf8,"))
	require.Len(t, stopAfterAction.GetParamsSchema(), 1)
	require.Equal(t, "mode", stopAfterAction.GetParamsSchema()[0].GetKey())
	require.Equal(t, pluginv1.SettingFieldType_SETTING_FIELD_TYPE_SELECT, stopAfterAction.GetParamsSchema()[0].GetType())

	trigIDs := make([]string, 0, len(man.GetTriggers()))
	for _, tr := range man.GetTriggers() {
		trigIDs = append(trigIDs, tr.GetId())
	}
	for _, want := range []string{
		TriggerStopAfterCurrentTriggered,
		TriggerStopAfterCurrentChanged,
		TriggerTrackStarted,
		TriggerTrackEnded,
		TriggerPlaybackStopped,
		TriggerSongRequest,
		TriggerSongRequested,
		TriggerRequestPending,
		TriggerRequestRejected,
	} {
		require.Contains(t, trigIDs, want)
	}

	findStopAfterVisual := func() *pluginv1.ActionVisualState {
		for _, st := range p.computeActionVisuals() {
			if st.GetActionId() == "stop_after_current" {
				return st
			}
		}
		return nil
	}

	// Initially unarmed
	require.False(t, p.stopAfterCurrent.Load())
	vOff := findStopAfterVisual()
	require.NotNil(t, vOff)
	require.Equal(t, int32(0), vOff.GetState())
	require.Equal(t, "Off", vOff.GetSubtitle())

	// Toggle via RunAction -> armed
	resp, err := p.RunAction(&pluginv1.RunActionRequest{ActionId: "stop_after_current"})
	require.NoError(t, err)
	require.True(t, resp.GetContinueChain())
	require.True(t, p.stopAfterCurrent.Load())
	require.True(t, resp.GetUpdatedArgs().GetArgs()["stopAfterCurrent"].GetBoolVal())

	vOn := findStopAfterVisual()
	require.NotNil(t, vOn)
	require.Equal(t, int32(1), vOn.GetState())
	require.Equal(t, "ARMED", vOn.GetSubtitle())

	// Set current track and check declarative UI snapshot reflects armed state
	p.queueMgr.SetCurrentTrack(&media.Track{ID: "t1", Title: "Song One", Artist: "Artist", Duration: 2 * time.Minute, Requester: "viewer"})
	snap, err := p.RenderView("player")
	require.NoError(t, err)
	stopAfterBtn := findUINode(snap.GetRoot(), "stop-after-btn")
	require.NotNil(t, stopAfterBtn)
	require.Equal(t, "Stopping After", stopAfterBtn.GetButton().GetLabel())
	require.Equal(t, pluginv1.ButtonImportance_BUTTON_IMPORTANCE_WARNING, stopAfterBtn.GetButton().GetImportance())
	nowSub := findUINode(snap.GetRoot(), "now-sub")
	require.NotNil(t, nowSub)
	require.Contains(t, nowSub.GetText().GetText(), "Stopping after this song")

	// Explicit mode=disable -> disarmed
	resp, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "stop_after_current",
		Args:     pluginsdk.ActionArgsFromMap(map[string]any{"mode": "disable"}),
	})
	require.NoError(t, err)
	require.False(t, p.stopAfterCurrent.Load())
	require.False(t, resp.GetUpdatedArgs().GetArgs()["stopAfterCurrent"].GetBoolVal())

	// Explicit mode=enable -> armed, then UI button click toggles off
	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "stop_after_current",
		Args:     pluginsdk.ActionArgsFromMap(map[string]any{"mode": "enable"}),
	})
	require.NoError(t, err)
	require.True(t, p.stopAfterCurrent.Load())

	_, err = p.OnUIEvent(&pluginv1.UIEvent{
		ViewId: "player",
		NodeId: "stop-after-btn",
		Kind:   pluginv1.UIEventKind_UI_EVENT_KIND_CLICK,
	})
	require.NoError(t, err)
	require.False(t, p.stopAfterCurrent.Load())

	// Explicit enabled=true via RunAction
	_, err = p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "stop_after_current",
		Args:     pluginsdk.ActionArgsFromMap(map[string]any{"enabled": true}),
	})
	require.NoError(t, err)
	require.True(t, p.stopAfterCurrent.Load())
}

func TestCrowdDJPluginStopAfterCurrentTriggersPipeE2E(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.Autoplay = true
	cfg.RequestsCutIn = true
	p := NewCrowdDJPlugin(cfg, nil, waveBlockingStubResolver{})

	hostConn, pluginConn := net.Pipe()
	defer func() { _ = hostConn.Close() }()
	defer func() { _ = pluginConn.Close() }()

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- pluginsdk.ServeConn(pluginConn, p)
	}()

	type capturedTrigger struct {
		id   string
		args map[string]any
	}
	var trigMu sync.Mutex
	var triggers []capturedTrigger
	ackCh := make(chan *pluginv1.PluginEnvelope, 16)
	var writeMu sync.Mutex

	sendToPlugin := func(env *pluginv1.HostEnvelope) {
		writeMu.Lock()
		defer writeMu.Unlock()
		require.NoError(t, pluginsdk.WriteFrame(hostConn, env))
	}

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			var pEnv pluginv1.PluginEnvelope
			if err := pluginsdk.ReadFrame(hostConn, &pEnv); err != nil {
				return
			}
			switch pay := pEnv.Payload.(type) {
			case *pluginv1.PluginEnvelope_EmitTrigger:
				trigMu.Lock()
				triggers = append(triggers, capturedTrigger{
					id:   pay.EmitTrigger.GetTriggerId(),
					args: pluginsdk.ActionArgsToMap(pay.EmitTrigger.GetArgs()),
				})
				trigMu.Unlock()
				sendToPlugin(&pluginv1.HostEnvelope{
					RequestId: pEnv.GetRequestId(),
					Payload:   &pluginv1.HostEnvelope_HostCallResponse{HostCallResponse: &pluginv1.HostCallResponse{Ok: true}},
				})
			case *pluginv1.PluginEnvelope_Log,
				*pluginv1.PluginEnvelope_GetGlobalSettings,
				*pluginv1.PluginEnvelope_SaveGlobalSettings,
				*pluginv1.PluginEnvelope_PushUiSnapshot,
				*pluginv1.PluginEnvelope_PushUiPatch,
				*pluginv1.PluginEnvelope_OverlayBroadcast,
				*pluginv1.PluginEnvelope_UpdateActionVisual:
				sendToPlugin(&pluginv1.HostEnvelope{
					RequestId: pEnv.GetRequestId(),
					Payload:   &pluginv1.HostEnvelope_HostCallResponse{HostCallResponse: &pluginv1.HostCallResponse{Ok: true}},
				})
			default:
				ackCh <- &pEnv
			}
		}
	}()

	sendToPlugin(&pluginv1.HostEnvelope{
		RequestId: 1,
		Payload:   &pluginv1.HostEnvelope_Init{Init: &pluginv1.InitRequest{}},
	})
	initAck := <-ackCh
	require.True(t, initAck.GetAck().GetOk())

	t1 := &media.Track{ID: "tr-1", Title: "Song One", Artist: "Artist A", Duration: 180 * time.Second, IsBackup: true, Requester: "Backup Playlist"}
	t2 := &media.Track{ID: "tr-2", Title: "Song Two", Artist: "Artist B", Duration: 200 * time.Second, Requester: "viewer1"}
	p.queueMgr.AddStreamerRequest(t2)

	// Start track 1 -> emits crowddj_track_started only after playback actually begins
	p.startStreamingTrack(t1)
	gen := p.playGen.Load()
	require.Eventually(t, func() bool {
		trigMu.Lock()
		defer trigMu.Unlock()
		return len(triggers) >= 1 && triggers[0].id == TriggerTrackStarted
	}, 3*time.Second, 10*time.Millisecond)

	// Arm stop after current -> emits crowddj_stop_after_current_changed(enabled=true)
	sendToPlugin(&pluginv1.HostEnvelope{
		RequestId: 2,
		Payload: &pluginv1.HostEnvelope_RunAction{
			RunAction: &pluginv1.RunActionRequest{
				ActionId: "stop_after_current",
				Args:     pluginsdk.ActionArgsFromMap(map[string]any{"mode": "enable"}),
			},
		},
	})
	raAck := <-ackCh
	require.True(t, raAck.GetRunActionResponse().GetContinueChain())

	// Incoming request_song with RequestsCutIn=true while armed must NOT cut in ahead of current track
	reqResp, err := p.RunAction(&pluginv1.RunActionRequest{
		ActionId: "request_song",
		Args: pluginsdk.ActionArgsFromMap(map[string]any{
			"platform": "twitch",
			"user":     "viewer2",
			"query":    "neon nights",
		}),
	})
	require.NoError(t, err)
	require.True(t, reqResp.GetContinueChain())
	require.Equal(t, "tr-1", p.queueMgr.CurrentTrack().ID)

	// Natural completion of track 1 stops playback and fires triggers without starting track 2
	p.onTrackFinished(gen, t1)

	require.False(t, p.stopAfterCurrent.Load())
	require.False(t, p.playMode.Load())
	require.Nil(t, p.queueMgr.CurrentTrack())
	snap := p.queueMgr.Snapshot()
	require.Len(t, snap.History, 1)
	require.Equal(t, "tr-1", snap.History[0].ID)
	require.Equal(t, 2, snap.TotalRequestCount)

	// Arm again then manually stop -> disarms and emits changed(false) + playback_stopped(manual)
	p.queueMgr.SetCurrentTrack(t2)
	p.playMode.Store(true)
	p.setStopAfterCurrent(true)
	p.stopPlayback()
	require.False(t, p.stopAfterCurrent.Load())

	sendToPlugin(&pluginv1.HostEnvelope{
		RequestId: 3,
		Payload:   &pluginv1.HostEnvelope_Shutdown{Shutdown: &pluginv1.ShutdownRequest{}},
	})
	sdAck := <-ackCh
	require.True(t, sdAck.GetAck().GetOk())
	require.NoError(t, <-serveDone)
	_ = hostConn.Close()
	<-readerDone

	trigMu.Lock()
	defer trigMu.Unlock()

	expectedOrder := []string{
		TriggerTrackStarted,
		TriggerStopAfterCurrentChanged,
		TriggerSongRequest,
		TriggerSongRequested,
		TriggerTrackEnded,
		TriggerStopAfterCurrentChanged,
		TriggerStopAfterCurrentTriggered,
		TriggerPlaybackStopped,
		TriggerStopAfterCurrentChanged,
		TriggerStopAfterCurrentChanged,
		TriggerPlaybackStopped,
	}
	gotIDs := make([]string, len(triggers))
	for i, tr := range triggers {
		gotIDs[i] = tr.id
	}
	require.Equal(t, expectedOrder, gotIDs)
	require.Equal(t, true, triggers[1].args["enabled"])
	require.Equal(t, "tr-1", triggers[4].args["trackId"])
	require.Equal(t, true, triggers[4].args["stoppedAfterCurrent"])
	require.Equal(t, false, triggers[5].args["enabled"])
	require.Equal(t, "stop_after_current", triggers[6].args["reason"])
	require.Equal(t, "Song One", triggers[6].args["title"])
	require.Equal(t, "stop_after_current", triggers[7].args["reason"])
	require.Equal(t, false, triggers[9].args["enabled"])
	require.Equal(t, "manual", triggers[10].args["reason"])
}

func TestCrowdDJPluginPlaybackSessionAndEdgeCases(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	// 1. Stream-open failure must NOT emit TriggerTrackStarted; playback session stays consistent.
	cfgFail := config.DefaultConfig()
	cfgFail.Autoplay = false
	pFail := NewCrowdDJPlugin(cfgFail, nil, failingStreamStubResolver{})

	hostConn, pluginConn := net.Pipe()
	defer func() { _ = hostConn.Close() }()
	defer func() { _ = pluginConn.Close() }()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- pluginsdk.ServeConn(pluginConn, pFail)
	}()

	var trigMu sync.Mutex
	var trigIDs []string
	ackCh := make(chan *pluginv1.PluginEnvelope, 16)
	var writeMu sync.Mutex
	sendToPlugin := func(env *pluginv1.HostEnvelope) {
		writeMu.Lock()
		defer writeMu.Unlock()
		require.NoError(t, pluginsdk.WriteFrame(hostConn, env))
	}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			var pEnv pluginv1.PluginEnvelope
			if err := pluginsdk.ReadFrame(hostConn, &pEnv); err != nil {
				return
			}
			switch pay := pEnv.Payload.(type) {
			case *pluginv1.PluginEnvelope_EmitTrigger:
				trigMu.Lock()
				trigIDs = append(trigIDs, pay.EmitTrigger.GetTriggerId())
				trigMu.Unlock()
				sendToPlugin(&pluginv1.HostEnvelope{
					RequestId: pEnv.GetRequestId(),
					Payload:   &pluginv1.HostEnvelope_HostCallResponse{HostCallResponse: &pluginv1.HostCallResponse{Ok: true}},
				})
			case *pluginv1.PluginEnvelope_Log,
				*pluginv1.PluginEnvelope_GetGlobalSettings,
				*pluginv1.PluginEnvelope_SaveGlobalSettings,
				*pluginv1.PluginEnvelope_PushUiSnapshot,
				*pluginv1.PluginEnvelope_PushUiPatch,
				*pluginv1.PluginEnvelope_OverlayBroadcast,
				*pluginv1.PluginEnvelope_UpdateActionVisual:
				sendToPlugin(&pluginv1.HostEnvelope{
					RequestId: pEnv.GetRequestId(),
					Payload:   &pluginv1.HostEnvelope_HostCallResponse{HostCallResponse: &pluginv1.HostCallResponse{Ok: true}},
				})
			default:
				ackCh <- &pEnv
			}
		}
	}()

	sendToPlugin(&pluginv1.HostEnvelope{RequestId: 1, Payload: &pluginv1.HostEnvelope_Init{Init: &pluginv1.InitRequest{}}})
	require.True(t, (<-ackCh).GetAck().GetOk())

	pFail.startStreamingTrack(&media.Track{ID: "fail-1", Title: "Broken", Artist: "Nobody", Duration: time.Minute})
	require.Eventually(t, func() bool {
		trigMu.Lock()
		defer trigMu.Unlock()
		return len(trigIDs) >= 1
	}, 3*time.Second, 10*time.Millisecond)

	sendToPlugin(&pluginv1.HostEnvelope{RequestId: 2, Payload: &pluginv1.HostEnvelope_Shutdown{Shutdown: &pluginv1.ShutdownRequest{}}})
	require.True(t, (<-ackCh).GetAck().GetOk())
	require.NoError(t, <-serveDone)
	_ = hostConn.Close()
	<-readerDone

	trigMu.Lock()
	require.NotContains(t, trigIDs, TriggerTrackStarted)
	require.Contains(t, trigIDs, TriggerPlaybackStopped)
	trigMu.Unlock()

	// 2. Resuming cued backup track while Stop After is armed must NOT cut in to viewer request.
	cfg := config.DefaultConfig()
	cfg.Autoplay = true
	cfg.RequestsCutIn = true
	p := NewCrowdDJPlugin(cfg, nil, blockingStubResolver{})
	require.NoError(t, p.Init(nil))
	defer func() { _ = p.Shutdown() }()

	backup := &media.Track{ID: "bkp-1", Title: "Backup Cue", Artist: "Bkp", Duration: 2 * time.Minute, IsBackup: true, Requester: "Backup Playlist"}
	req := &media.Track{ID: "req-1", Title: "Viewer Req", Artist: "Viewer", Duration: 2 * time.Minute, Requester: "viewer1"}
	p.queueMgr.SetCurrentTrack(backup)
	p.cuedPaused.Store(true)
	p.queueMgr.AddStreamerRequest(req)
	p.setStopAfterCurrent(true)

	p.resumeOrPlay()
	require.Equal(t, "bkp-1", p.queueMgr.CurrentTrack().ID)
	require.True(t, p.isPlaying())

	// 3. Stale generation completion cannot consume a newer Stop After arm or stop the current track.
	staleGen := p.playGen.Load() - 1
	p.onTrackFinished(staleGen, backup)
	require.True(t, p.stopAfterCurrent.Load())
	require.Equal(t, "bkp-1", p.queueMgr.CurrentTrack().ID)

	// 4. Continuous playMode visual stays Playing even when CurrentTrack is momentarily nil between retries.
	p.queueMgr.DiscardCurrentTrack()
	p.playMode.Store(true)
	require.True(t, p.isPlaying())
	var ppVis *pluginv1.ActionVisualState
	for _, st := range p.computeActionVisuals() {
		if st.GetActionId() == "play_pause" {
			ppVis = st
			break
		}
	}
	require.NotNil(t, ppVis)
	require.Equal(t, "Playing", ppVis.GetTitle())
	require.Equal(t, "#22C55E", ppVis.GetColor())

	// ActionPause clears playMode.
	p.pausePlayback()
	require.False(t, p.playMode.Load())
	require.False(t, p.isPlaying())

	// 5. Overlay display_mode schema & HTML include "While Playing or Paused" (hide when stopped).
	man := p.Manifest()
	var modeOpts []string
	for _, f := range man.GetOverlayWidgets()[0].GetStyleSchema() {
		if f.GetKey() == "display_mode" {
			for _, o := range f.GetOptions() {
				modeOpts = append(modeOpts, o.GetValue())
			}
		}
	}
	require.Contains(t, modeOpts, "While Playing or Paused")
	require.Contains(t, string(nowPlayingOverlayHTML), "currentState.paused")
}
