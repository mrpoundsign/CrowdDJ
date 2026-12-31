# CrowdDJ — Agent & Project Knowledge Base (AGENTS.md)

## 1. User Preferences & Working Rules

> [!IMPORTANT]
> Always adhere strictly to these core working preferences:
> 1. **True Pair Programming Assistant (No "Vibe Coding")**: Always communicate technical findings, underlying root causes, and proposed designs first and align with the user before making major architectural changes, filing tickets, or opening PRs.
> 2. **Pre-Commit Quality Gate**: Before committing changes, run:
>    - `./build.sh lint` (Go installer `go fix -diff ./...` + `go vet ./...` + `golangci-lint-v2 run ./...`, plus `cd blood && blood lint`, 0 issues)
>    - `./build.sh test` (Go installer `CGO_ENABLED=1 go test -race -count=1 ./...`, plus `cd blood && blood check && blood test --timeout 60`)
> 3. **User Tests GUI Before Finalizing**: Let the user manually test desktop GUI and plugin behavior when practical before finalizing or pushing commits.
> 4. **Always Build Windows Binaries via WSL (`./build.sh win` / `./build.sh installer`)**: Build `build/bin/CrowdDJ-blood.exe` / `CrowdDJ.exe` and `build/bin/CrowdDJ-Setup.exe` via WSL (or GitHub Actions `windows-latest` + `PREBUILT_WIN_BIN`), never natively on Windows via `go build` (so `-ldflags="-H windowsgui"` and icon resources are included). Keep build outputs inside `build/bin/`.
> 5. **Strict Test Isolation**: Tests MUST never touch real `%APPDATA%` or `~/.config` paths. Always use `t.TempDir()` / `std.r#test.TempDir`, temporary config stores, or test safety guards.
> 6. **Local `go.work` Rule**: During cross-repo development against an unpushed `TownCrier` branch, a local untracked `go.work` / `go.work.sum` may point to the TownCrier checkout/worktree. Never commit `go.work` or `go.work.sum`.

---

## 2. Project Overview & Stack

**CrowdDJ** (`github.com/mrpoundsign/CrowdDJ`) is a livestream song-request & YouTube Music DJ desktop application built primarily in **Blood** (`v0.0.28`) as a 13-package workspace under `blood/`, paired with a slim **Go** (`1.27+`) Windows setup installer (`cmd/installer` via `appinstaller`) that embeds the compiled Blood `CrowdDJ.exe`. It runs both as a standalone desktop app and headlessly as a **TownCrier Native Subprocess Plugin** (`--towncrier-plugin`).

- **Audio & Media (`cdj-audio`, `cdj-media`, `cdj-ytauth`)**: Native playback & decoding (`winmm` + Media Foundation AAC MFT/`IMFSourceReader` + dynamic Opus on Windows; CoreAudio/AudioToolbox on macOS), WAV/WebM/Ogg/MP4 demuxers, 12-band FFT spectrum analysis, streaming compressed AAC `AacTrackBuffer` with frame-accurate seeking, SQLite (`bsqlite`) backup playlists & unplayable tracking, YouTube InnerTube (`ANDROID_VR`, `IOS`, `ANDROID`, `TVHTML5`, `WEB_REMIX`) + SABR/UMP playback, and zero-DLL Diet Edge WebView2 COM authentication/extraction.
- **Integrations (`cdj-platform`, `cdj-ws`, `cdj-plugin`, `cdj-integrations`, `internal/streamdeck`, `internal/towncrierlink`)**: Twitch IRC/EventSub/Device Code OAuth chat requests, Stream Deck plugin installer/bridge, local HTTP/WS control & OBS Now Playing overlay, and native TownCrier plugin mode.

---

## 3. Architecture & Codebase Map

```text
CrowdDJ/
├── assets/                   # Application icons and embedded assets (Go installer)
├── blood/                    # Primary Blood v0.0.28 13-package workspace
│   ├── cdj-audio/            # Native audio playback/decoding, demuxers, FFT spectrum
│   ├── cdj-config/           # Persistent config, filters, web server & plugin settings
│   ├── cdj-desktop/          # Native GUI entry point, runtime workers, --smoke/--smoke-net
│   ├── cdj-integrations/     # Stream Deck & TownCrier link registration helpers
│   ├── cdj-kit/              # Dark Indigo Slate UI widget/theme toolkit
│   ├── cdj-media/            # InnerTube resolver, SABR/UMP client, SQLite playlist DB
│   ├── cdj-platform/         # Twitch chat client and command processor
│   ├── cdj-plugin/           # TownCrier Native Subprocess plugin (TCRP/tc-proto, UI, SVG tiles)
│   ├── cdj-queue/            # Request & backup playlist queue manager
│   ├── cdj-secrets/          # OS keyring (chunked Windows CredMan / macOS Keychain)
│   ├── cdj-tls/              # Native TLS (Schannel / Network.framework), HTTP streaming, WS
│   ├── cdj-ws/               # Local HTTP/WS server & OBS overlays
│   ├── cdj-ytauth/           # Zero-DLL Diet Edge WebView2 COM auth & SABR extraction
│   └── scripts/              # Windows build/staging scripts (build-windows.sh, etc.)
├── build/bin/                # Compiled CrowdDJ-blood.exe / CrowdDJ.exe / crowddj output (gitignored)
├── cmd/
│   └── installer/            # Slim Go Windows Setup installer (appinstaller) embedding Blood CrowdDJ.exe
├── internal/
│   ├── streamdeck/           # Stream Deck plugin installer/assets bundled by installer
│   └── towncrierlink/        # TownCrier drop-in .link.json registration helper
├── plugin.json               # TownCrier native plugin manifest
└── build.sh                  # Unified Blood + Go installer build, lint, test, and packaging script
```

---

## 4. TownCrier Native Plugin Integration (`--towncrier-plugin`)

1. **Loopback TCP Protobuf Host**:
   - `blood/cdj-plugin/` connects to TownCrier's loopback TCP host using the exact 12-byte `TCRP` preamble, bearer token, and dual Go `proto/plugin/v1` / Blood `tc-proto` envelope bridge (`SubscribedEvents` scoped to `tts_lifecycle` and `mic_activity`, 16 `crowddj_*` triggers, 9 Bot Automation plugin actions).
2. **Registration & SHA-256 Trust Approval**:
   - `CrowdDJ-Setup.exe` (via its optional `Install / Register in TownCrier` component) and CrowdDJ's **OBS & Stream Deck → TownCrier Integration** tab register CrowdDJ by writing a drop-in `%APPDATA%\com.github.mrpoundsign.towncrier\plugins\native\com.github.mrpoundsign.crowddj.link.json` pointing to CrowdDJ's directory (alongside `plugin.json`), avoiding duplicate binaries or `config.json` races.
   - TownCrier pins native binary SHA-256 hashes in `config.json` (`plugins.trusted_native`); after installing or rebuilding CrowdDJ, approve the binary once in TownCrier's **Settings → Plugins** tab so it auto-starts.
3. **Deck Visual State & Play Mode Consistency**:
   - `blood/cdj-plugin/` generates 8 borderless 144×144 Obsidian Slate SVG action tiles for PoundControl/Stream Deck and declares rich `Manifest().Actions` (`HideTitle`, `DefaultImage`, Keypad+Encoder `volume`).
   - Active playback session state (`playMode`) is tracked across track transitions so `play_pause` remains in the Playing state between tracks and keeps track titles synchronized.
