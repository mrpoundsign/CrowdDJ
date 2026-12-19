package media

import (
	"fmt"
	"time"
)

// Track represents a resolved audio track in the media request queue or backup playlist.
type Track struct {
	ID            string        `json:"id"`
	Title         string        `json:"title"`
	Artist        string        `json:"artist"`
	Duration      time.Duration `json:"duration"`
	ThumbnailURL  string        `json:"thumbnail_url"`
	WebpageURL    string        `json:"webpage_url"`
	StreamURL     string        `json:"stream_url,omitempty"`
	Requester     string        `json:"requester"`
	RequesterRole string        `json:"requester_role"`
	DiscoveredBy  string        `json:"discovered_by,omitempty"`
	IsBackup      bool          `json:"is_backup"`
	Paid          bool          `json:"paid"`
	Category      string        `json:"category"`
	ViewCount     int64         `json:"view_count"`
	LikeCount     int64         `json:"like_count"`
	Tags          []string      `json:"tags"`
	AddedAt       time.Time     `json:"added_at"`

	// Optional TownCrier origin metadata for deferred plugin triggers (approval, start, skip, fail).
	OriginPlatform     string `json:"origin_platform,omitempty"`
	OriginChannel      string `json:"origin_channel,omitempty"`
	OriginUserID       string `json:"origin_user_id,omitempty"`
	OriginDisplayName  string `json:"origin_display_name,omitempty"`
	OriginMessageID    string `json:"origin_message_id,omitempty"`
	OriginRewardID     string `json:"origin_reward_id,omitempty"`
	OriginRewardTitle  string `json:"origin_reward_title,omitempty"`
	OriginRedemptionID string `json:"origin_redemption_id,omitempty"`
	RequestQuery       string `json:"request_query,omitempty"`
}

// DurationString formats the track duration as MM:SS or HH:MM:SS.
func (t *Track) DurationString() string {
	if t == nil {
		return "00:00"
	}
	s := max(int(t.Duration.Seconds()), 0)
	hrs := s / 3600
	mins := (s % 3600) / 60
	secs := s % 60
	if hrs > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", hrs, mins, secs)
	}
	return fmt.Sprintf("%02d:%02d", mins, secs)
}

// FormatTime formats a duration in seconds into MM:SS.
func FormatTime(d time.Duration) string {
	s := max(int(d.Seconds()), 0)
	hrs := s / 3600
	mins := (s % 3600) / 60
	secs := s % 60
	if hrs > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", hrs, mins, secs)
	}
	return fmt.Sprintf("%02d:%02d", mins, secs)
}
