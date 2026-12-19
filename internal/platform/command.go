package platform

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
)

// CommandAction represents an action triggered by a chat command.
type CommandAction string

const (
	ActionNone             CommandAction = "none"
	ActionPlay             CommandAction = "play"
	ActionPause            CommandAction = "pause"
	ActionResume           CommandAction = "resume"
	ActionSkip             CommandAction = "skip"
	ActionClear            CommandAction = "clear"
	ActionAdd              CommandAction = "add"
	ActionVolume           CommandAction = "volume"
	ActionStopAfterCurrent CommandAction = "stop_after_current"
)

// CommandResult represents the outcome of evaluating a stream chat message.
type CommandResult struct {
	Handled          bool
	Command          string
	Action           CommandAction
	Reply            string
	Track            *media.Track
	VolumeTarget     float32
	StopAfterCurrent *bool
	Status           string
	Outcome          string
	Position         int
	NeedsApproval    bool
	Rejected         bool
	Reason           string
	Query            string
	Votes            int
	VotesNeeded      int
	VotePassed       bool
	Removed          bool
	ClearedCount     int
	WaitMinutes      int
}

// CommandProcessor evaluates inbound chat messages against MediaRequest commands.
type CommandProcessor struct {
	cfg      *config.Config
	queueMgr *queue.Manager
	voteSkip *queue.VoteSkip
	resolver media.Resolver
}

// NewCommandProcessor creates a command processor.
func NewCommandProcessor(cfg *config.Config, qm *queue.Manager, vs *queue.VoteSkip, res media.Resolver) *CommandProcessor {
	return &CommandProcessor{
		cfg:      cfg,
		queueMgr: qm,
		voteSkip: vs,
		resolver: res,
	}
}

