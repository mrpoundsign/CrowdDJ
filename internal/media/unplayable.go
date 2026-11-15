package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

// UnplayableTrack represents a track that failed playback or is unavailable.
type UnplayableTrack struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Artist       string    `json:"artist"`
	ThumbnailURL string    `json:"thumbnail_url,omitempty"`
	WebpageURL   string    `json:"webpage_url"`
	Reason       string    `json:"reason"`
	Requester    string    `json:"requester,omitempty"`
	IsBackup     bool      `json:"is_backup"`
	FailCount    int       `json:"fail_count"`
	FailedAt     time.Time `json:"failed_at"`
}

// UnplayableTracksPath returns the file path for persisted unplayable tracks.
func UnplayableTracksPath() (string, error) {
	dir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "unplayable_tracks.json"), nil
}

// SaveUnplayableTracks persists unplayable tracks to disk.
func SaveUnplayableTracks(items []UnplayableTrack) error {
	path, err := UnplayableTracksPath()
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
			return errors.New("refusing to save unplayable tracks outside of temporary directory during unit tests")
		}
	}

	if items == nil {
		items = []UnplayableTrack{}
	}

	data, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal unplayable tracks: %w", err)
	}

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return fmt.Errorf("write temp unplayable tracks: %w", err)
	}
	_ = os.Remove(path)
	return os.Rename(tmpPath, path)
}

// LoadUnplayableTracks loads cached unplayable tracks from disk.
func LoadUnplayableTracks() ([]UnplayableTrack, error) {
	path, err := UnplayableTracksPath()
	if err != nil {
		return []UnplayableTrack{}, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []UnplayableTrack{}, nil
		}
		return nil, err
	}

	var items []UnplayableTrack
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, fmt.Errorf("parse unplayable tracks: %w", err)
	}
	if items == nil {
		items = []UnplayableTrack{}
	}
	return items, nil
}

// CleanReasonString sanitizes error strings for user display.
func CleanReasonString(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", " — ")
	s = strings.ReplaceAll(s, "\n", " — ")
	s = strings.ReplaceAll(s, "\r", " — ")

	prefixes := []string{
		"open audio stream:",
		"get video info:",
		"yt-dlp stream url:",
	}

	for {
		trimmed := strings.TrimSpace(s)
		stripped := false
		for _, p := range prefixes {
			if strings.HasPrefix(strings.ToLower(trimmed), p) {
				trimmed = strings.TrimSpace(trimmed[len(p):])
				stripped = true
			}
		}
		s = trimmed
		if !stripped {
			break
		}
	}

	// Collapse whitespace
	words := strings.Fields(s)
	s = strings.Join(words, " ")

	if s == "" {
		return "Playback failed (unavailable or region-restricted)"
	}

	runes := []rune(s)
	if len(runes) > 180 {
		s = string(runes[:177]) + "..."
	}

	return s
}

// FormatPlaybackErrorReason converts an error into a clean unplayable reason string.
func FormatPlaybackErrorReason(err error) string {
	if err == nil {
		return "Playback failed (unavailable or region-restricted)"
	}
	return CleanReasonString(err.Error())
}

