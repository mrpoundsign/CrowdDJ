//go:build cgo

package audio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/gen2brain/malgo"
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
	spectrumRing [SpectrumFFTSize]float32
	spectrumPos  int
	totalFrames  atomic.Int64
	playedFrames atomic.Int64

	volumeBits atomic.Uint32 // float32 stored as uint32
	paused     atomic.Bool
	playing    atomic.Bool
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
	deviceConfig.Wasapi.NoAutoConvertSRC = 1 // Use miniaudio's internal high-quality resampler for WASAPI endpoints

	if deviceIDHex != "" {
		matched := false
		devices, err := p.ctx.Devices(malgo.Playback)
		if err == nil {
			for _, dev := range devices {
				if MatchDeviceID(dev.ID, deviceIDHex) {
					deviceConfig.Playback.DeviceID = dev.ID.Pointer()
					matched = true
					break
				}
			}
		}
		if !matched {
			log.Printf("audio: requested playback device %q not found; falling back to default device", deviceIDHex)
		}
	}

	callbacks := malgo.DeviceCallbacks{
		Data: p.onAudioCallback,
	}

	device, err := malgo.InitDevice(p.ctx.Context, deviceConfig, callbacks)
	if err != nil {
		if deviceConfig.Playback.DeviceID != nil {
			log.Printf("audio: failed to init requested playback device %q (%v); falling back to default device", deviceIDHex, err)
		}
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
	if numFrames <= 0 {
		return
	}

	devChannels := Channels
	if p.device != nil {
		if ch := int(p.device.PlaybackChannels()); ch > 0 {
			devChannels = ch
		}
	}

	bytesNeeded := numFrames * devChannels * 4
	if len(pOutput) < bytesNeeded {
		return
	}

	outSamples := unsafe.Slice((*float32)(unsafe.Pointer(&pOutput[0])), numFrames*devChannels)
	vol := p.Volume()
	isPaused := p.paused.Load()

	p.bufMu.Lock()
	defer p.bufMu.Unlock()

	if isPaused || !p.playing.Load() {
		for i := range outSamples {
			outSamples[i] = 0
		}
		// Decay real-time spectrum ring to silence when paused or stopped.
		for range numFrames {
			p.spectrumRing[p.spectrumPos] = 0
			p.spectrumPos = (p.spectrumPos + 1) & (SpectrumFFTSize - 1)
		}
	} else {
		// Available stereo frames in p.buffer (Channels = 2)
		availFrames := (len(p.buffer) - p.cursor) / Channels
		framesToCopy := min(availFrames, numFrames)

		for f := range framesToCopy {
			left := p.buffer[p.cursor] * vol
			right := p.buffer[p.cursor+1] * vol
			p.cursor += 2

			// Capture real-time mono mix for FFT spectrum analysis (zero-alloc).
			p.spectrumRing[p.spectrumPos] = (left + right) * 0.5
			p.spectrumPos = (p.spectrumPos + 1) & (SpectrumFFTSize - 1)

			switch devChannels {
			case 1:
				outSamples[f] = (left + right) * 0.5
			case 2:
				outSamples[f*2] = left
				outSamples[f*2+1] = right
			default:
				base := f * devChannels
				outSamples[base] = left
				outSamples[base+1] = right
				for c := 2; c < devChannels; c++ {
					outSamples[base+c] = 0
				}
			}
		}

		// Pad underrun with silence
		for f := framesToCopy; f < numFrames; f++ {
			p.spectrumRing[p.spectrumPos] = 0
			p.spectrumPos = (p.spectrumPos + 1) & (SpectrumFFTSize - 1)
			base := f * devChannels
			for c := 0; c < devChannels; c++ {
				outSamples[base+c] = 0
			}
		}

		// Advance played frame count
		p.playedFrames.Add(int64(framesToCopy))

		// Reclaim memory periodically if cursor has advanced significantly
		if p.cursor > SampleRate*Channels*10 {
			p.buffer = append(p.buffer[:0], p.buffer[p.cursor:]...)
			p.cursor = 0
		}
	}

	// Mix any active test chime samples on top
	if p.chimeCursor < len(p.chimeBuf) {
		chimeAvailFrames := (len(p.chimeBuf) - p.chimeCursor) / Channels
		chimeCopyFrames := min(chimeAvailFrames, numFrames)
		chimeVol := vol
		if chimeVol < 0.25 {
			chimeVol = 0.5 // ensure test chime is audible even if slider is low
		}
		for f := range chimeCopyFrames {
			cL := p.chimeBuf[p.chimeCursor] * chimeVol
			cR := p.chimeBuf[p.chimeCursor+1] * chimeVol
			p.chimeCursor += 2

			switch devChannels {
			case 1:
				outSamples[f] += (cL + cR) * 0.5
			case 2:
				outSamples[f*2] += cL
				outSamples[f*2+1] += cR
			default:
				base := f * devChannels
				outSamples[base] += cL
				outSamples[base+1] += cR
			}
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
	p.spectrumRing = [SpectrumFFTSize]float32{}
	p.spectrumPos = 0
	p.playedFrames.Store(0)
	p.totalFrames.Store(0)
	p.bufMu.Unlock()
}

// SpectrumBands computes real-time normalized FFT frequency bands [0.0..1.0]
// from the live PCM audio samples currently being played.
func (p *StreamPlayer) SpectrumBands() []float32 {
	if !p.IsPlaying() {
		return make([]float32, SpectrumBandCount)
	}

	var ordered [SpectrumFFTSize]float32
	p.bufMu.Lock()
	pos := p.spectrumPos
	copy(ordered[:], p.spectrumRing[pos:])
	copy(ordered[SpectrumFFTSize-pos:], p.spectrumRing[:pos])
	p.bufMu.Unlock()

	return ComputeSpectrumBands(ordered[:], SampleRate)
}

// Elapsed returns the duration of audio played so far.
func (p *StreamPlayer) Elapsed() time.Duration {
	frames := p.playedFrames.Load()
	return time.Duration(float64(frames) / float64(SampleRate) * float64(time.Second))
}

// DecodedDuration returns the duration of audio decoded into the playback buffer so far.
func (p *StreamPlayer) DecodedDuration() time.Duration {
	frames := p.totalFrames.Load()
	return time.Duration(float64(frames) / float64(SampleRate) * float64(time.Second))
}

// PlayReader decodes an audio stream (WebM/Opus, Ogg/Opus, or WAV) directly in-process
// and plays it through the active audio output device without external binaries.
func (p *StreamPlayer) PlayReader(ctx context.Context, r io.ReadCloser, onFinished func(err error)) error {
	return p.PlayReaderWithCallbacks(ctx, r, nil, onFinished)
}

// PlayReaderWithCallbacks decodes an audio stream and invokes onStarted once playback
// actually begins (jitter buffer filled or short stream decoded with >0 frames), and
// onFinished when playback drains or fails.
func (p *StreamPlayer) PlayReaderWithCallbacks(ctx context.Context, r io.ReadCloser, onStarted func(), onFinished func(err error)) error {
	p.Stop()

	if r == nil {
		return errors.New("nil audio stream reader")
	}

	streamCtx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.curCancel = cancel
	p.mu.Unlock()

	// Keep playing = false until jitter cushion is buffered, preventing startup glitching
	p.playing.Store(false)
	p.paused.Store(false)

	go func() {
		var naturalFinish bool
		var decodeErr error
		defer func() {
			_ = r.Close()
			p.playing.Store(false)
			if onFinished != nil && streamCtx.Err() == nil {
				if naturalFinish {
					onFinished(nil)
				} else if decodeErr != nil {
					onFinished(decodeErr)
				}
			}
		}()

		const prebufferSamples = SampleRate * Channels * 1     // 1.0s jitter cushion
		const maxLookaheadSamples = SampleRate * Channels * 15 // 15 seconds lookahead cap
		var bufferedEnough bool
		var startedOnce bool
		notifyStarted := func() {
			if !startedOnce && onStarted != nil && streamCtx.Err() == nil {
				startedOnce = true
				onStarted()
			}
		}

		decodeErr = DecodeAudioStream(streamCtx, r, func(samples []float32) error {
			// Apply backpressure if buffer already holds > 15s of unplayed audio
			for !testing.Testing() {
				select {
				case <-streamCtx.Done():
					return streamCtx.Err()
				default:
				}
				p.bufMu.Lock()
				unplayed := len(p.buffer) - p.cursor
				p.bufMu.Unlock()
				if unplayed < maxLookaheadSamples {
					break
				}
				time.Sleep(30 * time.Millisecond)
			}

			var fireStarted bool
			p.bufMu.Lock()
			p.buffer = append(p.buffer, samples...)
			p.totalFrames.Add(int64(len(samples) / Channels))
			unplayed := len(p.buffer) - p.cursor
			if !bufferedEnough && unplayed >= prebufferSamples {
				bufferedEnough = true
				p.playing.Store(true)
				fireStarted = true
			}
			p.bufMu.Unlock()
			if fireStarted {
				notifyStarted()
			}
			return nil
		})

		if streamCtx.Err() != nil {
			return
		}

		if decodeErr != nil && p.totalFrames.Load() == 0 {
			// Early decode failure before playing any frames: do not mark as natural finish or started
			return
		}

		// If stream finished before filling the full 1.0s cushion (e.g. short audio/test chime), start playback immediately
		if p.totalFrames.Load() > 0 {
			p.playing.Store(true)
			notifyStarted()
		}

		// In unit tests (where hardware audio device callback is not running), finish immediately
		if testing.Testing() {
			if decodeErr == nil || errors.Is(decodeErr, io.EOF) {
				naturalFinish = true
			}
			return
		}

		// Wait for remaining buffered samples to finish playing through the sound card
		ticker := time.NewTicker(40 * time.Millisecond)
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
					if decodeErr == nil || errors.Is(decodeErr, io.EOF) {
						naturalFinish = true
					}
					return
				}
			}
		}
	}()

	return nil
}

