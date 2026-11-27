package towncrierlink

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	// PluginUUID is CrowdDJ's canonical TownCrier plugin identifier.
	PluginUUID = "com.github.mrpoundsign.crowddj"
	// LinkFileName is the drop-in descriptor file read by TownCrier's plugin host.
	LinkFileName = "com.github.mrpoundsign.crowddj.link.json"
	// ManifestFileName is the TownCrier native plugin manifest filename.
	ManifestFileName = "plugin.json"
)

// Status describes the detection and registration state of CrowdDJ's TownCrier link.
type Status struct {
	TownCrierDetected bool
	Linked            bool
	PluginDir         string
	LinkPath          string
}

type linkDescriptor struct {
	PluginDir string `json:"plugin_dir"`
}

type pluginManifest struct {
	UUID        string            `json:"uuid"`
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Author      string            `json:"author"`
	Description string            `json:"description"`
	Binaries    map[string]string `json:"binaries"`
}

// DefaultTownCrierNativeDir returns TownCrier's managed native plugins drop-in directory.
func DefaultTownCrierNativeDir() (string, error) {
	if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			return filepath.Join(appData, "com.github.mrpoundsign.towncrier", "plugins", "native"), nil
		}
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("towncrierlink: resolve user config dir: %w", err)
	}
	return filepath.Join(cfgDir, "com.github.mrpoundsign.towncrier", "plugins", "native"), nil
}

func resolveNativeDir(targetNativeDir string) (string, error) {
	dir := strings.TrimSpace(targetNativeDir)
	if dir != "" {
		return filepath.Clean(dir), nil
	}
	if testing.Testing() {
		return "", errors.New("towncrierlink: refusing to access default user directory during unit tests")
	}
	return DefaultTownCrierNativeDir()
}

// IsTownCrierInstalled reports whether TownCrier's configuration/plugin directory exists on this host.
func IsTownCrierInstalled(targetNativeDir string) bool {
	if testing.Testing() && strings.TrimSpace(targetNativeDir) == "" {
		return false
	}
	dir, err := resolveNativeDir(targetNativeDir)
	if err != nil {
		return false
	}
	for _, cand := range []string{dir, filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
		if info, statErr := os.Stat(cand); statErr == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// IsLinked reports whether a valid CrowdDJ .link.json exists inside targetNativeDir and returns its plugin_dir.
func IsLinked(targetNativeDir string) (bool, string) {
	if testing.Testing() && strings.TrimSpace(targetNativeDir) == "" {
		return false, ""
	}
	dir, err := resolveNativeDir(targetNativeDir)
	if err != nil {
		return false, ""
	}
	linkPath := filepath.Join(dir, LinkFileName)
	raw, err := os.ReadFile(linkPath)
	if err != nil {
		return false, ""
	}
	var desc linkDescriptor
	if err := json.Unmarshal(raw, &desc); err != nil {
		return false, ""
	}
	pluginDir := strings.TrimSpace(desc.PluginDir)
	if pluginDir == "" || !filepath.IsAbs(pluginDir) {
		return false, ""
	}
	return true, filepath.Clean(pluginDir)
}

// CheckStatus returns TownCrier detection and CrowdDJ link status for targetNativeDir.
func CheckStatus(targetNativeDir string) Status {
	detected := IsTownCrierInstalled(targetNativeDir)
	linked, pluginDir := IsLinked(targetNativeDir)
	var linkPath string
	if dir, err := resolveNativeDir(targetNativeDir); err == nil && linked {
		linkPath = filepath.Join(dir, LinkFileName)
	}
	return Status{
		TownCrierDetected: detected,
		Linked:            linked,
		PluginDir:         pluginDir,
		LinkPath:          linkPath,
	}
}

// EnsurePluginManifest writes a valid plugin.json inside pluginDir if one does not already exist.
func EnsurePluginManifest(pluginDir, exeBaseName string) error {
	cleanDir := filepath.Clean(strings.TrimSpace(pluginDir))
	if cleanDir == "" || cleanDir == "." {
		return errors.New("towncrierlink: plugin directory is required")
	}
	info, err := os.Stat(cleanDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("towncrierlink: plugin directory %q does not exist", cleanDir)
	}
	manifestPath := filepath.Join(cleanDir, ManifestFileName)
	if st, statErr := os.Stat(manifestPath); statErr == nil && !st.IsDir() && st.Size() > 0 {
		return nil
	}

	bins := map[string]string{
		"windows/amd64": "CrowdDJ.exe",
		"linux/amd64":   "crowddj",
		"darwin/arm64":  "crowddj",
		"darwin/amd64":  "crowddj",
	}
	if base := strings.TrimSpace(filepath.Base(exeBaseName)); base != "" && base != "." && base != string(filepath.Separator) {
		bins[runtime.GOOS+"/"+runtime.GOARCH] = base
	}

	m := pluginManifest{
		UUID:        PluginUUID,
		Name:        "CrowdDJ",
		Version:     "1.0.0",
		Author:      "mrpoundsign",
		Description: "Stream song requests, backup playlists, YouTube Music playback, TTS audio ducking, and OBS Now Playing overlay.",
		Binaries:    bins,
	}
	encoded, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return writeFileAtomically(cleanDir, manifestPath, encoded)
}

// InstallLink ensures pluginDir has a plugin.json manifest and atomically writes CrowdDJ's
// .link.json descriptor into TownCrier's plugins/native directory.
func InstallLink(pluginDir, targetNativeDir string) (string, error) {
	trimmedPluginDir := strings.TrimSpace(pluginDir)
	if trimmedPluginDir == "" {
		return "", errors.New("towncrierlink: plugin directory is required")
	}
	absDir, err := filepath.Abs(filepath.Clean(trimmedPluginDir))
	if err != nil {
		return "", fmt.Errorf("towncrierlink: resolve plugin dir: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("towncrierlink: plugin directory %q does not exist", absDir)
	}
	if err := EnsurePluginManifest(absDir, ""); err != nil {
		return "", err
	}

	nativeDir, err := resolveNativeDir(targetNativeDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(nativeDir, 0o755); err != nil {
		return "", fmt.Errorf("towncrierlink: create native plugins dir: %w", err)
	}

	encoded, err := json.MarshalIndent(linkDescriptor{PluginDir: absDir}, "", "  ")
	if err != nil {
		return "", err
	}
	encoded = append(encoded, '\n')

	linkPath := filepath.Join(nativeDir, LinkFileName)
	if err := writeFileAtomically(nativeDir, linkPath, encoded); err != nil {
		return "", fmt.Errorf("towncrierlink: write link descriptor: %w", err)
	}
	return linkPath, nil
}

// RemoveLink deletes CrowdDJ's .link.json descriptor from TownCrier's plugins/native directory.
func RemoveLink(targetNativeDir string) error {
	if testing.Testing() && strings.TrimSpace(targetNativeDir) == "" {
		return errors.New("towncrierlink: refusing to access default user directory during unit tests")
	}
	nativeDir, err := resolveNativeDir(targetNativeDir)
	if err != nil {
		return err
	}
	linkPath := filepath.Join(nativeDir, LinkFileName)
	if err := os.Remove(linkPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("towncrierlink: remove link descriptor: %w", err)
	}
	return nil
}

func writeFileAtomically(baseDir, destPath string, data []byte) error {
	tmpFile, err := os.CreateTemp(baseDir, ".stage-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	_ = os.Remove(destPath)
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}
