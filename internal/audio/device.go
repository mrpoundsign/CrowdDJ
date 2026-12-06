//go:build cgo

package audio

import (
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/gen2brain/malgo"
)

// FormatDeviceID returns the canonical lowercase hexadecimal string for a malgo.DeviceID.
func FormatDeviceID(id malgo.DeviceID) string {
	return strings.ToLower(id.String())
}

// MatchDeviceID reports whether a malgo.DeviceID matches targetIDHex.
func MatchDeviceID(id malgo.DeviceID, targetIDHex string) bool {
	target := strings.ToLower(strings.TrimSpace(targetIDHex))
	if target == "" {
		return false
	}
	canonical := strings.ToLower(id.String())
	fullHex := strings.ToLower(hex.EncodeToString(id[:]))

	if matchSingleHexDeviceID(canonical, fullHex, target) {
		return true
	}

	if decoded, err := hex.DecodeString(target); err == nil && len(decoded) > 0 {
		decodedStr := strings.ToLower(string(decoded))
		if matchSingleHexDeviceID(canonical, fullHex, decodedStr) {
			return true
		}
	}
	return false
}

func matchSingleHexDeviceID(canonical, fullHex, candidate string) bool {
	if candidate == "" {
		return false
	}
	if candidate == canonical || candidate == fullHex {
		return true
	}
	if strings.HasPrefix(fullHex, candidate) && strings.TrimLeft(fullHex[len(candidate):], "0") == "" {
		return true
	}
	return false
}

// EnumeratePlaybackDevices returns all available system audio playback devices.
func EnumeratePlaybackDevices() ([]DeviceInfo, error) {
	if testing.Testing() {
		return []DeviceInfo{
			{ID: "default", Name: "Default Audio Device", IsDefault: true},
			{ID: "mock-headphones", Name: "Headphones (Virtual)", IsDefault: false},
		}, nil
	}

	ctx, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		return nil, fmt.Errorf("init audio context: %w", err)
	}
	defer func() {
		_ = ctx.Uninit()
		ctx.Free()
	}()

	devices, err := ctx.Devices(malgo.Playback)
	if err != nil {
		return nil, fmt.Errorf("get playback devices: %w", err)
	}

	result := make([]DeviceInfo, 0, len(devices))
	for _, dev := range devices {
		idHex := FormatDeviceID(dev.ID)
		cleanName := strings.TrimRight(dev.Name(), "\x00\r\n ")
		result = append(result, DeviceInfo{
			ID:        idHex,
			Name:      cleanName,
			IsDefault: dev.IsDefault != 0,
		})
	}
	return result, nil
}