// RequestSong resolves, filters, and enqueues a song request directly from a plugin action or chat command.
func (p *CommandProcessor) RequestSong(ctx context.Context, username string, roles []string, query string, isPaid bool) CommandResult {
	return p.handleSongRequest(ctx, username, roles, strings.TrimSpace(query), isPaid)
}
// ProcessMessage checks if text is a MediaRequest command and executes it.
func (p *CommandProcessor) ProcessMessage(ctx context.Context, username string, roles []string, text string, isChannelPointsRedemption bool) CommandResult {
	cleanText := strings.TrimSpace(text)
	if cleanText == "" {
		return CommandResult{Handled: false}
	}

	// 1. Channel Points Custom Reward Redemption
	if isChannelPointsRedemption {
		return p.handleSongRequest(ctx, username, roles, cleanText, true)
	}

	// 2. Normal chat command with prefix '!'
	if !strings.HasPrefix(cleanText, "!") {
		return CommandResult{Handled: false}
	}

	parts := strings.SplitN(cleanText, " ", 2)
	cmd := strings.ToLower(parts[0])
	args := ""
	if len(parts) > 1 {
		args = strings.TrimSpace(parts[1])
	}

	isMod := config.MeetsUserLevel(roles, config.UserLevelModerator)

	switch cmd {
	// --- Viewer Commands ---
	case "!songrequest", "!sr":
		return p.handleSongRequest(ctx, username, roles, args, false)

	case "!song", "!currentsong":
		curr := p.queueMgr.CurrentTrack()
		if curr == nil {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   "No song is currently playing.",
			}
		}
		var credit string
		if curr.IsBackup {
			if curr.DiscoveredBy != "" {
				credit = "Discovered by: @" + strings.TrimPrefix(curr.DiscoveredBy, "@")
			} else {
				credit = "Backup Playlist"
			}
		} else {
			requester := curr.Requester
			if requester == "" {
				requester = "Backup Playlist"
			}
			credit = "Requested by: @" + strings.TrimPrefix(requester, "@")
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Reply:   fmt.Sprintf("Now playing: %q by %s (%s) [%s]", curr.Title, curr.Artist, credit, curr.DurationString()),
			Track:   curr,
		}

	case "!next", "!nextsong":
		next := p.queueMgr.NextUpTrack()
		if next == nil {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   "The queue is empty.",
			}
		}
		var credit string
		if next.IsBackup {
			if next.DiscoveredBy != "" {
				credit = "Discovered by: @" + strings.TrimPrefix(next.DiscoveredBy, "@")
			} else {
				credit = "Backup Playlist"
			}
		} else {
			credit = "Requested by: @" + strings.TrimPrefix(next.Requester, "@")
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Reply:   fmt.Sprintf("Next song: %q by %s (%s) [%s]", next.Title, next.Artist, credit, next.DurationString()),
			Track:   next,
		}

	case "!when":
		pos, wait, track, found := p.queueMgr.GetEstimatedWaitTime(username)
		if !found {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   fmt.Sprintf("@%s You do not have any songs waiting in the queue.", username),
			}
		}
		mins := int(wait.Minutes())
		return CommandResult{
			Handled:     true,
			Command:     cmd,
			Reply:       fmt.Sprintf("@%s Your song %q is #%d in queue (~%d minutes).", username, track.Title, pos, mins),
			Track:       track,
			Position:    pos,
			WaitMinutes: mins,
		}

	case "!wrongsong":
		removed, err := p.queueMgr.RemoveUserLastRequest(username)
		if err != nil {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   fmt.Sprintf("@%s You don't have any songs in the queue to remove.", username),
			}
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Reply:   fmt.Sprintf("@%s Removed your last requested song: %q.", username, removed.Title),
			Track:   removed,
			Removed: true,
		}

	case "!voteskip", "!skipsong":
		if !p.cfg.EnableSkipVoting {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   "Skip voting is currently disabled.",
			}
		}
		curr := p.queueMgr.CurrentTrack()
		if curr == nil {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   "No song is currently playing.",
			}
		}
		votes, needed, triggered := p.voteSkip.CastVote(curr.ID, username, p.cfg.VotesRequired)
		if triggered {
			return CommandResult{
				Handled:     true,
				Command:     cmd,
				Action:      ActionSkip,
				Reply:       fmt.Sprintf("Vote skip passed (%d/%d votes)! Skipping %q.", votes, needed, curr.Title),
				Track:       curr,
				Votes:       votes,
				VotesNeeded: needed,
				VotePassed:  true,
			}
		}
		return CommandResult{
			Handled:     true,
			Command:     cmd,
			Reply:       fmt.Sprintf("@%s voted to skip the current song (%d/%d votes required).", username, votes, needed),
			Track:       curr,
			Votes:       votes,
			VotesNeeded: needed,
		}

	case "!volume":
		if args != "" && isMod {
			val, err := strconv.Atoi(args)
			if err == nil && val >= 0 && val <= 100 {
				volTarget := float32(val) / 100.0
				p.cfg.Volume = volTarget
				return CommandResult{
					Handled:      true,
					Command:      cmd,
					Action:       ActionVolume,
					VolumeTarget: volTarget,
					Reply:        fmt.Sprintf("Volume set to %d%%.", val),
				}
			}
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Reply:   fmt.Sprintf("Current media volume is %d%%.", int(p.cfg.Volume*100)),
		}

	// --- Moderator Commands ---
	case "!skip":
		if !isMod {
			return CommandResult{Handled: false}
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Action:  ActionSkip,
			Reply:   "Song skipped by moderator.",
			Track:   p.queueMgr.CurrentTrack(),
		}

	case "!pause":
		if !isMod {
			return CommandResult{Handled: false}
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Action:  ActionPause,
			Reply:   "Playback paused by moderator.",
		}

	case "!play", "!resume":
		if !isMod {
			return CommandResult{Handled: false}
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Action:  ActionResume,
			Reply:   "Playback resumed.",
		}

	case "!stopafter":
		if !isMod {
			return CommandResult{Handled: false}
		}
		var target *bool
		reply := "Toggled stop after current song."
		switch strings.ToLower(strings.TrimSpace(args)) {
		case "on", "true", "1", "enable":
			v := true
			target = &v
			reply = "Playback will stop after the current song ends."
		case "off", "false", "0", "disable", "cancel":
			v := false
			target = &v
			reply = "Canceled stop after current song."
		}
		return CommandResult{
			Handled:          true,
			Command:          cmd,
			Action:           ActionStopAfterCurrent,
			StopAfterCurrent: target,
			Reply:            reply,
		}

	case "!srclear":
		if !isMod {
			return CommandResult{Handled: false}
		}
		cleared := p.queueMgr.ClearRequests()
		return CommandResult{
			Handled:      true,
			Command:      cmd,
			Action:       ActionClear,
			Reply:        fmt.Sprintf("Cleared %d songs from the media request queue.", cleared),
			ClearedCount: cleared,
		}

	case "!songqueue", "!queue":
		snap := p.queueMgr.Snapshot()
		if len(snap.RequestQueue) == 0 {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   "Request queue is currently empty.",
			}
		}
		var songList []string
		for i, t := range snap.RequestQueue {
			if i >= 3 {
				songList = append(songList, fmt.Sprintf("...and %d more", len(snap.RequestQueue)-3))
				break
			}
			songList = append(songList, fmt.Sprintf("#%d %q (@%s)", i+1, t.Title, t.Requester))
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Reply:   fmt.Sprintf("Queue (%d songs): %s", len(snap.RequestQueue), strings.Join(songList, ", ")),
		}

	case "!removesong":
		if !isMod || args == "" {
			return CommandResult{Handled: false}
		}
		// Can remove by position (#1), user (@name), or ID
		removed := p.removeSpecificSong(args)
		if removed != nil {
			return CommandResult{
				Handled: true,
				Command: cmd,
				Reply:   fmt.Sprintf("Removed %q from the queue.", removed.Title),
				Track:   removed,
				Removed: true,
			}
		}
		return CommandResult{
			Handled: true,
			Command: cmd,
			Reply:   fmt.Sprintf("Could not find matching song in queue for %q.", args),
		}
	}

	return CommandResult{Handled: false}
}

