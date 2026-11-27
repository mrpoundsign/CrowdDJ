# CrowdDJ — Agent & Project Knowledge Base (AGENTS.md)

## 1. User Preferences & Working Rules

> [!IMPORTANT]
> Always adhere strictly to these core working preferences:
> 1. **True Pair Programming Assistant (No "Vibe Coding")**: Always communicate technical findings, underlying root causes, and proposed designs first and align with the user before making major architectural changes, filing tickets, or opening PRs.
> 2. **Pre-Commit Quality Gate**: Before committing changes, run:
>    - `./build.sh lint` (`go fix -diff ./...` + `golangci-lint-v2 run ./...`, 0 issues)
>    - `./build.sh test` (`CGO_ENABLED=1 go test -race -count=1 ./...`)
> 3. **User Tests GUI Before Finalizing**: Let the user manually test desktop GUI and plugin behavior when practical before finalizing or pushing commits.
> 4. **Always Build Windows Binaries via WSL (`./build.sh win` / `./build.sh installer`)**: Build `build/bin/crowddj.exe` and `build/bin/CrowdDJ-Setup.exe` via WSL, never natively on Windows via `go build` (so `-ldflags="-H windowsgui"` and icon resources are included). Keep build outputs inside `build/bin/`.
> 5. **Strict Test Isolation**: Tests MUST never touch real `%APPDATA%` or `~/.config` paths. Always use `t.TempDir()`, temporary config stores, or test safety guards.
> 6. **Local `go.work` Rule**: During cross-repo development against an unpushed `TownCrier` branch, a local untracked `go.work` / `go.work.sum` may point to the TownCrier checkout/worktree. Never commit `go.work` or `go.work.sum`.

---

## 2. Project Overview & Stack

**CrowdDJ** (`github.com/mrpoundsign/CrowdDJ`) is a livestream song-request & YouTube Music DJ desktop application built with **Go** (`1.27+`) and **Fyne v2** (`v2.8.2`). It runs both as a standalone desktop app and headlessly as a **TownCrier Native Subprocess Plugin** (`--towncrier-plugin`).

- **Audio & Media**: `malgo` playback, Opus/WebM/MP4-AAC streaming with resumable HTTP range/ALR handling, FFT audio spectrum analysis, SQLite (`modernc.org/sqlite`) backup playlists & unplayable tracking, and WebView2 `ytauth` for authenticated/YouTube Music playlists.
- **Integrations**: Twitch IRC chat requests, Stream Deck plugin (`internal/streamdeck`), local HTTP/WS control & OBS Now Playing overlay (`internal/ws`), and native TownCrier plugin mode (`internal/plugin`).

---

## 3. Architecture & Codebase Map

```text
CrowdDJ/
├── assets/               # Application icons and embedded assets
├── build/bin/            # Compiled crowddj.exe output (gitignored)
├── cmd/
│   ├── crowddj/          # Entry point (desktop GUI or --towncrier-plugin mode)
│   └── installer/        # Setup installer via appinstaller
├── internal/
│   ├── audio/            # malgo playback, Opus/AAC decoding, spectrum analysis
│   ├── config/           # Persistent config, filters, web server & plugin settings
│   ├── logging/          # Structured rotating file logging
│   ├── media/            # YouTube/YTMusic playlist resolver, HTTP stream resume, SQLite playlist DB
│   ├── platform/         # Twitch chat client and command processor
│   ├── plugin/           # TownCrier Native Subprocess plugin client, declarative UI, overlay, SVG visuals
│   ├── proc/             # Windows window/process helpers
│   ├── queue/            # Request & backup playlist queue manager
│   ├── secrets/          # OS keyring wrapper
│   ├── streamdeck/       # Stream Deck bridge client
│   ├── ui/               # Fyne desktop UI
│   ├── ws/               # Local HTTP/WS server & OBS overlays
│   └── ytauth/           # WebView2 YouTube Music authentication & cookie refresh
├── plugin.json           # TownCrier native plugin manifest
└── build.sh              # WSL test, Windows GUI cross-compile, and installer script
```

---

## 4. TownCrier Native Plugin Integration (`--towncrier-plugin`)

1. **Loopback TCP Protobuf Host**:
   - `internal/plugin/` (`plugin.go`, `ui_adapter.go`, `overlay.go`, `visuals.go`) connects to TownCrier's loopback TCP host using `proto/plugin/v1` (`TCRP` preamble + bearer token + `pkg/pluginsdk`).
2. **Registration & SHA-256 Trust Approval**:
   - `CrowdDJ-Setup.exe` (via its optional `Install / Register in TownCrier` component) and CrowdDJ's **OBS & Stream Deck → TownCrier Integration** tab register CrowdDJ by writing a drop-in `%APPDATA%\com.github.mrpoundsign.towncrier\plugins\native\com.github.mrpoundsign.crowddj.link.json` pointing to CrowdDJ's directory (alongside `plugin.json`), avoiding duplicate binaries or `config.json` races.
   - TownCrier pins native binary SHA-256 hashes in `config.json` (`plugins.trusted_native`); after installing or rebuilding CrowdDJ, approve the binary once in TownCrier's **Settings → Plugins** tab so it auto-starts.
3. **Deck Visual State & Play Mode Consistency**:
   - `visuals.go` generates borderless 144×144 Obsidian Slate SVG action tiles for PoundControl/Stream Deck and declares rich `Manifest().Actions` (`HideTitle`, `DefaultImage`, Keypad+Encoder `volume`).
   - `plugin.go` tracks `playMode` (`atomic.Bool`) across track transitions via `computeActionVisuals()` and `tickProgressAndOverlay()` so `play_pause` remains in the Playing state between tracks and keeps track titles synchronized.
