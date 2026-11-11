//go:build cgo

package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/gen2brain/malgo"
	"github.com/mrpoundsign/CrowdDJ/internal/deps"
	"github.com/mrpoundsign/CrowdDJ/internal/proc"
)

// StreamPlayer plays streaming or file audio through a selected sound device with volume and pause control.
type StreamPlayer struct {
	mu           sync.Mutex
	ctx          *malgo.AllocatedContext
	device       *malgo.Device
	targetDevHex string

	// Playback buffer
	bufMu        sync.Mutex
	buffer       []float32
	cursor       int
	chimeBuf     []float32
	chimeCursor  int
	totalFrames  atomic.Int64
	playedFrames atomic.Int64

	volumeBits atomic.Uint32 // float32 stored as uint32
	paused     atomic.Bool
	playing    atomic.Bool
	stopChan   chan struct{}
	curCancel  context.CancelFunc
}

// NewStreamPlayer initializes the malgo audio player.
func NewStreamPlayer(targetDeviceID string) (*StreamPlayer, error) {
	p := &StreamPlayer{
		targetDevHex: targetDeviceID,
		buffer:       make([]float32, 0, SampleRate*Channels*4), // pre-allocate ~4 sec buffer
	}
	p.SetVolume(0.8)

	if testing.Testing() {
		return p, nil
	}

	ctx, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		return nil, fmt.Errorf("init audio context: %w", err)
	}
	p.ctx = ctx

	if err := p.initDevice(targetDeviceID); err != nil {
		_ = ctx.Uninit()
		ctx.Free()
		return nil, err
	}

	return p, nil
}

func (p *StreamPlayer) initDevice(deviceIDHex string) error {
	if p.ctx == nil {
		return nil
	}

	deviceConfig := malgo.DefaultDeviceConfig(malgo.Playback)
	deviceConfig.Playback.Format = malgo.FormatF32
	deviceConfig.Playback.Channels = Channels
	deviceConfig.SampleRate = SampleRate
	deviceConfig.Alsa.NoMMap = 1

	if deviceIDHex != "" {
		devices, err := p.ctx.Devices(malgo.Playback)
		if err == nil {
			for _, dev := range devices {
				if MatchDeviceID(dev.ID, deviceIDHex) {
					deviceConfig.Playback.DeviceID = dev.ID.Pointer()
					break
				}
			}
		}
	}

	callbacks := malgo.DeviceCallbacks{
		Data: p.onAudioCallback,
	}

	device, err := malgo.InitDevice(p.ctx.Context, deviceConfig, callbacks)
	if err != nil {
		// Fallback to default device
		deviceConfig.Playback.DeviceID = nil
		device, err = malgo.InitDevice(p.ctx.Context, deviceConfig, callbacks)
		if err != nil {
			return fmt.Errorf("init playback device: %w", err)
		}
	}

	if err := device.Start(); err != nil {
		device.Uninit()
		return fmt.Errorf("start playback device: %w", err)
	}

	p.device = device
	return nil
}

// SwitchDevice shifts playback to a different audio output device.
func (p *StreamPlayer) SwitchDevice(deviceIDHex string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.targetDevHex = deviceIDHex
	if p.device != nil {
		p.device.Uninit()
		p.device = nil
	}

	return p.initDevice(deviceIDHex)
}

// onAudioCallback handles miniaudio real-time PCM requests.
func (p *StreamPlayer) onAudioCallback(pOutput, pInput []byte, frameCount uint32) {
	numFrames := int(frameCount)
	if numFrames <= 0 || len(pOutput) < numFrames*Channels*4 {
		return
	}

	outSamples := unsafe.Slice((*float32)(unsafe.Pointer(&pOutput[0])), numFrames*Channels)
	vol := p.Volume()
	isPaused := p.paused.Load()

	p.bufMu.Lock()
	defer p.bufMu.Unlock()

	neededSamples := numFrames * Channels

	if isPaused || !p.playing.Load() {
		for i := range outSamples {
			outSamples[i] = 0
		}
	} else {
		available := len(p.buffer) - p.cursor
		toCopy := neededSamples
		if available < toCopy {
			toCopy = available
		}

		for i := 0; i < toCopy; i++ {
			outSamples[i] = p.buffer[p.cursor] * vol
			p.cursor++
		}

		// Pad with silence if underrun
		for i := toCopy; i < neededSamples; i++ {
			outSamples[i] = 0
		}

		// Advance played frame count
		p.playedFrames.Add(int64(toCopy / Channels))

		// Reclaim memory periodically if cursor has advanced significantly
		if p.cursor > SampleRate*Channels*10 {
			p.buffer = append(p.buffer[:0], p.buffer[p.cursor:]...)
			p.cursor = 0
		}
	}

	// Mix any active test chime samples on top
	if p.chimeCursor < len(p.chimeBuf) {
		chimeAvail := len(p.chimeBuf) - p.chimeCursor
		chimeCopy := neededSamples
		if chimeAvail < chimeCopy {
			chimeCopy = chimeAvail
		}
		chimeVol := vol
		if chimeVol < 0.25 {
			chimeVol = 0.5 // ensure test chime is audible even if slider is low
		}
		for i := 0; i < chimeCopy; i++ {
			outSamples[i] += p.chimeBuf[p.chimeCursor] * chimeVol
			p.chimeCursor++
		}
		if p.chimeCursor >= len(p.chimeBuf) {
			p.chimeBuf = p.chimeBuf[:0]
			p.chimeCursor = 0
		}
	}
}

