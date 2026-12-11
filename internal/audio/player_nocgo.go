//go:build !cgo

package audio

import (
	"context"
	"io"
	"math"
	"sync"
	"sync/atomic"
	"time"
)

// StreamPlayer implements a mock headless player when CGO is disabled.
type StreamPlayer struct {
	mu           sync.Mutex
	targetDevHex string
	volumeBits   atomic.Uint32
	paused       atomic.Bool
	playing      atomic.Bool
	playedFrames atomic.Int64
}

// NewStreamPlayer creates a headless stream player.
func NewStreamPlayer(targetDeviceID string) (*StreamPlayer, error) {
	p := &StreamPlayer{
		targetDevHex: targetDeviceID,
	}
	p.SetVolume(0.8)
	return p, nil
}

func (p *StreamPlayer) SwitchDevice(deviceIDHex string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.targetDevHex = deviceIDHex
	return nil
}

func (p *StreamPlayer) SetVolume(vol float32) {
	if vol < 0 {
		vol = 0
	}
	if vol > 1.5 {
		vol = 1.5
	}
	p.volumeBits.Store(math.Float32bits(vol))
}

func (p *StreamPlayer) Volume() float32 {
	return math.Float32frombits(p.volumeBits.Load())
}

func (p *StreamPlayer) Pause() {
	p.paused.Store(true)
}

func (p *StreamPlayer) Resume() {
	p.paused.Store(false)
}

func (p *StreamPlayer) IsPaused() bool {
	return p.paused.Load()
}

func (p *StreamPlayer) IsPlaying() bool {
	return p.playing.Load() && !p.paused.Load()
}

func (p *StreamPlayer) Stop() {
	p.playing.Store(false)
	p.paused.Store(false)
	p.playedFrames.Store(0)
}

func (p *StreamPlayer) Elapsed() time.Duration {
	frames := p.playedFrames.Load()
	return time.Duration(float64(frames) / float64(SampleRate) * float64(time.Second))
}

// DecodedDuration returns the duration of audio decoded into the playback buffer so far.
func (p *StreamPlayer) DecodedDuration() time.Duration {
	return p.Elapsed()
}

func (p *StreamPlayer) PlayStream(ctx context.Context, audioURL string, onFinished func(err error)) error {
	return p.PlayStreamWithCallbacks(ctx, audioURL, nil, onFinished)
}

func (p *StreamPlayer) PlayStreamWithCallbacks(ctx context.Context, _ string, onStarted func(), onFinished func(err error)) error {
	p.Stop()
	p.playing.Store(true)
	p.paused.Store(false)
	if onStarted != nil {
		onStarted()
	}

	go func() {
		<-ctx.Done()
		p.playing.Store(false)
		if onFinished != nil && ctx.Err() == nil {
			onFinished(nil)
		}
	}()
	return nil
}

func (p *StreamPlayer) PlayReader(ctx context.Context, r io.ReadCloser, onFinished func(err error)) error {
	return p.PlayReaderWithCallbacks(ctx, r, nil, onFinished)
}

func (p *StreamPlayer) PlayReaderWithCallbacks(ctx context.Context, r io.ReadCloser, onStarted func(), onFinished func(err error)) error {
	p.Stop()
	if r != nil {
		defer r.Close()
	}
	p.playing.Store(true)
	p.paused.Store(false)
	if onStarted != nil {
		onStarted()
	}

	go func() {
		<-ctx.Done()
		p.playing.Store(false)
		if onFinished != nil && ctx.Err() == nil {
			onFinished(nil)
		}
	}()
	return nil
}

func (p *StreamPlayer) PlayTestChime() error {
	_ = SynthesizeTestChime()
	return nil
}

// SpectrumBands returns zeroed spectrum bands when CGO playback is disabled.
func (p *StreamPlayer) SpectrumBands() []float32 {
	return make([]float32, SpectrumBandCount)
}

func (p *StreamPlayer) Close() error {
	p.Stop()
	return nil
}