func (p *CommandProcessor) handleSongRequest(ctx context.Context, username string, roles []string, query string, isPaid bool) CommandResult {
	if query == "" {
		return CommandResult{
			Handled:  true,
			Command:  "!sr",
			Reply:    fmt.Sprintf("@%s Usage: !sr <song title, artist, or YouTube URL>", username),
			Status:   "rejected",
			Outcome:  "missing_query",
			Rejected: true,
			Reason:   "missing song query",
		}
	}

	// 1. Resolve metadata via zero-auth resolver
	resolveCtx := media.WithLimitToMusic(ctx, p.cfg.LimitToMusic)
	track, err := p.resolver.Resolve(resolveCtx, query)
	if err != nil {
		return CommandResult{
			Handled:  true,
			Command:  "!sr",
			Reply:    fmt.Sprintf("@%s Sorry, could not find or resolve that song (%v).", username, err),
			Status:   "not_found",
			Outcome:  "not_found",
			Rejected: true,
			Reason:   err.Error(),
			Query:    query,
		}
	}

	track.Requester = username
	if len(roles) > 0 {
		track.RequesterRole = roles[0]
	}
	track.Paid = isPaid
	track.RequestQuery = query

	// 2. Evaluate filters
	eval := media.EvaluateTrack(track, p.cfg)
	if !eval.Allowed {
		return CommandResult{
			Handled:  true,
			Command:  "!sr",
			Reply:    fmt.Sprintf("@%s Song rejected: %s", username, eval.Reason),
			Track:    track,
			Status:   "rejected",
			Outcome:  "filtered",
			Rejected: true,
			Reason:   eval.Reason,
			Query:    query,
		}
	}

	// 3. Add to queue
	pos, needsApproval, err := p.queueMgr.AddRequest(track, roles)
	if err != nil {
		return CommandResult{
			Handled:  true,
			Command:  "!sr",
			Reply:    fmt.Sprintf("@%s Request failed: %v", username, err),
			Track:    track,
			Status:   "rejected",
			Outcome:  queueErrorOutcome(err),
			Rejected: true,
			Reason:   err.Error(),
			Query:    query,
		}
	}

	if needsApproval {
		return CommandResult{
			Handled:       true,
			Command:       "!sr",
			Reply:         fmt.Sprintf("@%s %q (%s) has been submitted for streamer approval.", username, track.Title, track.DurationString()),
			Track:         track,
			Status:        "pending",
			Outcome:       "pending_approval",
			Position:      pos,
			NeedsApproval: true,
			Query:         query,
		}
	}

	action := ActionAdd
	curr := p.queueMgr.CurrentTrack()
	if (curr == nil || curr.IsBackup) && p.cfg.RequestsCutIn {
		action = ActionPlay
	}

	return CommandResult{
		Handled:  true,
		Command:  "!sr",
		Action:   action,
		Reply:    fmt.Sprintf("@%s %q by %s [%s] was added to the queue at position #%d.", username, track.Title, track.Artist, track.DurationString(), pos),
		Track:    track,
		Status:   "queued",
		Outcome:  "queued",
		Position: pos,
		Query:    query,
	}
}

func queueErrorOutcome(err error) string {
	switch {
	case errors.Is(err, queue.ErrRequestsDisabled):
		return "requests_closed"
	case errors.Is(err, queue.ErrUserLevelTooLow):
		return "level_too_low"
	case errors.Is(err, queue.ErrQueueFull):
		return "queue_full"
	case errors.Is(err, queue.ErrUserLimitReached):
		return "user_limit"
	default:
		return "error"
	}
}

func (p *CommandProcessor) removeSpecificSong(target string) *media.Track {
	snap := p.queueMgr.Snapshot()
	clean := strings.ToLower(strings.TrimSpace(target))

	// By index number #1, #2, etc.
	clean = strings.TrimPrefix(clean, "#")
	if idx, err := strconv.Atoi(clean); err == nil && idx > 0 && idx <= len(snap.RequestQueue) {
		t := snap.RequestQueue[idx-1]
		if rem, err := p.queueMgr.RemoveRequest(t.ID); err == nil {
			return rem
		}
	}

	// By user login
	userClean := strings.TrimPrefix(clean, "@")
	if rem, err := p.queueMgr.RemoveUserLastRequest(userClean); err == nil {
		return rem
	}

	// By video ID
	for _, t := range snap.RequestQueue {
		if strings.EqualFold(t.ID, clean) {
			if rem, err := p.queueMgr.RemoveRequest(t.ID); err == nil {
				return rem
			}
		}
	}

	return nil
}
