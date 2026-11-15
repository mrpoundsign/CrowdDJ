package media

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlaylistDB_OpenAndMigrateFromJSON(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	// Step 1: Seed cache with SaveBackupPlaylistCache
	tracks := []*Track{
		{
			ID:           "yt1",
			Title:        "Migrated Track 1",
			Artist:       "Artist One",
			Duration:     180 * time.Second,
			ThumbnailURL: "https://example.com/thumb1.jpg",
			WebpageURL:   "https://youtube.com/watch?v=yt1",
			StreamURL:    "https://googlevideo.com/playback1",
			Requester:    "DJ Test",
			AddedAt:      time.Now().Add(-10 * time.Minute),
		},
		{
			ID:         "yt2",
			Title:      "Migrated Track 2",
			Artist:     "Artist Two",
			Duration:   240 * time.Second,
			WebpageURL: "https://youtube.com/watch?v=yt2",
		},
	}
	if err := SaveBackupPlaylistCache(tracks); err != nil {
		t.Fatalf("failed to save backup cache: %v", err)
	}

	// Open DB which triggers MigrateFromJSONIfEmpty()
	db, err := OpenPlaylistDB()
	if err != nil {
		t.Fatalf("failed to open playlist db: %v", err)
	}
	defer db.Close()

	count, err := db.CountActive()
	if err != nil {
		t.Fatalf("failed to count active tracks: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 active tracks, got %d", count)
	}

	active, err := db.LoadActiveBackupTracks()
	if err != nil {
		t.Fatalf("failed to load active backup tracks: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("expected 2 tracks, got %d", len(active))
	}
	if active[0].ID != "yt1" || active[0].Title != "Migrated Track 1" || !active[0].IsBackup || active[0].Requester != "DJ Test" {
		t.Errorf("unexpected active track 0: %+v", active[0])
	}
	if active[1].ID != "yt2" || active[1].Title != "Migrated Track 2" || !active[1].IsBackup || active[1].Requester != "Backup Playlist" {
		t.Errorf("unexpected active track 1: %+v", active[1])
	}

	// Secondary call to MigrateFromJSONIfEmpty should do nothing since count > 0
	migrated, err := db.MigrateFromJSONIfEmpty()
	if err != nil {
		t.Fatalf("second migration call failed: %v", err)
	}
	if migrated != 0 {
		t.Errorf("expected 0 migrated on second call, got %d", migrated)
	}
}

func TestPlaylistDB_AddTrackAndNewLocalTrack(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("CROWDDJ_CONFIG_DIR", tempDir)

	db, err := OpenPlaylistDB()
	if err != nil {
		t.Fatalf("failed to open playlist db: %v", err)
	}
	defer db.Close()

	// Test NewLocalTrack error cases
	if _, err := NewLocalTrack(filepath.Join(tempDir, "nonexistent.wav")); err == nil {
		t.Errorf("expected error for nonexistent file")
	}
	if _, err := NewLocalTrack(tempDir); err == nil {
		t.Errorf("expected error for directory")
	}
	mp3Path := filepath.Join(tempDir, "test.mp3")
	if err := os.WriteFile(mp3Path, []byte("fake mp3"), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}
	if _, err := NewLocalTrack(mp3Path); err == nil {
		t.Errorf("expected error for unsupported .mp3 extension")
	}

	// Create a valid .wav file
	wavPath := filepath.Join(tempDir, "cool_beat.wav")
	if err := os.WriteFile(wavPath, []byte("RIFFfakeWAVE"), 0644); err != nil {
		t.Fatalf("failed to write dummy wav: %v", err)
	}

	localTrack, err := NewLocalTrack(wavPath)
	if err != nil {
		t.Fatalf("failed to create local track: %v", err)
	}
	expectedID := "local:" + filepath.Clean(wavPath)
	if localTrack.ID != expectedID {
		t.Errorf("expected ID %q, got %q", expectedID, localTrack.ID)
	}
	if localTrack.Title != "cool_beat" {
		t.Errorf("expected Title %q, got %q", "cool_beat", localTrack.Title)
	}
	if localTrack.Artist != "Local File" {
		t.Errorf("expected Artist 'Local File', got %q", localTrack.Artist)
	}
	if !localTrack.IsBackup {
		t.Errorf("expected IsBackup to be true")
	}

	// Add local track to DB
	if err := db.AddTrack(localTrack); err != nil {
		t.Fatalf("failed to add local track: %v", err)
	}

	// Add YouTube track to DB
	ytTrack := &Track{
		ID:         "yt_song",
		Title:      "YouTube Song",
		Artist:     "YT Artist",
		Duration:   200 * time.Second,
		WebpageURL: "https://youtube.com/watch?v=yt_song",
		StreamURL:  "https://googlevideo.com/stream",
	}
	if err := db.AddTrack(ytTrack); err != nil {
		t.Fatalf("failed to add YouTube track: %v", err)
	}

	// Validation errors on AddTrack
	if err := db.AddTrack(nil); err == nil {
		t.Errorf("expected error when adding nil track")
	}
	if err := db.AddTrack(&Track{}); err == nil {
		t.Errorf("expected error when adding track without ID or URL")
	}

	active, err := db.LoadActiveBackupTracks()
	if err != nil {
		t.Fatalf("failed to load active backup tracks: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("expected 2 active tracks, got %d", len(active))
	}
	if active[0].ID != expectedID {
		t.Errorf("expected first track to be %s, got %s", expectedID, active[0].ID)
	}
	if active[1].ID != "yt_song" {
		t.Errorf("expected second track to be yt_song, got %s", active[1].ID)
	}
}

func TestPlaylistDB_RemoveTrackTombstoneAndImport(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	db, err := OpenPlaylistDB()
	if err != nil {
		t.Fatalf("failed to open playlist db: %v", err)
	}
	defer db.Close()

	// Call RemoveTrack for a track that does not exist in the DB yet -> should insert tombstone
	if err := db.RemoveTrack("tombstone_item"); err != nil {
		t.Fatalf("failed to remove nonexistent track: %v", err)
	}

	// Active count must remain 0
	count, err := db.CountActive()
	if err != nil {
		t.Fatalf("failed to count active: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 active tracks, got %d", count)
	}

	// Attempt to import tracks with replace = false:
	// 1 tombstoned track, 1 fresh track
	importList := []*Track{
		{
			ID:    "tombstone_item",
			Title: "Should Not Be Added",
		},
		{
			ID:         "fresh_item",
			Title:      "Fresh Song",
			WebpageURL: "https://youtube.com/watch?v=fresh_item",
		},
	}
	added, skippedRemoved, err := db.ImportTracks(importList, false)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if added != 1 {
		t.Errorf("expected added == 1, got %d", added)
	}
	if skippedRemoved != 1 {
		t.Errorf("expected skippedRemoved == 1, got %d", skippedRemoved)
	}

	// Verify only fresh_item is in active tracks
	active, err := db.LoadActiveBackupTracks()
	if err != nil {
		t.Fatalf("failed to load active tracks: %v", err)
	}
	if len(active) != 1 || active[0].ID != "fresh_item" {
		t.Fatalf("expected only fresh_item active, got %+v", active)
	}

	// Remove fresh_item by URL
	if err := db.RemoveTrack("https://youtube.com/watch?v=fresh_item"); err != nil {
		t.Fatalf("failed to remove fresh_item: %v", err)
	}
	count, err = db.CountActive()
	if err != nil {
		t.Fatalf("failed to count active after remove: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0 active tracks after removal, got %d", count)
	}
}

func TestPlaylistDB_ImportTracksReplace(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	db, err := OpenPlaylistDB()
	if err != nil {
		t.Fatalf("failed to open playlist db: %v", err)
	}
	defer db.Close()

	// Add an initial track
	if err := db.AddTrack(&Track{ID: "initial_1", Title: "Initial Track"}); err != nil {
		t.Fatalf("failed to add initial track: %v", err)
	}
	count, _ := db.CountActive()
	if count != 1 {
		t.Fatalf("expected count 1, got %d", count)
	}

	// Import replacement list
	newTracks := []*Track{
		{ID: "rep_1", Title: "Replacement 1"},
		{ID: "rep_2", Title: "Replacement 2"},
		{ID: "rep_3", Title: "Replacement 3"},
	}
	added, skipped, err := db.ImportTracks(newTracks, true)
	if err != nil {
		t.Fatalf("failed to import replacement tracks: %v", err)
	}
	if added != 3 || skipped != 0 {
		t.Errorf("expected added=3, skipped=0, got added=%d, skipped=%d", added, skipped)
	}

	active, err := db.LoadActiveBackupTracks()
	if err != nil {
		t.Fatalf("failed to load active tracks: %v", err)
	}
	if len(active) != 3 {
		t.Fatalf("expected 3 tracks, got %d", len(active))
	}
	if active[0].ID != "rep_1" || active[1].ID != "rep_2" || active[2].ID != "rep_3" {
		t.Errorf("unexpected track list: %+v", active)
	}
}

func TestPlaylistDB_ClearAllAndCountActive(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	db, err := OpenPlaylistDB()
	if err != nil {
		t.Fatalf("failed to open playlist db: %v", err)
	}
	defer db.Close()

	if err := db.AddTrack(&Track{ID: "t1", Title: "Track 1"}); err != nil {
		t.Fatalf("failed to add track: %v", err)
	}
	if err := db.AddTrack(&Track{ID: "t2", Title: "Track 2"}); err != nil {
		t.Fatalf("failed to add track: %v", err)
	}

	count, err := db.CountActive()
	if err != nil {
		t.Fatalf("failed to count: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 tracks, got %d", count)
	}

	if err := db.ClearAll(); err != nil {
		t.Fatalf("failed to clear all: %v", err)
	}

	count, err = db.CountActive()
	if err != nil {
		t.Fatalf("failed to count after clear: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 tracks after clear, got %d", count)
	}
}

func TestPlaylistDB_SafetyGuard(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("skipping safety test: user home dir unavailable")
	}
	nonTempDir := filepath.Join(home, ".crowddj-safety-db-test")
	_ = os.MkdirAll(nonTempDir, 0755)
	defer os.RemoveAll(nonTempDir)

	t.Setenv("CROWDDJ_CONFIG_DIR", nonTempDir)

	_, err = OpenPlaylistDB()
	if err == nil {
		t.Fatalf("expected OpenPlaylistDB to be rejected outside os.TempDir() during unit tests, but it succeeded")
	}
	if !strings.Contains(err.Error(), "refusing to open playlist database outside of temporary directory") {
		t.Errorf("unexpected error: %v", err)
	}
}
