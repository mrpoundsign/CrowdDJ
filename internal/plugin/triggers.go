package plugin

import (
	"maps"
	"strings"

	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
	"github.com/mrpoundsign/TownCrier/pkg/pluginv1"
)

// TownCrier Bot Automation custom trigger IDs emitted by CrowdDJ.
const (
	TriggerStopAfterCurrentTriggered = "crowddj_stop_after_current_triggered"
	TriggerStopAfterCurrentChanged   = "crowddj_stop_after_current_changed"
	TriggerTrackStarted              = "crowddj_track_started"
	TriggerTrackEnded                = "crowddj_track_ended"
	TriggerPlaybackStopped           = "crowddj_playback_stopped"

	TriggerSongRequest     = "crowddj_song_request"
	TriggerSongRequested   = "crowddj_song_requested"
	TriggerRequestPending  = "crowddj_request_pending"
	TriggerRequestRejected = "crowddj_request_rejected"
	TriggerRequestApproved = "crowddj_request_approved"
	TriggerRequestDenied   = "crowddj_request_denied"
	TriggerRequestRemoved  = "crowddj_request_removed"
	TriggerTrackSkipped    = "crowddj_track_skipped"
	TriggerTrackFailed     = "crowddj_track_failed"
	TriggerVoteSkip        = "crowddj_vote_skip"
	TriggerRequestsToggled = "crowddj_requests_toggled"
)

func argDesc(key, desc, sample string) *pluginv1.TriggerArgDescriptor {
	return &pluginv1.TriggerArgDescriptor{
		Key:         key,
		Description: desc,
		Sample:      sample,
	}
}

func commonOriginArgDescs() []*pluginv1.TriggerArgDescriptor {
	return []*pluginv1.TriggerArgDescriptor{
		argDesc("platform", "Originating chat platform (twitch, youtube, kick, tiktok)", "twitch"),
		argDesc("channel", "Originating channel name or ID", "mrpoundsign"),
		argDesc("user", "Originating username", "viewer1"),
		argDesc("displayName", "Originating user display name", "Viewer1"),
		argDesc("userId", "Originating platform user ID", "123456"),
		argDesc("messageId", "Originating chat message ID for reply threading", "msg-1"),
	}
}

func commonTrackArgDescs() []*pluginv1.TriggerArgDescriptor {
	return []*pluginv1.TriggerArgDescriptor{
		argDesc("trackId", "YouTube video ID", "dQw4w9WgXcQ"),
		argDesc("title", "Resolved track title", "Never Gonna Give You Up"),
		argDesc("artist", "Resolved track artist or channel", "Rick Astley"),
		argDesc("duration", "Formatted track duration (MM:SS)", "03:33"),
		argDesc("durationSec", "Track duration in seconds", "213"),
		argDesc("url", "Track webpage URL", "https://youtube.com/watch?v=dQw4w9WgXcQ"),
		argDesc("thumbnailUrl", "Track thumbnail URL", "https://i.ytimg.com/vi/dQw4w9WgXcQ/hqdefault.jpg"),
		argDesc("requester", "Requester username or Backup Playlist", "viewer1"),
		argDesc("isBackup", "Whether the track came from the backup playlist (true/false)", "false"),
		argDesc("queueLength", "Total songs currently in the request queue", "3"),
	}
}

func redemptionArgDescs() []*pluginv1.TriggerArgDescriptor {
	return []*pluginv1.TriggerArgDescriptor{
		argDesc("rewardId", "Channel Point reward ID (if redeemed)", "reward-song"),
		argDesc("rewardTitle", "Channel Point reward title (if redeemed)", "Song Request"),
		argDesc("redemptionId", "Channel Point redemption ID for Fulfill/Refund actions", "redemp-1"),
	}
}

