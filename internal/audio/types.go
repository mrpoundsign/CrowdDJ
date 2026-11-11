package audio

// DeviceInfo represents an enumerated audio playback device.
type DeviceInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsDefault bool   `json:"is_default"`
}

const (
	SampleRate = 48000
	Channels   = 2
)
