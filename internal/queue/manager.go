package queue

import (
	"errors"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
)

var (
	ErrQueueFull          = errors.New("the request queue is full")
	ErrUserLimitReached   = errors.New("you have reached your maximum active song requests")
	ErrTrackNotFound      = errors.New("track not found")
	ErrRequestsDisabled   = errors.New("song requests are currently closed")
	ErrUserLevelTooLow    = errors.New("your chat user level does not meet the minimum required for song requests")
)

// QueueSnapshot provides a point-in-time immutable copy of the player state and queues.
type QueueSnapshot struct {
	CurrentTrack      *media.Track   `json:"current_track"`
	IsPlayingBackup   bool           `json:"is_playing_backup"`
	RequestQueue      []*media.Track `json:"request_queue"`
	BackupQueue       []*media.Track `json:"backup_queue"`
	BackupIndex       int            `json:"backup_index"`
	ApprovalQueue     []*media.Track `json:"approval_queue"`
	History           []*media.Track `json:"history"`
	TotalRequestCount int            `json:"total_request_count"`
	TotalBackupCount  int            `json:"total_backup_count"`
}

// Manager coordinates the active request queue, backup playlist, approvals, and history.
type Manager struct {
	mu sync.RWMutex

	requests        []*media.Track
	backup          []*media.Track
	backupIndex     int
	approval        []*media.Track
	history         []*media.Track
	currentTrack    *media.Track
	isPlayingBackup bool

	cfg *config.Config
	rng *rand.Rand
}

// NewManager creates a queue manager configured with cfg.
func NewManager(cfg *config.Config) *Manager {
	return &Manager{
		requests: make([]*media.Track, 0),
		backup:   make([]*media.Track, 0),
		approval: make([]*media.Track, 0),
		history:  make([]*media.Track, 0),
		cfg:      cfg,
		rng:      rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

// AddRequest validates and enqueues a new viewer request.
func (m *Manager) AddRequest(track *media.Track, requesterRoles []string) (pos int, needsApproval bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 1. Check if requests are open
	if !m.cfg.AcceptingRequests {
		return 0, false, ErrRequestsDisabled
	}

	// 2. Check user level requirement
	if !config.MeetsUserLevel(requesterRoles, m.cfg.MinimumUserLevel) {
		return 0, false, ErrUserLevelTooLow
	}

	// 3. Check queue size limit
	if m.cfg.QueueLimit > 0 && len(m.requests) >= m.cfg.QueueLimit {
		return 0, false, ErrQueueFull
	}

	// 4. Check user active request limit (exempt roles bypass)
	isExempt := track.Paid || config.MeetsUserLevel(requesterRoles, m.cfg.ExemptUserLevel)
	if !isExempt {
		userCount := 0
		userClean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(track.Requester), "@"))
		for _, req := range m.requests {
			if strings.ToLower(strings.TrimPrefix(strings.TrimSpace(req.Requester), "@")) == userClean {
				userCount++
			}
		}
		if m.cfg.MaxFreeRequestsPerUser > 0 && userCount >= m.cfg.MaxFreeRequestsPerUser {
			return 0, false, ErrUserLimitReached
		}
	}

	track.IsBackup = false
	track.AddedAt = time.Now()

	// 5. Approval Queue check
	if m.cfg.ApproveRequestsFirst && !track.Paid {
		m.approval = append(m.approval, track)
		return len(m.approval), true, nil
	}

	// 6. Direct addition to active request queue
	m.requests = append(m.requests, track)
	return len(m.requests), false, nil
}

// AddStreamerRequest directly enqueues a track from the streamer UI into the active request queue,
// bypassing viewer request gates (AcceptingRequests, QueueLimit, approval queue, and user limits).
func (m *Manager) AddStreamerRequest(track *media.Track) int {
	m.mu.Lock()
	defer m.mu.Unlock()

	if track.Requester == "" {
		track.Requester = "Streamer"
	}
	if track.RequesterRole == "" {
		track.RequesterRole = config.UserLevelBroadcaster
	}
	track.Paid = true
	track.IsBackup = false
	track.AddedAt = time.Now()

	m.requests = append(m.requests, track)
	return len(m.requests)
}

// AddBackupTrack manually adds a track to the backup playlist.
func (m *Manager) AddBackupTrack(track *media.Track) {
	m.mu.Lock()
	defer m.mu.Unlock()
	track.IsBackup = true
	if track.Requester == "" {
		track.Requester = "Backup Playlist"
	}
	m.backup = append(m.backup, track)
}