func concatArgDescs(groups ...[]*pluginv1.TriggerArgDescriptor) []*pluginv1.TriggerArgDescriptor {
	var total int
	for _, g := range groups {
		total += len(g)
	}
	out := make([]*pluginv1.TriggerArgDescriptor, 0, total)
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

func manifestTriggers() []*pluginv1.TriggerDescriptor {
	return []*pluginv1.TriggerDescriptor{
		{
			Id:          TriggerSongRequest,
			Name:        "Song Request",
			Category:    "CrowdDJ",
			Description: "Fires for every song request attempt (queued, pending approval, not_found, or rejected) so one action can reply with what happened.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				redemptionArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("status", "Request outcome status (queued, pending, not_found, rejected)", "queued"),
					argDesc("outcome", "Detailed outcome (queued, pending_approval, not_found, filtered, queue_full, user_limit, requests_closed, level_too_low, missing_query, error)", "queued"),
					argDesc("success", "Whether the request was accepted/queued (true/false)", "true"),
					argDesc("reason", "Rejection or failure reason when success is false", ""),
					argDesc("queuePosition", "1-based position in the request queue when queued", "1"),
					argDesc("approvalPosition", "1-based position in the approval queue when pending", "1"),
					argDesc("source", "Request origin (chat, redemption, ui, action)", "chat"),
					argDesc("paid", "Whether the request came from a paid redemption or streamer UI (true/false)", "false"),
					argDesc("query", "Original song search query or URL", "never gonna give you up"),
					argDesc("reply", "CrowdDJ formatted confirmation or error message", `@viewer1 "Never Gonna Give You Up" by Rick Astley [03:33] was added to the queue at position #1.`),
				},
			),
		},
		{
			Id:          TriggerSongRequested,
			Name:        "Song Added to Queue",
			Category:    "CrowdDJ",
			Description: "Fires when a song is resolved and added to the active request queue.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				redemptionArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("queuePosition", "1-based position in the request queue", "1"),
					argDesc("source", "Request origin (chat, redemption, ui, action)", "chat"),
					argDesc("paid", "Whether the request came from a paid redemption or streamer UI (true/false)", "false"),
					argDesc("query", "Original song search query or URL", "never gonna give you up"),
					argDesc("reply", "CrowdDJ formatted confirmation message", `@viewer1 "Never Gonna Give You Up" by Rick Astley [03:33] was added to the queue at position #1.`),
				},
			),
		},
		{
			Id:          TriggerRequestPending,
			Name:        "Song Request Pending Approval",
			Category:    "CrowdDJ",
			Description: "Fires when a song request enters CrowdDJ's streamer approval queue.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				redemptionArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("approvalPosition", "1-based position in the approval queue", "1"),
					argDesc("query", "Original song search query or URL", "never gonna give you up"),
					argDesc("reply", "CrowdDJ formatted pending-approval message", `@viewer1 "Never Gonna Give You Up" (03:33) has been submitted for streamer approval.`),
				},
			),
		},
		{
			Id:          TriggerRequestRejected,
			Name:        "Song Request Rejected / Not Found",
			Category:    "CrowdDJ",
			Description: "Fires when a song request is not found, hits filters/limits, or arrives while requests are closed.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				redemptionArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("status", "Failure category (not_found or rejected)", "not_found"),
					argDesc("outcome", "Detailed failure reason code (not_found, filtered, queue_full, user_limit, requests_closed, level_too_low, missing_query, error)", "not_found"),
					argDesc("reason", "Rejection or failure reason", "no matching track"),
					argDesc("query", "Original song search query or URL", "rickroll"),
					argDesc("reply", "CrowdDJ formatted error or rejection message", "@viewer1 Sorry, could not find or resolve that song (no matching track)."),
				},
			),
		},
		{
			Id:          TriggerRequestApproved,
			Name:        "Song Request Approved",
			Category:    "CrowdDJ",
			Description: "Fires when the streamer approves a pending song request in CrowdDJ.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				redemptionArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("queuePosition", "1-based position in the request queue", "1"),
				},
			),
		},
		{
			Id:          TriggerRequestDenied,
			Name:        "Song Request Denied",
			Category:    "CrowdDJ",
			Description: "Fires when the streamer denies a pending song request in CrowdDJ.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				redemptionArgDescs(),
			),
		},
		{
			Id:          TriggerRequestRemoved,
			Name:        "Song Removed from Queue",
			Category:    "CrowdDJ",
			Description: "Fires when a queued request is removed via remove_user_song, remove_song, or CrowdDJ UI delete.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("removedBy", "Username or actor who removed the song", "viewer1"),
					argDesc("reason", "Removal reason (wrongsong, moderator, streamer)", "wrongsong"),
					argDesc("reply", "CrowdDJ formatted removal message", `@viewer1 Removed your last requested song: "Never Gonna Give You Up".`),
				},
			),
		},
		{
			Id:          TriggerTrackStarted,
			Name:        "Track Started",
			Category:    "CrowdDJ",
			Description: "Fires when CrowdDJ begins playing a song.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("discoveredBy", "Backup track discoverer username if known", "viewer1"),
					argDesc("credit", "Formatted requester or discovery credit", "Requested by @viewer1"),
				},
			),
		},
		{
			Id:          TriggerTrackEnded,
			Name:        "Track Ended",
			Category:    "CrowdDJ",
			Description: "Fires when a song finishes naturally (stoppedAfterCurrent indicates whether playback stopped afterward).",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("stoppedAfterCurrent", "Whether Stop After Current Song halted playback afterward (true/false)", "false"),
				},
			),
		},
		{
			Id:          TriggerTrackSkipped,
			Name:        "Track Skipped",
			Category:    "CrowdDJ",
			Description: "Fires when the current playing track is skipped via skip, vote_skip, or CrowdDJ UI.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("reason", "Skip reason (moderator, vote_skip, streamer, action)", "action"),
					argDesc("skippedBy", "Username or actor that triggered the skip", "modUser"),
					argDesc("reply", "CrowdDJ formatted skip message if available", "Song skipped."),
				},
			),
		},
		{
			Id:          TriggerTrackFailed,
			Name:        "Track Playback Failed",
			Category:    "CrowdDJ",
			Description: "Fires when a track fails audio playback and is marked unplayable.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("reason", "Formatted playback failure reason", "Audio stream unavailable"),
				},
			),
		},
		{
			Id:          TriggerPlaybackStopped,
			Name:        "Playback Stopped",
			Category:    "CrowdDJ",
			Description: "Fires when CrowdDJ playback stops (manual, stop_after_current, queue_empty, autoplay_off, or error).",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("reason", "Stop reason (manual, stop_after_current, queue_empty, autoplay_off, error)", "manual"),
				},
			),
		},
		{
			Id:          TriggerStopAfterCurrentChanged,
			Name:        "Stop After Current Changed",
			Category:    "CrowdDJ",
			Description: "Fires whenever Stop After Current Song is armed or disarmed (enabled).",
			Args: concatArgDescs(
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("enabled", "Whether Stop After Current Song is now armed (true/false)", "true"),
				},
			),
		},
		{
			Id:          TriggerStopAfterCurrentTriggered,
			Name:        "Stopped After Current Song",
			Category:    "CrowdDJ",
			Description: "Fires when CrowdDJ finishes (or stops) the current song and halts playback because Stop After Current Song was armed.",
			Args: concatArgDescs(
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("reason", "Stop reason", "stop_after_current"),
				},
			),
		},
		{
			Id:          TriggerVoteSkip,
			Name:        "Vote Skip Cast",
			Category:    "CrowdDJ",
			Description: "Fires when a viewer casts a vote_skip vote against the active track.",
			Args: concatArgDescs(
				commonOriginArgDescs(),
				commonTrackArgDescs(),
				[]*pluginv1.TriggerArgDescriptor{
					argDesc("votes", "Current skip vote count", "1"),
					argDesc("votesNeeded", "Total votes required to skip", "3"),
					argDesc("passed", "Whether the vote threshold was reached (true/false)", "false"),
					argDesc("reply", "CrowdDJ formatted vote-skip status message", "@viewer1 voted to skip the current song (1/3 votes required)."),
				},
			),
		},
		{
			Id:          TriggerRequestsToggled,
			Name:        "Song Requests Opened / Closed",
			Category:    "CrowdDJ",
			Description: "Fires when accepting song requests is toggled on or off.",
			Args: []*pluginv1.TriggerArgDescriptor{
				argDesc("acceptingRequests", "Whether CrowdDJ is now accepting requests (true/false)", "true"),
				argDesc("statusText", "Human-readable status (open or closed)", "open"),
			},
		},
	}
}

