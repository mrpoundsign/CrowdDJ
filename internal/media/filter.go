package media

import (
	"fmt"
	"strings"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

// FilterResult holds the outcome of evaluating a track against stream filters.
type FilterResult struct {
	Allowed bool
	Reason  string
}

// IsMusicCategory reports whether a YouTube video category corresponds to Music.
func IsMusicCategory(category string) bool {
	catLower := strings.ToLower(strings.TrimSpace(category))
	return catLower == "music" || strings.Contains(catLower, "music")
}

// EvaluateTrack verifies whether track meets all configured content filters and limits.
func EvaluateTrack(track *Track, cfg *config.Config) FilterResult {
	if track == nil {
		return FilterResult{Allowed: false, Reason: "invalid track"}
	}

	// 1. Check user ban
	if cfg.IsUserBanned(track.Requester) {
		return FilterResult{Allowed: false, Reason: fmt.Sprintf("user @%s is banned from requesting songs", track.Requester)}
	}

	// 2. Check video blacklist
	if cfg.IsVideoBlacklisted(track.ID, track.WebpageURL) {
		return FilterResult{Allowed: false, Reason: "this video is blacklisted"}
	}

	// 3. Check max free duration (exempt if paid or requester is exempt role)
	isExempt := track.Paid || (track.RequesterRole != "" && config.MeetsUserLevel([]string{track.RequesterRole}, cfg.ExemptUserLevel))
	if !isExempt {
		maxDur := cfg.MaxFreeDuration()
		if maxDur > 0 && track.Duration > maxDur {
			return FilterResult{
				Allowed: false,
				Reason:  fmt.Sprintf("song duration (%s) exceeds maximum allowed duration (%s)", track.DurationString(), FormatTime(maxDur)),
			}
		}
	}

	// 4. Check "Limit to music"
	if cfg.LimitToMusic {
		if strings.TrimSpace(track.Category) != "" && !IsMusicCategory(track.Category) {
			return FilterResult{
				Allowed: false,
				Reason:  fmt.Sprintf("video category %q is not in YouTube's Music category", track.Category),
			}
		}
	}

	// 5. Auto Filter views thresholds
	switch strings.ToLower(cfg.AutoFilter) {
	case config.AutoFilterLow:
		if track.ViewCount > 0 && track.ViewCount < 5000 {
			return FilterResult{Allowed: false, Reason: fmt.Sprintf("video views (%d) below minimum threshold (5,000)", track.ViewCount)}
		}
	case config.AutoFilterMedium:
		if track.ViewCount > 0 && track.ViewCount < 25000 {
			return FilterResult{Allowed: false, Reason: fmt.Sprintf("video views (%d) below medium threshold (25,000)", track.ViewCount)}
		}
	case config.AutoFilterHigh:
		if track.ViewCount > 0 && track.ViewCount < 100000 {
			return FilterResult{Allowed: false, Reason: fmt.Sprintf("video views (%d) below high threshold (100,000)", track.ViewCount)}
		}
	}

	// 6. Check banned tags
	if hasBanned, tag := cfg.HasBannedTag(track.Tags); hasBanned {
		return FilterResult{Allowed: false, Reason: fmt.Sprintf("video contains banned tag %q", tag)}
	}

	return FilterResult{Allowed: true, Reason: "passed"}
}