// PartitionPlaylistTracks separates playable tracks from [Deleted video] and [Private video] entries.
func PartitionPlaylistTracks(tracks []*Track) (playable []*Track, unplayable []UnplayableTrack) {
	playable = make([]*Track, 0, len(tracks))
	unplayable = make([]UnplayableTrack, 0)

	for _, t := range tracks {
		if t == nil || t.ID == "" {
			continue
		}
		title := strings.TrimSpace(t.Title)
		if strings.EqualFold(title, "[Deleted video]") {
			webURL := t.WebpageURL
			if webURL == "" {
				webURL = "https://www.youtube.com/watch?v=" + t.ID
			}
			unplayable = append(unplayable, UnplayableTrack{
				ID:           t.ID,
				Title:        t.Title,
				Artist:       t.Artist,
				ThumbnailURL: t.ThumbnailURL,
				WebpageURL:   webURL,
				Reason:       "Deleted video in YouTube playlist",
				Requester:    t.Requester,
				IsBackup:     true,
				FailCount:    1,
				FailedAt:     time.Now(),
			})
			continue
		}
		if strings.EqualFold(title, "[Private video]") {
			webURL := t.WebpageURL
			if webURL == "" {
				webURL = "https://www.youtube.com/watch?v=" + t.ID
			}
			unplayable = append(unplayable, UnplayableTrack{
				ID:           t.ID,
				Title:        t.Title,
				Artist:       t.Artist,
				ThumbnailURL: t.ThumbnailURL,
				WebpageURL:   webURL,
				Reason:       "Private video in YouTube playlist",
				Requester:    t.Requester,
				IsBackup:     true,
				FailCount:    1,
				FailedAt:     time.Now(),
			})
			continue
		}
		playable = append(playable, t)
	}

	return playable, unplayable
}

// UnplayableStore manages failed/unplayable tracks in a thread-safe manner with disk persistence.
type UnplayableStore struct {
	mu    sync.RWMutex
	items []UnplayableTrack
}

// NewUnplayableStore initializes a new store from disk cache.
func NewUnplayableStore() *UnplayableStore {
	items, err := LoadUnplayableTracks()
	if err != nil || items == nil {
		items = make([]UnplayableTrack, 0)
	}
	return &UnplayableStore{
		items: items,
	}
}

// Record adds or updates an unplayable track entry, moves it to index 0, and saves to disk.
func (s *UnplayableStore) Record(track *Track, reason string) UnplayableTrack {
	if track == nil {
		return UnplayableTrack{}
	}

	cleanedReason := CleanReasonString(reason)
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()

	foundIdx := -1
	for i, item := range s.items {
		if track.ID != "" && item.ID == track.ID {
			foundIdx = i
			break
		} else if track.ID == "" && track.WebpageURL != "" && item.WebpageURL == track.WebpageURL {
			foundIdx = i
			break
		}
	}

	var entry UnplayableTrack
	if foundIdx >= 0 {
		entry = s.items[foundIdx]
		entry.FailCount++
		entry.Reason = cleanedReason
		entry.FailedAt = now
		if track.Title != "" {
			entry.Title = track.Title
		}
		if track.Artist != "" {
			entry.Artist = track.Artist
		}
		if track.ThumbnailURL != "" {
			entry.ThumbnailURL = track.ThumbnailURL
		}
		if track.Requester != "" {
			entry.Requester = track.Requester
		}
		if track.IsBackup {
			entry.IsBackup = true
		}
		// Move to index 0
		s.items = append(s.items[:foundIdx], s.items[foundIdx+1:]...)
		s.items = append([]UnplayableTrack{entry}, s.items...)
	} else {
		webURL := track.WebpageURL
		if webURL == "" && track.ID != "" {
			webURL = "https://www.youtube.com/watch?v=" + track.ID
		}
		entry = UnplayableTrack{
			ID:           track.ID,
			Title:        track.Title,
			Artist:       track.Artist,
			ThumbnailURL: track.ThumbnailURL,
			WebpageURL:   webURL,
			Reason:       cleanedReason,
			Requester:    track.Requester,
			IsBackup:     track.IsBackup,
			FailCount:    1,
			FailedAt:     now,
		}
		s.items = append([]UnplayableTrack{entry}, s.items...)
	}

	_ = SaveUnplayableTracks(s.items)
	return entry
}

