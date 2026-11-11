package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/deps"
	"github.com/mrpoundsign/CrowdDJ/internal/proc"
)

// Resolver resolves search queries or URLs into Track metadata.
type Resolver interface {
	Resolve(ctx context.Context, query string) (*Track, error)
	GetAudioStreamURL(ctx context.Context, videoIDOrURL string) (string, error)
	FetchPlaylist(ctx context.Context, playlistURL string) ([]*Track, error)
}

// YtDlpJSON represents the JSON output from yt-dlp.
type YtDlpJSON struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Uploader    string   `json:"uploader"`
	Artist      string   `json:"artist"`
	Duration    float64  `json:"duration"`
	Thumbnail   string   `json:"thumbnail"`
	WebpageURL  string   `json:"webpage_url"`
	URL         string   `json:"url"`
	Categories  []string `json:"categories"`
	ViewCount   int64    `json:"view_count"`
	LikeCount   int64    `json:"like_count"`
	Tags        []string `json:"tags"`
	DirectURL   string   `json:"direct_url"`
	IsLive      bool     `json:"is_live"`
	Entries     []YtDlpJSON `json:"entries"`
}

// YtDlpResolver implements Resolver using the yt-dlp binary.
type YtDlpResolver struct {
	binPath string
}

// NewYtDlpResolver creates a resolver using the located yt-dlp binary.
func NewYtDlpResolver(binPath string) (*YtDlpResolver, error) {
	if binPath == "" {
		p, err := deps.FindBinary("yt-dlp")
		if err != nil {
			return nil, err
		}
		binPath = p
	}
	return &YtDlpResolver{binPath: binPath}, nil
}

// Resolve fetches track metadata for a query (URL or search keywords).
func (r *YtDlpResolver) Resolve(ctx context.Context, query string) (*Track, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, errors.New("empty query")
	}

	target := trimmed
	// If not an http(s) URL, use YouTube search (first result)
	if !strings.HasPrefix(strings.ToLower(trimmed), "http://") && !strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		target = "ytsearch1:" + trimmed
	}

	args := []string{
		"--dump-json",
		"--no-playlist",
		"--no-warnings",
		"--default-search", "ytsearch",
		target,
	}

	cmd := exec.CommandContext(ctx, r.binPath, args...)
	proc.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("yt-dlp resolve failed (%w): %s", err, stderr.String())
	}

	// Parse first JSON object from stdout
	var meta YtDlpJSON
	decoder := json.NewDecoder(&stdout)
	if err := decoder.Decode(&meta); err != nil {
		return nil, fmt.Errorf("failed to parse yt-dlp JSON: %w", err)
	}

	// If result came from search, it might be nested in entries
	if len(meta.Entries) > 0 {
		meta = meta.Entries[0]
	}

	if meta.ID == "" {
		return nil, errors.New("no matching video found")
	}
	if meta.IsLive {
		return nil, errors.New("live streams cannot be requested")
	}

	artist := meta.Artist
	if artist == "" {
		artist = meta.Uploader
	}

	category := ""
	if len(meta.Categories) > 0 {
		category = meta.Categories[0]
	}

	webURL := meta.WebpageURL
	if webURL == "" {
		webURL = "https://www.youtube.com/watch?v= " + meta.ID
	}

	track := &Track{
		ID:           meta.ID,
		Title:        meta.Title,
		Artist:       artist,
		Duration:     time.Duration(meta.Duration * float64(time.Second)),
		ThumbnailURL: meta.Thumbnail,
		WebpageURL:   webURL,
		Category:     category,
		ViewCount:    meta.ViewCount,
		LikeCount:    meta.LikeCount,
		Tags:         meta.Tags,
		AddedAt:      time.Now(),
	}

	return track, nil
}

// GetAudioStreamURL extracts direct audio stream URL for a given video ID or URL.
func (r *YtDlpResolver) GetAudioStreamURL(ctx context.Context, videoIDOrURL string) (string, error) {
	trimmed := strings.TrimSpace(videoIDOrURL)
	if trimmed == "" {
		return "", errors.New("empty video ID or URL")
	}

	target := trimmed
	if !strings.HasPrefix(strings.ToLower(trimmed), "http://") && !strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		target = "https://www.youtube.com/watch?v=" + trimmed
	}

	args := []string{
		"-g",
		"-f", "bestaudio/best",
		"--no-warnings",
		target,
	}

	cmd := exec.CommandContext(ctx, r.binPath, args...)
	proc.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("extract audio stream url (%w): %s", err, stderr.String())
	}

	streamURL := strings.TrimSpace(strings.Split(stdout.String(), "\n")[0])
	if streamURL == "" {
		return "", errors.New("no audio stream URL returned")
	}
	return streamURL, nil
}

