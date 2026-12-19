package plugin

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

type triggerTestResolver struct {
	failOpenStream atomic.Bool
}

func (r *triggerTestResolver) Resolve(_ context.Context, query string) (*media.Track, error) {
	if query == "notfound" {
		return nil, errors.New("no matching track")
	}
	dur := 3*time.Minute + 15*time.Second
	if query == "toolong" {
		dur = 25 * time.Minute
	}
	return &media.Track{
		ID:           "vid-" + query,
		Title:        "Title: " + query,
		Artist:       "Artist: " + query,
		Duration:     dur,
		ThumbnailURL: "https://i.ytimg.com/vi/vid/hqdefault.jpg",
		WebpageURL:   "https://youtube.com/watch?v=vid-" + query,
	}, nil
}

func (r *triggerTestResolver) GetAudioStreamURL(context.Context, string) (string, error) {
	return "", nil
}

func (r *triggerTestResolver) OpenAudioStream(ctx context.Context, _ string) (io.ReadCloser, error) {
	if r.failOpenStream.Load() {
		return nil, errors.New("audio stream unavailable")
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (r *triggerTestResolver) FetchPlaylist(context.Context, string) ([]*media.Track, error) {
	return nil, nil
}

func actionValueToString(v *pluginv1.ActionValue) string {
	if v == nil {
		return ""
	}
	switch k := v.Kind.(type) {
	case *pluginv1.ActionValue_StringVal:
		return k.StringVal
	case *pluginv1.ActionValue_IntVal:
		return strconv.FormatInt(k.IntVal, 10)
	case *pluginv1.ActionValue_DoubleVal:
		return strconv.FormatFloat(k.DoubleVal, 'f', -1, 64)
	case *pluginv1.ActionValue_BoolVal:
		return strconv.FormatBool(k.BoolVal)
	default:
		return ""
	}
}

func actionArgsToStringMap(args *pluginv1.ActionArgs) map[string]string {
	out := make(map[string]string, len(args.GetArgs()))
	for k, v := range args.GetArgs() {
		out[k] = actionValueToString(v)
	}
	return out
}

type capturedTrigger struct {
	ID   string
	Args map[string]string
}

type triggerPipeHarness struct {
	t         *testing.T
	hostConn  net.Conn
	plugConn  net.Conn
	nextID    atomic.Uint64
	sendCh    chan *pluginv1.HostEnvelope
	closedCh  chan struct{}
	closeOnce sync.Once
	ackCh     chan *pluginv1.PluginEnvelope
	trigMu    sync.Mutex
	triggers  []capturedTrigger
	trigCh    chan capturedTrigger
	doneCh    chan error
	readDone  chan struct{}
	writeDone chan struct{}
}

func startTriggerPipeHarness(t *testing.T, plug *CrowdDJPlugin) *triggerPipeHarness {
	t.Helper()
	hostConn, plugConn := net.Pipe()
	h := &triggerPipeHarness{
		t:         t,
		hostConn:  hostConn,
		plugConn:  plugConn,
		sendCh:    make(chan *pluginv1.HostEnvelope, 128),
		closedCh:  make(chan struct{}),
		ackCh:     make(chan *pluginv1.PluginEnvelope, 32),
		trigCh:    make(chan capturedTrigger, 64),
		doneCh:    make(chan error, 1),
		readDone:  make(chan struct{}),
		writeDone: make(chan struct{}),
	}

	go func() {
		h.doneCh <- pluginsdk.ServeConn(plugConn, plug)
	}()

	go func() {
		defer close(h.writeDone)
		for {
			select {
			case <-h.closedCh:
				return
			case env := <-h.sendCh:
				if env == nil {
					continue
				}
				if err := pluginsdk.WriteFrame(hostConn, env); err != nil {
					return
				}
			}
		}
	}()

	go func() {
		defer close(h.readDone)
		for {
			var pEnv pluginv1.PluginEnvelope
			if err := pluginsdk.ReadFrame(hostConn, &pEnv); err != nil {
				return
			}
			switch pay := pEnv.Payload.(type) {
			case *pluginv1.PluginEnvelope_Ack,
				*pluginv1.PluginEnvelope_Manifest,
				*pluginv1.PluginEnvelope_UiSnapshot,
				*pluginv1.PluginEnvelope_UiPatch,
				*pluginv1.PluginEnvelope_RunActionResponse,
				*pluginv1.PluginEnvelope_BeforeTtsResponse,
				*pluginv1.PluginEnvelope_GetOverlayAssetResponse:
				h.ackCh <- &pEnv
			case *pluginv1.PluginEnvelope_EmitTrigger:
				ev := capturedTrigger{
					ID:   pay.EmitTrigger.GetTriggerId(),
					Args: actionArgsToStringMap(pay.EmitTrigger.GetArgs()),
				}
				h.trigMu.Lock()
				h.triggers = append(h.triggers, ev)
				h.trigMu.Unlock()
				h.trigCh <- ev
				h.send(&pluginv1.HostEnvelope{
					RequestId: pEnv.GetRequestId(),
					Payload:   &pluginv1.HostEnvelope_HostCallResponse{HostCallResponse: &pluginv1.HostCallResponse{Ok: true}},
				})
			case *pluginv1.PluginEnvelope_GetGlobalSettings:
				h.send(&pluginv1.HostEnvelope{
					RequestId: pEnv.GetRequestId(),
					Payload: &pluginv1.HostEnvelope_HostCallResponse{
						HostCallResponse: &pluginv1.HostCallResponse{
							Ok: true,
							Result: &pluginv1.HostCallResponse_GlobalSettings{
								GlobalSettings: &pluginv1.GetGlobalSettingsResponse{},
							},
						},
					},
				})
			default:
				h.send(&pluginv1.HostEnvelope{
					RequestId: pEnv.GetRequestId(),
					Payload:   &pluginv1.HostEnvelope_HostCallResponse{HostCallResponse: &pluginv1.HostCallResponse{Ok: true}},
				})
			}
		}
	}()

	return h
}

func (h *triggerPipeHarness) send(env *pluginv1.HostEnvelope) {
	select {
	case h.sendCh <- env:
	case <-h.closedCh:
	}
}

func (h *triggerPipeHarness) call(payload *pluginv1.HostEnvelope) *pluginv1.PluginEnvelope {
	h.t.Helper()
	payload.RequestId = h.nextID.Add(1)
	h.send(payload)
	select {
	case resp := <-h.ackCh:
		return resp
	case <-time.After(5 * time.Second):
		h.t.Fatalf("timed out waiting for plugin response to %T", payload.Payload)
		return nil
	}
}

func (h *triggerPipeHarness) runAction(actionID string, args map[string]any) map[string]string {
	h.t.Helper()
	resp := h.call(&pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_RunAction{
			RunAction: &pluginv1.RunActionRequest{
				ActionId: actionID,
				Args:     pluginsdk.ActionArgsFromMap(args),
			},
		},
	})
	ra := resp.GetRunActionResponse()
	require.NotNil(h.t, ra)
	require.Nil(h.t, ra.GetError())
	require.True(h.t, ra.GetContinueChain())
	return actionArgsToStringMap(ra.GetUpdatedArgs())
}

func (h *triggerPipeHarness) waitTrigger(id string) capturedTrigger {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-h.trigCh:
			if ev.ID == id {
				return ev
			}
		case <-deadline:
			h.t.Fatalf("timed out waiting for trigger %q", id)
			return capturedTrigger{}
		}
	}
}

