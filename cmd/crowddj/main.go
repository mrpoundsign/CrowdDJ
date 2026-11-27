package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"slices"

	"github.com/mrpoundsign/CrowdDJ/internal/config"
	"github.com/mrpoundsign/CrowdDJ/internal/logging"
	"github.com/mrpoundsign/CrowdDJ/internal/media"
	"github.com/mrpoundsign/CrowdDJ/internal/plugin"
	"github.com/mrpoundsign/CrowdDJ/internal/secrets"
	"github.com/mrpoundsign/CrowdDJ/internal/ui"
	"github.com/mrpoundsign/CrowdDJ/internal/ytauth"
	"github.com/mrpoundsign/TownCrier/pkg/pluginsdk"
)

func run() error {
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

	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	ytauth.StartBackgroundRefresher(bgCtx, ytProvider, ytauth.DefaultStaleAfter, ytauth.DefaultRefreshInterval)

	if slices.Contains(os.Args[1:], "--towncrier-plugin") {
		p := plugin.NewCrowdDJPlugin(cfg, ytProvider, resolver)
		pluginsdk.Register(p)
		if runErr := pluginsdk.Run(); runErr != nil {
			log.Printf("CrowdDJ plugin exited with error: %v", runErr)
		}
		_ = p.Shutdown()
		return nil
	}

	mainWindow, err := ui.NewMainWindow(cfg, resolver)
	if err != nil {
		return fmt.Errorf("failed to initialize CrowdDJ main window: %w", err)
	}
	defer mainWindow.Close()
	mainWindow.SetYouTubeSessionProvider(ytProvider)

	mainWindow.ShowAndRun()
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Printf("Fatal: %v", err)
		os.Exit(1)
	}
}
