package queue

import (
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
)

func TestQueueManagerLimitsAndAdd(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.QueueLimit = 3
	cfg.MaxFreeRequestsPerUser = 2
	cfg.AcceptingRequests = true

	mgr := NewManager(cfg)

	t1 := &media.Track{ID: "1", Title: "Song 1", Requester: "userA", Duration: 3 * time.Minute}
	t2 := &media.Track{ID: "2", Title: "Song 2", Requester: "userA", Duration: 3 * time.Minute}
	t3 := &media.Track{ID: "3", Title: "Song 3", Requester: "userA", Duration: 3 * time.Minute}

	pos, needsApp, err := mgr.AddRequest(t1, []string{})
	if err != nil || pos != 1 || needsApp {
		t.Fatalf("unexpected t1 add: pos=%d, app=%v, err=%v", pos, needsApp, err)
	}

	pos, _, err = mgr.AddRequest(t2, []string{})
	if err != nil || pos != 2 {
		t.Fatalf("unexpected t2 add: pos=%d, err=%v", pos, err)
	}

	// 3rd request from userA exceeds user limit
	_, _, err = mgr.AddRequest(t3, []string{})
	if err != ErrUserLimitReached {
		t.Fatalf("expected ErrUserLimitReached, got %v", err)
	}

	// userB should be able to add
	t4 := &media.Track{ID: "4", Title: "Song 4", Requester: "userB", Duration: 3 * time.Minute}
	pos, _, err = mgr.AddRequest(t4, []string{})
	if err != nil || pos != 3 {
		t.Fatalf("unexpected t4 add: pos=%d, err=%v", pos, err)
	}

	// 4th overall request exceeds queue limit
	t5 := &media.Track{ID: "5", Title: "Song 5", Requester: "userC", Duration: 3 * time.Minute}
	_, _, err = mgr.AddRequest(t5, []string{})
	if err != ErrQueueFull {
		t.Fatalf("expected ErrQueueFull, got %v", err)
	}
}

func TestQueueApprovalFlow(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.ApproveRequestsFirst = true

	mgr := NewManager(cfg)
	t1 := &media.Track{ID: "app1", Title: "Song Need Approval", Requester: "userA"}

	pos, needsApp, err := mgr.AddRequest(t1, []string{})
	if err != nil || !needsApp || pos != 1 {
		t.Fatalf("expected queued into approval, pos=%d, needsApp=%v, err=%v", pos, needsApp, err)
	}

	snap := mgr.Snapshot()
	if len(snap.ApprovalQueue) != 1 || len(snap.RequestQueue) != 0 {
		t.Fatalf("expected 1 in approval, 0 in requests")
	}

	approved, err := mgr.Approve("app1")
	if err != nil || approved.ID != "app1" {
		t.Fatalf("expected successful approval")
	}

	snap = mgr.Snapshot()
	if len(snap.ApprovalQueue) != 0 || len(snap.RequestQueue) != 1 {
		t.Fatalf("expected 0 in approval, 1 in requests")
	}
}

func TestWrongSongAndBump(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := NewManager(cfg)

	t1 := &media.Track{ID: "1", Title: "Song 1", Requester: "userA", Duration: 2 * time.Minute}
	t2 := &media.Track{ID: "2", Title: "Song 2", Requester: "userB", Duration: 3 * time.Minute}
	t3 := &media.Track{ID: "3", Title: "Song 3", Requester: "userA", Duration: 4 * time.Minute}

	_, _, _ = mgr.AddRequest(t1, nil)
	_, _, _ = mgr.AddRequest(t2, nil)
	_, _, _ = mgr.AddRequest(t3, nil)

	// !wrongsong by userA should remove t3 (most recent by userA)
	removed, err := mgr.RemoveUserLastRequest("userA")
	if err != nil || removed.ID != "t3" && removed.ID != "3" {
		t.Fatalf("expected removed track 3, got %v, err=%v", removed, err)
	}

	// Bump t2 to top
	if err := mgr.BumpToTop("2"); err != nil {
		t.Fatalf("failed to bump t2: %v", err)
	}
	snap := mgr.Snapshot()
	if snap.RequestQueue[0].ID != "2" {
		t.Errorf("expected t2 to be at position 0 after bump")
	}
}

func TestVoteSkip(t *testing.T) {
	vs := NewVoteSkip()
	trackID := "test1"

	votes, needed, triggered := vs.CastVote(trackID, "user1", 3)
	if votes != 1 || needed != 3 || triggered {
		t.Errorf("unexpected 1st vote state: votes=%d, triggered=%v", votes, triggered)
	}

	// Duplicate vote from user1 should not increment
	votes, _, triggered = vs.CastVote(trackID, "user1", 3)
	if votes != 1 || triggered {
		t.Errorf("duplicate vote should not count: votes=%d", votes)
	}

	_, _, _ = vs.CastVote(trackID, "user2", 3)
	votes, _, triggered = vs.CastVote(trackID, "user3", 3)
	if votes != 3 || !triggered {
		t.Errorf("expected 3 votes to trigger skip, got votes=%d, triggered=%v", votes, triggered)
	}
}

func TestBackupPlaylistAndCutIn(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.RequestsCutIn = true
	mgr := NewManager(cfg)

	b1 := &media.Track{ID: "b1", Title: "Backup 1", IsBackup: true}
	b2 := &media.Track{ID: "b2", Title: "Backup 2", IsBackup: true}
	mgr.SetBackupPlaylist([]*media.Track{b1, b2}, false)

	// First next track should be b1
	next, interrupt := mgr.NextTrack()
	if next == nil || next.ID != "b1" || interrupt {
		t.Fatalf("expected b1 from backup, got %v, interrupt=%v", next, interrupt)
	}
	mgr.SetCurrentTrack(next)

	// Now a viewer requests a track
	req := &media.Track{ID: "r1", Title: "Request 1", Requester: "fan"}
	_, _, _ = mgr.AddRequest(req, nil)

	// Next track should be r1, and interruptBackup should be true!
	next, interrupt = mgr.NextTrack()
	if next == nil || next.ID != "r1" || !interrupt {
		t.Fatalf("expected request r1 with interrupt=true, got %v, interrupt=%v", next, interrupt)
	}
}
