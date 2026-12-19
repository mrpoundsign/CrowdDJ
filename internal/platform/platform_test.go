package platform

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/queue"
)

func TestCommandProcessorCommands(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.EnableSkipVoting = true
	cfg.VotesRequired = 2

	qm := queue.NewManager(cfg)
	vs := queue.NewVoteSkip()
	res := media.NewMockResolver()
	proc := NewCommandProcessor(cfg, qm, vs, res)
	ctx := context.Background()

	// 1. !sr with valid song
	r := proc.ProcessMessage(ctx, "viewer1", []string{"subscriber"}, "!sr rick", false)
	if !r.Handled || r.Action != ActionAdd || !strings.Contains(r.Reply, "was added to the queue") {
		t.Fatalf("unexpected !sr result: handled=%v, reply=%s", r.Handled, r.Reply)
	}

	// 2. !song when nothing playing
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!song", false)
	if !r.Handled || !strings.Contains(r.Reply, "No song is currently playing") {
		t.Fatalf("unexpected !song result: %s", r.Reply)
	}

	// 3. !next
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!next", false)
	if !r.Handled || !strings.Contains(r.Reply, "Never Gonna Give You Up") {
		t.Fatalf("unexpected !next result: %s", r.Reply)
	}

	// 4. Advance queue and play track
	next, _ := qm.NextTrack()
	qm.SetCurrentTrack(next)

	// Now !song shows current track
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!song", false)
	if !r.Handled || !strings.Contains(r.Reply, "Now playing") {
		t.Fatalf("unexpected !song when playing: %s", r.Reply)
	}

	// 5. !voteskip
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!voteskip", false)
	if !r.Handled || !strings.Contains(r.Reply, "1/2 votes required") {
		t.Fatalf("unexpected !voteskip 1: %s", r.Reply)
	}

	r = proc.ProcessMessage(ctx, "viewer2", nil, "!voteskip", false)
	if !r.Handled || r.Action != ActionSkip || !strings.Contains(r.Reply, "Vote skip passed") {
		t.Fatalf("unexpected !voteskip 2: %s", r.Reply)
	}

	// 6. Moderator commands
	// Non-mod !skip should be ignored
	r = proc.ProcessMessage(ctx, "viewer1", []string{"everyone"}, "!skip", false)
	if r.Handled {
		t.Fatalf("expected non-mod !skip to be ignored")
	}

	// Mod !skip should be handled
	r = proc.ProcessMessage(ctx, "modUser", []string{"moderator"}, "!skip", false)
	if !r.Handled || r.Action != ActionSkip {
		t.Fatalf("expected mod !skip to trigger ActionSkip")
	}

	// Mod !volume 50
	r = proc.ProcessMessage(ctx, "modUser", []string{"moderator"}, "!volume 50", false)
	if !r.Handled || r.Action != ActionVolume || r.VolumeTarget != 0.5 {
		t.Fatalf("expected volume target 0.5, got %v", r.VolumeTarget)
	}

	// Non-mod !stopafter should be ignored
	r = proc.ProcessMessage(ctx, "viewer1", []string{"everyone"}, "!stopafter", false)
	if r.Handled {
		t.Fatalf("expected non-mod !stopafter to be ignored")
	}

	// Mod !stopafter toggle
	r = proc.ProcessMessage(ctx, "modUser", []string{"moderator"}, "!stopafter", false)
	if !r.Handled || r.Action != ActionStopAfterCurrent || r.StopAfterCurrent != nil {
		t.Fatalf("expected mod !stopafter toggle, got handled=%v action=%v target=%v", r.Handled, r.Action, r.StopAfterCurrent)
	}

	// Mod !stopafter on
	r = proc.ProcessMessage(ctx, "modUser", []string{"moderator"}, "!stopafter on", false)
	if !r.Handled || r.Action != ActionStopAfterCurrent || r.StopAfterCurrent == nil || !*r.StopAfterCurrent {
		t.Fatalf("expected mod !stopafter on to set true, got handled=%v action=%v target=%v", r.Handled, r.Action, r.StopAfterCurrent)
	}

	// Mod !stopafter off
	r = proc.ProcessMessage(ctx, "modUser", []string{"moderator"}, "!stopafter off", false)
	if !r.Handled || r.Action != ActionStopAfterCurrent || r.StopAfterCurrent == nil || *r.StopAfterCurrent {
		t.Fatalf("expected mod !stopafter off to set false, got handled=%v action=%v target=%v", r.Handled, r.Action, r.StopAfterCurrent)
	}
}