func attachStreamOrigin(track *media.Track, ev *pluginv1.StreamEvent, query string) {
	if track == nil {
		return
	}
	if q := strings.TrimSpace(query); q != "" && track.RequestQuery == "" {
		track.RequestQuery = q
	}
	if ev == nil {
		return
	}
	track.OriginPlatform = strings.TrimSpace(ev.GetPlatform())
	track.OriginChannel = strings.TrimSpace(ev.GetChannel())
	track.OriginUserID = strings.TrimSpace(ev.GetUserId())
	disp := strings.TrimSpace(ev.GetDisplayName())
	if disp == "" {
		disp = strings.TrimSpace(ev.GetUserName())
	}
	track.OriginDisplayName = disp
	track.OriginMessageID = strings.TrimSpace(ev.GetId())
	track.OriginRewardID = strings.TrimSpace(ev.GetRewardId())
	track.OriginRewardTitle = strings.TrimSpace(ev.GetRewardTitle())
	if strings.EqualFold(strings.TrimSpace(ev.GetKind()), "redemption") {
		track.OriginRedemptionID = strings.TrimSpace(ev.GetId())
	}
}

func populateTrackArgs(args map[string]any, track *media.Track) {
	if args == nil || track == nil {
		return
	}
	requester := strings.TrimPrefix(strings.TrimSpace(track.Requester), "@")
	if requester == "" || track.IsBackup {
		requester = "Backup Playlist"
	}
	args["trackId"] = track.ID
	args["title"] = track.Title
	args["artist"] = track.Artist
	args["duration"] = track.DurationString()
	args["durationSec"] = int64(track.Duration.Seconds())
	if track.WebpageURL != "" {
		args["url"] = track.WebpageURL
	}
	if track.ThumbnailURL != "" {
		args["thumbnailUrl"] = track.ThumbnailURL
	}
	args["requester"] = requester
	if d := strings.TrimPrefix(strings.TrimSpace(track.DiscoveredBy), "@"); d != "" {
		args["discoveredBy"] = d
	}
	if credit := formatTrackCredit(track); credit != "" {
		args["credit"] = credit
	}
	args["isBackup"] = track.IsBackup
	args["paid"] = track.Paid
}