func (h *triggerPipeHarness) close() {
	_ = h.call(&pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_Shutdown{Shutdown: &pluginv1.ShutdownRequest{}},
	})
	h.closeOnce.Do(func() {
		close(h.closedCh)
	})
	_ = h.hostConn.Close()
	_ = h.plugConn.Close()
	<-h.readDone
	<-h.writeDone
	require.NoError(h.t, <-h.doneCh)
}

func TestManifestTriggersAndActionsDeclared(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())
	p := NewCrowdDJPlugin(config.DefaultConfig(), nil, &triggerTestResolver{})
	man := p.Manifest()

	require.ElementsMatch(t, []string{"tts_lifecycle", "mic_activity"}, man.GetSubscribedEvents())

	wantTrigIDs := []string{
		TriggerSongRequest,
		TriggerSongRequested,
		TriggerRequestPending,
		TriggerRequestRejected,
		TriggerRequestApproved,
		TriggerRequestDenied,
		TriggerRequestRemoved,
		TriggerTrackStarted,
		TriggerTrackEnded,
		TriggerTrackSkipped,
		TriggerTrackFailed,
		TriggerPlaybackStopped,
		TriggerStopAfterCurrentChanged,
		TriggerStopAfterCurrentTriggered,
		TriggerVoteSkip,
		TriggerRequestsToggled,
	}
	trigByID := make(map[string]*pluginv1.TriggerDescriptor, len(man.GetTriggers()))
	for _, td := range man.GetTriggers() {
		trigByID[td.GetId()] = td
		require.NotEmpty(t, td.GetName())
		require.NotEmpty(t, td.GetDescription())
		require.Equal(t, "CrowdDJ", td.GetCategory())
		require.NotEmpty(t, td.GetArgs(), "expected documented TriggerArgDescriptors for %s", td.GetId())
		for _, arg := range td.GetArgs() {
			require.NotEmpty(t, arg.GetKey())
			require.NotEmpty(t, arg.GetDescription())
		}
	}
	for _, id := range wantTrigIDs {
		require.Contains(t, trigByID, id)
	}
	require.Len(t, man.GetTriggers(), len(wantTrigIDs))

	actByID := make(map[string]*pluginv1.ActionDescriptor, len(man.GetActions()))
	for _, ad := range man.GetActions() {
		actByID[ad.GetId()] = ad
	}
	for _, wantAct := range []string{
		"request_song", "current_song", "next_song", "queue_info",
		"when_song", "remove_user_song", "remove_song", "clear_queue", "vote_skip",
	} {
		require.Contains(t, actByID, wantAct)
	}
}