func TestSimulator(t *testing.T) {
	cfg := config.DefaultConfig()
	qm := queue.NewManager(cfg)
	vs := queue.NewVoteSkip()
	res := media.NewMockResolver()
	proc := NewCommandProcessor(cfg, qm, vs, res)

	var lastAction CommandResult
	sim := NewSimulator(proc, func(result CommandResult) {
		lastAction = result
	})

	resCmd := sim.Send("streamfan", "subscriber", "!sr bohemian")
	if !resCmd.Handled || resCmd.Track == nil || resCmd.Track.Title != "Bohemian Rhapsody" {
		t.Fatalf("unexpected simulator result: %+v", resCmd)
	}
	if lastAction.Track == nil || lastAction.Track.Title != "Bohemian Rhapsody" {
		t.Fatalf("action callback was not invoked")
	}
}

func TestCommandResultStructuredFields(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ApproveRequestsFirst = true
	cfg.EnableSkipVoting = true
	cfg.VotesRequired = 2
	cfg.MaxFreeDurationMinutes = 0
	cfg.MaxFreeDurationSeconds = 60

	qm := queue.NewManager(cfg)
	vs := queue.NewVoteSkip()
	res := media.NewMockResolver()
	proc := NewCommandProcessor(cfg, qm, vs, res)
	ctx := context.Background()

	// Empty query -> rejected / missing_query
	r := proc.ProcessMessage(ctx, "viewer1", nil, "!sr", false)
	if !r.Handled || !r.Rejected || r.Status != "rejected" || r.Outcome != "missing_query" || r.Reason == "" {
		t.Fatalf("unexpected empty !sr result: %+v", r)
	}

	// Not found -> status=not_found, outcome=not_found
	res.Err = errors.New("no matching track")
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!sr unknown_xyz_missing", false)
	res.Err = nil
	if !r.Handled || !r.Rejected || r.Status != "not_found" || r.Outcome != "not_found" || r.Query != "unknown_xyz_missing" {
		t.Fatalf("unexpected not_found result: %+v", r)
	}

	// Duration filter rejection -> status=rejected, outcome=filtered, keeps Track
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!sr bohemian", false)
	if !r.Handled || !r.Rejected || r.Status != "rejected" || r.Outcome != "filtered" || r.Track == nil || r.Reason == "" {
		t.Fatalf("unexpected filtered result: %+v", r)
	}

	// Requests closed -> status=rejected, outcome=requests_closed
	cfg.AcceptingRequests = false
	cfg.MaxFreeDurationMinutes = 10
	cfg.MaxFreeDurationSeconds = 0
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!sr rick", false)
	if !r.Handled || !r.Rejected || r.Status != "rejected" || r.Outcome != "requests_closed" {
		t.Fatalf("unexpected requests_closed result: %+v", r)
	}
	cfg.AcceptingRequests = true

	// Approval queue -> status=pending, outcome=pending_approval, NeedsApproval, Position=1
	r = proc.ProcessMessage(ctx, "viewer1", nil, "!sr rick", false)
	if !r.Handled || !r.NeedsApproval || r.Status != "pending" || r.Outcome != "pending_approval" || r.Position != 1 {
		t.Fatalf("unexpected pending result: %+v", r)
	}

	// Paid redemption bypasses approval -> status=queued, outcome=queued, Position=1
	r = proc.ProcessMessage(ctx, "viewer2", nil, "rick", true)
	if !r.Handled || r.NeedsApproval || r.Status != "queued" || r.Outcome != "queued" || r.Position != 1 || r.Action != ActionAdd || r.Track == nil {
		t.Fatalf("unexpected queued result: %+v", r)
	}

	// !wrongsong -> Removed
	r = proc.ProcessMessage(ctx, "viewer2", nil, "!wrongsong", false)
	if !r.Handled || !r.Removed || r.Track == nil {
		t.Fatalf("expected !wrongsong Removed=true, got %+v", r)
	}

	// Play track, vote skip twice -> Votes/VotesNeeded/VotePassed
	r = proc.ProcessMessage(ctx, "viewer2", nil, "!sr rick", true)
	if !r.Handled || r.Track == nil {
		t.Fatalf("expected second paid request, got %+v", r)
	}
	next, _ := qm.NextTrack()
	qm.SetCurrentTrack(next)

	r = proc.ProcessMessage(ctx, "viewer1", nil, "!voteskip", false)
	if !r.Handled || r.Votes != 1 || r.VotesNeeded != 2 || r.VotePassed || r.Track == nil {
		t.Fatalf("unexpected first voteskip stats: %+v", r)
	}
	r = proc.ProcessMessage(ctx, "viewer2", nil, "!voteskip", false)
	if !r.Handled || r.Votes != 2 || r.VotesNeeded != 2 || !r.VotePassed || r.Action != ActionSkip || r.Track == nil {
		t.Fatalf("unexpected passed voteskip stats: %+v", r)
	}
}
