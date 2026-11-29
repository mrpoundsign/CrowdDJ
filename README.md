# CrowdDJ

**Interactive Livestream Song-Request & YouTube Music DJ System**

[![Latest Release](https://img.shields.io/github/v/release/mrpoundsign/CrowdDJ?style=for-the-badge&color=818CF8)](https://github.com/mrpoundsign/CrowdDJ/releases/latest)
[![Documentation](https://img.shields.io/badge/Docs-mrpoundsign.com-646CFF?style=for-the-badge)](https://mrpoundsign.com/CrowdDJ/)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPL_v3-blue.svg?style=for-the-badge)](LICENSE)

**CrowdDJ** is an open-source, local-first livestream song-request and YouTube Music DJ application built in **Go** and **Fyne v2** for **Windows**, **macOS**, and **Linux**. Accept Twitch chat requests with zero external bot setup, maintain a deduplicated SQLite backup playlist library, serve customizable **OBS Studio** Now Playing overlays, and run standalone or as a native **TownCrier** subprocess plugin (`--towncrier-plugin`) with automatic TTS audio ducking.

<p align="center">
  <img src="docs/screenshots/player-queue.png" alt="CrowdDJ Player Queue showing Pending Approval, Up Next viewer requests, Unplayable warning bar, Backup Playlist search, and Now Playing transport controls" width="900" />
</p>

| Connections & YouTube Music | TownCrier, OBS & Stream Deck |
| :---: | :---: |
| <img src="docs/screenshots/connections.png" alt="CrowdDJ Connections tab" width="440" /> | <img src="docs/screenshots/overlays-integrations.png" alt="CrowdDJ OBS & Stream Deck Integrations" width="440" /> |

| Queue Settings & Filters | Offline Chat Simulator |
| :---: | :---: |
| <img src="docs/screenshots/settings.png" alt="CrowdDJ Settings tab" width="440" /> | <img src="docs/screenshots/simulator.png" alt="CrowdDJ Offline Chat Simulator" width="440" /> |

---

## Download & Install

Grab the artifact for your platform from the **[Latest GitHub Release](https://github.com/mrpoundsign/CrowdDJ/releases/latest)**:

- **Windows (64-bit)**: Run `CrowdDJ-v*-windows-amd64-setup.exe` for the guided installer (includes optional **Elgato Stream Deck** and **Register in TownCrier** components plus SHA-256 self-updates), or extract `CrowdDJ-v*-windows-amd64.zip` for portable use.
- **macOS (Apple Silicon)**: Extract `CrowdDJ-v*-darwin-arm64.tar.gz` and drag `CrowdDJ.app` into **Applications**.
- **Linux (`x86_64`)**: Extract `CrowdDJ-v*-linux-amd64.tar.gz` and run `./crowddj`.

Every release includes `checksums.txt`, `SHA256SUMS.txt`, and keyless **SLSA Build Provenance** attestations (`gh attestation verify <file> --repo mrpoundsign/CrowdDJ`). See the [Download & Install Guide](https://mrpoundsign.com/CrowdDJ/install.html) for full details.

---

## Key Features

- **Twitch Chat & Channel Points**: Join chat instantly via zero-auth anonymous IRC or connect Twitch Device Code OAuth (stored in your OS keyring) for bot chat replies (`!sr`, `!song`, `!next`, `!queue`, `!when`, `!wrongsong`, `!voteskip`) and Channel Points song redemptions.
- **YouTube & YouTube Music (`WEB_REMIX`) Playback**: Stream Opus/WebM and Media Foundation AAC audio, optionally sign in with WebView2 **YouTube Music (Premium)** for 256 kbps streams and private playlists, and track unplayable songs for one-click re-queuing or blocking.
- **SQLite Backup Playlists**: Import playlists once into a local SQLite library with URL uniqueness, type-ahead search, local audio files, and `@discoverer` attribution.
- **TownCrier Native Plugin (`--towncrier-plugin`)**: Integrates via `.link.json` drop-in and `proto/plugin/v1` for native TownCrier UI tabs, automatic TTS audio ducking, `overlay.widgets.v1` Unified OBS Canvas widgets, and 144×144 Obsidian Slate SVG action tiles for **Elgato Stream Deck** and **PoundControl**.
- **Standalone OBS Overlay & Control API**: Built-in HTTP/WebSocket control server (`127.0.0.1:8766`), `/overlay/nowplaying` Browser Source, and live `/overlay/designer` styling.
- **Offline Chat Simulator**: Test viewer and moderator commands locally before going live.

---

## Building from Source

From Windows PowerShell (delegates to WSL MinGW-w64):

```powershell
.\build.ps1 win          # Cross-compile Windows GUI -> build\bin\crowddj.exe
.\build.ps1 installer    # Build CrowdDJ-Setup.exe -> build\bin\ & dist\
.\build.ps1 test         # Run unit tests with race detector
.\build.ps1 screenshots  # Generate isolated headless UI docshots -> docs\screenshots\
.\build.ps1 lint         # Run go fix -diff & golangci-lint-v2
```

From WSL / Linux / macOS:

```bash
./build.sh win           # Cross-compile Windows GUI -> build/bin/crowddj.exe
./build.sh installer     # Build CrowdDJ-Setup.exe -> build/bin/ & dist/
./build.sh linux         # Build native Linux GUI -> build/bin/crowddj
./build.sh mac           # Build native macOS GUI -> build/bin/crowddj
./build.sh test          # Run unit tests with race detector
./build.sh screenshots   # Generate isolated headless UI docshots -> docs/screenshots/
./build.sh lint          # Run go fix -diff & golangci-lint-v2
```

---

## Documentation & License

- [Official Website & Documentation](https://mrpoundsign.com/CrowdDJ/)
- [Download & Install Guide](https://mrpoundsign.com/CrowdDJ/install.html)
- [Changelog](CHANGELOG.md)
- Licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)** — see [`LICENSE`](LICENSE).