func streamEventFromActionArgs(args *pluginv1.ActionArgs) (ev *pluginv1.StreamEvent, user string, roles []string) {
	user = strings.TrimSpace(pluginsdk.GetArgString(args, "user", ""))
	if user == "" {
		user = strings.TrimSpace(pluginsdk.GetArgString(args, "userName", ""))
	}
	disp := strings.TrimSpace(pluginsdk.GetArgString(args, "displayName", ""))
	if user == "" {
		user = disp
	}
	if disp == "" {
		disp = user
	}

	msgID := strings.TrimSpace(pluginsdk.GetArgString(args, "messageId", ""))
	if msgID == "" {
		msgID = strings.TrimSpace(pluginsdk.GetArgString(args, "msgId", ""))
	}
	redempID := strings.TrimSpace(pluginsdk.GetArgString(args, "redemptionId", ""))
	kind := strings.ToLower(strings.TrimSpace(pluginsdk.GetArgString(args, "kind", "")))
	if kind == "" && redempID != "" {
		kind = "redemption"
	}
	if msgID == "" && redempID != "" {
		msgID = redempID
	}

	rawRoles := strings.TrimSpace(pluginsdk.GetArgString(args, "roles", ""))
	if rawRoles != "" {
		for r := range strings.SplitSeq(rawRoles, ",") {
			if clean := strings.TrimSpace(r); clean != "" {
				roles = append(roles, clean)
			}
		}
	}
	if len(roles) == 0 {
		if parseBoolTrue(args, "isBroadcaster") {
			roles = append(roles, "broadcaster")
		}
		if parseBoolTrue(args, "isModerator") {
			roles = append(roles, "moderator")
		}
		if parseBoolTrue(args, "isVip") {
			roles = append(roles, "vip")
		}
		if parseBoolTrue(args, "isSubscriber") || parseBoolTrue(args, "isSubscribed") {
			roles = append(roles, "subscriber")
		}
	}

	ev = &pluginv1.StreamEvent{
		Id:          msgID,
		Platform:    strings.TrimSpace(pluginsdk.GetArgString(args, "platform", "")),
		Channel:     strings.TrimSpace(pluginsdk.GetArgString(args, "channel", "")),
		Kind:        kind,
		UserId:      strings.TrimSpace(pluginsdk.GetArgString(args, "userId", "")),
		UserName:    user,
		DisplayName: disp,
		Roles:       roles,
		RewardId:    strings.TrimSpace(pluginsdk.GetArgString(args, "rewardId", "")),
		RewardTitle: strings.TrimSpace(pluginsdk.GetArgString(args, "rewardTitle", "")),
	}
	return ev, user, roles
}

