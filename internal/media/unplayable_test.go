package media

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestUnplayableStoreRecordAndDedup(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	store := NewUnplayableStore()
	if store.Count() != 0 {
		t.Fatalf("expected empty store, got %d", store.Count())
	}

	track1 := &Track{
		ID:        "video1",
		Title:     "Song One",
		Artist:    "Artist One",
		Duration:  3 * time.Minute,
		Requester: "user1",
	}

	entry := store.Record(track1, "open audio stream: get video info: Video unavailable in your country")
	if store.Count() != 1 {
		t.Fatalf("expected count 1, got %d", store.Count())
	}
	if entry.FailCount != 1 {
		t.Errorf("expected FailCount 1, got %d", entry.FailCount)
	}
	if entry.Reason != "Video unavailable in your country" {
		t.Errorf("expected cleaned reason 'Video unavailable in your country', got %q", entry.Reason)
	}
	if entry.WebpageURL != "https://www.youtube.com/watch?v=video1" {
		t.Errorf("expected fallback webpage URL, got %q", entry.WebpageURL)
	}

	// Record track 2
	track2 := &Track{
		ID:         "video2",
		Title:      "Song Two",
		Artist:     "Artist Two",
		WebpageURL: "https://youtu.be/video2",
	}
	store.Record(track2, "yt-dlp stream url: Sign in to confirm your age")
	if store.Count() != 2 {
		t.Fatalf("expected count 2, got %d", store.Count())
	}

	// Verify track 2 is now at index 0
	list := store.List()
	if list[0].ID != "video2" {
		t.Errorf("expected video2 at index 0, got %s", list[0].ID)
	}

	// Re-record track 1 with new error -> should deduplicate, increment FailCount, move to index 0
	entry1Updated := store.Record(track1, "Playback timeout\r\nConnection reset")
	if store.Count() != 2 {
		t.Fatalf("expected count still 2, got %d", store.Count())
	}
	if entry1Updated.FailCount != 2 {
		t.Errorf("expected FailCount 2, got %d", entry1Updated.FailCount)
	}
	if entry1Updated.Reason != "Playback timeout — Connection reset" {
		t.Errorf("expected new cleaned reason with dash separator, got %q", entry1Updated.Reason)
	}

	list = store.List()
	if list[0].ID != "video1" {
		t.Errorf("expected video1 bumped to index 0, got %s", list[0].ID)
	}

	// RecordBatch deduplication
	batch := []UnplayableTrack{
		{
			ID:        "video1",
			Reason:    "Third error",
			FailCount: 1,
		},
		{
			ID:        "video3",
			Title:     "Song Three",
			Artist:    "Artist Three",
			Reason:    "Deleted video",
			FailCount: 1,
		},
	}
	store.RecordBatch(batch)
	if store.Count() != 3 {
		t.Fatalf("expected count 3 after batch, got %d", store.Count())
	}

	list = store.List()
	// video1 should now have fail count 3
	for _, it := range list {
		if it.ID == "video1" && it.FailCount != 3 {
			t.Errorf("expected video1 to have fail count 3 after batch, got %d", it.FailCount)
		}
	}
}

func TestUnplayableStorePersistence(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("CROWDDJ_CONFIG_DIR", tempDir)

	store1 := NewUnplayableStore()
	store1.Record(&Track{ID: "p1", Title: "Persist 1", Artist: "Artist 1"}, "Err 1")
	store1.Record(&Track{ID: "p2", Title: "Persist 2", Artist: "Artist 2"}, "Err 2")

	// Create new store instance reading from disk
	store2 := NewUnplayableStore()
	if store2.Count() != 2 {
		t.Fatalf("expected 2 items reloaded from disk, got %d", store2.Count())
	}

	list := store2.List()
	if list[0].ID != "p2" || list[1].ID != "p1" {
		t.Errorf("unexpected list order after reload: %v", list)
	}
}

