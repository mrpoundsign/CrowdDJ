package ui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"github.com/mrpoundsign/CrowdDJ/internal/config"
	_ "golang.org/x/image/webp"
)

var (
	thumbMu      sync.RWMutex
	thumbCache   = make(map[string]fyne.Resource)
	thumbWaiters = make(map[string][]*canvas.Image)
	httpClient   = &http.Client{Timeout: 5 * time.Second}
)

func thumbDiskPath(thumbURL string) string {
	dir, err := config.ConfigDir()
	if err != nil || dir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(thumbURL))
	return filepath.Join(dir, "thumbs", hex.EncodeToString(sum[:])+".img")
}

// NewThumbnailImage returns a CanvasObject representing a track's thumbnail.
// If the thumbnail is already cached in memory, it is shown immediately.
// Otherwise, a placeholder icon is shown while it loads asynchronously from disk cache or HTTP
// with in-flight deduplication.
func NewThumbnailImage(thumbURL string, width, height float32) *canvas.Image {
	img := canvas.NewImageFromResource(theme.MediaMusicIcon())
	img.SetMinSize(fyne.NewSize(width, height))
	img.FillMode = canvas.ImageFillContain

	if thumbURL == "" || (!strings.HasPrefix(thumbURL, "http://") && !strings.HasPrefix(thumbURL, "https://")) {
		return img
	}

	thumbMu.Lock()
	if cached, ok := thumbCache[thumbURL]; ok {
		thumbMu.Unlock()
		if cached != nil {
			img.Resource = cached
		}
		return img
	}

	// Deduplicate concurrent requests for the same URL.
	if waiters, inFlight := thumbWaiters[thumbURL]; inFlight {
		thumbWaiters[thumbURL] = append(waiters, img)
		thumbMu.Unlock()
		return img
	}
	thumbWaiters[thumbURL] = []*canvas.Image{img}
	thumbMu.Unlock()

	go func() {
		res, ok := loadOrFetchThumbnail(thumbURL)

		thumbMu.Lock()
		waiters := thumbWaiters[thumbURL]
		delete(thumbWaiters, thumbURL)
		if ok {
			thumbCache[thumbURL] = res
		}
		thumbMu.Unlock()

		if res == nil {
			return
		}

		fyne.Do(func() {
			for _, w := range waiters {
				w.Resource = res
				w.Refresh()
			}
		})
	}()

	return img
}

func loadOrFetchThumbnail(thumbURL string) (fyne.Resource, bool) {
	diskPath := thumbDiskPath(thumbURL)
	if diskPath != "" {
		if data, err := os.ReadFile(diskPath); err == nil && len(data) > 0 {
			if _, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
				return fyne.NewStaticResource(fmt.Sprintf("%s.%s", filepath.Base(diskPath), format), data), true
			}
		}
	}

	resp, err := httpClient.Get(thumbURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil || len(data) == 0 {
		return nil, false
	}

	// Validate image bytes (including WebP) before handing to Fyne so Fyne
	// does not spam "image: unknown format" errors on every render pass.
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, true
	}

	if diskPath != "" {
		if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err == nil {
			_ = os.WriteFile(diskPath, data, 0o644)
		}
	}

	name := fmt.Sprintf("thumb_%d.%s", time.Now().UnixNano(), format)
	if diskPath != "" {
		name = fmt.Sprintf("%s.%s", filepath.Base(diskPath), format)
	}
	return fyne.NewStaticResource(name, data), true
}
