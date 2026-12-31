# Changelog

## [Unreleased]

---

## v0.5.1 — 2026-12-31

### Changed
- **Broader macOS Platform Support**: Lowered the macOS deployment target from `15.0` (Sequoia) to **`14.0` (Sonoma+)** (`MACOSX_DEPLOYMENT_TARGET=14.0` and `Info.plist` `LSMinimumSystemVersion`), while promoting `macos-26` to the primary CI/release runner with `macos-15` fallback (#15).
- **CI Cleanup**: Removed legacy Go lint and test gates from CI workflows now that CrowdDJ is fully rewritten in Blood `v0.0.28`, keeping Go setup strictly for packaging `CrowdDJ-Setup.exe` (#15).

### Fixed
- **macOS CI Stability**: Replaced a fixed `60ms` sleep in the `cdj-ws` loopback WebSocket test with a bounded `1s` poll loop (#15).

---

## v0.5.0 — 2026-12-30

### Added
- **Blood `v0.0.28` Native Rewrite (`blood/`)**:
  - Replaced the Go desktop & plugin application with a 13-package Blood `v0.0.28` workspace (`cdj-config`, `cdj-secrets`, `cdj-tls`, `cdj-queue`, `cdj-integrations`, `cdj-audio`, `cdj-ytauth`, `cdj-media`, `cdj-platform`, `cdj-ws`, `cdj-plugin`, `cdj-kit`, `cdj-desktop`) while retaining a slim Go `cmd/installer` wrapper (`appinstaller`) that packages the Blood `CrowdDJ.exe` into `CrowdDJ-Setup.exe`.
  - **Windows-First Native Backends**: Generation-versioned chunked Windows Credential Manager secrets (up to 64 KiB for YouTube cookies), Schannel TLS 1.2/1.3 (including post-handshake `SEC_I_RENEGOTIATE`) + HTTPS streaming/ALR (`Accept-Encoding: identity`) + RFC 6455 WebSocket, `winmm` 48 kHz stereo playback (strict `0.0` silence at 0% volume/mute/`NaN`), Media Foundation AAC MFT/`IMFSourceReader` + dynamic Opus decoding, WAV/WebM/Ogg/MP4 demuxers, 12-band FFT spectrum analysis, and a zero-DLL Edge WebView2 COM bridge discovering `EmbeddedBrowserWebView.dll` via EdgeUpdate registry.
  - **macOS Native Backends**: CoreAudio/AudioToolbox playback and decoding, Keychain secrets storage, and Network.framework TLS/HTTP transport.
  - **Native Desktop GUI (`cdj-kit`, `cdj-desktop`)**: Dark Indigo Slate UI matching CrowdDJ's layout across all views, plus `--screenshot`, `--smoke`, `--smoke-net`, and `--towncrier-plugin` CLI modes and Windows build/staging scripts (`blood/scripts/build-windows.sh`, `blood/scripts/build-windows-gui.ps1`).
  - **Live YouTube Search, Real Seeking & Low-RAM Streaming**: InnerTube `ANDROID_VR`, updated `IOS` (`21.02.3`), `ANDROID` (`20.10.38`), and `TVHTML5` (`7.20250923.13.00`) clients with `prefer_aac` format selection for stock Windows (no `opus.dll` required), streaming compressed AAC `AacTrackBuffer` with frame-accurate seeking (including while paused), live Chat Simulator YouTube search dispatching real async resolves, and manual-Stop re-queue preservation.
  - **Full TownCrier Plugin Parity (`--towncrier-plugin`)**: Exact 12-byte `TCRP` preamble, Go `proto/plugin/v1` and Blood `tc-proto` dual envelope bridge, 8 borderless 144×144 SVG deck tiles, dual TTS/mic ducking ramps, declarative `ui.proto` tabs, and embedded `now_playing.html`.
- **TownCrier Bot Automation Plugin Actions & Event Triggers (#13)**:
  - Exported 9 TownCrier Bot Automation Plugin Actions (`request_song`, `current_song`, `next_song`, `queue_info`, `when_song`, `remove_user_song`, `remove_song`, `clear_queue`, `vote_skip`) returning `status`, `outcome`, `success`, `reason`, `reply`, queue counts, and track metadata in `UpdatedArgs`.
  - Added the unified `crowddj_song_request` (**Song Request**) trigger with `status` (`queued`, `pending`, `not_found`, `rejected`), `outcome`, `success`, `reason`, `reply`, `queuePosition`, `approvalPosition`, and full track/origin metadata, plus 10 lifecycle triggers (`crowddj_song_requested`, `crowddj_request_pending`, `crowddj_request_rejected`, `crowddj_request_approved`, `crowddj_request_denied`, `crowddj_request_removed`, `crowddj_track_skipped`, `crowddj_track_failed`, `crowddj_vote_skip`, `crowddj_requests_toggled`) with `%token%` variable descriptors across all 16 CrowdDJ triggers.
  - Preserved originating platform, channel, user, message ID, and Channel Point reward/redemption metadata across the request queue, approval queue, playback start, and skip/failure lifecycles.
- **Stop After Current Song**:
  - Added a one-shot **Stop After Current Song** control across the standalone desktop transport bar (`After Song` / `Stopping After`), TownCrier embedded UI (`stop-after-btn`), local WebSocket/HTTP API (`stop_after_current` / `StateSnapshot.stop_after_current`), and moderator chat command (`!stopafter [on|off]`), keeping `RequestsCutIn` from interrupting an armed track (including on cued resume) and auto-disarming after the song finishes, fails, empties, or is manually stopped.
  - Added the TownCrier `stop_after_current` plugin action (with `toggle` / `enable` / `disable` parameter schema and reactive Obsidian Slate SVG deck tile) plus 5 triggers (`crowddj_stop_after_current_triggered`, `crowddj_stop_after_current_changed`, `crowddj_track_started`, `crowddj_track_ended`, and `crowddj_playback_stopped`), with `crowddj_track_started` firing only once audio playback actually begins.
- **Continuous Playback Session State & Overlay Visibility Mode**:
  - Tracked active playback session state (`playMode`) consistently across track transitions and retries in both desktop and TownCrier plugin modes so PoundControl tiles, transport buttons, and overlays stay in the Playing state instead of flashing paused/stopped between songs.
  - Added the **While Playing or Paused** OBS overlay visibility mode across the standalone overlay, TownCrier overlay widget, Style Designer, and Settings tab so the card can remain visible when paused while hiding when stopped.
- **Nightly Builds of `main` & Discord Release Notifications (`.github/workflows/nightly.yml`, `.github/workflows/release.yml`)**:
  - Added a scheduled (`23:30 UTC`) and manually dispatchable (`force` override) GitHub Actions workflow publishing rolling `nightly` pre-releases with consolidated SHA-256 checksums, SLSA OIDC provenance attestation, zero-downtime stale asset cleanup, and `DISCORD_WEBHOOK_URL` embed notifications on both tagged releases and nightly builds, plus `macos-15` to `macos-26` runner fallback and Node 24 action bumps.

### Changed
- **Cut Over Packaging & CI/CD to Blood `v0.0.28`**:
  - Switched desktop/plugin builds across Windows, Linux, and macOS to Blood `v0.0.28` and slimmed the Go module down to the Windows setup installer (`cmd/installer`), `assets`, `internal/streamdeck` installer, and `internal/towncrierlink`.
  - Handed full ownership of stream chat commands and Channel Point redemptions to TownCrier when CrowdDJ runs as a plugin (`OnEvent` no longer intercepts `message` or `redemption` passively; `SubscribedEvents` is limited to `tts_lifecycle` and `mic_activity`).
  - Bumped `plugin.json`, `FyneApp.toml` (Build 7), and all 13 Blood workspace packages to `0.5.0`.

### Fixed
- **YouTube Music SABR/UMP Audio Playback & Diet WebView2 (`cdj-ytauth`, `cdj-media`)**:
  - Hooked `window.fetch` and `XMLHttpRequest` in the hidden WebView2 resolver to capture signed-in YouTube Music SABR (`sabr=1`) `VideoPlaybackAbrRequest` payloads, `po_token`, `ustreamer_config`, and `audio/*` `adaptiveFormats` metadata while keeping the direct non-SABR `GET` fast-path intact.
  - Added pure UMP frame parsing, protobuf wire codec, and pull-on-demand audio-only SABR streaming preserving Premium 256kbps Opus (`774`) / AAC (`141`) → standard Opus (`251`) / AAC (`140`) priority, with raw binary protobuf POST transport and `X-Youtube-Client-Name` header alignment.
  - Added Diet WebView2 lean Chromium flags, disabled unused WebView2 UI settings, `MODE_SABR` subresource/ad/video blocking, session serialization (`g_session_lock`), `0x8007139F` fallback retry, and secret-free extraction diagnostics — cutting peak `msedgewebview2.exe` working set delta by ~240 MB (-35%) and cleanly returning to baseline on exit.
- **YouTube Text Search Category Lookup & `HTTP 403` Fast-Skip (`cdj-media`)**:
  - Added lenient `parse_player_category_only` / `fetch_video_category_web` so `UNPLAYABLE` `WEB` player responses still yield video categories for `limit_to_music` searches while metadata comes from `IOS` / `ANDROID` / `ANDROID_VR`.
  - Immediately broke out of candidate format loops on `HTTP 403` (before any bytes are emitted) instead of retrying all cliff-gated formats sequentially.

---

## v0.4.1 — 2026-12-07

### Fixed
- **Plugin Runtime Version Sync (`internal/plugin`, `build.sh`)**:
  - Replaced hardcoded `"1.0.0"` in `CrowdDJPlugin.Manifest()` with `internal/plugin.PluginVersion` injected via `-ldflags` and kept in sync with `plugin.json`, fixing the mismatch between the Browse Plugins installer (`0.4.0`) and the running plugin display (`v1.0.0`, which also triggered a false "Update Available" badge).
  - Defaulted `build.sh` `VERSION` from `FyneApp.toml` and removed the duplicate leading `v` prefix when injecting `internal/ui.AppVersion`.

### Changed
- **Release Metadata**:
  - Bumped `FyneApp.toml` to `0.4.1` (Build 6) and synced `plugin.json`, `PluginVersion`, and `AppVersion` constants to `0.4.1`.

---

## v0.4.0 — 2026-12-06

### Added
- **TownCrier Plugin Audio Output Device Selection (`internal/plugin`)**:
  - Added an **Audio Output Device** card in CrowdDJ's embedded TownCrier **Settings** tab with a device selector, **Refresh** button, and **Test** chime button (`set-card-audio`, `set-audio-device`, `set-audio-refresh`, `set-audio-test`), synced with TownCrier's plugin settings (`audio_device`).
  - Added a **Test Output Device** (`test_audio_device`) button in TownCrier **Settings → Plugins → CrowdDJ → Configure** to play CrowdDJ's harmonic test chime on the active output device.

### Fixed
- **Audio Device Enumeration & ID Matching (`internal/audio`, `internal/plugin`, `internal/ui`)**:
  - Trimmed trailing null bytes and whitespace from enumerated playback device names (`EnumeratePlaybackDevices`) and added `MatchHexDeviceIDStrings` for consistent device ID matching across standalone and plugin modes.
  - Resolved plugin output device selection by `AudioDeviceID` (with `" (System Default)"` suffix normalization) and added an explicit `"Default Audio Device"` entry to standalone UI dropdowns without triggering spurious device switches on refresh.

### Changed
- **Release Metadata**:
  - Bumped `FyneApp.toml` to `0.4.0` (Build 5) and synced `plugin.json` and `AppVersion` constants to `0.4.0`.

---

## v0.3.0 — 2026-12-05

### Added
- **TownCrier Microphone-Activity Music Ducking (`internal/plugin`)**:
  - Subscribed CrowdDJ's TownCrier plugin to `mic_activity` events (`OnMicActivity`) so music smoothly ducks whenever TownCrier detects microphone activity, even while TownCrier TTS or its own Mic Gate is off.
  - Added independent **Duck Music During Mic Activity** toggle and **Mic Ducked Volume (%)** slider in both CrowdDJ's **Settings** tab and TownCrier **Settings → Plugins** (`enable_mic_ducking`, `mic_duck_percent`), automatically applying the lower target volume when TTS and microphone ducking overlap.

### Fixed
- **In-Tab Ducking Settings Persistence (`internal/plugin/ui_adapter.go`)**:
  - Persisted ducking toggle and percentage slider changes made inside CrowdDJ's embedded TownCrier **Settings** tab back to TownCrier's plugin global settings store.

### Changed
- **Curated TownCrier Plugin Installer Support**:
  - Synced `plugin.json` version with the release version (required by TownCrier's curated installer manifest check).
  - macOS archives now also stage the raw `crowddj` binary beside `plugin.json` at the tar root so curated installs resolve the `darwin/*` binary.
  - Bumped `FyneApp.toml` to `0.3.0` (Build 4).

---

## v0.2.0 — 2026-11-27

### Added
- **Unified Canvas & Style Designer Integration (`overlay.widgets.v1`)**:
  - Migrated CrowdDJ's Now Playing OBS overlay to TownCrier's `overlay.widgets.v1` ABI (`TownCrier v0.2.0`) for native widget placement and styling inside TownCrier's Unified OBS Canvas (`/overlay`) and Visual Style Designer (`/overlay/designer`).

### Changed
- **Compressed Windows Setup Installer (`appinstaller@v0.2.0`) & Tooling**:
  - Switched `CrowdDJ-Setup.exe` to build-time zstd-compressed embedded payloads via `appinstaller@v0.2.0` (reducing installer size from ~65.0 MB to ~39.7 MB).
  - Migrated Windows executables to `go-winres` (icon, GUI DPI manifest, and version metadata) and added `.githooks/pre-commit` quality gates.

---

## v0.1.0 — 2026-11-26

### Added
- **TownCrier Native Plugin Integration**:
  - Added full integration with **TownCrier** (`proto/plugin/v1`) featuring a Declarative Native Fyne UI tab (`Queue`, `Now Playing`, `Search`, `Settings`), OBS **Now Playing** web overlay route, automatic TTS audio ducking coordination, and dynamic SVG tile actions exposed to **Elgato Stream Deck** and **PoundControl**.
  - Added drop-in `.link.json` plugin registration in `CrowdDJ-Setup.exe` (and clean uninstallation hooks) alongside an in-app **OBS & Stream Deck → TownCrier Integration** card.
- **YouTube Music (`WEB_REMIX`), Premium Streaming & Authenticated Playlists**:
  - Added YouTube Music `WEB_REMIX` search, embedded WebView2 YouTube Premium authentication/streaming, Media Foundation AAC playback, and authenticated InnerTube API support for private and YouTube Music playlists.
- **Backup Playlist Management, Attribution & Audio Visualizer**:
  - Added SQLite-backed backup playlist storage with `DiscoveredBy` viewer attribution, multi-playlist backlog queuing, type-ahead backup search without focus loss, **Unplayable** song tracking with **Re-queue All**, **Clear Backup Playlist** confirmation action, and a real-time FFT audio spectrum visualizer.

### Changed
- **One-Time Playlist Import & Unique Track Enforcement**:
  - Replaced startup background playlist auto-sync with explicit one-time YouTube / YouTube Music playlist imports (avoiding repeated background growth and stale playlist URLs) and enforced URL uniqueness via a SQLite partial unique index (`idx_backup_tracks_webpage_url`).
- **Licensing, Guided Installer & CI Pipeline**:
  - Adopted GNU Affero General Public License v3.0 (AGPL-3.0), upgraded `CrowdDJ-Setup.exe` to `appinstaller@v0.1.0` (remembering Elgato Stream Deck & TownCrier integration components across updates), and unified GitHub Actions CI & release builds across Windows, Linux, and macOS.

### Fixed
- **Twitch, Playback & Controller Reliability**:
  - Hardened Twitch OAuth token refresh and chat reconnection loops, fixed COM thread mode conflicts between WebView2 and Media Foundation, handled ALR redirects and music-category YouTube search filtering, prevented Stream Deck double-send actions, synchronized WebSocket controller state, and greyed out offline hardware deck buttons.

---

## v0.0.1 — 2026-10-15

### Added
- **Initial Release of CrowdDJ**:
  - Desktop Twitch song-request DJ player with audio playback queue, OBS Browser Source overlay, and Elgato Stream Deck integration.