// RecordBatch merges and deduplicates multiple unplayable entries under one lock and saves once.
func (s *UnplayableStore) RecordBatch(entries []UnplayableTrack) {
	if len(entries) == 0 {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	for _, entry := range entries {
		cleanedReason := CleanReasonString(entry.Reason)
		foundIdx := -1
		for i, item := range s.items {
			if entry.ID != "" && item.ID == entry.ID {
				foundIdx = i
				break
			} else if entry.ID == "" && entry.WebpageURL != "" && item.WebpageURL == entry.WebpageURL {
				foundIdx = i
				break
			}
		}

		if foundIdx >= 0 {
			existing := s.items[foundIdx]
			if entry.FailCount > 0 {
				existing.FailCount += entry.FailCount
			} else {
				existing.FailCount++
			}
			existing.Reason = cleanedReason
			if !entry.FailedAt.IsZero() {
				existing.FailedAt = entry.FailedAt
			} else {
				existing.FailedAt = now
			}
			if entry.Title != "" {
				existing.Title = entry.Title
			}
			if entry.Artist != "" {
				existing.Artist = entry.Artist
			}
			if entry.ThumbnailURL != "" {
				existing.ThumbnailURL = entry.ThumbnailURL
			}
			if entry.Requester != "" {
				existing.Requester = entry.Requester
			}
			if entry.IsBackup {
				existing.IsBackup = true
			}
			if entry.WebpageURL != "" {
				existing.WebpageURL = entry.WebpageURL
			}
			s.items = append(s.items[:foundIdx], s.items[foundIdx+1:]...)
			s.items = append([]UnplayableTrack{existing}, s.items...)
		} else {
			webURL := entry.WebpageURL
			if webURL == "" && entry.ID != "" {
				webURL = "https://www.youtube.com/watch?v=" + entry.ID
			}
			failCount := entry.FailCount
			if failCount <= 0 {
				failCount = 1
			}
			failedAt := entry.FailedAt
			if failedAt.IsZero() {
				failedAt = now
			}
			newEntry := UnplayableTrack{
				ID:           entry.ID,
				Title:        entry.Title,
				Artist:       entry.Artist,
				ThumbnailURL: entry.ThumbnailURL,
				WebpageURL:   webURL,
				Reason:       cleanedReason,
				Requester:    entry.Requester,
				IsBackup:     entry.IsBackup,
				FailCount:    failCount,
				FailedAt:     failedAt,
			}
			s.items = append([]UnplayableTrack{newEntry}, s.items...)
		}
	}

	_ = SaveUnplayableTracks(s.items)
}

// Remove removes entries matching idOrURL, persists if changed, and returns true if an entry was removed.
func (s *UnplayableStore) Remove(idOrURL string) bool {
	if idOrURL == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	filtered := make([]UnplayableTrack, 0, len(s.items))
	removed := false
	for _, item := range s.items {
		if item.ID == idOrURL || item.WebpageURL == idOrURL {
			removed = true
			continue
		}
		filtered = append(filtered, item)
	}

	if removed {
		s.items = filtered
		_ = SaveUnplayableTracks(s.items)
	}
	return removed
}

// Clear removes all unplayable tracks and updates the disk file.
func (s *UnplayableStore) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.items = []UnplayableTrack{}
	_ = SaveUnplayableTracks(s.items)
}

// List returns a copy of all unplayable tracks.
func (s *UnplayableStore) List() []UnplayableTrack {
	s.mu.RLock()
	defer s.mu.RUnlock()

	cp := make([]UnplayableTrack, len(s.items))
	copy(cp, s.items)
	return cp
}

// Count returns the number of unplayable tracks.
func (s *UnplayableStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return len(s.items)
}

// FormatPlainTextList formats numbered lines: 1. Title - Artist (https://www.youtube.com/watch?v=ID) — Reason.
func (s *UnplayableStore) FormatPlainTextList() string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if len(s.items) == 0 {
		return ""
	}

	lines := make([]string, 0, len(s.items))
	for i, item := range s.items {
		titleArtist := item.Title
		if item.Title != "" && item.Artist != "" {
			titleArtist = item.Title + " - " + item.Artist
		} else if item.Artist != "" {
			titleArtist = item.Artist
		} else if item.Title == "" {
			titleArtist = "Unknown Track"
		}

		url := item.WebpageURL
		if url == "" && item.ID != "" {
			url = "https://www.youtube.com/watch?v=" + item.ID
		}
		line := fmt.Sprintf("%d. %s (%s) — %s", i+1, titleArtist, url, item.Reason)
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
