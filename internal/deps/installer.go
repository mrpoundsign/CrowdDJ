package deps

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

const (
	ytDlpWinURL = "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp.exe"
	ytDlpUnixURL = "https://github.com/yt-dlp/yt-dlp/releases/latest/download/yt-dlp"
	ffmpegWinURL = "https://github.com/yt-dlp/FFmpeg-Builds/releases/download/latest/ffmpeg-master-latest-win64-gpl.zip"
)

// Status reports the presence and paths of external media dependencies.
type Status struct {
	YtDlpPath   string
	YtDlpFound  bool
	FFmpegPath  string
	FFmpegFound bool
}

// Ready reports whether both yt-dlp and ffmpeg are available.
func (s Status) Ready() bool {
	return s.YtDlpFound && s.FFmpegFound
}

var (
	binDirOnce sync.Once
	binDirPath string
)

// BinDir returns the directory dedicated for CrowdDJ bundled binaries.
func BinDir() (string, error) {
	cfgDir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cfgDir, "bin")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("create bin dir: %w", err)
	}
	return dir, nil
}

// FindBinary looks for a binary in BinDir, then current working directory, then system PATH.
func FindBinary(name string) (string, error) {
	exeName := name
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(exeName), ".exe") {
		exeName += ".exe"
	}

	// 1. Check CrowdDJ AppData BinDir
	if binDir, err := BinDir(); err == nil {
		localPath := filepath.Join(binDir, exeName)
		if fi, err := os.Stat(localPath); err == nil && !fi.IsDir() {
			return localPath, nil
		}
	}

	// 2. Check local ./bin directory
	localRel := filepath.Join("bin", exeName)
	if fi, err := os.Stat(localRel); err == nil && !fi.IsDir() {
		if abs, err := filepath.Abs(localRel); err == nil {
			return abs, nil
		}
		return localRel, nil
	}

	// 3. Check system PATH
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath(exeName); err == nil {
			return p, nil
		}
	}

	return "", fmt.Errorf("binary %q not found", name)
}

// CheckStatus checks availability of both yt-dlp and ffmpeg.
func CheckStatus() Status {
	s := Status{}
	if p, err := FindBinary("yt-dlp"); err == nil {
		s.YtDlpPath = p
		s.YtDlpFound = true
	}
	if p, err := FindBinary("ffmpeg"); err == nil {
		s.FFmpegPath = p
		s.FFmpegFound = true
	}
	return s
}

// ProgressFunc reports download progress (0.0 to 1.0) and status message.
type ProgressFunc func(message string, percent float64)

// DownloadFile downloads a URL to targetPath with progress reporting.
func DownloadFile(ctx context.Context, url, targetPath string, progress ProgressFunc) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("create download request: %w", err)
	}
	req.Header.Set("User-Agent", "CrowdDJ/1.0")

	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("download %s returned status %s", url, resp.Status)
	}

	tmpFile := targetPath + ".downloading"
	_ = os.Remove(tmpFile)
	out, err := os.Create(tmpFile)
	if err != nil {
		return fmt.Errorf("create temp download file: %w", err)
	}
	defer func() {
		_ = out.Close()
		_ = os.Remove(tmpFile)
	}()

	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 64*1024)

	lastUpdate := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := out.Write(buf[:n]); writeErr != nil {
				return fmt.Errorf("write download chunk: %w", writeErr)
			}
			downloaded += int64(n)
			if progress != nil && time.Since(lastUpdate) > 100*time.Millisecond {
				lastUpdate = time.Now()
				pct := 0.0
				if total > 0 {
					pct = float64(downloaded) / float64(total)
				}
				progress(fmt.Sprintf("%.1f / %.1f MB", float64(downloaded)/(1024*1024), float64(total)/(1024*1024)), pct)
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return fmt.Errorf("read download chunk: %w", readErr)
		}
	}

	_ = out.Close()
	_ = os.Remove(targetPath)
	if err := os.Rename(tmpFile, targetPath); err != nil {
		return fmt.Errorf("rename to target %s: %w", targetPath, err)
	}

	// Ensure binary has executable permissions on unix
	if runtime.GOOS != "windows" {
		_ = os.Chmod(targetPath, 0755)
	}

	if progress != nil {
		progress("Download complete", 1.0)
	}
	return nil
}

// DownloadYtDlp fetches yt-dlp into BinDir.
func DownloadYtDlp(ctx context.Context, progress ProgressFunc) (string, error) {
	binDir, err := BinDir()
	if err != nil {
		return "", err
	}

	url := ytDlpUnixURL
	exeName := "yt-dlp"
	if runtime.GOOS == "windows" {
		url = ytDlpWinURL
		exeName = "yt-dlp.exe"
	}

	target := filepath.Join(binDir, exeName)
	if progress != nil {
		progress("Downloading yt-dlp...", 0.0)
	}

	if err := DownloadFile(ctx, url, target, progress); err != nil {
		return "", fmt.Errorf("download yt-dlp: %w", err)
	}
	return target, nil
}

// DownloadFFmpeg fetches FFmpeg archive and extracts the binary into BinDir.
func DownloadFFmpeg(ctx context.Context, progress ProgressFunc) (string, error) {
	if runtime.GOOS != "windows" {
		return "", fmt.Errorf("automatic ffmpeg download is only supported on Windows. Please install ffmpeg via your package manager")
	}

	binDir, err := BinDir()
	if err != nil {
		return "", err
	}

	zipTarget := filepath.Join(binDir, "ffmpeg-bundle.zip")
	targetExe := filepath.Join(binDir, "ffmpeg.exe")

	if progress != nil {
		progress("Downloading FFmpeg zip package (~35MB)...", 0.0)
	}

	if err := DownloadFile(ctx, ffmpegWinURL, zipTarget, progress); err != nil {
		return "", fmt.Errorf("download ffmpeg zip: %w", err)
	}
	defer os.Remove(zipTarget)

	if progress != nil {
		progress("Extracting ffmpeg.exe...", 0.95)
	}

	zr, err := zip.OpenReader(zipTarget)
	if err != nil {
		return "", fmt.Errorf("open ffmpeg zip: %w", err)
	}
	defer zr.Close()

	var foundFile *zip.File
	for _, f := range zr.File {
		if strings.EqualFold(filepath.Base(f.Name), "ffmpeg.exe") {
			foundFile = f
			break
		}
	}

	if foundFile == nil {
		return "", fmt.Errorf("ffmpeg.exe not found inside zip package")
	}

	rc, err := foundFile.Open()
	if err != nil {
		return "", fmt.Errorf("open ffmpeg.exe from zip: %w", err)
	}
	defer rc.Close()

	tmpOut := targetExe + ".tmp"
	_ = os.Remove(tmpOut)
	outFile, err := os.Create(tmpOut)
	if err != nil {
		return "", fmt.Errorf("create target ffmpeg.exe: %w", err)
	}

	if _, err := io.Copy(outFile, rc); err != nil {
		_ = outFile.Close()
		_ = os.Remove(tmpOut)
		return "", fmt.Errorf("extract ffmpeg.exe: %w", err)
	}
	_ = outFile.Close()

	_ = os.Remove(targetExe)
	if err := os.Rename(tmpOut, targetExe); err != nil {
		return "", fmt.Errorf("install ffmpeg.exe: %w", err)
	}

	if progress != nil {
		progress("FFmpeg ready", 1.0)
	}
	return targetExe, nil
}
