package media

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	_ "modernc.org/sqlite"
)

// PlaylistDBPath returns the file path for the local SQLite database.
func PlaylistDBPath() (string, error) {
	dir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "crowddj.db"), nil
}

// PlaylistDB manages the local SQLite database for backup playlist tracks.
type PlaylistDB struct {
	mu sync.Mutex
	db *sql.DB
}

// OpenPlaylistDB opens or creates the local SQLite database for backup playlist storage.
func OpenPlaylistDB() (*PlaylistDB, error) {
	path, err := PlaylistDBPath()
	if err != nil {
		return nil, err
	}

	if testing.Testing() {
		// During unit tests, never write to the host user config.
		// Only writes inside os.TempDir() are permitted (TownCrier safety pattern).
		tempDir := filepath.Clean(os.TempDir())
		cleanPath := filepath.Clean(path)
		rel, err := filepath.Rel(tempDir, cleanPath)
		isTemp := err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
		if !isTemp {
			return nil, errors.New("refusing to open playlist database outside of temporary directory during unit tests")
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("create playlist db directory: %w", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite db: %w", err)
	}

	if _, err := db.Exec("PRAGMA journal_mode=WAL;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set wal journal mode: %w", err)
	}
	if _, err := db.Exec("PRAGMA busy_timeout=5000;"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set busy timeout: %w", err)
	}

	createTableQuery := `
CREATE TABLE IF NOT EXISTS backup_tracks (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    artist TEXT NOT NULL DEFAULT '',
    duration_ns INTEGER NOT NULL DEFAULT 0,
    thumbnail_url TEXT NOT NULL DEFAULT '',
    webpage_url TEXT NOT NULL DEFAULT '',
    stream_url TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'youtube',
    requester TEXT NOT NULL DEFAULT 'Backup Playlist',
    discovered_by TEXT NOT NULL DEFAULT '',
    added_at INTEGER NOT NULL DEFAULT 0,
    sort_order INTEGER NOT NULL DEFAULT 0,
    removed INTEGER NOT NULL DEFAULT 0
);`
	if _, err := db.Exec(createTableQuery); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("create backup_tracks table: %w", err)
	}

	if err := ensureBackupTracksColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate backup_tracks schema: %w", err)
	}
	if err := ensureBackupTracksIndexes(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("create backup_tracks indexes: %w", err)
	}

	p := &PlaylistDB{db: db}
	_, _ = p.MigrateFromJSONIfEmpty()
	return p, nil
}

// ensureBackupTracksIndexes deduplicates legacy rows with identical non-empty webpage_url values
// and enforces uniqueness via a partial SQLite unique index.
func ensureBackupTracksIndexes(db *sql.DB) error {
	dedupeQuery := `
DELETE FROM backup_tracks
WHERE webpage_url != ''
  AND rowid NOT IN (
      SELECT rowid FROM (
          SELECT rowid, ROW_NUMBER() OVER (PARTITION BY webpage_url ORDER BY removed ASC, sort_order ASC, rowid ASC) AS rn
          FROM backup_tracks
          WHERE webpage_url != ''
      ) WHERE rn = 1
  );`
	if _, err := db.Exec(dedupeQuery); err != nil {
		return err
	}
	_, err := db.Exec(`
CREATE UNIQUE INDEX IF NOT EXISTS idx_backup_tracks_webpage_url
ON backup_tracks(webpage_url)
WHERE webpage_url != '';`)
	return err
}

