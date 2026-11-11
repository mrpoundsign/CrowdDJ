package logging

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
)

var (
	mu      sync.Mutex
	logFile *os.File
	logPath string
)

type multiWriter struct {
	writers []io.Writer
}

func (w *multiWriter) Write(p []byte) (n int, err error) {
	for _, writer := range w.writers {
		if writer != nil {
			_, _ = writer.Write(p)
		}
	}
	return len(p), nil
}

// Init initializes application logging to a persistent log file and stderr.
// If customPath is empty, it defaults to %APPDATA%/CrowdDJ/logs/crowddj.log.
func Init(customPath string) (string, error) {
	mu.Lock()
	defer mu.Unlock()

	if logFile != nil {
		return logPath, nil
	}

	target := customPath
	if target == "" {
		configDir, err := config.ConfigDir()
		if err != nil {
			configDir = "."
		}
		target = filepath.Join(configDir, "logs", "crowddj.log")
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", fmt.Errorf("create log dir: %w", err)
	}

	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", fmt.Errorf("open log file: %w", err)
	}

	logFile = f
	logPath = target

	var writers []io.Writer
	writers = append(writers, f)
	if os.Stderr != nil {
		writers = append(writers, os.Stderr)
	}

	log.SetOutput(&multiWriter{writers: writers})
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds | log.Lshortfile)

	return target, nil
}

// LogPath returns the active log file path.
func LogPath() string {
	mu.Lock()
	defer mu.Unlock()
	return logPath
}

// Close flushes and closes the active log file.
func Close() {
	mu.Lock()
	defer mu.Unlock()
	if logFile != nil {
		_ = logFile.Sync()
		_ = logFile.Close()
		logFile = nil
	}
}

// Sync flushes pending log writes to disk.
func Sync() {
	mu.Lock()
	defer mu.Unlock()
	if logFile != nil {
		_ = logFile.Sync()
	}
}
