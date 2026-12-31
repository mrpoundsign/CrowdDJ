# CrowdDJ Blood Rewrite Architecture (`v0.0.28`, Windows-First)

Complete feature breakdown and package map for rewriting CrowdDJ (`github.com/mrpoundsign/CrowdDJ`, rebased onto `main` @ `b3ab823` incl. PR #13 plugin event triggers) in Blood `v0.0.28`.

## Reference Assets
- **Go CrowdDJ source**: `/home/mrp/projects/CrowdDJ/{cmd,internal}/`
- **Go CrowdDJ docshots**: `/home/mrp/projects/CrowdDJ/docs/screenshots/` (`player-queue.png`, `player-history.png`, `player-unplayable.png`, `settings.png`, `connections.png`, `simulator.png`, `overlays-integrations.png`)
- **Blood TownCrier reference**: `/home/mrp/.gemini/antigravity/worktrees/TownCrier/rewrite_towncrier_blood/blood/`
- **Go TownCrier plugin proto**: `/home/mrp/projects/TownCrier/proto/plugin/v1/*.proto` and `pkg/pluginsdk/framing.go`

## Package DAG (13 Members)

| Blood Package | Go Source Equivalent | Responsibility |
|---|---|---|
| `cdj-config` | `internal/config/config.go`, `internal/media/track.go`, `internal/logging/logger.go` | Shared `Track` (incl. PR #13 `Origin*` metadata), `Config`, `TwitchConfig`, `WebServerConfig`, `UpdateConfig`, JSON serde, `CROWDDJ_CONFIG_DIR`, atomic temp+rename save, legacy migration, role hierarchy, ban/blacklist/tag checks, structured logger. |
| `cdj-secrets` | `internal/secrets/keyring.go` | Windows Credential Manager (`advapi32` `CredWriteW`/`CredReadW`/`CredDeleteW`, prefix `CrowdDJ/`, **chunked up to 64 KiB** for YouTube cookies) + Linux `libsecret-1` dlopen + memory test store. |
| `cdj-tls` | (adapted from `tc-tls`) | OS-native TLS 1.2/1.3 (Windows Schannel, Linux OpenSSL 3 `dlopen`), HTTP/1.1 + HTTPS/1.1 client with arbitrary headers, redirects (5 hops), chunked decoding, streaming Range/ALR body reader, and RFC 6455 WebSocket-over-TLS. |
| `cdj-queue` | `internal/queue/{manager.go,voteskip.go}` | `QueueManager` (requests, approval queue, backup playlist, history max 100, `AddRequest`, `AddStreamerRequest`, `Approve`, `Reject`, `RemoveRequest`, `RemoveUserLastRequest`, `BumpToTop`, `ClearRequests`, `SetBackupPlaylist`, `RemoveBackupTrack`, `HasBackupTrack`, `ShuffleBackup`, `NextTrack` -> `(Option<Track>, bool interrupt_backup)`, `SetCurrentTrack`, `DiscardCurrentTrack`, `GetUserActiveRequestCount`, `GetEstimatedWaitTime`, `NextUpTrack`, `Snapshot`) + `VoteSkip`. |
| `cdj-integrations` | `internal/streamdeck/installer.go`, `internal/towncrierlink/link.go` | Elgato Stream Deck plugin installer/version checker (`com.github.mrpoundsign.crowddj.sdPlugin`) + TownCrier native `.link.json` drop-in registration and `plugin.json` assurance. |
| `cdj-audio` | `internal/audio/{types.go,device.go,player.go,webm.go,mp4_aac.go,aac_windows.go,spectrum.go}` | 48 kHz stereo float32 playback (`winmm` on Windows, PulseAudio on Linux), device selection + hex matching, test chime synthesis, Hann 1024-pt Radix-2 FFT 12-band spectrum, pure-Blood WAV/EBML-WebM/Ogg/MP4 demuxers, Windows Media Foundation AAC MFT & `IMFSourceReader`, dynamic `opus.dll`/`libopus.so.0` Opus decoder, Windows shell helpers (`open_url`, `clipboard_set`, `pick_audio_file`, `single_instance`), strict `vol <= 0.0 => silence`. |
| `cdj-ytauth` | `internal/ytauth/{provider.go,provider_windows.go}` | `StoredCookie`, `CookieBundle` in `cdj-secrets` (`youtube_music_cookies`), `SAPISIDHASH` SHA-1 headers, `SABRFormat`/`SABRSession`, Windows Edge WebView2 COM bridge (`WebView2Loader.dll`) for interactive SignIn, hidden Refresh, cookie capture, and SABR extraction, Linux keyring/import fallback. |
| `cdj-media` | `internal/media/{filter.go,playlist_db.go,unplayable.go,cache.go,resolver.go,playlist.go,sabr.go,sabr_ump.go}` | Track filter (`EvaluateTrack`, music category, auto-filter 5k/25k/100k views, max duration, tags), `bsqlite` `crowddj.db` (`backup_tracks` + `discovered_by` + unique `webpage_url` index), `UnplayableStore` JSON, metadata cache, UMP/SABR streaming (`selectBestSABRFormat`), InnerTube `/player` + `/search` + `/browse` playlist pagination, direct Range/ALR streaming, local file tracks. |
| `cdj-platform` | `internal/platform/{command.go,twitch.go,oauth.go}` | Full `CommandProcessor` (`!sr`/`!songrequest`, `!song`, `!next`, `!when`, `!wrongsong`, `!voteskip`, Channel Points redemption, mod commands `!skip`, `!play`, `!pause`, `!stop`, `!stopafter`, `!vol`, `!clearqueue`, `!open`, `!close`, `!approve`, `!reject`, `!ban`, `!bump`, `!shuffle`), structured outcomes for PR #13 plugin triggers, Twitch Device Code OAuth + Helix, TLS IRC (`irc.chat.twitch.tv:6697`), EventSub WebSocket-over-TLS (`channel.channel_points_custom_reward_redemption.add`). |
| `cdj-ws` | `internal/ws/{server.go,overlay.go}` | Local HTTP/WS/SSE server (`127.0.0.1:8766`), constant-time Bearer/query auth, `GET /api/state`, `POST /api/control` (9 actions), `GET/POST /api/overlay/style`, `POST /api/overlay/test`, `GET /ws` (RFC 6455 JSON control + state + 12-band FFT spectrum), `GET /events` (SSE), `GET /overlay/nowplaying`, `GET /overlay/designer`. |
| `cdj-plugin` | `internal/plugin/{plugin.go,triggers.go,ui_adapter.go,visuals.go,overlay.go,overlays/now_playing.html}` | Exact 12-byte `TCRP` loopback TCP client (`TOWNCRIER_IPC_ADDR`, `TOWNCRIER_IPC_TOKEN`), Go `proto/plugin/v1` codecs + Blood `tc-proto` compatibility bridge, PR #13 full ownership (`SubscribedEvents`: `tts_lifecycle`, `mic_activity` only), all 8 actions + 144×144 SVG deck tiles, **all 9 Bot Automation plugin actions**, **all 16 `crowddj_*` custom triggers** with full `%token%` descriptors and origin metadata, dual TTS + Mic ducking ramps, declarative `ui.proto` tabs (`tab-player`, `tab-settings`, `tab-overlay`), and embedded `now_playing.html`. |
| `cdj-kit` | `internal/ui/theme.go` (adapted from `tc-kit`) | Dark Indigo Slate design tokens (`#12141A`, `#181B24`, `#1A1D26`, `#222634`, `#2D3347`, `#646CFF`, `#F0F2F5`, `#70788C`), CrowdDJ vector icons, buttons/tabs/pills/badges/cards/inputs/password/dropdown/slider/radio/checkbox/banner/confirm_modal/procedural cover art. |
| `cdj-desktop` | `cmd/crowddj/main.go`, `internal/ui/*.go` | Native desktop app (D3D12/DirectWrite on Windows, Vulkan/X11 on Linux), CLI flags (`--towncrier-plugin`, `--screenshot <out_dir>`, `--smoke`), all 5 primary tabs (Player w/ Queue/History/Unplayable, Settings, Connections, Chat Simulator, OBS & Stream Deck) + persistent top header & bottom player bar, live background workers, Windows PE icon/VERSIONINFO/SUBSYSTEM:WINDOWS, and `scripts/build-windows.{ps1,sh}`. |

## CLI Flags (`cdj-desktop`)
- (none): Open native desktop GUI window.
- `--towncrier-plugin`: Run headlessly as a TownCrier native subprocess plugin (`TCRP`).
- `--screenshot <out_dir>`: Render all 7 deterministic offline docshots (1280×860).
- `--smoke`: Execute headless end-to-end verification across config, queue, SQLite, commands, audio, WS server, and TCRP loopback.

## PR #13 Plugin Triggers (16 Total)
1. `crowddj_song_request` (unified: `queued`, `pending`, `not_found`, `rejected`)
2. `crowddj_song_requested`
3. `crowddj_request_pending`
4. `crowddj_request_rejected`
5. `crowddj_request_approved`
6. `crowddj_request_denied`
7. `crowddj_request_removed`
8. `crowddj_track_skipped`
9. `crowddj_track_failed`
10. `crowddj_vote_skip`
11. `crowddj_requests_toggled`
12. `crowddj_stop_after_current_triggered`
13. `crowddj_stop_after_current_changed`
14. `crowddj_track_started`
15. `crowddj_track_ended`
16. `crowddj_playback_stopped`

## PR #13 Bot Automation Actions (9 Exported)
`request_song`, `current_song`, `next_song`, `queue_info`, `when_song`, `remove_user_song`, `remove_song`, `clear_queue`, `vote_skip`.

## Docshot Targets (`1280×860`)
1. `player-queue.png`
2. `player-history.png`
3. `player-unplayable.png`
4. `settings.png`
5. `connections.png`
6. `simulator.png`
7. `overlays-integrations.png`