// ensureBackupTracksColumns adds newer schema columns to existing SQLite databases.
func ensureBackupTracksColumns(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(backup_tracks)")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	hasDiscoveredBy := false
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return err
		}
		if strings.EqualFold(name, "discovered_by") {
			hasDiscoveredBy = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !hasDiscoveredBy {
		if _, err := db.Exec("ALTER TABLE backup_tracks ADD COLUMN discovered_by TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	return nil
}

func cleanDiscoveredBy(name string) string {
	cleaned := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@"))
	if strings.EqualFold(cleaned, "Backup Playlist") {
		return ""
	}
	return cleaned
}

// Close closes the underlying SQLite database connection.
func (p *PlaylistDB) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.db == nil {
		return nil
	}
	err := p.db.Close()
	p.db = nil
	return err
}

// MigrateFromJSONIfEmpty populates the SQLite database from backup_playlist.json
// if backup_tracks is currently empty.
func (p *PlaylistDB) MigrateFromJSONIfEmpty() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	var count int
	if err := p.db.QueryRow("SELECT COUNT(*) FROM backup_tracks").Scan(&count); err != nil {
		return 0, fmt.Errorf("count backup tracks: %w", err)
	}
	if count > 0 {
		return 0, nil
	}

	cached, err := LoadBackupPlaylistCache()
	if err != nil || len(cached) == 0 {
		return 0, nil
	}

	tx, err := p.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin migration tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`
INSERT OR REPLACE INTO backup_tracks (
    id, title, artist, duration_ns, thumbnail_url, webpage_url, stream_url,
    source, requester, discovered_by, added_at, sort_order, removed
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`)
	if err != nil {
		return 0, fmt.Errorf("prepare insert track: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	seenIDs := make(map[string]struct{})
	seenWebpage := make(map[string]struct{})
	inserted := 0
	for _, t := range cached {
		if t == nil {
			continue
		}
		webpageURL := strings.TrimSpace(t.WebpageURL)
		streamURL := strings.TrimSpace(t.StreamURL)
		id := strings.TrimSpace(t.ID)
		if id == "" {
			id = streamURL
			if id == "" {
				id = webpageURL
			}
		}
		if id == "" {
			continue
		}
		if _, dup := seenIDs[id]; dup {
			continue
		}
		if webpageURL != "" {
			if _, dup := seenWebpage[webpageURL]; dup {
				continue
			}
			seenWebpage[webpageURL] = struct{}{}
		}
		seenIDs[id] = struct{}{}

		source := "youtube"
		if streamURL != "" && !strings.HasPrefix(strings.ToLower(streamURL), "http") {
			source = "local"
		}
		requester := strings.TrimSpace(t.Requester)
		if requester == "" {
			requester = "Backup Playlist"
		}
		discoveredBy := cleanDiscoveredBy(t.DiscoveredBy)
		addedAt := t.AddedAt.UnixNano()
		if addedAt <= 0 {
			addedAt = time.Now().UnixNano()
		}
		inserted++
		sortOrder := inserted

		_, err := stmt.Exec(
			id,
			t.Title,
			t.Artist,
			t.Duration.Nanoseconds(),
			t.ThumbnailURL,
			webpageURL,
			streamURL,
			source,
			requester,
			discoveredBy,
			addedAt,
			sortOrder,
		)
		if err != nil {
			return 0, fmt.Errorf("insert migrated track %s: %w", id, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit migration tx: %w", err)
	}
	return inserted, nil
}

// LoadActiveBackupTracks queries all active (removed = 0) backup tracks ordered by sort_order and added_at.
func (p *PlaylistDB) LoadActiveBackupTracks() ([]*Track, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	rows, err := p.db.Query(`
		SELECT id, title, artist, duration_ns, thumbnail_url, webpage_url, stream_url, requester, discovered_by, added_at
		FROM backup_tracks
		WHERE removed = 0
		ORDER BY sort_order ASC, added_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query active backup tracks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var tracks []*Track
	for rows.Next() {
		var (
			id, title, artist, thumb, webpage, stream, req, discoveredBy string
			durationNs, addedAtNs                                        int64
		)
		if err := rows.Scan(&id, &title, &artist, &durationNs, &thumb, &webpage, &stream, &req, &discoveredBy, &addedAtNs); err != nil {
			return nil, fmt.Errorf("scan backup track: %w", err)
		}
		var addedAt time.Time
		if addedAtNs > 0 {
			addedAt = time.Unix(0, addedAtNs)
		}
		tracks = append(tracks, &Track{
			ID:           id,
			Title:        title,
			Artist:       artist,
			Duration:     time.Duration(durationNs),
			ThumbnailURL: thumb,
			WebpageURL:   webpage,
			StreamURL:    stream,
			Requester:    req,
			DiscoveredBy: discoveredBy,
			IsBackup:     true,
			AddedAt:      addedAt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backup tracks: %w", err)
	}
	if tracks == nil {
		tracks = []*Track{}
	}
	return tracks, nil
}

// AddTrack inserts or updates a track in the backup playlist, ensuring it is active (removed = 0).
func (p *PlaylistDB) AddTrack(track *Track) error {
	if track == nil {
		return errors.New("track cannot be nil")
	}

	webpageURL := strings.TrimSpace(track.WebpageURL)
	streamURL := strings.TrimSpace(track.StreamURL)
	id := strings.TrimSpace(track.ID)
	if id == "" {
		id = streamURL
		if id == "" {
			id = webpageURL
		}
	}
	if id == "" {
		return errors.New("track ID or URL is required")
	}

	source := "youtube"
	if streamURL != "" && !strings.HasPrefix(strings.ToLower(streamURL), "http") {
		source = "local"
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if webpageURL != "" {
		var existingID string
		if err := p.db.QueryRow("SELECT id FROM backup_tracks WHERE webpage_url = ? LIMIT 1", webpageURL).Scan(&existingID); err == nil && existingID != "" {
			id = existingID
		}
	}

	var nextOrder int
	if err := p.db.QueryRow("SELECT COALESCE(MAX(sort_order), 0) + 1 FROM backup_tracks").Scan(&nextOrder); err != nil {
		return fmt.Errorf("get next sort order: %w", err)
	}

	requester := strings.TrimSpace(track.Requester)
	if requester == "" {
		requester = "Backup Playlist"
	}
	discoveredBy := cleanDiscoveredBy(track.DiscoveredBy)
	addedAt := track.AddedAt.UnixNano()
	if addedAt <= 0 {
		addedAt = time.Now().UnixNano()
	}

	query := `
INSERT INTO backup_tracks (
    id, title, artist, duration_ns, thumbnail_url, webpage_url, stream_url,
    source, requester, discovered_by, added_at, sort_order, removed
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT(id) DO UPDATE SET
    title = excluded.title,
    artist = excluded.artist,
    duration_ns = excluded.duration_ns,
    thumbnail_url = excluded.thumbnail_url,
    webpage_url = excluded.webpage_url,
    stream_url = excluded.stream_url,
    source = excluded.source,
    discovered_by = CASE WHEN backup_tracks.removed = 1 THEN excluded.discovered_by ELSE backup_tracks.discovered_by END,
    removed = 0`

	_, err := p.db.Exec(query,
		id,
		track.Title,
		track.Artist,
		track.Duration.Nanoseconds(),
		track.ThumbnailURL,
		webpageURL,
		streamURL,
		source,
		requester,
		discoveredBy,
		addedAt,
		nextOrder,
	)
	if err != nil {
		return fmt.Errorf("upsert track: %w", err)
	}
	return nil
}

// ImportTracks imports multiple tracks. If replace is true, existing tracks are cleared first.
// Any existing tracks with removed = 1 are skipped.
func (p *PlaylistDB) ImportTracks(tracks []*Track, replace bool) (int, int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	tx, err := p.db.Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("begin import tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if replace {
		if _, err := tx.Exec("DELETE FROM backup_tracks"); err != nil {
			return 0, 0, fmt.Errorf("delete backup tracks: %w", err)
		}
	}

	existingMap := make(map[string]int)
	rows, err := tx.Query("SELECT id, webpage_url, stream_url, removed FROM backup_tracks")
	if err != nil {
		return 0, 0, fmt.Errorf("query existing tracks: %w", err)
	}
	for rows.Next() {
		var id, webpage, stream string
		var removed int
		if err := rows.Scan(&id, &webpage, &stream, &removed); err != nil {
			_ = rows.Close()
			return 0, 0, fmt.Errorf("scan existing track: %w", err)
		}
		if id != "" {
			existingMap[id] = removed
		}
		if w := strings.TrimSpace(webpage); w != "" {
			existingMap[w] = removed
		}
		if s := strings.TrimSpace(stream); s != "" {
			existingMap[s] = removed
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, fmt.Errorf("iterate existing tracks: %w", err)
	}
	_ = rows.Close()

	var maxOrder int
	_ = tx.QueryRow("SELECT COALESCE(MAX(sort_order), 0) FROM backup_tracks").Scan(&maxOrder)

	stmt, err := tx.Prepare(`
INSERT INTO backup_tracks (
    id, title, artist, duration_ns, thumbnail_url, webpage_url, stream_url,
    source, requester, discovered_by, added_at, sort_order, removed
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`)
	if err != nil {
		return 0, 0, fmt.Errorf("prepare insert track: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	var added, skippedRemoved int
	for _, t := range tracks {
		if t == nil {
			continue
		}
		webpageURL := strings.TrimSpace(t.WebpageURL)
		streamURL := strings.TrimSpace(t.StreamURL)
		id := strings.TrimSpace(t.ID)
		if id == "" {
			id = streamURL
			if id == "" {
				id = webpageURL
			}
		}
		if id == "" {
			continue
		}

		// Check if existing
		rem, exists := existingMap[id]
		if !exists && webpageURL != "" {
			rem, exists = existingMap[webpageURL]
		}
		if !exists && streamURL != "" {
			rem, exists = existingMap[streamURL]
		}

		if exists {
			if rem == 1 {
				skippedRemoved++
			}
			continue
		}

		source := "youtube"
		if streamURL != "" && !strings.HasPrefix(strings.ToLower(streamURL), "http") {
			source = "local"
		}
		requester := strings.TrimSpace(t.Requester)
		if requester == "" {
			requester = "Backup Playlist"
		}
		discoveredBy := cleanDiscoveredBy(t.DiscoveredBy)
		addedAt := t.AddedAt.UnixNano()
		if addedAt <= 0 {
			addedAt = time.Now().UnixNano()
		}
		maxOrder++
		sortOrder := maxOrder

		_, err := stmt.Exec(
			id,
			t.Title,
			t.Artist,
			t.Duration.Nanoseconds(),
			t.ThumbnailURL,
			webpageURL,
			streamURL,
			source,
			requester,
			discoveredBy,
			addedAt,
			sortOrder,
		)
		if err != nil {
			return 0, 0, fmt.Errorf("insert track %s: %w", id, err)
		}

		existingMap[id] = 0
		if webpageURL != "" {
			existingMap[webpageURL] = 0
		}
		if streamURL != "" {
			existingMap[streamURL] = 0
		}
		added++
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit import tx: %w", err)
	}
	return added, skippedRemoved, nil
}

// RemoveTrack marks a track as removed (removed = 1) by its ID, webpage_url, or stream_url.
// If the track does not exist in the database, a tombstone is inserted so subsequent imports skip it.
func (p *PlaylistDB) RemoveTrack(idOrURL string) error {
	target := strings.TrimSpace(idOrURL)
	if target == "" {
		return nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	res, err := p.db.Exec("UPDATE backup_tracks SET removed = 1 WHERE id = ? OR webpage_url = ? OR stream_url = ?", target, target, target)
	if err != nil {
		return fmt.Errorf("remove track: %w", err)
	}

	ra, err := res.RowsAffected()
	if err == nil && ra == 0 {
		if _, err := p.db.Exec("INSERT OR IGNORE INTO backup_tracks (id, removed) VALUES (?, 1)", target); err != nil {
			return fmt.Errorf("insert tombstone: %w", err)
		}
	}
	return nil
}

// ClearAll deletes all tracks and tombstones from backup_tracks.
func (p *PlaylistDB) ClearAll() error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, err := p.db.Exec("DELETE FROM backup_tracks"); err != nil {
		return fmt.Errorf("clear backup tracks: %w", err)
	}
	return nil
}

// CountActive returns the number of active (removed = 0) backup tracks.
func (p *PlaylistDB) CountActive() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	var count int
	if err := p.db.QueryRow("SELECT COUNT(*) FROM backup_tracks WHERE removed = 0").Scan(&count); err != nil {
		return 0, fmt.Errorf("count active tracks: %w", err)
	}
	return count, nil
}

// NewLocalTrack validates a local audio file and returns a backup Track configured for local playback.
func NewLocalTrack(filePath string) (*Track, error) {
	cleaned := filepath.Clean(filePath)
	info, err := os.Stat(cleaned)
	if err != nil {
		return nil, fmt.Errorf("stat local file: %w", err)
	}
	if info.IsDir() {
		return nil, errors.New("local file path is a directory")
	}

	ext := strings.ToLower(filepath.Ext(cleaned))
	switch ext {
	case ".webm", ".opus", ".ogg", ".wav":
		// Supported audio format
	default:
		return nil, fmt.Errorf("unsupported audio file format %q (expected .webm, .opus, .ogg, or .wav)", ext)
	}

	base := filepath.Base(cleaned)
	baseWithoutExt := strings.TrimSuffix(base, filepath.Ext(base))

	return &Track{
		ID:         "local:" + cleaned,
		Title:      baseWithoutExt,
		Artist:     "Local File",
		StreamURL:  cleaned,
		WebpageURL: cleaned,
		IsBackup:   true,
		Requester:  "Backup Playlist",
		AddedAt:    time.Now(),
	}, nil
}