func parseBoolTrue(args *pluginv1.ActionArgs, key string) bool {
	b, ok := parseActionBool(args, key)
	return ok && b
}

func mergeActionArgs(base *pluginv1.ActionArgs, extra map[string]any) *pluginv1.ActionArgs {
	out := &pluginv1.ActionArgs{Args: make(map[string]*pluginv1.ActionValue, len(base.GetArgs())+len(extra))}
	maps.Copy(out.Args, base.GetArgs())
	if len(extra) > 0 {
		encoded := pluginsdk.ActionArgsFromMap(extra)
		maps.Copy(out.Args, encoded.GetArgs())
	}
	return out
}

func (p *CrowdDJPlugin) emitTrigger(triggerID string, track *media.Track, extra map[string]any) {
	p.emitTriggerWithEvent(triggerID, nil, track, extra)
}

func (p *CrowdDJPlugin) emitTriggerWithEvent(triggerID string, ev *pluginv1.StreamEvent, track *media.Track, extra map[string]any) {
	p.mu.RLock()
	h := p.host
	p.mu.RUnlock()
	if h == nil {
		return
	}

	args := map[string]any{
		"queueLength": p.queueMgr.Snapshot().TotalRequestCount,
	}

	var user, disp, userID, plat, ch, msgID, rewardID, rewardTitle, redemptionID, query string
	if ev != nil {
		user = strings.TrimSpace(ev.GetUserName())
		disp = strings.TrimSpace(ev.GetDisplayName())
		userID = strings.TrimSpace(ev.GetUserId())
		plat = strings.TrimSpace(ev.GetPlatform())
		ch = strings.TrimSpace(ev.GetChannel())
		msgID = strings.TrimSpace(ev.GetId())
		rewardID = strings.TrimSpace(ev.GetRewardId())
		rewardTitle = strings.TrimSpace(ev.GetRewardTitle())
		if strings.EqualFold(strings.TrimSpace(ev.GetKind()), "redemption") {
			redemptionID = msgID
		}
	}
	if track != nil {
		if user == "" && !track.IsBackup {
			user = strings.TrimPrefix(strings.TrimSpace(track.Requester), "@")
		}
		if disp == "" {
			disp = strings.TrimSpace(track.OriginDisplayName)
		}
		if userID == "" {
			userID = strings.TrimSpace(track.OriginUserID)
		}
		if plat == "" {
			plat = strings.TrimSpace(track.OriginPlatform)
		}
		if ch == "" {
			ch = strings.TrimSpace(track.OriginChannel)
		}
		if msgID == "" {
			msgID = strings.TrimSpace(track.OriginMessageID)
		}
		if rewardID == "" {
			rewardID = strings.TrimSpace(track.OriginRewardID)
		}
		if rewardTitle == "" {
			rewardTitle = strings.TrimSpace(track.OriginRewardTitle)
		}
		if redemptionID == "" {
			redemptionID = strings.TrimSpace(track.OriginRedemptionID)
		}
		query = strings.TrimSpace(track.RequestQuery)
		populateTrackArgs(args, track)
	}
	if disp == "" {
		disp = user
	}
	if user == "" {
		user = disp
	}
	setNonEmpty := func(k, v string) {
		if v != "" {
			args[k] = v
		}
	}
	setNonEmpty("user", user)
	setNonEmpty("userName", strings.ToLower(user))
	setNonEmpty("displayName", disp)
	setNonEmpty("userId", userID)
	setNonEmpty("platform", plat)
	setNonEmpty("channel", ch)
	setNonEmpty("messageId", msgID)
	setNonEmpty("msgId", msgID)
	setNonEmpty("rewardId", rewardID)
	setNonEmpty("rewardTitle", rewardTitle)
	setNonEmpty("redemptionId", redemptionID)
	setNonEmpty("query", query)

	maps.Copy(args, extra)
	if err := h.EmitTrigger(triggerID, pluginsdk.ActionArgsFromMap(args)); err != nil {
		h.Logf("CrowdDJ trigger %s emit failed: %v", triggerID, err)
	}
}