// FetchPlaylist extracts track metadata list from a public YouTube playlist.
func (r *YtDlpResolver) FetchPlaylist(ctx context.Context, playlistURL string) ([]*Track, error) {
	trimmed := strings.TrimSpace(playlistURL)
	if trimmed == "" {
		return nil, errors.New("empty playlist URL")
	}

	args := []string{
		"--flat-playlist",
		"--dump-single-json",
		"--no-warnings",
		trimmed,
	}

	cmd := exec.CommandContext(ctx, r.binPath, args...)
	proc.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("fetch playlist (%w): %s", err, stderr.String())
	}

	var root YtDlpJSON
	if err := json.Unmarshal(stdout.Bytes(), &root); err != nil {
		return nil, fmt.Errorf("parse playlist json: %w", err)
	}

	var tracks []*Track
	for _, entry := range root.Entries {
		if entry.ID == "" {
			continue
		}
		artist := entry.Artist
		if artist == "" {
			artist = entry.Uploader
		}
		tracks = append(tracks, &Track{
			ID:           entry.ID,
			Title:        entry.Title,
			Artist:       artist,
			Duration:     time.Duration(entry.Duration * float64(time.Second)),
			ThumbnailURL: entry.Thumbnail,
			WebpageURL:   "https://www.youtube.com/watch?v=" + entry.ID,
			IsBackup:     true,
			Requester:    "Backup Playlist",
			AddedAt:      time.Now(),
		})
	}

	return tracks, nil
}

// MockResolver implements Resolver for automated tests without network or external binaries.
type MockResolver struct {
	Tracks    map[string]*Track
	StreamURL string
	Err       error
}

// NewMockResolver returns a mock resolver populated with sample tracks.
func NewMockResolver() *MockResolver {
	return &MockResolver{
		Tracks: map[string]*Track{
			"rick": {
				ID:        "dQw4w9WgXcQ",
				Title:     "Never Gonna Give You Up",
				Artist:    "Rick Astley",
				Duration:  213 * time.Second,
				Category:  "Music",
				ViewCount: 1500000000,
				Tags:      []string{"80s", "pop", "rick astley"},
			},
			"bohemian": {
				ID:        "fJ9rUzIMcZQ",
				Title:     "Bohemian Rhapsody",
				Artist:    "Queen",
				Duration:  359 * time.Second,
				Category:  "Music",
				ViewCount: 1800000000,
				Tags:      []string{"rock", "queen"},
			},
			"longsong": {
				ID:        "longSongID",
				Title:     "10 Hour Relaxing Loop",
				Artist:    "Ambient",
				Duration:  600 * time.Minute,
				Category:  "Entertainment",
				ViewCount: 50000,
			},
		},
		StreamURL: "http://127.0.0.1:0/mock.opus",
	}
}

func (m *MockResolver) Resolve(ctx context.Context, query string) (*Track, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	q := strings.ToLower(query)
	for key, track := range m.Tracks {
		if strings.Contains(q, key) || strings.Contains(strings.ToLower(track.Title), q) {
			copy := *track
			return &copy, nil
		}
	}
	// Fallback generic track
	return &Track{
		ID:        "genericID",
		Title:     query,
		Artist:    "Unknown Artist",
		Duration:  180 * time.Second,
		Category:  "Music",
		ViewCount: 10000,
	}, nil
}

func (m *MockResolver) GetAudioStreamURL(ctx context.Context, videoIDOrURL string) (string, error) {
	if m.Err != nil {
		return "", m.Err
	}
	return m.StreamURL, nil
}

func (m *MockResolver) FetchPlaylist(ctx context.Context, playlistURL string) ([]*Track, error) {
	if m.Err != nil {
		return nil, m.Err
	}
	var res []*Track
	for _, t := range m.Tracks {
		copy := *t
		copy.IsBackup = true
		copy.Requester = "Backup Playlist"
		res = append(res, &copy)
	}
	return res, nil
}
