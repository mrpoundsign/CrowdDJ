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

func TestSetBackupPlaylistBlacklist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.VideoBlacklist = []string{"blacklisted_1", "blacklisted_url"}
	mgr := NewManager(cfg)

	origTrack1 := &media.Track{ID: "good1", Title: "Good Track 1"}
	origTrack2 := &media.Track{ID: "blacklisted_1", Title: "Bad Track 1"}
	origTrack3 := &media.Track{ID: "good2", Title: "Bad Track URL", WebpageURL: "https://youtube.com/watch?v=blacklisted_url"}
	origTrack4 := &media.Track{ID: "good3", Title: "Good Track 2"}

	tracks := []*media.Track{
		nil,
		origTrack1,
		origTrack2,
		origTrack3,
		origTrack4,
	}

	mgr.SetBackupPlaylist(tracks, false)

	snap := mgr.Snapshot()
	if len(snap.BackupQueue) != 2 {
		t.Fatalf("expected 2 backup tracks after blacklist filtering, got %d", len(snap.BackupQueue))
	}
	if snap.BackupQueue[0].ID != "good1" || snap.BackupQueue[1].ID != "good3" {
		t.Errorf("unexpected backup queue items: %+v", snap.BackupQueue)
	}

	// Verify caller's tracks were not mutated
	if origTrack1.IsBackup {
		t.Errorf("expected original track not to have IsBackup set on caller slice")
	}

	// Verify non-repeat logic: if current track is backup and matches backup[0], backupIndex set to 1
	mgr.SetCurrentTrack(snap.BackupQueue[0])
	mgr.SetBackupPlaylist([]*media.Track{
		{ID: "good1", Title: "Good Track 1"},
		{ID: "good3", Title: "Good Track 2"},
	}, false)

	snap = mgr.Snapshot()
	if snap.BackupIndex != 1 {
		t.Errorf("expected backupIndex to be 1 to avoid repeating current song, got %d", snap.BackupIndex)
	}
}

func TestRemoveBackupTrackAndIndexAdjustment(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := NewManager(cfg)

	tracks := []*media.Track{
		{ID: "b0", Title: "Track 0"},
		{ID: "b1", Title: "Track 1"},
		{ID: "b2", Title: "Track 2"},
		{ID: "b3", Title: "Track 3"},
	}
	mgr.SetBackupPlaylist(tracks, false)

	// Advance twice so NextTrack has yielded b0 and b1, backupIndex is now 2 (pointing to b2)
	tr, _ := mgr.NextTrack()
	if tr.ID != "b0" {
		t.Fatalf("expected b0, got %s", tr.ID)
	}
	tr, _ = mgr.NextTrack()
	if tr.ID != "b1" {
		t.Fatalf("expected b1, got %s", tr.ID)
	}
	if snap := mgr.Snapshot(); snap.BackupIndex != 2 {
		t.Fatalf("expected backupIndex 2, got %d", snap.BackupIndex)
	}

	// Remove b0 (index 0 < backupIndex 2) -> backupIndex should decrement to 1
	if !mgr.RemoveBackupTrack("b0") {
		t.Errorf("expected RemoveBackupTrack('b0') to return true")
	}
	snap := mgr.Snapshot()
	if snap.BackupIndex != 1 {
		t.Errorf("expected backupIndex to decrement to 1, got %d", snap.BackupIndex)
	}
	if len(snap.BackupQueue) != 3 {
		t.Fatalf("expected 3 tracks remaining, got %d", len(snap.BackupQueue))
	}
	// The next track to play should still be b2 (which is now at index 1)
	next, _ := mgr.NextTrack()
	if next == nil || next.ID != "b2" {
		t.Fatalf("expected next track to be b2, got %v", next)
	}

	// Remove b3 (after current index)
	if !mgr.RemoveBackupTrack("b3") {
		t.Errorf("expected RemoveBackupTrack('b3') to return true")
	}

	// Test removing nonexistent
	if mgr.RemoveBackupTrack("nonexistent") {
		t.Errorf("expected false for nonexistent track")
	}

	// Test clamping when all remaining are removed
	mgr.RemoveBackupTrack("b1")
	mgr.RemoveBackupTrack("b2")
	snap = mgr.Snapshot()
	if len(snap.BackupQueue) != 0 || snap.BackupIndex != 0 {
		t.Errorf("expected empty backup queue with backupIndex 0, got len=%d, idx=%d", len(snap.BackupQueue), snap.BackupIndex)
	}
}

func TestHasBackupTrack(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := NewManager(cfg)

	mgr.SetBackupPlaylist([]*media.Track{
		{ID: "t1", Title: "Track 1"},
		{ID: "t2", Title: "Track 2"},
	}, false)

	if !mgr.HasBackupTrack("t1") {
		t.Errorf("expected HasBackupTrack('t1') to be true")
	}
	if !mgr.HasBackupTrack("t2") {
		t.Errorf("expected HasBackupTrack('t2') to be true")
	}
	if mgr.HasBackupTrack("t99") {
		t.Errorf("expected HasBackupTrack('t99') to be false")
	}
	if mgr.HasBackupTrack("") {
		t.Errorf("expected HasBackupTrack('') to be false")
	}
}

func TestDiscardCurrentTrack(t *testing.T) {
	cfg := config.DefaultConfig()
	mgr := NewManager(cfg)

	current := &media.Track{ID: "cur1", Title: "Currently Playing", IsBackup: true}
	mgr.SetCurrentTrack(current)

	if mgr.CurrentTrack() == nil || mgr.CurrentTrack().ID != "cur1" {
		t.Fatalf("expected currentTrack to be cur1")
	}

	mgr.DiscardCurrentTrack()

	if mgr.CurrentTrack() != nil {
		t.Errorf("expected CurrentTrack to be nil after DiscardCurrentTrack")
	}

	snap := mgr.Snapshot()
	if snap.CurrentTrack != nil {
		t.Errorf("expected snapshot CurrentTrack to be nil")
	}
	if snap.IsPlayingBackup {
		t.Errorf("expected snapshot IsPlayingBackup to be false")
	}
	if len(snap.History) != 0 {
		t.Errorf("expected History to remain empty without recording discarded track, got len=%d", len(snap.History))
	}
}

func TestAddStreamerRequestBypassesViewerGates(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AcceptingRequests = false
	cfg.ApproveRequestsFirst = true
	cfg.QueueLimit = 0
	mgr := NewManager(cfg)

	// Viewer AddRequest should fail when AcceptingRequests is false.
	if _, _, err := mgr.AddRequest(&media.Track{ID: "v1", Requester: "viewer"}, []string{config.UserLevelEveryone}); err != ErrRequestsDisabled {
		t.Fatalf("expected ErrRequestsDisabled for viewer, got %v", err)
	}

	// Streamer UI enqueue should bypass AcceptingRequests, QueueLimit, and ApproveRequestsFirst.
	pos := mgr.AddStreamerRequest(&media.Track{ID: "s1", Title: "Backup Jump", IsBackup: true})
	if pos != 1 {
		t.Fatalf("expected position 1, got %d", pos)
	}

	snap := mgr.Snapshot()
	if len(snap.RequestQueue) != 1 || snap.RequestQueue[0].ID != "s1" {
		t.Fatalf("expected s1 in RequestQueue, got %+v", snap.RequestQueue)
	}
	if snap.RequestQueue[0].IsBackup {
		t.Errorf("expected IsBackup=false on enqueued streamer track")
	}
	if len(snap.ApprovalQueue) != 0 {
		t.Errorf("expected ApprovalQueue to remain empty, got %d", len(snap.ApprovalQueue))
	}
}