func TestPartitionPlaylistTracks(t *testing.T) {
	tracks := []*Track{
		nil,
		{ID: ""},
		{ID: "valid1", Title: "Valid Song", Artist: "Band"},
		{ID: "del1", Title: "[Deleted video]"},
		{ID: "priv1", Title: " [Private video] "},
		{ID: "valid2", Title: "Another Valid Song", Artist: "Singer"},
	}

	playable, unplayable := PartitionPlaylistTracks(tracks)

	if len(playable) != 2 {
		t.Fatalf("expected 2 playable tracks, got %d", len(playable))
	}
	if playable[0].ID != "valid1" || playable[1].ID != "valid2" {
		t.Errorf("unexpected playable items: %v", playable)
	}

	if len(unplayable) != 2 {
		t.Fatalf("expected 2 unplayable tracks, got %d", len(unplayable))
	}
	if unplayable[0].ID != "del1" || unplayable[0].Reason != "Deleted video in YouTube playlist" {
		t.Errorf("unexpected unplayable[0]: %+v", unplayable[0])
	}
	if !unplayable[0].IsBackup || unplayable[0].FailCount != 1 {
		t.Errorf("expected IsBackup=true, FailCount=1 on unplayable[0]")
	}
	if unplayable[0].WebpageURL != "https://www.youtube.com/watch?v=del1" {
		t.Errorf("expected fallback URL on unplayable[0], got %s", unplayable[0].WebpageURL)
	}

	if unplayable[1].ID != "priv1" || unplayable[1].Reason != "Private video in YouTube playlist" {
		t.Errorf("unexpected unplayable[1]: %+v", unplayable[1])
	}
}

func TestCleanReasonStringAndFormatting(t *testing.T) {
	// Wrapper prefix stripping and newline replacement
	raw := "open audio stream: get video info: yt-dlp stream url: Video unavailable\r\nCheck restrictions\nContact uploader"
	cleaned := CleanReasonString(raw)
	expected := "Video unavailable — Check restrictions — Contact uploader"
	if cleaned != expected {
		t.Errorf("expected %q, got %q", expected, cleaned)
	}

	// Empty string fallback
	if fallback := CleanReasonString(""); fallback != "Playback failed (unavailable or region-restricted)" {
		t.Errorf("expected default fallback, got %q", fallback)
	}
	if fallback := FormatPlaybackErrorReason(nil); fallback != "Playback failed (unavailable or region-restricted)" {
		t.Errorf("expected default fallback for nil error, got %q", fallback)
	}

	// Wrapper error that trims down to empty
	if fallback := CleanReasonString("open audio stream:   get video info:   "); fallback != "Playback failed (unavailable or region-restricted)" {
		t.Errorf("expected fallback when only wrappers, got %q", fallback)
	}

	// Long rune truncation (capped at 180 runes)
	longRaw := strings.Repeat("A", 200)
	longCleaned := CleanReasonString(longRaw)
	if len([]rune(longCleaned)) != 180 {
		t.Errorf("expected 180 runes, got %d", len([]rune(longCleaned)))
	}
	if !strings.HasSuffix(longCleaned, "...") {
		t.Errorf("expected suffix '...', got %q", longCleaned)
	}
}

func TestFormatPlainTextList(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	store := NewUnplayableStore()
	store.Record(&Track{
		ID:         "id1",
		Title:      "Bohemian Rhapsody",
		Artist:     "Queen",
		WebpageURL: "https://www.youtube.com/watch?v=id1",
	}, "Blocked in country")
	store.Record(&Track{
		ID:         "id2",
		Title:      "Never Gonna Give You Up",
		Artist:     "Rick Astley",
		WebpageURL: "https://www.youtube.com/watch?v=id2",
	}, "Private video")

	text := store.FormatPlainTextList()
	lines := strings.Split(text, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d:\n%s", len(lines), text)
	}

	expectedLine1 := "1. Never Gonna Give You Up - Rick Astley (https://www.youtube.com/watch?v=id2) — Private video"
	expectedLine2 := "2. Bohemian Rhapsody - Queen (https://www.youtube.com/watch?v=id1) — Blocked in country"
	if lines[0] != expectedLine1 {
		t.Errorf("line 0 mismatch:\nexpected: %s\ngot:      %s", expectedLine1, lines[0])
	}
	if lines[1] != expectedLine2 {
		t.Errorf("line 1 mismatch:\nexpected: %s\ngot:      %s", expectedLine2, lines[1])
	}
}

