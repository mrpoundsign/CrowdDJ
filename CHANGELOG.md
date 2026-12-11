# Changelog

## [Unreleased]

### Added
- **Stop After Current Song (`internal/ui`, `internal/plugin`, `internal/ws`, `internal/platform`)**:
  - Added a one-shot **Stop After Current Song** control across the standalone desktop transport bar (`After Song` / `Stopping After`), TownCrier embedded UI (`stop-after-btn`), local WebSocket/HTTP API (`stop_after_current` / `StateSnapshot.stop_after_current`), and moderator chat command (`!stopafter [on|off]`), keeping `RequestsCutIn` from interrupting or replacing an armed track (including on cued resume) and automatically disarming after the song finishes, fails, empties, or is manually stopped.
  - Added the TownCrier `stop_after_current` plugin action (with `toggle` / `enable` / `disable` parameter schema and reactive Obsidian Slate SVG deck tile) plus 5 TownCrier Bot Automation triggers (`crowddj_stop_after_current_triggered`, `crowddj_stop_after_current_changed`, `crowddj_track_started`, `crowddj_track_ended`, and `crowddj_playback_stopped`), with `crowddj_track_started` firing only once audio playback actually begins (`PlayReaderWithCallbacks` / `PlayStreamWithCallbacks`).
- **Continuous Playback Session State & Overlay Visibility Mode (`internal/plugin`, `internal/ui`, `internal/ws`)**:
  - Tracked active playback session state (`playMode`) consistently across track transitions and retries in both desktop and TownCrier plugin modes so PoundControl tiles, transport buttons, and overlays stay in the Playing state instead of flashing paused/stopped between songs.
  - Added the **While Playing or Paused** OBS overlay visibility mode across the standalone overlay, TownCrier overlay widget, Style Designer, and Settings tab so the card can remain visible when paused while hiding when stopped.
- **Nightly Builds of `main` & Discord Release Notifications (`.github/workflows/nightly.yml`, `.github/workflows/release.yml`)**: Added a scheduled (`23:30 UTC`) and manually dispatchable (`force` override) GitHub Actions workflow that runs lint, race tests, and cross-platform builds (`Windows`, `Linux`, `macOS`) when `main` has new commits, publishing a rolling `nightly` pre-release with consolidated SHA-256 checksums, SLSA OIDC provenance attestation, zero-downtime stale asset cleanup, and `DISCORD_WEBHOOK_URL` embed notifications (with compare/changelog/download links) on both tagged releases and nightly builds.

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
