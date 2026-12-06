package audio

import (
	"encoding/hex"
	"math"
	"strings"
)

// DeviceInfo represents an enumerated audio playback device.
type DeviceInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsDefault bool   `json:"is_default"`
}

// MatchHexDeviceIDStrings reports whether an enumerated device ID string (canonicalHex)
// matches targetIDHex, supporting both canonical single-hex and legacy double-hex IDs.
func MatchHexDeviceIDStrings(canonicalHex, targetIDHex string) bool {
	c := strings.ToLower(strings.TrimSpace(canonicalHex))
	t := strings.ToLower(strings.TrimSpace(targetIDHex))
	if c == "" || t == "" {
		return false
	}
	if c == t {
		return true
	}
	if decoded, err := hex.DecodeString(t); err == nil && len(decoded) > 0 {
		if strings.ToLower(string(decoded)) == c {
			return true
		}
	}
	return false
}

const (
	SampleRate = 48000
	Channels   = 2
)

// SynthesizeTestChime generates a 48kHz stereo float32 three-note ascending harmonic chime
// (E5 659.25 Hz -> A5 880.00 Hz -> C#6 1108.73 Hz, ~360ms total) for testing audio output devices.
func SynthesizeTestChime() []float32 {
	note1Frames := int(SampleRate * 0.100) // 100ms E5
	note2Frames := int(SampleRate * 0.100) // 100ms A5
	note3Frames := int(SampleRate * 0.160) // 160ms C#6
	totalFrames := note1Frames + note2Frames + note3Frames
	buf := make([]float32, totalFrames*Channels)

	attackFrames := int(0.004 * SampleRate)
	for i := range totalFrames {
		var freq float64
		var localIdx int
		var noteLen int
		switch {
		case i < note1Frames:
			freq = 659.25 // E5
			localIdx = i
			noteLen = note1Frames
		case i < note1Frames+note2Frames:
			freq = 880.00 // A5
			localIdx = i - note1Frames
			noteLen = note2Frames
		default:
			freq = 1108.73 // C#6
			localIdx = i - (note1Frames + note2Frames)
			noteLen = note3Frames
		}

		t := float64(localIdx) / float64(SampleRate)
		env := 1.0
		if localIdx < attackFrames {
			env = float64(localIdx) / float64(attackFrames)
		}
		progress := float64(localIdx) / float64(noteLen)
		decay := math.Exp(-3.8 * progress)

		fundamental := math.Sin(2.0 * math.Pi * freq * t)
		harmonic := 0.25 * math.Sin(2.0*math.Pi*(freq*2.0)*t)
		sample := float32(0.35 * env * decay * (fundamental + harmonic))

		buf[i*2] = sample
		buf[i*2+1] = sample
	}
	return buf
}