func TestUnplayableStoreRemoveAndClear(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	store := NewUnplayableStore()
	store.Record(&Track{ID: "rem1", Title: "Removable 1"}, "Err 1")
	store.Record(&Track{ID: "rem2", Title: "Removable 2"}, "Err 2")

	if !store.Remove("rem1") {
		t.Errorf("expected Remove('rem1') to return true")
	}
	if store.Remove("rem1") {
		t.Errorf("expected second Remove('rem1') to return false")
	}
	if store.Count() != 1 {
		t.Errorf("expected count 1, got %d", store.Count())
	}

	store.Clear()
	if store.Count() != 0 {
		t.Errorf("expected count 0 after clear, got %d", store.Count())
	}

	// Verify reload after clear
	reloaded := NewUnplayableStore()
	if reloaded.Count() != 0 {
		t.Errorf("expected 0 after reload from disk, got %d", reloaded.Count())
	}
}

func TestRemoveTrackFromBackupCache(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	// Initially empty or nonexistent cache
	if err := RemoveTrackFromBackupCache("none"); err != nil {
		t.Fatalf("unexpected error on empty cache: %v", err)
	}

	tracks := []*Track{
		{ID: "b1", Title: "Backup 1"},
		{ID: "b2", Title: "Backup 2"},
		{ID: "b3", Title: "Backup 3"},
	}
	if err := SaveBackupPlaylistCache(tracks); err != nil {
		t.Fatalf("failed to save cache: %v", err)
	}

	// Remove b2
	if err := RemoveTrackFromBackupCache("b2"); err != nil {
		t.Fatalf("failed to remove b2 from cache: %v", err)
	}

	loaded, err := LoadBackupPlaylistCache()
	if err != nil {
		t.Fatalf("failed to reload cache: %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("expected 2 remaining tracks, got %d", len(loaded))
	}
	if loaded[0].ID != "b1" || loaded[1].ID != "b3" {
		t.Errorf("unexpected loaded tracks: %+v", loaded)
	}

	// Remove nonexistent -> should be no-op without error
	if err := RemoveTrackFromBackupCache("not-in-cache"); err != nil {
		t.Fatalf("unexpected error on nonexistent track: %v", err)
	}
}

func TestMockResolverStreamErrByID(t *testing.T) {
	mock := NewMockResolver()
	ctx := context.Background()

	mock.StreamErrByID["fail_id"] = errors.New("custom stream failure")

	// Calling fail_id should return the custom error
	_, err := mock.GetAudioStreamURL(ctx, "fail_id")
	if err == nil || !strings.Contains(err.Error(), "custom stream failure") {
		t.Fatalf("expected custom stream failure, got %v", err)
	}

	rc, err := mock.OpenAudioStream(ctx, "fail_id")
	if err == nil || !strings.Contains(err.Error(), "custom stream failure") {
		t.Fatalf("expected custom stream failure from OpenAudioStream, got %v", err)
	}
	if rc != nil {
		_ = rc.Close()
	}

	// Calling other ID should return normal stream URL and reader
	url, err := mock.GetAudioStreamURL(ctx, "rick")
	if err != nil || url != mock.StreamURL {
		t.Fatalf("expected default stream url, got %q, err=%v", url, err)
	}

	rc, err = mock.OpenAudioStream(ctx, "rick")
	if err != nil || rc == nil {
		t.Fatalf("expected valid stream reader, got %v, err=%v", rc, err)
	}
	_ = rc.Close()
}