// PlayStream opens an HTTP(S) stream URL or local file path and decodes it in-process.
func (p *StreamPlayer) PlayStream(ctx context.Context, audioURL string, onFinished func(err error)) error {
	return p.PlayStreamWithCallbacks(ctx, audioURL, nil, onFinished)
}

// PlayStreamWithCallbacks opens an HTTP(S) stream URL or local file path, invokes onStarted
// once playback actually begins, and invokes onFinished when playback ends or fails.
func (p *StreamPlayer) PlayStreamWithCallbacks(ctx context.Context, audioURL string, onStarted func(), onFinished func(err error)) error {
	trimmed := strings.TrimSpace(audioURL)
	if trimmed == "" {
		return errors.New("empty audio stream URL")
	}

	if strings.HasPrefix(strings.ToLower(trimmed), "http://") || strings.HasPrefix(strings.ToLower(trimmed), "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, trimmed, nil)
		if err != nil {
			return fmt.Errorf("build stream request: %w", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return fmt.Errorf("open stream url: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return fmt.Errorf("stream url returned HTTP %d", resp.StatusCode)
		}
		return p.PlayReaderWithCallbacks(ctx, resp.Body, onStarted, onFinished)
	}

	f, err := os.Open(trimmed)
	if err != nil {
		return fmt.Errorf("open audio file: %w", err)
	}
	return p.PlayReaderWithCallbacks(ctx, f, onStarted, onFinished)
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
