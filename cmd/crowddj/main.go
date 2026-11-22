package main

import (
	"context"
	"log"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/logging"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
	"github.com/mrpoundsign/CrowdDJ/internal/ui"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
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

	secretStore := secrets.NewKeyringStore(secrets.ServiceName)
	ytProvider := ytauth.NewSessionProvider(secretStore)

	resolver := media.NewNativeResolver()
	resolver.SetSessionProvider(ytProvider)

	mainWindow, err := ui.NewMainWindow(cfg, resolver)
	if err != nil {
		log.Fatalf("Fatal: failed to initialize CrowdDJ main window: %v", err)
	}
	defer mainWindow.Close()
	mainWindow.SetYouTubeSessionProvider(ytProvider)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	ytauth.StartBackgroundRefresher(bgCtx, ytProvider, ytauth.DefaultStaleAfter, ytauth.DefaultRefreshInterval)

	mainWindow.ShowAndRun()
}
