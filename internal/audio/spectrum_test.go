package audio

import (
	"math"
	"testing"
)

func TestComputeSpectrumBands_Silence(t *testing.T) {
	silence := make([]float32, SpectrumFFTSize)
	bands := ComputeSpectrumBands(silence, SampleRate)
	if len(bands) != SpectrumBandCount {
		t.Fatalf("expected %d bands, got %d", SpectrumBandCount, len(bands))
	}
	for i, v := range bands {
		if v != 0 {
			t.Errorf("expected band %d to be 0 for silence, got %f", i, v)
		}
	}
}

func TestComputeSpectrumBands_FrequencySelectivity(t *testing.T) {
	makeSine := func(freq float64) []float32 {
		out := make([]float32, SpectrumFFTSize)
		for i := range out {
			out[i] = float32(0.5 * math.Sin(2*math.Pi*freq*float64(i)/float64(SampleRate)))
		}
		return out
	}

	lowBands := ComputeSpectrumBands(makeSine(120.0), SampleRate)
	highBands := ComputeSpectrumBands(makeSine(4000.0), SampleRate)

	// 120 Hz falls in band 1 (95-149 Hz); high bands (e.g. band 9, ~3.6-5.7 kHz) must be much lower.
	if lowBands[1] < 0.5 {
		t.Errorf("expected strong energy in low band 1 for 120 Hz sine, got %f (all: %v)", lowBands[1], lowBands)
	}
	if lowBands[9] > 0.1 {
		t.Errorf("expected near-zero energy in high band 9 for 120 Hz sine, got %f", lowBands[9])
	}

	// 4000 Hz falls in band 9 (~3.6-5.7 kHz); low band 1 must be near zero.
	if highBands[9] < 0.5 {
		t.Errorf("expected strong energy in high band 9 for 4000 Hz sine, got %f (all: %v)", highBands[9], highBands)
	}
	if highBands[1] > 0.1 {
		t.Errorf("expected near-zero energy in low band 1 for 4000 Hz sine, got %f", highBands[1])
	}

	// Verify bounds [0, 1] for all bands.
	for i, v := range lowBands {
		if math.IsNaN(float64(v)) || v < 0 || v > 1 {
			t.Errorf("lowBands[%d] out of range: %f", i, v)
		}
	}
	for i, v := range highBands {
		if math.IsNaN(float64(v)) || v < 0 || v > 1 {
			t.Errorf("highBands[%d] out of range: %f", i, v)
		}
	}
}
