package audio

import "math"

const (
	// SpectrumFFTSize is the number of mono PCM samples used for each real-time FFT frame.
	// At 48 kHz, 1024 samples = ~21.3 ms window with 46.875 Hz bin resolution.
	SpectrumFFTSize = 1024

	// SpectrumBandCount is the number of logarithmically spaced frequency bands output.
	SpectrumBandCount = 12
)

var hannWindow [SpectrumFFTSize]float64

func init() {
	for i := 0; i < SpectrumFFTSize; i++ {
		hannWindow[i] = 0.5 * (1.0 - math.Cos(2.0*math.Pi*float64(i)/float64(SpectrumFFTSize-1)))
	}
}

// ComputeSpectrumBands runs a Hann-windowed Radix-2 FFT on the supplied mono PCM samples
// and returns SpectrumBandCount normalized [0.0, 1.0] frequency band levels spaced
// logarithmically from 60 Hz to 14 kHz.
func ComputeSpectrumBands(samples []float32, sampleRate int) []float32 {
	bands := make([]float32, SpectrumBandCount)
	if len(samples) == 0 || sampleRate <= 0 {
		return bands
	}

	var re [SpectrumFFTSize]float64
	var im [SpectrumFFTSize]float64

	// Copy the most recent SpectrumFFTSize samples and apply Hann window.
	start := 0
	if len(samples) > SpectrumFFTSize {
		start = len(samples) - SpectrumFFTSize
	}
	offset := SpectrumFFTSize - (len(samples) - start)
	var energy float64
	for i := start; i < len(samples); i++ {
		idx := offset + (i - start)
		v := float64(samples[i])
		energy += v * v
		re[idx] = v * hannWindow[idx]
	}

	// Fast path for complete silence.
	if energy < 1e-12 {
		return bands
	}

	fftRadix2(re[:], im[:])

	half := SpectrumFFTSize / 2
	binHz := float64(sampleRate) / float64(SpectrumFFTSize)
	const (
		minFreq = 60.0
		maxFreq = 14000.0
		minDB   = -60.0
		maxDB   = -6.0
		invNorm = 2.0 / float64(SpectrumFFTSize)
	)
	logRatio := math.Pow(maxFreq/minFreq, 1.0/float64(SpectrumBandCount))

	for b := 0; b < SpectrumBandCount; b++ {
		fLow := minFreq * math.Pow(logRatio, float64(b))
		fHigh := minFreq * math.Pow(logRatio, float64(b+1))

		binStart := int(math.Floor(fLow / binHz))
		binEnd := int(math.Ceil(fHigh / binHz))
		if binStart < 1 {
			binStart = 1
		}
		if binEnd <= binStart {
			binEnd = binStart + 1
		}
		if binEnd > half {
			binEnd = half
		}

		var sumSq float64
		count := 0
		for k := binStart; k < binEnd; k++ {
			mag := math.Hypot(re[k], im[k]) * invNorm
			sumSq += mag * mag
			count++
		}
		if count == 0 {
			continue
		}
		rms := math.Sqrt(sumSq / float64(count))
		if rms <= 1e-9 {
			continue
		}
		db := 20.0 * math.Log10(rms)
		norm := (db - minDB) / (maxDB - minDB)
		if norm < 0 {
			norm = 0
		} else if norm > 1 {
			norm = 1
		}
		bands[b] = float32(norm)
	}

	return bands
}

// fftRadix2 performs an in-place iterative Cooley-Tukey Radix-2 FFT.
// len(re) and len(im) must be equal and a power of two.
func fftRadix2(re, im []float64) {
	n := len(re)
	if n <= 1 {
		return
	}

	// Bit-reversal permutation.
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}

	// Butterfly stages.
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		angleStep := -2.0 * math.Pi / float64(size)
		wStepRe := math.Cos(angleStep)
		wStepIm := math.Sin(angleStep)

		for start := 0; start < n; start += size {
			wRe := 1.0
			wIm := 0.0
			for k := 0; k < half; k++ {
				even := start + k
				odd := even + half

				tRe := wRe*re[odd] - wIm*im[odd]
				tIm := wRe*im[odd] + wIm*re[odd]

				re[odd] = re[even] - tRe
				im[odd] = im[even] - tIm
				re[even] += tRe
				im[even] += tIm

				nextWRe := wRe*wStepRe - wIm*wStepIm
				wIm = wRe*wStepIm + wIm*wStepRe
				wRe = nextWRe
			}
		}
	}
}