func (p *CrowdDJPlugin) emitRequestsToggledTrigger() {
	accepting := p.cfg != nil && p.cfg.AcceptingRequests
	statusText := "closed"
	if accepting {
		statusText = "open"
	}
	p.emitTriggerWithEvent(TriggerRequestsToggled, nil, nil, map[string]any{
		"acceptingRequests": accepting,
		"statusText":        statusText,
	})
}

func (p *CrowdDJPlugin) buildSongRequestExtra(source string, paid bool, res platform.CommandResult) map[string]any {
	extra := map[string]any{
		"source":      source,
		"paid":        paid,
		"status":      res.Status,
		"outcome":     res.Outcome,
		"success":     !res.Rejected,
		"queueLength": p.queueMgr.Snapshot().TotalRequestCount,
	}
	if res.Query != "" {
		extra["query"] = res.Query
	}
	if res.Reply != "" {
		extra["reply"] = res.Reply
	}
	switch {
	case res.Rejected:
		extra["reason"] = res.Reason
	case res.NeedsApproval:
		extra["approvalPosition"] = res.Position
	case res.Track != nil:
		extra["queuePosition"] = res.Position
	}
	return extra
}

func (p *CrowdDJPlugin) emitSongRequestTriggers(ev *pluginv1.StreamEvent, source string, paid bool, res platform.CommandResult) {
	extra := p.buildSongRequestExtra(source, paid, res)
	// Always emit the unified crowddj_song_request trigger so a single bot action
	// can respond to queued, pending, not_found, or rejected requests.
	p.emitTriggerWithEvent(TriggerSongRequest, ev, res.Track, extra)

	switch {
	case res.Rejected:
		p.emitTriggerWithEvent(TriggerRequestRejected, ev, res.Track, extra)
	case res.NeedsApproval:
		p.emitTriggerWithEvent(TriggerRequestPending, ev, res.Track, extra)
	case res.Track != nil:
		p.emitTriggerWithEvent(TriggerSongRequested, ev, res.Track, extra)
	}
}