// Approve moves a track from the approval queue to the request queue.
func (m *Manager) Approve(trackID string) (*media.Track, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, t := range m.approval {
		if t.ID == trackID {
			m.approval = append(m.approval[:i], m.approval[i+1:]...)
			m.requests = append(m.requests, t)
			return t, nil
		}
	}
	return nil, ErrTrackNotFound
}

// Reject drops a track from the approval queue.
func (m *Manager) Reject(trackID string) (*media.Track, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, t := range m.approval {
		if t.ID == trackID {
			m.approval = append(m.approval[:i], m.approval[i+1:]...)
			return t, nil
		}
	}
	return nil, ErrTrackNotFound
}

// RemoveRequest removes a track from the active request queue.
func (m *Manager) RemoveRequest(trackID string) (*media.Track, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, t := range m.requests {
		if t.ID == trackID {
			m.requests = append(m.requests[:i], m.requests[i+1:]...)
			return t, nil
		}
	}
	return nil, ErrTrackNotFound
}

// RemoveUserLastRequest removes the most recent request made by a specific user (!wrongsong).
func (m *Manager) RemoveUserLastRequest(username string) (*media.Track, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	userClean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
	for i := len(m.requests) - 1; i >= 0; i-- {
		t := m.requests[i]
		if strings.ToLower(strings.TrimPrefix(strings.TrimSpace(t.Requester), "@")) == userClean {
			m.requests = append(m.requests[:i], m.requests[i+1:]...)
			return t, nil
		}
	}
	return nil, ErrTrackNotFound
}

// BumpToTop moves an existing requested track to position 0 (next up).
func (m *Manager) BumpToTop(trackID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, t := range m.requests {
		if t.ID == trackID {
			if i == 0 {
				return nil
			}
			m.requests = append(m.requests[:i], m.requests[i+1:]...)
			m.requests = append([]*media.Track{t}, m.requests...)
			return nil
		}
	}
	return ErrTrackNotFound
}

// ClearRequests empties the entire active request queue.
func (m *Manager) ClearRequests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := len(m.requests)
	m.requests = m.requests[:0]
	return count
}

// SetBackupPlaylist replaces the backup tracks and optionally shuffles them.
// Skips nil tracks and blacklisted tracks, making shallow copies of each valid track.
func (m *Manager) SetBackupPlaylist(tracks []*media.Track, shuffle bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	filtered := make([]*media.Track, 0, len(tracks))
	for _, t := range tracks {
		if t == nil {
			continue
		}
		if m.cfg != nil && m.cfg.IsVideoBlacklisted(t.ID, t.WebpageURL) {
			continue
		}
		cp := *t
		cp.IsBackup = true
		if cp.Requester == "" {
			cp.Requester = "Backup Playlist"
		}
		filtered = append(filtered, &cp)
	}

	m.backup = filtered
	m.backupIndex = 0

	if shuffle && len(m.backup) > 1 {
		m.rng.Shuffle(len(m.backup), func(i, j int) {
			m.backup[i], m.backup[j] = m.backup[j], m.backup[i]
		})
	}

	if m.currentTrack != nil && m.currentTrack.IsBackup && len(m.backup) > 1 && m.backup[0].ID == m.currentTrack.ID {
		m.backupIndex = 1
	}
}

// RemoveBackupTrack removes any track in the backup playlist matching trackID (or URL).
// Decrements backupIndex for each removed element whose index < backupIndex,
// and clamps backupIndex to [0, len(m.backup)-1] (or 0 if empty).
func (m *Manager) RemoveBackupTrack(trackID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	if trackID == "" || len(m.backup) == 0 {
		return false
	}

	newBackup := make([]*media.Track, 0, len(m.backup))
	removed := false

	for i, t := range m.backup {
		match := false
		if t != nil {
			if t.ID == trackID || (t.ID == "" && t.WebpageURL == trackID) || (trackID != "" && t.WebpageURL == trackID) {
				match = true
			}
		}
		if match {
			removed = true
			if i < m.backupIndex {
				m.backupIndex--
			}
		} else {
			newBackup = append(newBackup, t)
		}
	}

	if !removed {
		return false
	}

	m.backup = newBackup
	if len(m.backup) == 0 {
		m.backupIndex = 0
	} else {
		if m.backupIndex < 0 {
			m.backupIndex = 0
		} else if m.backupIndex >= len(m.backup) {
			m.backupIndex = len(m.backup) - 1
		}
	}
	return true
}

// HasBackupTrack reports whether trackID exists in the backup playlist.
func (m *Manager) HasBackupTrack(trackID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if trackID == "" {
		return false
	}
	for _, t := range m.backup {
		if t != nil && t.ID == trackID {
			return true
		}
	}
	return false
}

