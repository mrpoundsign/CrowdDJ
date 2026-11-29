//go:build docshots

package ui

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/platform"
	"github.com/mrpoundsign/CrowdDJ/internal/streamdeck"
	"github.com/mrpoundsign/CrowdDJ/internal/towncrierlink"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
)

type docShotsResolver struct {
	tracks map[string]*media.Track
}

func (r *docShotsResolver) Resolve(_ context.Context, query string) (*media.Track, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	for k, tr := range r.tracks {
		if strings.Contains(q, k) || strings.Contains(strings.ToLower(tr.Title), q) || strings.Contains(strings.ToLower(tr.Artist), q) {
			cp := *tr
			return &cp, nil
		}
	}
	return &media.Track{
		ID:         "dQw4w9WgXcQ",
		Title:      query,
		Artist:     "SynthWave Collective",
		Duration:   214 * time.Second,
		WebpageURL: "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		Category:   "Music",
		ViewCount:  420000,
	}, nil
}

func (r *docShotsResolver) GetAudioStreamURL(_ context.Context, _ string) (string, error) {
	return "http://127.0.0.1:0/docshots-stream.opus", nil
}

func (r *docShotsResolver) OpenAudioStream(_ context.Context, _ string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(nil)), nil
}

func (r *docShotsResolver) FetchPlaylist(_ context.Context, _ string) ([]*media.Track, error) {
	out := make([]*media.Track, 0, len(r.tracks))
	for _, tr := range r.tracks {
		cp := *tr
		cp.IsBackup = true
		out = append(out, &cp)
	}
	return out, nil
}

type docShotsYTSessionProvider struct {
	status ytauth.SessionStatus
}

func (p *docShotsYTSessionProvider) Status() ytauth.SessionStatus { return p.status }
func (p *docShotsYTSessionProvider) SignIn(context.Context) error  { return nil }
func (p *docShotsYTSessionProvider) Refresh(context.Context) error { return nil }
func (p *docShotsYTSessionProvider) SignOut(context.Context) error { return nil }
func (p *docShotsYTSessionProvider) Cookies(context.Context) ([]*http.Cookie, error) {
	return nil, nil
}
func (p *docShotsYTSessionProvider) AuthHeaders(string) http.Header { return http.Header{} }