// PlayTestChime plays a synthesized harmonic chime through the active audio output device.
func (p *StreamPlayer) PlayTestChime() error {
	samples := SynthesizeTestChime()
	p.bufMu.Lock()
	p.chimeBuf = samples
	p.chimeCursor = 0
	p.bufMu.Unlock()
	return nil
}

// SetVolume updates the master volume scalar (0.0 to 1.5).
func (p *StreamPlayer) SetVolume(vol float32) {
	if vol < 0 {
		vol = 0
	}
	if vol > 1.5 {
		vol = 1.5
	}
	p.volumeBits.Store(math.Float32bits(vol))
}

// Volume returns current volume scalar.
func (p *StreamPlayer) Volume() float32 {
	return math.Float32frombits(p.volumeBits.Load())
}

// Pause pauses audio playback.
func (p *StreamPlayer) Pause() {
	p.paused.Store(true)
}

// Resume unpauses audio playback.
func (p *StreamPlayer) Resume() {
	p.paused.Store(false)
}

// IsPaused returns true if paused.
func (p *StreamPlayer) IsPaused() bool {
	return p.paused.Load()
}

// IsPlaying returns true if audio is actively playing or streaming.
func (p *StreamPlayer) IsPlaying() bool {
	return p.playing.Load() && !p.paused.Load()
}

// Stop terminates current playback and clears the buffer.
func (p *StreamPlayer) Stop() {
	p.mu.Lock()
	if p.curCancel != nil {
		p.curCancel()
		p.curCancel = nil
	}
	p.mu.Unlock()

	p.playing.Store(false)
	p.paused.Store(false)

	p.bufMu.Lock()
	p.buffer = p.buffer[:0]
	p.cursor = 0
	p.playedFrames.Store(0)
	p.totalFrames.Store(0)
	p.bufMu.Unlock()
}

// Elapsed returns the duration of audio played so far.
func (p *StreamPlayer) Elapsed() time.Duration {
	frames := p.playedFrames.Load()
	return time.Duration(float64(frames) / float64(SampleRate) * float64(time.Second))
}

// PlayStream pipes an audio stream URL via FFmpeg into the audio player.
func (p *StreamPlayer) PlayStream(ctx context.Context, audioURL string, onFinished func(err error)) error {
	p.Stop()

	ffmpegBin, err := deps.FindBinary("ffmpeg")
	if err != nil {
		return fmt.Errorf("ffmpeg not found: %w", err)
	}

	streamCtx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.curCancel = cancel
	p.mu.Unlock()

	args := []string{
		"-reconnect", "1",
		"-reconnect_streamed", "1",
		"-reconnect_delay_max", "5",
		"-i", audioURL,
		"-vn",
		"-f", "f32le",
		"-ar", fmt.Sprintf("%d", SampleRate),
		"-ac", fmt.Sprintf("%d", Channels),
		"-",
	}

	cmd := exec.CommandContext(streamCtx, ffmpegBin, args...)
	proc.HideWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return fmt.Errorf("ffmpeg pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		cancel()
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	p.playing.Store(true)
	p.paused.Store(false)

	go func() {
		var naturalFinish bool
		defer func() {
			_ = cmd.Wait()
			p.playing.Store(false)
			if naturalFinish && onFinished != nil && streamCtx.Err() == nil {
				onFinished(nil)
			}
		}()

		byteBuf := make([]byte, 8192) // 1024 float32 samples = 512 frames
		for {
			select {
			case <-streamCtx.Done():
				return
			default:
			}

			n, err := io.ReadFull(stdout, byteBuf)
			if n > 0 {
				samplesCount := n / 4
				sampleSlice := make([]float32, samplesCount)
				for i := 0; i < samplesCount; i++ {
					bits := binary.LittleEndian.Uint32(byteBuf[i*4 : (i+1)*4])
					sampleSlice[i] = math.Float32frombits(bits)
				}

				p.bufMu.Lock()
				p.buffer = append(p.buffer, sampleSlice...)
				p.totalFrames.Add(int64(samplesCount / Channels))
				p.bufMu.Unlock()
			}

			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					break
				}
				return
			}
		}

		// Wait for remaining buffered samples to finish playing
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-streamCtx.Done():
				return
			case <-ticker.C:
				p.bufMu.Lock()
				drained := p.cursor >= len(p.buffer)
				p.bufMu.Unlock()
				if drained {
					naturalFinish = true
					return
				}
			}
		}
	}()

	return nil
}

// Close shuts down the audio device and context.
func (p *StreamPlayer) Close() error {
	p.Stop()
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.device != nil {
		p.device.Uninit()
		p.device = nil
	}
	if p.ctx != nil {
		_ = p.ctx.Uninit()
		p.ctx.Free()
		p.ctx = nil
	}
	return nil
}