func TestCrowdDJPluginActionsAndTriggersOverWire(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	cfg := config.DefaultConfig()
	cfg.AcceptingRequests = true
	cfg.ApproveRequestsFirst = false
	cfg.RequestsCutIn = true
	cfg.EnableSkipVoting = true
	cfg.VotesRequired = 2
	cfg.MaxFreeDurationMinutes = 10
	cfg.MaxFreeDurationSeconds = 0

	res := &triggerTestResolver{}
	p := NewCrowdDJPlugin(cfg, nil, res)
	h := startTriggerPipeHarness(t, p)
	defer h.close()

	initResp := h.call(&pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_Init{Init: &pluginv1.InitRequest{}},
	})
	require.True(t, initResp.GetAck().GetOk())

	// 0. Passive OnEvent must NOT intercept chat messages or redemptions in plugin mode.
	msgAck := h.call(&pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnEvent{
			OnEvent: &pluginv1.OnEventRequest{
				Event: &pluginv1.OnEventRequest_StreamEvent{
					StreamEvent: &pluginv1.StreamEvent{
						Id:       "msg-passive",
						Platform: "twitch",
						Kind:     "message",
						UserName: "viewer0",
						Text:     "!sr ignored",
					},
				},
			},
		},
	})
	require.True(t, msgAck.GetAck().GetOk())
	require.Empty(t, p.queueMgr.Snapshot().RequestQueue)
	require.Nil(t, p.queueMgr.CurrentTrack())

	// 1. TownCrier runs request_song -> UpdatedArgs + crowddj_song_request (queued) + crowddj_song_requested
	res1 := h.runAction("request_song", map[string]any{
		"platform":    "twitch",
		"channel":     "mrpoundsign",
		"user":        "viewer1",
		"displayName": "ViewerOne",
		"userId":      "u-101",
		"messageId":   "msg-101",
		"rawInput":    "resonance",
	})
	require.Equal(t, "queued", res1["status"])
	require.Equal(t, "queued", res1["outcome"])
	require.Equal(t, "true", res1["success"])
	require.Equal(t, "Title: resonance", res1["title"])
	require.Equal(t, "1", res1["queuePosition"])
	require.Contains(t, res1["reply"], "Title: resonance")

	unifiedQueued := h.waitTrigger(TriggerSongRequest)
	require.Equal(t, "queued", unifiedQueued.Args["status"])
	require.Equal(t, "twitch", unifiedQueued.Args["platform"])
	require.Equal(t, "mrpoundsign", unifiedQueued.Args["channel"])
	require.Equal(t, "viewer1", unifiedQueued.Args["user"])
	require.Equal(t, "ViewerOne", unifiedQueued.Args["displayName"])
	require.Equal(t, "msg-101", unifiedQueued.Args["messageId"])
	require.Equal(t, "Title: resonance", unifiedQueued.Args["title"])
	require.Equal(t, "Artist: resonance", unifiedQueued.Args["artist"])
	require.Equal(t, "03:15", unifiedQueued.Args["duration"])
	require.Equal(t, "1", unifiedQueued.Args["queuePosition"])
	require.Equal(t, "chat", unifiedQueued.Args["source"])
	_ = h.waitTrigger(TriggerSongRequested)

	// 1b. current_song, next_song, queue_info, when_song
	currOut := h.runAction("current_song", nil)
	require.Equal(t, "true", currOut["hasTrack"])
	require.Equal(t, "Title: resonance", currOut["title"])
	require.Contains(t, currOut["reply"], "Now playing:")

	resQueued2 := h.runAction("request_song", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "viewer2",
		"rawInput": "sunrise",
	})
	require.Equal(t, "queued", resQueued2["status"])
	_ = h.waitTrigger(TriggerSongRequest)
	_ = h.waitTrigger(TriggerSongRequested)

	nextOut := h.runAction("next_song", nil)
	require.Equal(t, "true", nextOut["hasTrack"])
	require.Equal(t, "Title: sunrise", nextOut["title"])
	require.Contains(t, nextOut["reply"], "Next song:")

	qOut := h.runAction("queue_info", nil)
	require.Equal(t, "1", qOut["queueLength"])
	require.Contains(t, qOut["reply"], "Title: sunrise")

	whenOut := h.runAction("when_song", map[string]any{"user": "viewer2"})
	require.Equal(t, "true", whenOut["found"])
	require.Equal(t, "1", whenOut["queuePosition"])
	require.Contains(t, whenOut["reply"], "#1 in queue")

	// 2. vote_skip (1/2) -> crowddj_vote_skip (passed=false)
	vs1 := h.runAction("vote_skip", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "voter1",
	})
	require.Equal(t, "1", vs1["votes"])
	require.Equal(t, "2", vs1["votesNeeded"])
	require.Equal(t, "false", vs1["passed"])
	vote1 := h.waitTrigger(TriggerVoteSkip)
	require.Equal(t, "1", vote1.Args["votes"])
	require.Equal(t, "false", vote1.Args["passed"])

	// 3. vote_skip (2/2) -> crowddj_vote_skip (passed=true) + crowddj_track_skipped
	vs2 := h.runAction("vote_skip", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "voter2",
	})
	require.Equal(t, "2", vs2["votes"])
	require.Equal(t, "true", vs2["passed"])
	vote2 := h.waitTrigger(TriggerVoteSkip)
	require.Equal(t, "true", vote2.Args["passed"])

	skipTrig := h.waitTrigger(TriggerTrackSkipped)
	require.Equal(t, "Title: resonance", skipTrig.Args["title"])
	require.Equal(t, "vote_skip", skipTrig.Args["reason"])
	require.Equal(t, "voter2", skipTrig.Args["skippedBy"])

	// Clear remaining queue via clear_queue action
	clrOut := h.runAction("clear_queue", nil)
	require.Equal(t, "0", clrOut["queueLength"])

	// 4. Channel Point redemption not_found -> crowddj_song_request (status=not_found, success=false) + crowddj_request_rejected
	nfOut := h.runAction("request_song", map[string]any{
		"platform":     "twitch",
		"channel":      "mrpoundsign",
		"kind":         "redemption",
		"userId":       "u-200",
		"user":         "redeemer",
		"rewardId":     "rew-song",
		"rewardTitle":  "Song Request",
		"redemptionId": "redemp-777",
		"message":      "notfound",
	})
	require.Equal(t, "not_found", nfOut["status"])
	require.Equal(t, "not_found", nfOut["outcome"])
	require.Equal(t, "false", nfOut["success"])
	require.Contains(t, nfOut["reason"], "no matching track")

	unifiedNotFound := h.waitTrigger(TriggerSongRequest)
	require.Equal(t, "not_found", unifiedNotFound.Args["status"])
	require.Equal(t, "not_found", unifiedNotFound.Args["outcome"])
	require.Equal(t, "false", unifiedNotFound.Args["success"])
	require.Equal(t, "redemption", unifiedNotFound.Args["source"])
	require.Equal(t, "rew-song", unifiedNotFound.Args["rewardId"])
	require.Equal(t, "redemp-777", unifiedNotFound.Args["redemptionId"])
	require.Equal(t, "notfound", unifiedNotFound.Args["query"])
	rejTrig := h.waitTrigger(TriggerRequestRejected)
	require.Equal(t, "not_found", rejTrig.Args["status"])

	// 5. Duration filter rejection -> crowddj_song_request (status=rejected, outcome=filtered)
	filtOut := h.runAction("request_song", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "toolonguser",
		"rawInput": "toolong",
	})
	require.Equal(t, "rejected", filtOut["status"])
	require.Equal(t, "filtered", filtOut["outcome"])
	require.Equal(t, "false", filtOut["success"])
	unifiedFiltered := h.waitTrigger(TriggerSongRequest)
	require.Equal(t, "rejected", unifiedFiltered.Args["status"])
	require.Equal(t, "filtered", unifiedFiltered.Args["outcome"])
	require.Equal(t, "Title: toolong", unifiedFiltered.Args["title"])
	_ = h.waitTrigger(TriggerRequestRejected)

	// 6. Approval workflow: pending -> UI approve (preserves origin) -> UI deny (preserves origin)
	cfg.ApproveRequestsFirst = true
	pendOut := h.runAction("request_song", map[string]any{
		"platform":    "youtube",
		"channel":     "yt-chan",
		"userId":      "u-301",
		"user":        "ytfan",
		"displayName": "YTFan",
		"messageId":   "msg-301",
		"rawInput":    "nightcall",
	})
	require.Equal(t, "pending", pendOut["status"])
	require.Equal(t, "pending_approval", pendOut["outcome"])
	require.Equal(t, "true", pendOut["success"])
	require.Equal(t, "1", pendOut["approvalPosition"])

	unifiedPending := h.waitTrigger(TriggerSongRequest)
	require.Equal(t, "pending", unifiedPending.Args["status"])
	pendTrig := h.waitTrigger(TriggerRequestPending)
	require.Equal(t, "youtube", pendTrig.Args["platform"])
	require.Equal(t, "Title: nightcall", pendTrig.Args["title"])

	// Approve from UI -> crowddj_request_approved preserves youtube origin
	_ = h.call(&pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnUiEvent{
			OnUiEvent: &pluginv1.UIEvent{NodeId: "act:appr-ok:vid-nightcall"},
		},
	})
	apprTrig := h.waitTrigger(TriggerRequestApproved)
	require.Equal(t, "youtube", apprTrig.Args["platform"])
	require.Equal(t, "yt-chan", apprTrig.Args["channel"])
	require.Equal(t, "ytfan", apprTrig.Args["user"])
	require.Equal(t, "Title: nightcall", apprTrig.Args["title"])

	// Second pending request -> UI deny preserves origin
	_ = h.runAction("request_song", map[string]any{
		"platform": "kick",
		"channel":  "kick-chan",
		"userId":   "u-302",
		"user":     "kickfan",
		"rawInput": "badguy",
	})
	_ = h.waitTrigger(TriggerRequestPending)
	_ = h.call(&pluginv1.HostEnvelope{
		Payload: &pluginv1.HostEnvelope_OnUiEvent{
			OnUiEvent: &pluginv1.UIEvent{NodeId: "act:appr-no:vid-badguy"},
		},
	})
	denyTrig := h.waitTrigger(TriggerRequestDenied)
	require.Equal(t, "kick", denyTrig.Args["platform"])
	require.Equal(t, "kickfan", denyTrig.Args["user"])
	require.Equal(t, "Title: badguy", denyTrig.Args["title"])

	// 7. remove_user_song & remove_song -> crowddj_request_removed
	cfg.ApproveRequestsFirst = false
	_ = h.runAction("request_song", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "remover",
		"rawInput": "sunset",
	})
	_ = h.waitTrigger(TriggerSongRequested)
	remOut := h.runAction("remove_user_song", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "remover",
	})
	require.Equal(t, "true", remOut["removed"])
	remTrig := h.waitTrigger(TriggerRequestRemoved)
	require.Equal(t, "wrongsong", remTrig.Args["reason"])
	require.Equal(t, "remover", remTrig.Args["removedBy"])
	require.Equal(t, "Title: sunset", remTrig.Args["title"])

	_ = h.runAction("request_song", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "viewer3",
		"rawInput": "moonlight",
	})
	_ = h.waitTrigger(TriggerSongRequested)
	remModOut := h.runAction("remove_song", map[string]any{
		"platform": "twitch",
		"channel":  "mrpoundsign",
		"user":     "modUser",
		"target":   "#1",
	})
	require.Equal(t, "true", remModOut["removed"])
	remModTrig := h.waitTrigger(TriggerRequestRemoved)
	require.Equal(t, "moderator", remModTrig.Args["reason"])
	require.Equal(t, "modUser", remModTrig.Args["removedBy"])

	// 8. toggle_requests -> crowddj_requests_toggled
	_ = h.runAction("toggle_requests", nil)
	togTrig := h.waitTrigger(TriggerRequestsToggled)
	require.Equal(t, "false", togTrig.Args["acceptingRequests"])
	require.Equal(t, "closed", togTrig.Args["statusText"])

	// 9. Playback failure -> crowddj_track_failed
	res.failOpenStream.Store(true)
	p.handleTrackFailure(p.playGen.Load(), &media.Track{
		ID:             "vid-fail",
		Title:          "Broken Song",
		Artist:         "Broken Artist",
		OriginPlatform: "twitch",
		Requester:      "viewer1",
	}, context.Background(), errors.New("audio stream unavailable"))
	failTrig := h.waitTrigger(TriggerTrackFailed)
	require.Equal(t, "Broken Song", failTrig.Args["title"])
	require.NotEmpty(t, failTrig.Args["reason"])
}
