package queue

import (
	"strings"
	"sync"
)

// VoteSkip tracks chatter votes to skip the currently playing track.
type VoteSkip struct {
	mu             sync.Mutex
	currentTrackID string
	voters         map[string]struct{}
}

// NewVoteSkip creates a new VoteSkip tracker.
func NewVoteSkip() *VoteSkip {
	return &VoteSkip{
		voters: make(map[string]struct{}),
	}
}

// Reset clears recorded votes for a new track.
func (v *VoteSkip) Reset(trackID string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.currentTrackID = trackID
	v.voters = make(map[string]struct{})
}

// CastVote records a vote from username for trackID.
// Returns: current vote count, required votes, and whether skip condition was triggered.
func (v *VoteSkip) CastVote(trackID, username string, votesRequired int) (int, int, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()

	cleanUser := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(username), "@"))
	if cleanUser == "" {
		return len(v.voters), votesRequired, false
	}

	// If track changed, reset tracker
	if trackID != v.currentTrackID {
		v.currentTrackID = trackID
		v.voters = make(map[string]struct{})
	}

	v.voters[cleanUser] = struct{}{}
	votes := len(v.voters)
	needed := votesRequired
	if needed < 1 {
		needed = 1
	}

	triggered := votes >= needed
	return votes, needed, triggered
}

// VoterCount returns the number of unique votes cast for the current track.
func (v *VoteSkip) VoterCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.voters)
}
