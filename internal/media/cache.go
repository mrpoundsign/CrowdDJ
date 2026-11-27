package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

	if testing.Testing() {
		// During unit tests, never write to the host user config.
		// Only writes inside os.TempDir() are permitted (TownCrier safety pattern).
		tempDir := filepath.Clean(os.TempDir())
		cleanPath := filepath.Clean(path)
		rel, err := filepath.Rel(tempDir, cleanPath)
		isTemp := err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
		if !isTemp {
			return errors.New("refusing to save backup playlist outside of temporary directory during unit tests")
		}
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
		if os.IsNotExist(err) && !testing.Testing() {
			// Check legacy path in %APPDATA%\CrowdDJ\backup_playlist.json
			if appData := os.Getenv("APPDATA"); appData != "" {
				legacyPath := filepath.Join(appData, "CrowdDJ", "backup_playlist.json")
				if legData, lErr := os.ReadFile(legacyPath); lErr == nil && len(legData) > 0 {
					var tracks []*Track
					if json.Unmarshal(legData, &tracks) == nil && len(tracks) > 0 {
						_ = SaveBackupPlaylistCache(tracks)
						return tracks, nil
					}
				}
			}
		}
		return nil, err
	}
	var tracks []*Track
	if err := json.Unmarshal(data, &tracks); err != nil {
		return nil, fmt.Errorf("parse backup cache: %w", err)
	}
	return tracks, nil
}

// RemoveTrackFromBackupCache removes a track matching trackID or URL from the cached backup playlist.
func RemoveTrackFromBackupCache(trackID string) error {
	tracks, err := LoadBackupPlaylistCache()
	if err != nil || len(tracks) == 0 {
		return nil
	}

	filtered := make([]*Track, 0, len(tracks))
	for _, t := range tracks {
		if t == nil {
			continue
		}
		if t.ID == trackID || (trackID != "" && t.WebpageURL == trackID) {
			continue
		}
		filtered = append(filtered, t)
	}

	if len(filtered) != len(tracks) {
		return SaveBackupPlaylistCache(filtered)
	}
	return nil
}

