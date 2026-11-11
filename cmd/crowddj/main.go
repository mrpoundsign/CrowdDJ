package main

import (
	"log"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/logging"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/ui"
)

func main() {
	logPath, err := logging.Init("")
	if err != nil {
		log.Printf("Warning: failed to initialize log file: %v", err)
	} else {
		log.Printf("=== CrowdDJ Starting (Log: %s) ===", logPath)
	}
	defer logging.Close()

	cfg, err := config.Load()
	if err != nil {
		log.Printf("Notice: could not load config, using defaults: %v", err)
		cfg = config.DefaultConfig()
	}

	var resolver media.Resolver
	ytRes, err := media.NewYtDlpResolver("")
	if err != nil {
		log.Printf("Notice: yt-dlp binary not found on PATH or AppData. Using mock resolver until installed via Connections tab: %v", err)
		resolver = media.NewMockResolver()
	} else {
		resolver = ytRes
	}

	mainWindow, err := ui.NewMainWindow(cfg, resolver)
	if err != nil {
		log.Fatalf("Fatal: failed to initialize CrowdDJ main window: %v", err)
	}

	mainWindow.ShowAndRun()
}