func makeCoverPNG(c1, c2, accent color.NRGBA, variant int) []byte {
	const w, h = 128, 96
	img := image.NewNRGBA(image.Rect(0, 0, w, h))

	for y := range h {
		ty := float64(y) / float64(h-1)
		for x := range w {
			tx := float64(x) / float64(w-1)
			t := 0.55*tx + 0.45*ty
			r := uint8(float64(c1.R)*(1-t) + float64(c2.R)*t)
			g := uint8(float64(c1.G)*(1-t) + float64(c2.G)*t)
			b := uint8(float64(c1.B)*(1-t) + float64(c2.B)*t)
			px := color.NRGBA{R: r, G: g, B: b, A: 255}

			dx := float64(x) - float64(w)/2
			dy := float64(y) - float64(h)/2
			dist := math.Hypot(dx, dy)

			switch variant % 3 {
			case 0:
				// Vinyl disc & glowing groove ring
				switch {
				case dist < 31 && dist > 26:
					px = accent
				case dist <= 26 && dist > 9:
					shade := uint8(24 + int(dist)%4*4)
					px = color.NRGBA{R: shade, G: shade + 2, B: shade + 10, A: 255}
				case dist <= 9:
					px = accent
				}
			case 1:
				// Equalizer bars motif
				barIdx := (x - 20) / 14
				inBarX := (x - 20) % 14
				if x >= 20 && x < w-20 && inBarX < 9 {
					barH := 18 + ((barIdx*17 + variant*11) % 44)
					if y >= h-16-barH && y < h-16 {
						px = accent
					}
				}
			default:
				// Retro horizon sun & scanlines
				if dist < 24 && y < 56 {
					px = accent
				}
				if y >= 56 && y%6 < 2 {
					px = color.NRGBA{R: accent.R / 2, G: accent.G / 2, B: accent.B / 2, A: 255}
				}
			}

			img.SetNRGBA(x, y, px)
		}
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func startDocShotsThumbServer(t *testing.T) (*httptest.Server, map[string]string) {
	t.Helper()

	palettes := []struct {
		c1, c2, accent color.NRGBA
	}{
		{color.NRGBA{0x1e, 0x1b, 0x4b, 0xff}, color.NRGBA{0x7c, 0x3a, 0xed, 0xff}, color.NRGBA{0x38, 0xbd, 0xf8, 0xff}},
		{color.NRGBA{0x0f, 0x17, 0x2a, 0xff}, color.NRGBA{0x02, 0x84, 0xc7, 0xff}, color.NRGBA{0x34, 0xd3, 0x99, 0xff}},
		{color.NRGBA{0x3b, 0x07, 0x64, 0xff}, color.NRGBA{0xdb, 0x27, 0x77, 0xff}, color.NRGBA{0xfb, 0xbf, 0x24, 0xff}},
		{color.NRGBA{0x06, 0x4e, 0x3b, 0xff}, color.NRGBA{0x0d, 0x94, 0x88, 0xff}, color.NRGBA{0xa7, 0xf3, 0xd0, 0xff}},
		{color.NRGBA{0x45, 0x1a, 0x03, 0xff}, color.NRGBA{0xea, 0x58, 0x0c, 0xff}, color.NRGBA{0xfd, 0xe0, 0x47, 0xff}},
		{color.NRGBA{0x17, 0x25, 0x54, 0xff}, color.NRGBA{0x4f, 0x46, 0xe5, 0xff}, color.NRGBA{0xf4, 0x72, 0xb6, 0xff}},
		{color.NRGBA{0x31, 0x10, 0x2f, 0xff}, color.NRGBA{0xbe, 0x18, 0x5d, 0xff}, color.NRGBA{0x67, 0xe8, 0xf9, 0xff}},
		{color.NRGBA{0x1e, 0x29, 0x3b, 0xff}, color.NRGBA{0x33, 0x41, 0x55, 0xff}, color.NRGBA{0x81, 0x8c, 0xf8, 0xff}},
		{color.NRGBA{0x4c, 0x05, 0x19, 0xff}, color.NRGBA{0xe1, 0x1d, 0x48, 0xff}, color.NRGBA{0xfd, 0xba, 0x74, 0xff}},
		{color.NRGBA{0x0c, 0x4a, 0x6e, 0xff}, color.NRGBA{0x25, 0x63, 0xeb, 0xff}, color.NRGBA{0xc0, 0x84, 0xfc, 0xff}},
	}

	assets := make(map[string][]byte, len(palettes))
	for i, p := range palettes {
		path := fmt.Sprintf("/cover-%d.png", i+1)
		assets[path] = makeCoverPNG(p.c1, p.c2, p.accent, i)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := assets[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)

	urls := make(map[string]string, len(palettes))
	for i := range palettes {
		key := fmt.Sprintf("cover-%d", i+1)
		urls[key] = srv.URL + fmt.Sprintf("/cover-%d.png", i+1)
	}
	t.Cleanup(func() {
		thumbMu.Lock()
		for _, u := range urls {
			delete(thumbCache, u)
		}
		thumbMu.Unlock()
	})
	return srv, urls
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate ephemeral port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitForThumbnails(t *testing.T, urls []string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		allCached := true
		thumbMu.RLock()
		for _, u := range urls {
			if _, ok := thumbCache[u]; !ok {
				allCached = false
				break
			}
		}
		thumbMu.RUnlock()
		if allCached {
			fyne.DoAndWait(func() {})
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	fyne.DoAndWait(func() {})
}

func flushUIAndRefresh(w fyne.Window) {
	fyne.DoAndWait(func() {})
	time.Sleep(60 * time.Millisecond)
	if w != nil && w.Canvas() != nil && w.Canvas().Content() != nil {
		fyne.DoAndWait(func() {
			w.Canvas().Content().Refresh()
		})
	}
	time.Sleep(40 * time.Millisecond)
	fyne.DoAndWait(func() {})
}

func captureWindowPNG(t *testing.T, w fyne.Window, outPath string) {
	t.Helper()
	flushUIAndRefresh(w)
	img := w.Canvas().Capture()
	if img == nil {
		t.Fatalf("Canvas().Capture() returned nil for %s", outPath)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(outPath), err)
	}
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create %s: %v", outPath, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			t.Errorf("close %s: %v", outPath, closeErr)
		}
	}()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode png %s: %v", outPath, err)
	}
}

func TestGenerateDocShots(t *testing.T) {
	outDir := os.Getenv("DOCSHOTS_OUT_DIR")
	if outDir == "" {
		outDir = filepath.Join("..", "..", "docs", "screenshots")
	}

	tmpDir := t.TempDir()
	t.Setenv("CROWDDJ_CONFIG_DIR", tmpDir)

	_, coverURLs := startDocShotsThumbServer(t)
	wsPort := freeLoopbackPort(t)

	cfg := config.DefaultConfig()
	cfg.AcceptingRequests = true
	cfg.RequestMode = config.RequestModeBoth
	cfg.ApproveRequestsFirst = true
	cfg.QueueLimit = 30
	cfg.MaxFreeDurationMinutes = 8
	cfg.MaxFreeDurationSeconds = 0
	cfg.MaxFreeRequestsPerUser = 3
	cfg.MaxPaidRequestsPerUser = 5
	cfg.ShuffleBackup = true
	cfg.RequestsCutIn = true
	cfg.LoyaltyCost = 250
	cfg.SubscriberDiscount = 50
	cfg.MinimumUserLevel = config.UserLevelEveryone
	cfg.ExemptUserLevel = config.UserLevelVIP
	cfg.EnableSkipVoting = true
	cfg.VotesRequired = 3
	cfg.Autoplay = true
	cfg.DelayBetweenVideos = 1
	cfg.Volume = 0.78
	cfg.LimitToMusic = true
	cfg.AutoFilter = config.AutoFilterLow
	cfg.StreamLocation = "US"
	cfg.VideoBlacklist = []string{
		"https://www.youtube.com/watch?v=9bZkp7q19f0",
		"dQw4w9WgXcQ",
	}
	cfg.BannedTags = []string{"earrape", "troll", "10 hours"}
	cfg.BannedUsers = []string{"SpamBot9000"}
	cfg.Update.CheckOnStartup = false
	cfg.Twitch = config.TwitchConfig{
		Channel:     "synthwaveradio",
		Enabled:     true,
		ClientID:    config.DefaultTwitchClientID,
		BotUser:     "SynthWaveRadio",
		ReplyInChat: true,
		RewardTitle: "Song Request",
	}
	cfg.WebServer = config.WebServerConfig{
		Enabled:              true,
		Host:                 config.DefaultWebSocketHost,
		Port:                 wsPort,
		AuthToken:            "crowddj-studio-token",
		NowPlayingEnabled:    true,
		OverlayPosition:      "Bottom-Left",
		OverlayScale:         100,
		OverlayDisplayMode:   "While Playing",
		OverlayAccentColor:   "#646CFF",
		OverlayBgOpacity:     90,
		OverlayShowThumbnail: true,
		OverlayShowRequester: true,
		OverlayShowProgress:  true,
	}

	resolver := &docShotsResolver{
		tracks: map[string]*media.Track{
			"veridis": {
				ID:           "TCd0_a8l-2g",
				Title:        "Veridis Quo",
				Artist:       "Daft Punk",
				Duration:     345 * time.Second,
				ThumbnailURL: coverURLs["cover-5"],
				WebpageURL:   "https://www.youtube.com/watch?v=TCd0_a8l-2g",
				Category:     "Music",
				ViewCount:    24000000,
			},
			"bohemian": {
				ID:           "fJ9rUzIMcZQ",
				Title:        "Bohemian Rhapsody",
				Artist:       "Queen",
				Duration:     354 * time.Second,
				ThumbnailURL: coverURLs["cover-6"],
				WebpageURL:   "https://www.youtube.com/watch?v=fJ9rUzIMcZQ",
				Category:     "Music",
				ViewCount:    1800000000,
			},
		},
	}

	appObj := test.NewApp()
	appObj.Settings().SetTheme(&CrowdDJTheme{})
	defer appObj.Quit()

	mw, err := NewMainWindowWithApp(appObj, cfg, resolver)
	if err != nil {
		t.Fatalf("NewMainWindowWithApp: %v", err)
	}
	defer mw.Close()

	// Isolate OverlaysTabView integrations to temp dirs and install mock plugin links.
	tmpSDDir := filepath.Join(tmpDir, "streamdeck-plugins")
	tmpTCNativeDir := filepath.Join(tmpDir, "towncrier-native")
	tmpTCPluginDir := filepath.Join(tmpDir, "crowddj-plugin")
	if err := os.MkdirAll(tmpTCPluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	if _, err := streamdeck.InstallPlugin(tmpSDDir); err != nil {
		t.Fatalf("InstallPlugin: %v", err)
	}
	if err := towncrierlink.EnsurePluginManifest(tmpTCPluginDir, "CrowdDJ.exe"); err != nil {
		t.Fatalf("EnsurePluginManifest: %v", err)
	}
	if _, err := towncrierlink.InstallLink(tmpTCPluginDir, tmpTCNativeDir); err != nil {
		t.Fatalf("InstallLink: %v", err)
	}

	mw.overlaysView.SetStreamDeckPluginsDir(tmpSDDir)
	mw.overlaysView.SetTownCrierDirs(tmpTCNativeDir, tmpTCPluginDir)
	mw.overlaysView.Refresh()

	// Seed authenticated Twitch OAuth + connected status (using MemoryStore under testing.Testing()).
	if err := mw.twitchClient.OAuth().SaveTokens(&platform.TokenResponse{
		AccessToken: "docshots-access-token",
		ExpiresIn:   3600,
	}); err != nil {
		t.Fatalf("SaveTokens: %v", err)
	}
	mw.connectionsView.syncOAuthState()
	mw.connectionsView.twitchStatusLbl.SetText("● Connected to #synthwaveradio (Authenticated as @SynthWaveRadio)")
	mw.connectionsView.quickConnectBtn.SetText("Disconnect Chat")

	// Seed signed-in YouTube Music Premium session status without launching WebView2.
	mw.SetYouTubeSessionProvider(&docShotsYTSessionProvider{
		status: ytauth.SessionStatus{
			SignedIn:      true,
			Supported:     true,
			LastRefreshed: time.Date(2026, 11, 29, 14, 15, 0, 0, time.UTC),
		},
	})
	mw.connectionsView.ytStatusLbl.SetText("● YouTube Music: Signed in (refreshed Nov 29 06:15)")

	// Seed history, current track, and initial Up Next before running Chat Simulator commands
	// so bot replies (!song, !next, !voteskip) reflect live active playback & queue state.
	historyTracks := []*media.Track{
		{
			ID:           "hist-4",
			Title:        "Running in the Night",
			Artist:       "FM-84 feat. Ollie Wride",
			Duration:     270 * time.Second,
			ThumbnailURL: coverURLs["cover-9"],
			WebpageURL:   "https://www.youtube.com/watch?v=hist-4",
			IsBackup:     true,
			DiscoveredBy: "Veloce",
		},
		{
			ID:           "hist-3",
			Title:        "Turbo Killer",
			Artist:       "Carpenter Brut",
			Duration:     208 * time.Second,
			ThumbnailURL: coverURLs["cover-8"],
			WebpageURL:   "https://www.youtube.com/watch?v=hist-3",
			Requester:    "ArcadeFox",
		},
		{
			ID:           "hist-2",
			Title:        "Tech Noir",
			Artist:       "GUNSHIP",
			Duration:     297 * time.Second,
			ThumbnailURL: coverURLs["cover-7"],
			WebpageURL:   "https://www.youtube.com/watch?v=hist-2",
			Requester:    "PixelKnight",
			DiscoveredBy: "SynthWaveRadio",
		},
		{
			ID:           "hist-1",
			Title:        "A Real Hero",
			Artist:       "College & Electric Youth",
			Duration:     267 * time.Second,
			ThumbnailURL: coverURLs["cover-6"],
			WebpageURL:   "https://www.youtube.com/watch?v=hist-1",
			Requester:    "ModNova",
		},
	}
	for _, tr := range historyTracks {
		mw.queueMgr.SetCurrentTrack(tr)
	}

	currentTrack := &media.Track{
		ID:           "now-playing-1",
		Title:        "Midnight City",
		Artist:       "M83",
		Duration:     243 * time.Second,
		ThumbnailURL: coverURLs["cover-1"],
		WebpageURL:   "https://www.youtube.com/watch?v=now-playing-1",
		Requester:    "NeonDrifter",
	}
	mw.queueMgr.SetCurrentTrack(currentTrack)
	mw.voteSkip.Reset(currentTrack.ID)

	upNext := []*media.Track{
		{
			ID:           "req-1",
			Title:        "Nightcall",
			Artist:       "Kavinsky",
			Duration:     258 * time.Second,
			ThumbnailURL: coverURLs["cover-3"],
			WebpageURL:   "https://www.youtube.com/watch?v=req-1",
			Requester:    "PixelKnight",
			DiscoveredBy: "Veloce",
		},
		{
			ID:           "req-2",
			Title:        "Sunset",
			Artist:       "The Midnight",
			Duration:     276 * time.Second,
			ThumbnailURL: coverURLs["cover-4"],
			WebpageURL:   "https://www.youtube.com/watch?v=req-2",
			Requester:    "ArcadeFox",
		},
	}
	for _, tr := range upNext {
		mw.queueMgr.AddStreamerRequest(tr)
	}

	simSteps := []struct {
		user string
		role string
		msg  string
	}{
		{"PixelKnight", config.UserLevelSubscriber, "!sr Daft Punk Veridis Quo"},
		{"LoFiPilot", config.UserLevelRegular, "!song"},
		{"ModNova", config.UserLevelModerator, "!next"},
		{"ArcadeFox", config.UserLevelVIP, "!voteskip"},
	}
	for _, s := range simSteps {
		mw.simulatorView.userEntry.SetText(s.user)
		mw.simulatorView.roleSelect.SetSelected(s.role)
		mw.simulatorView.msgEntry.SetText(s.msg)
		mw.simulatorView.handleSend()
	}
	mw.simulatorView.userEntry.SetText("PixelKnight")
	mw.simulatorView.roleSelect.SetSelected(config.UserLevelSubscriber)
	mw.simulatorView.msgEntry.SetText("")

	// Restore exact curated request/approval queues for Player screenshots.
	mw.queueMgr.ClearRequests()
	for _, item := range mw.queueMgr.Snapshot().ApprovalQueue {
		_, _ = mw.queueMgr.Reject(item.ID)
	}

	// Approval queue (1 pending request when ApproveRequestsFirst is enabled).
	_, _, _ = mw.queueMgr.AddRequest(&media.Track{
		ID:           "appr-1",
		Title:        "Resonance",
		Artist:       "HOME",
		Duration:     212 * time.Second,
		ThumbnailURL: coverURLs["cover-2"],
		WebpageURL:   "https://www.youtube.com/watch?v=appr-1",
		Requester:    "LoFiPilot",
		Category:     "Music",
	}, []string{config.UserLevelEveryone})

	for _, tr := range upNext {
		mw.queueMgr.AddStreamerRequest(tr)
	}

	// Backup playlist (6 curated tracks, ordered deterministically for docshots).
	backupTracks := []*media.Track{
		{
			ID:           "bak-1",
			Title:        "Days of Thunder",
			Artist:       "The Midnight",
			Duration:     239 * time.Second,
			ThumbnailURL: coverURLs["cover-6"],
			WebpageURL:   "https://www.youtube.com/watch?v=bak-1",
			DiscoveredBy: "NeonDrifter",
		},
		{
			ID:           "bak-2",
			Title:        "Odyssey",
			Artist:       "HOME",
			Duration:     370 * time.Second,
			ThumbnailURL: coverURLs["cover-7"],
			WebpageURL:   "https://www.youtube.com/watch?v=bak-2",
			DiscoveredBy: "PixelKnight",
		},
		{
			ID:           "bak-3",
			Title:        "Pacific Coast Highway",
			Artist:       "Kavinsky",
			Duration:     379 * time.Second,
			ThumbnailURL: coverURLs["cover-8"],
			WebpageURL:   "https://www.youtube.com/watch?v=bak-3",
		},
		{
			ID:           "bak-4",
			Title:        "Running in the Night",
			Artist:       "FM-84 feat. Ollie Wride",
			Duration:     270 * time.Second,
			ThumbnailURL: coverURLs["cover-9"],
			WebpageURL:   "https://www.youtube.com/watch?v=bak-4",
			DiscoveredBy: "Veloce",
		},
		{
			ID:           "bak-5",
			Title:        "After Dark",
			Artist:       "Mr.Kitty",
			Duration:     259 * time.Second,
			ThumbnailURL: coverURLs["cover-10"],
			WebpageURL:   "https://www.youtube.com/watch?v=bak-5",
		},
		{
			ID:           "bak-6",
			Title:        "Los Angeles",
			Artist:       "The Midnight",
			Duration:     391 * time.Second,
			ThumbnailURL: coverURLs["cover-4"],
			WebpageURL:   "https://www.youtube.com/watch?v=bak-6",
			DiscoveredBy: "ArcadeFox",
		},
	}
	mw.queueMgr.SetBackupPlaylist(backupTracks, false)

	// Unplayable songs (2 realistic failures).
	mw.unplayableStore.RecordBatch([]media.UnplayableTrack{
		{
			ID:           "unp-1",
			Title:        "Outrun the Night (Tokyo Remix)",
			Artist:       "Neon Arcade",
			ThumbnailURL: coverURLs["cover-10"],
			WebpageURL:   "https://www.youtube.com/watch?v=unp-1",
			Reason:       "Video unavailable in streamer's region (geo-restricted)",
			Requester:    "PixelKnight",
			FailCount:    2,
		},
		{
			ID:           "unp-2",
			Title:        "Midnight Drive (Deleted Upload)",
			Artist:       "Analog Dreams",
			ThumbnailURL: coverURLs["cover-8"],
			WebpageURL:   "https://www.youtube.com/watch?v=unp-2",
			Reason:       "Private or deleted YouTube video",
			IsBackup:     true,
			FailCount:    1,
		},
	})

	// Configure Settings tab status text cleanly without touching external network.
	mw.settingsView.backupStatusLbl.SetText("✓ Imported 6 tracks into local SQLite backup library.")

	// Refresh Player & Transport UI with crisp mid-playback state and font-safe status dot.
	mw.playerView.viewMode = "queue"
	mw.playerView.Refresh()
	mw.updateTransportUI()
	mw.statusBadge.SetText("● Accepting Requests")
	mw.nowTitleLbl.SetText("Midnight City")
	mw.nowSubLbl.SetText("M83 • Requested by @NeonDrifter")
	mw.progressSlide.SetValue(42.0)
	mw.timeLbl.SetText("01:42 / 04:03")
	mw.playPauseBtn.SetIcon(theme.MediaPauseIcon())
	mw.playPauseBtn.SetTooltip("Pause")

	allCoverURLs := make([]string, 0, len(coverURLs))
	for _, u := range coverURLs {
		allCoverURLs = append(allCoverURLs, u)
	}
	waitForThumbnails(t, allCoverURLs, 5*time.Second)

	mw.Window.Resize(fyne.NewSize(1280, 980))
	mw.Window.Show()

	// 1. Player -> Queue (Hero)
	mw.mainTabs.SelectIndex(0)
	mw.playerView.viewMode = "queue"
	mw.playerView.Refresh()
	captureWindowPNG(t, mw.Window, filepath.Join(outDir, "player-queue.png"))

	// 2. Player -> History
	mw.Window.Resize(fyne.NewSize(1280, 860))
	mw.playerView.viewMode = "history"
	mw.playerView.Refresh()
	captureWindowPNG(t, mw.Window, filepath.Join(outDir, "player-history.png"))

	// 3. Player -> Unplayable
	mw.playerView.viewMode = "unplayable"
	mw.playerView.Refresh()
	captureWindowPNG(t, mw.Window, filepath.Join(outDir, "player-unplayable.png"))

	// Restore queue view mode on tab 0
	mw.playerView.viewMode = "queue"
	mw.playerView.Refresh()

	// 4. Settings
	mw.Window.Resize(fyne.NewSize(1280, 960))
	mw.mainTabs.SelectIndex(1)
	captureWindowPNG(t, mw.Window, filepath.Join(outDir, "settings.png"))

	// 5. Connections
	mw.Window.Resize(fyne.NewSize(1280, 1180))
	mw.mainTabs.SelectIndex(2)
	captureWindowPNG(t, mw.Window, filepath.Join(outDir, "connections.png"))

	// 6. Chat Simulator
	mw.Window.Resize(fyne.NewSize(1280, 860))
	mw.mainTabs.SelectIndex(3)
	captureWindowPNG(t, mw.Window, filepath.Join(outDir, "simulator.png"))

	// 7. OBS & Stream Deck (apply clean display strings after all refreshViews calls)
	mw.Window.Resize(fyne.NewSize(1280, 1260))
	mw.mainTabs.SelectIndex(4)
	mw.overlaysView.portEntry.SetText("8766")
	mw.overlaysView.serverStatusLbl.SetText("● Listening on http://127.0.0.1:8766 [Control API / Stream Deck / OBS] (2 connected clients)")
	mw.overlaysView.tcStatusLbl.SetText(`✓ Linked to TownCrier (C:\Program Files\CrowdDJ) — approve once in TownCrier -> Settings -> Plugins if updated`)
	captureWindowPNG(t, mw.Window, filepath.Join(outDir, "overlays-integrations.png"))
}
