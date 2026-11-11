package ui

import (
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
)

var (
	thumbMu    sync.RWMutex
	thumbCache = make(map[string]fyne.Resource)
	httpClient = &http.Client{Timeout: 5 * time.Second}
)

// NewThumbnailImage returns a CanvasObject representing a track's thumbnail.
// If the thumbnail is already cached, it is shown immediately.
// Otherwise, a placeholder icon is shown while the thumbnail loads asynchronously in the background.
func NewThumbnailImage(thumbURL string, width, height float32) *canvas.Image {
	img := canvas.NewImageFromResource(theme.MediaMusicIcon())
	img.SetMinSize(fyne.NewSize(width, height))
	img.FillMode = canvas.ImageFillContain

	if thumbURL == "" {
		return img
	}

	thumbMu.RLock()
	cached, ok := thumbCache[thumbURL]
	thumbMu.RUnlock()

	if ok && cached != nil {
		img.Resource = cached
		return img
	}

	go func() {
		resp, err := httpClient.Get(thumbURL)
		if err != nil || resp.StatusCode != http.StatusOK {
			if resp != nil {
				_ = resp.Body.Close()
			}
			return
		}
		defer resp.Body.Close()

		data, err := io.ReadAll(resp.Body)
		if err != nil || len(data) == 0 {
			return
		}

		res := fyne.NewStaticResource(fmt.Sprintf("thumb_%d.jpg", time.Now().UnixNano()), data)
		thumbMu.Lock()
		thumbCache[thumbURL] = res
		thumbMu.Unlock()

		fyne.Do(func() {
			img.Resource = res
			img.Refresh()
		})
	}()

	return img
}
