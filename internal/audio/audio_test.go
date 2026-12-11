package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"testing"
	"time"

	"github.com/tphakala/go-opus/oggopus"
	"github.com/tphakala/go-opus/opus"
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
	defer func() { _ = player.Close() }()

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

func TestDecodeOggOpusAndPlayReader(t *testing.T) {
	// Generate 100ms of 440Hz stereo 48kHz PCM (int16 little-endian)
	const numFrames = 4800
	pcmBytes := make([]byte, numFrames*2*2)
	for i := range numFrames {
		val := int16(math.Sin(2*math.Pi*440*float64(i)/48000.0) * 16000)
		binary.LittleEndian.PutUint16(pcmBytes[i*4:i*4+2], uint16(val))
		binary.LittleEndian.PutUint16(pcmBytes[i*4+2:i*4+4], uint16(val))
	}

	var oggBuf bytes.Buffer
	err := oggopus.EncodeInterleaved(&oggBuf, oggopus.Config{
		SampleRate: 48000,
		Channels:   2,
		Bitrate:    128000,
	}, pcmBytes)
	if err != nil {
		t.Fatalf("failed to encode ogg opus: %v", err)
	}

	var decoded []float32
	if err := DecodeAudioStream(context.Background(), bytes.NewReader(oggBuf.Bytes()), func(samples []float32) error {
		decoded = append(decoded, samples...)
		return nil
	}); err != nil {
		t.Fatalf("DecodeAudioStream failed on Ogg Opus: %v", err)
	}

	if len(decoded) < numFrames {
		t.Fatalf("expected decoded samples >= %d, got %d", numFrames, len(decoded))
	}

	// Test PlayReader with the encoded stream
	player, err := NewStreamPlayer("")
	if err != nil {
		t.Fatalf("NewStreamPlayer: %v", err)
	}
	defer func() { _ = player.Close() }()

	done := make(chan error, 1)
	if err := player.PlayReader(context.Background(), io.NopCloser(bytes.NewReader(oggBuf.Bytes())), func(err error) {
		done <- err
	}); err != nil {
		t.Fatalf("PlayReader failed: %v", err)
	}

	select {
	case finishErr := <-done:
		if finishErr != nil {
			t.Errorf("unexpected PlayReader finish err: %v", finishErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for PlayReader to finish")
	}
}

func TestDecodeWebMOpus(t *testing.T) {
	// Encode 2 frames (20ms = 960 samples per channel each) using opus.NewEncoder
	enc, err := opus.NewEncoder(opus.EncoderConfig{
		SampleRate: 48000,
		Channels:   2,
		Bitrate:    128000,
	})
	if err != nil {
		t.Fatalf("opus.NewEncoder: %v", err)
	}

	pcmIn := make([]int16, 960*2)
	for i := range 960 {
		v := int16(math.Sin(2*math.Pi*440*float64(i)/48000.0) * 14000)
		pcmIn[i*2] = v
		pcmIn[i*2+1] = v
	}

	pktBuf := make([]byte, 4000)
	n1, err := enc.Encode(pcmIn, pktBuf)
	if err != nil || n1 <= 0 {
		t.Fatalf("opus encode frame 1 failed: %v", err)
	}
	frame1 := append([]byte(nil), pktBuf[:n1]...)

	n2, err := enc.Encode(pcmIn, pktBuf)
	if err != nil || n2 <= 0 {
		t.Fatalf("opus encode frame 2 failed: %v", err)
	}
	frame2 := append([]byte(nil), pktBuf[:n2]...)

	// Construct minimal valid WebM container with TrackEntry (A_OPUS) and Cluster SimpleBlocks
	webmBytes := buildMinimalWebMOpus(1, 2, [][]byte{frame1, frame2})

	var totalSamples int
	err = DecodeAudioStream(context.Background(), bytes.NewReader(webmBytes), func(samples []float32) error {
		totalSamples += len(samples)
		return nil
	})
	if err != nil {
		t.Fatalf("DecodeAudioStream failed on WebM Opus: %v", err)
	}
	if totalSamples != 960*2*2 {
		t.Errorf("expected %d stereo samples from 2x20ms Opus frames, got %d", 960*2*2, totalSamples)
	}
}

func buildMinimalWebMOpus(trackNum byte, channels byte, frames [][]byte) []byte {
	var buf bytes.Buffer

	// 1. EBML Header (0x1A45DFA3) with empty payload
	buf.Write([]byte{0x1A, 0x45, 0xDF, 0xA3, 0x80})

	// Build TrackEntry (0xAE)
	var trackEntry bytes.Buffer
	// TrackNumber (0xD7), size 1, val trackNum
	trackEntry.Write([]byte{0xD7, 0x81, trackNum})
	// TrackType (0x83), size 1, val 2 (audio)
	trackEntry.Write([]byte{0x83, 0x81, 0x02})
	// CodecID (0x86), size 6, "A_OPUS"
	trackEntry.Write([]byte{0x86, 0x86})
	trackEntry.WriteString("A_OPUS")
	// Audio (0xE1), size 3 -> Channels (0x9F), size 1, val channels
	trackEntry.Write([]byte{0xE1, 0x83, 0x9F, 0x81, channels})
	// CodecPrivate (0x63A2), size 19, OpusHead with 0 preSkip
	opusHead := make([]byte, 19)
	copy(opusHead[0:8], "OpusHead")
	opusHead[8] = 1
	opusHead[9] = channels
	binary.LittleEndian.PutUint16(opusHead[10:12], 0) // preSkip = 0
	binary.LittleEndian.PutUint32(opusHead[12:16], 48000)
	trackEntry.Write([]byte{0x63, 0xA2, byte(0x80 | len(opusHead))})
	trackEntry.Write(opusHead)

	var tracks bytes.Buffer
	tracks.WriteByte(0xAE)
	writeEBMLDataSize(&tracks, len(trackEntry.Bytes()))
	tracks.Write(trackEntry.Bytes())

	var cluster bytes.Buffer
	for i, f := range frames {
		// SimpleBlock (0xA3): track VINT (0x80|trackNum), int16 timecode, flags (0x80 keyframe, no lacing), frame bytes
		blockLen := 4 + len(f)
		cluster.WriteByte(0xA3)
		writeEBMLDataSize(&cluster, blockLen)
		cluster.WriteByte(0x80 | trackNum)
		tc := uint16(i * 20)
		cluster.WriteByte(byte(tc >> 8))
		cluster.WriteByte(byte(tc))
		cluster.WriteByte(0x80)
		cluster.Write(f)
	}

	var segment bytes.Buffer
	// Tracks (0x1654AE6B)
	segment.Write([]byte{0x16, 0x54, 0xAE, 0x6B})
	writeEBMLDataSize(&segment, len(tracks.Bytes()))
	segment.Write(tracks.Bytes())
	// Cluster (0x1F43B675)
	segment.Write([]byte{0x1F, 0x43, 0xB6, 0x75})
	writeEBMLDataSize(&segment, len(cluster.Bytes()))
	segment.Write(cluster.Bytes())

	// Segment (0x18538067)
	buf.Write([]byte{0x18, 0x53, 0x80, 0x67})
	writeEBMLDataSize(&buf, len(segment.Bytes()))
	buf.Write(segment.Bytes())

	return buf.Bytes()
}

func writeEBMLDataSize(w *bytes.Buffer, n int) {
	if n < 127 {
		w.WriteByte(byte(0x80 | n))
		return
	}
	w.WriteByte(byte(0x40 | ((n >> 8) & 0x3F)))
	w.WriteByte(byte(n & 0xFF))
}

func TestMP4AACHelpers(t *testing.T) {
	// 44100 Hz stereo AAC-LC -> 0x12 0x10
	cfg := synthesizeAACLCConfig(44100, 2)
	if len(cfg) != 2 || cfg[0] != 0x12 || cfg[1] != 0x10 {
		t.Fatalf("expected 0x12 0x10 for 44100Hz stereo AAC-LC, got %x", cfg)
	}

	// parseESDSAudioSpecificConfig extracts tag 0x05 payload (0x03 ES_Descriptor -> 0x04 DecoderConfig -> 0x05 DecoderSpecificInfo)
	esds := []byte{
		0x03, 0x16, 0x00, 0x01, 0x00,
		0x04, 0x11, 0x40, 0x15, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x05, 0x02, 0x11, 0x90,
	}
	asc := parseESDSAudioSpecificConfig(esds)
	if len(asc) != 2 || asc[0] != 0x11 || asc[1] != 0x90 {
		t.Fatalf("expected 0x11 0x90 from esds, got %x", asc)
	}

	// normalizeTo48kStereo resamples 44100 Hz stereo -> 48000 Hz stereo
	in := make([]float32, 441*2) // 10ms at 44.1kHz stereo
	out := normalizeTo48kStereo(in, 44100, 2)
	if len(out) != 480*2 {
		t.Errorf("expected 960 samples (480 stereo frames), got %d", len(out))
	}
}

func TestIsSupportedContainerHeader(t *testing.T) {
	cases := []struct {
		name string
		hdr  []byte
		want bool
	}{
		{"webm", []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42, 0x86, 0x81}, true},
		{"ogg", []byte("OggS\x00\x02\x00\x00"), true},
		{"wav", []byte("RIFF\x24\x00\x00\x00"), true},
		{"mp4_ftyp", []byte("\x00\x00\x00\x18ftyp"), true},
		{"mp4_moov", []byte("\x00\x00\x00\x20moov"), true},
		{"mp4_moof", []byte("\x00\x00\x00\x10moof"), true},
		{"mp4_sidx", []byte("\x00\x00\x00\x1csidx"), true},
		{"alr_https", []byte("https://"), false},
		{"html", []byte("<!DOCTYP"), false},
		{"too_short", []byte{0x1A, 0x45, 0xDF, 0xA3}, false},
		{"empty", nil, false},
	}

	for _, tc := range cases {
		if got := IsSupportedContainerHeader(tc.hdr); got != tc.want {
			t.Errorf("%s: IsSupportedContainerHeader(%x) = %v, want %v", tc.name, tc.hdr, got, tc.want)
		}
	}
}

func TestMatchHexDeviceIDStrings(t *testing.T) {
	cases := []struct {
		name      string
		canonical string
		target    string
		want      bool
	}{
		{"exact", "abc123", "abc123", true},
		{"case_insensitive_trimmed", "ABC123", "  abc123 ", true},
		{"legacy_double_hex", "abc123", "616263313233", true},
		{"empty_canonical", "", "abc123", false},
		{"empty_target", "abc123", "", false},
		{"mismatch", "abc123", "def456", false},
	}

	for _, tc := range cases {
		if got := MatchHexDeviceIDStrings(tc.canonical, tc.target); got != tc.want {
			t.Errorf("%s: MatchHexDeviceIDStrings(%q, %q) = %v, want %v", tc.name, tc.canonical, tc.target, got, tc.want)
		}
	}
}

func TestPlayReaderWithCallbacksStartAndFailure(t *testing.T) {
	player, err := NewStreamPlayer("")
	if err != nil {
		t.Fatalf("NewStreamPlayer: %v", err)
	}
	defer func() { _ = player.Close() }()

	// 1. Valid short WAV stream invokes onStarted once and completes cleanly.
	const frames = 2400 // 50ms at 48kHz stereo
	pcmLen := uint32(frames * 4)
	wav := make([]byte, 44+pcmLen)
	copy(wav[0:4], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], 36+pcmLen)
	copy(wav[8:12], "WAVE")
	copy(wav[12:16], "fmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)
	binary.LittleEndian.PutUint16(wav[20:22], 1)
	binary.LittleEndian.PutUint16(wav[22:24], 2)
	binary.LittleEndian.PutUint32(wav[24:28], 48000)
	binary.LittleEndian.PutUint32(wav[28:32], 48000*4)
	binary.LittleEndian.PutUint16(wav[32:34], 4)
	binary.LittleEndian.PutUint16(wav[34:36], 16)
	copy(wav[36:40], "data")
	binary.LittleEndian.PutUint32(wav[40:44], pcmLen)

	started := make(chan struct{}, 2)
	finished := make(chan error, 1)
	if err := player.PlayReaderWithCallbacks(
		context.Background(),
		io.NopCloser(bytes.NewReader(wav)),
		func() { started <- struct{}{} },
		func(err error) { finished <- err },
	); err != nil {
		t.Fatalf("PlayReaderWithCallbacks valid WAV: %v", err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected onStarted to fire for valid WAV stream")
	}
	select {
	case finishErr := <-finished:
		if finishErr != nil {
			t.Fatalf("unexpected finish error: %v", finishErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for valid WAV stream finish")
	}

	// 2. Invalid/empty stream invokes onFinished with error and NEVER invokes onStarted.
	startedBad := make(chan struct{}, 1)
	finishedBad := make(chan error, 1)
	if err := player.PlayReaderWithCallbacks(
		context.Background(),
		io.NopCloser(bytes.NewReader([]byte("not-audio"))),
		func() { startedBad <- struct{}{} },
		func(err error) { finishedBad <- err },
	); err != nil {
		t.Fatalf("PlayReaderWithCallbacks invalid stream setup: %v", err)
	}
	select {
	case finishErr := <-finishedBad:
		if finishErr == nil {
			t.Fatalf("expected decode error for invalid stream")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for invalid stream error")
	}
	select {
	case <-startedBad:
		t.Fatalf("expected onStarted NOT to fire on failed stream")
	default:
	}
}
