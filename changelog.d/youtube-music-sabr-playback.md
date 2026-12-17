### Fixed
- **YouTube Music SABR/UMP Audio Playback (`internal/ytauth`, `internal/media`)**:
  - Hooked `window.fetch` and `XMLHttpRequest` in the hidden WebView2 resolver (`internal/ytauth`) to capture signed-in YouTube Music SABR (`sabr=1`) `VideoPlaybackAbrRequest` payloads, `po_token`, `ustreamer_config`, and `audio/*` `adaptiveFormats` metadata while keeping the direct non-SABR `GET` fast-path intact.
  - Added a pure-Go UMP frame parser, protobuf wire codec, and pull-on-demand audio-only SABR stream reader (`internal/media/sabr_ump.go`, `internal/media/sabr.go`) preserving Premium 256kbps Opus (`774`) / AAC (`141`) → standard Opus (`251`) / AAC (`140`) priority.
  - Added secret-free WebView2 extraction diagnostics on timeout/failure (`internal/ytauth`) and aligned `X-Youtube-Client-Name` headers in `metaInterceptTransport` (`internal/media/resolver.go`) to prevent HTTP 400 mismatches on non-mobile InnerTube clients.
