package audio

import (
	"testing"
	"time"
)

func TestAudioEnumerate(t *testing.T) {
	devices, err := EnumeratePlaybackDevices()
	if err != nil {
		t.Fatalf("unexpected error enumerating devices: %v", err)
	}
	if len(devices) == 0 {
		t.Errorf("expected at least 1 audio device")
	}
}

func TestStreamPlayerBasics(t *testing.T) {
	player, err := NewStreamPlayer("")
	if err != nil {
		t.Fatalf("failed to create player: %v", err)
	}
	defer player.Close()

	player.SetVolume(0.5)
	if vol := player.Volume(); vol < 0.49 || vol > 0.51 {
		t.Errorf("expected volume ~0.5, got %f", vol)
	}

	player.Pause()
	if !player.IsPaused() {
		t.Errorf("expected player to be paused")
	}

	player.Resume()
	if player.IsPaused() {
		t.Errorf("expected player to be resumed")
	}

	player.Stop()
	if player.Elapsed() != time.Duration(0) {
		t.Errorf("expected 0 elapsed time after stop")
	}

	chime := SynthesizeTestChime()
	if len(chime) == 0 || len(chime)%4 != 0 {
		t.Fatalf("expected non-empty stereo s16le chime buffer, got %d bytes", len(chime))
	}

	if err := player.PlayTestChime(); err != nil {
		t.Errorf("unexpected error playing test chime: %v", err)
	}
}
