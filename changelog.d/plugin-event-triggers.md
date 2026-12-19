### Changed
- Handed full ownership of stream chat commands and Channel Point redemptions to TownCrier when CrowdDJ runs as a plugin (`OnEvent` no longer intercepts `message` or `redemption` events passively; `SubscribedEvents` is limited to `tts_lifecycle` and `mic_activity`).

### Added
- Exported TownCrier Bot Automation Plugin Actions (`request_song`, `current_song`, `next_song`, `queue_info`, `when_song`, `remove_user_song`, `remove_song`, `clear_queue`, `vote_skip`) returning `status`, `outcome`, `success`, `reason`, `reply`, queue counts, and track metadata in `UpdatedArgs`.
- Added a unified `crowddj_song_request` (**Song Request**) plugin trigger with `status` (`queued`, `pending`, `not_found`, `rejected`), `outcome`, `success`, `reason`, `reply`, `queuePosition`, `approvalPosition`, and full track/origin metadata so a single TownCrier action can reply whether a song was queued, not found, pending approval, or rejected.
- Added 10 additional `crowddj_*` lifecycle triggers (`crowddj_song_requested`, `crowddj_request_pending`, `crowddj_request_rejected`, `crowddj_request_approved`, `crowddj_request_denied`, `crowddj_request_removed`, `crowddj_track_skipped`, `crowddj_track_failed`, `crowddj_vote_skip`, `crowddj_requests_toggled`) and documented `%token%` variable descriptors across all 16 exported CrowdDJ triggers.
- Preserved originating platform, channel, user, message ID, and Channel Point reward/redemption metadata across CrowdDJ's request queue, approval queue, playback start, and skip/failure lifecycles.
