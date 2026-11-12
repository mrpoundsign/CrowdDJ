package media

import (
	"testing"
	"time"
)

func TestBackupPlaylistCache(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	testTracks := []*Track{
		{
			ID:       "test1",
			Title:    "Track 1",
			Artist:   "Artist 1",
			Duration: 180 * time.Second,
			IsBackup: true,
		},
		{
			ID:       "test2",
			Title:    "Track 2",
			Artist:   "Artist 2",
			Duration: 210 * time.Second,
			IsBackup: true,
		},
	}

	if err := SaveBackupPlaylistCache(testTracks); err != nil {
		t.Fatalf("failed to save backup playlist cache: %v", err)
	}

	loaded, err := LoadBackupPlaylistCache()
	if err != nil {
		t.Fatalf("failed to load backup playlist cache: %v", err)
	}

	if len(loaded) != len(testTracks) {
		t.Fatalf("expected %d tracks, got %d", len(testTracks), len(loaded))
	}

	if loaded[0].Title != "Track 1" || loaded[1].Title != "Track 2" {
		t.Errorf("unexpected loaded tracks: %+v", loaded)
	}
}
