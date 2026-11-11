//go:build !cgo

package audio

import (
	"strings"
)

// MatchDeviceID reports whether device ID matches target.
func MatchDeviceID(id string, targetIDHex string) bool {
	return strings.EqualFold(strings.TrimSpace(id), strings.TrimSpace(targetIDHex))
}

// EnumeratePlaybackDevices returns mock devices when CGO is disabled.
func EnumeratePlaybackDevices() ([]DeviceInfo, error) {
	return []DeviceInfo{
		{ID: "default", Name: "Default Audio Device", IsDefault: true},
		{ID: "mock-headphones", Name: "Headphones (Virtual)", IsDefault: false},
	}, nil
}