// ShuffleBackup randomizes the backup playlist tracks.
func (m *Manager) ShuffleBackup() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.backup) > 1 {
		m.rng.Shuffle(len(m.backup), func(i, j int) {
			m.backup[i], m.backup[j] = m.backup[j], m.backup[i]
		})
		m.backupIndex = 0
	}
}

// NextTrack determines the next song to play.
// Returns the next track, and whether playing this track requires interrupting
// a currently playing backup track (when requests_cut_in is true).
func (m *Manager) NextTrack() (next *media.Track, interruptBackup bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// If there are viewer requests, they always take priority
	if len(m.requests) > 0 {
		t := m.requests[0]
		m.requests = m.requests[1:]
		interrupt := m.isPlayingBackup && m.cfg.RequestsCutIn
		return t, interrupt
	}

	// Otherwise, fallback to backup playlist
	if len(m.backup) > 0 {
		if m.backupIndex >= len(m.backup) {
			// Loop backup playlist
			m.backupIndex = 0
			if m.cfg.ShuffleBackup && len(m.backup) > 1 {
				m.rng.Shuffle(len(m.backup), func(i, j int) {
					m.backup[i], m.backup[j] = m.backup[j], m.backup[i]
				})
			}
		}
		t := m.backup[m.backupIndex]
		m.backupIndex++
		return t, false
	}

	return nil, false
}

// SetCurrentTrack updates the currently playing track and pushes previous track to history.
func (m *Manager) SetCurrentTrack(track *media.Track) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.currentTrack != nil {
		// Prepend to history (most recent first, up to 100 tracks)
		m.history = append([]*media.Track{m.currentTrack}, m.history...)
		if len(m.history) > 100 {
			m.history = m.history[:100]
		}
	}

	m.currentTrack = track
	if track != nil {
		m.isPlayingBackup = track.IsBackup
	} else {
		m.isPlayingBackup = false
	}
}

// DiscardCurrentTrack clears currentTrack and isPlayingBackup without pushing currentTrack to history.
func (m *Manager) DiscardCurrentTrack() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.currentTrack = nil
	m.isPlayingBackup = false
}

// CurrentTrack returns the currently playing track.
func (m *Manager) CurrentTrack() *media.Track {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.currentTrack
}

// GetUserActiveRequestCount returns how many requests this user currently has in queue.
func (m *Manager) GetUserActiveRequestCount(username string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()

	userClean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
	count := 0
	for _, t := range m.requests {
		if strings.ToLower(strings.TrimPrefix(strings.TrimSpace(t.Requester), "@")) == userClean {
			count++
		}
	}
	return count
}

// GetEstimatedWaitTime returns queue index and estimated wait time for the user's next scheduled song.
func (m *Manager) GetEstimatedWaitTime(username string) (pos int, wait time.Duration, track *media.Track, found bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	userClean := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
	totalWait := time.Duration(0)

	// Add remaining time on current track if playing
	if m.currentTrack != nil {
		totalWait += m.currentTrack.Duration
	}

	for i, t := range m.requests {
		if strings.ToLower(strings.TrimPrefix(strings.TrimSpace(t.Requester), "@")) == userClean {
			return i + 1, totalWait, t, true
		}
		totalWait += t.Duration
	}
	return 0, 0, nil, false
}

// NextUpTrack returns the upcoming track in the request queue or backup playlist without advancing.
func (m *Manager) NextUpTrack() *media.Track {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if len(m.requests) > 0 {
		return m.requests[0]
	}
	if len(m.backup) > 0 {
		idx := m.backupIndex
		if idx >= len(m.backup) {
			idx = 0
		}
		return m.backup[idx]
	}
	return nil
}

// Snapshot returns a copy of the current state for UI rendering.
func (m *Manager) Snapshot() QueueSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()

	reqCopy := make([]*media.Track, len(m.requests))
	copy(reqCopy, m.requests)

	backCopy := make([]*media.Track, len(m.backup))
	copy(backCopy, m.backup)

	appCopy := make([]*media.Track, len(m.approval))
	copy(appCopy, m.approval)

	histCopy := make([]*media.Track, len(m.history))
	copy(histCopy, m.history)

	return QueueSnapshot{
		CurrentTrack:      m.currentTrack,
		IsPlayingBackup:   m.isPlayingBackup,
		RequestQueue:      reqCopy,
		BackupQueue:       backCopy,
		BackupIndex:       m.backupIndex,
		ApprovalQueue:     appCopy,
		History:           histCopy,
		TotalRequestCount: len(reqCopy),
		TotalBackupCount:  len(backCopy),
	}
}
