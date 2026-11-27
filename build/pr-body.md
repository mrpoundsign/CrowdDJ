## CrowdDJ v0.1.0 Release

### Highlights
- **TownCrier Native Plugin Integration (`.link.json`)**: Auto-detects TownCrier during setup/uninstall via `appinstaller@v0.1.0`, registers `com.github.mrpoundsign.crowddj.link.json`, supports Declarative Fyne UI (`ui.v1`), OBS Now Playing overlay (`overlay.routes.v1`), TTS audio ducking, and SVG tile actions (`TownCrier@v0.1.0`).
- **One-Time Playlist Import & URL Uniqueness**: Switched backup playlists from startup auto-sync to one-time explicit imports with Clear Backup Playlist support and SQLite partial unique index on `webpage_url`.
- **Licensed & Unified Release Pipeline**: Adopted GNU AGPL-3.0, upgraded `appinstaller@v0.1.0` with smart Elgato Stream Deck & TownCrier installer components, and standardized GitHub Actions CI & releases.
