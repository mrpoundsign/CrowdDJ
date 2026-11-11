package media

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

// BackupPlaylistCachePath returns the file path for cached backup playlist tracks.
func BackupPlaylistCachePath() (string, error) {
	dir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "backup_playlist.json"), nil
}

// SaveBackupPlaylistCache persists the backup playlist tracks to disk.
func SaveBackupPlaylistCache(tracks []*Track) error {
	path, err := BackupPlaylistCachePath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(tracks, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal backup tracks: %w", err)
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return fmt.Errorf("write temp backup cache: %w", err)
	}
	_ = os.Remove(path)
	return os.Rename(tmpPath, path)
}

// LoadBackupPlaylistCache loads cached backup playlist tracks from disk.
func LoadBackupPlaylistCache() ([]*Track, error) {
	path, err := BackupPlaylistCachePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var tracks []*Track
	if err := json.Unmarshal(data, &tracks); err != nil {
		return nil, fmt.Errorf("parse backup cache: %w", err)
	}
	return tracks, nil
}
