package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestLoadOrFetchThumbnailDiskCache(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	pngBytes := makeTestPNG(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer srv.Close()

	// 1st call fetches over HTTP and writes to disk cache.
	res, ok := loadOrFetchThumbnail(srv.URL + "/thumb.png")
	if !ok || res == nil {
		t.Fatalf("expected valid thumbnail resource, got ok=%v res=%v", ok, res)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit, got %d", hits.Load())
	}

	diskPath := thumbDiskPath(srv.URL + "/thumb.png")
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("expected cached file at %s: %v", diskPath, err)
	}

	// 2nd call should load from disk without hitting HTTP.
	res2, ok2 := loadOrFetchThumbnail(srv.URL + "/thumb.png")
	if !ok2 || res2 == nil {
		t.Fatalf("expected disk-cached thumbnail resource, got ok=%v res=%v", ok2, res2)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected HTTP hits to remain 1 on disk cache hit, got %d", hits.Load())
	}
}

func TestLoadOrFetchThumbnailRejectsInvalidImage(t *testing.T) {
	t.Setenv("CROWDDJ_CONFIG_DIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not an image"))
	}))
	defer srv.Close()

	res, ok := loadOrFetchThumbnail(srv.URL + "/bad.jpg")
	if !ok || res != nil {
		t.Fatalf("expected ok=true (cached negative) and res=nil for invalid image, got ok=%v res=%v", ok, res)
	}
}
