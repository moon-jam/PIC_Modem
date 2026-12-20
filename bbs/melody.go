package main

// The melody of a recording (MP3, M4A, WAV or a video's soundtrack) as notes, for when there is
// no MIDI file.

import (
	"math"
	"sort"
)

func decimation(rate int) int {
	return max(1, int(math.RoundToEven(float64(rate)/11025)))
}

func totalDur(n []note) float64 {
	s := 0.0
	for _, q := range n {
		s += q.Dur
	}
	return s
}

// Monophonic pitch tracker (YIN) on a band-limited, ~11 kHz mono signal.
func trackMelody(x []float32, rate int) []note {
	dec := decimation(rate)
	sr := rate / dec
	y := highpass(lowpass(x, rate, min(2000, 0.45*float64(sr)), dec), sr, 120) // the melody band
	const N, hop = 1024, 256
	tauMin, tauMax := sr/1100, sr/75
	W := N - tauMax
	frames := max(0, (len(y)-N)/hop)
	f0, rms := make([]float64, frames), make([]float64, frames)
	d := make([]float64, tauMax+1)
	for f := 0; f < frames; f++ {
		s := y[f*hop : f*hop+N]
		e := 0.0
		for _, v := range s {
			e += float64(v * v)
		}
		rms[f] = math.Sqrt(e / N)
		d[0] = 1
		run, best := 0.0, -1
		for tau := 1; tau <= tauMax; tau++ {
			sum := 0.0
			for i := 0; i < W; i++ {
				v := float64(s[i] - s[i+tau])
				sum += v * v
			}
			run += sum
			d[tau] = 1
			if run > 0 {
				d[tau] = sum * float64(tau) / run
			}
		}
		for tau := tauMin; tau < tauMax; tau++ {
			if d[tau] < 0.15 {
				for tau+1 < tauMax && d[tau+1] < d[tau] {
					tau++
				}
				best = tau
				break
			}
		}
		if best < 0 {
			continue
		}
		a, b, c := d[best-1], d[best], d[best+1]
		t := float64(best)
		if den := a - 2*b + c; den != 0 {
			t += 0.5 * (a - c) / den
		}
		f0[f] = float64(sr) / t
	}

	// loudness gate: a tenth of the loud parts
	gate := 0.1 * percentile(rms, 0.9)
	mid := make([]float64, frames)
	for f := range mid {
		if f0[f] > 0 && rms[f] > gate {
			mid[f] = 69 + 12*math.Log2(f0[f]/440)
		}
	}
	yin := segment(mid, rms, 2, hop/float64(sr), N/2.0/float64(sr))

	// YIN only hears a pitch where one clean voice stands out. A full mix (singing over
	// synths and drums) rarely gives it one: then follow the strongest harmonic sound.
	length, covered := float64(len(x))/float64(rate), totalDur(yin)
	if covered >= 0.3*length {
		return yin
	}
	mix := trackMix(x, rate)
	logf("  only %.0f%% of the song has a clear single voice; following the loudest melody line instead", 100*covered/length)
	if totalDur(mix) > covered {
		return mix
	}
	return yin
}

func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[min(len(s)-1, int(float64(len(s))*p))]
}

// Predominant melody of a full mix: for each frame of a spectrogram, the pitch whose
// harmonics add up loudest (only spectral peaks count, so drums weigh less), E3 to D6.
func trackMix(x []float32, rate int) []note {
	dec := decimation(rate)
	sr := rate / dec
	y := lowpass(x, rate, 0.45*float64(sr), dec)
	const N, hop, lo, hi, harm = 2048, 256, 52, 86, 8
	frames := max(0, (len(y)-N)/hop)
	binHz := float64(sr) / N
	win := make([]float64, N)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/N)
	}
	// each candidate's harmonics, as bin ranges half a semitone either side
	var kLo, kHi [hi - lo + 1][harm]int
	for p := lo; p <= hi; p++ {
		for h := 0; h < harm; h++ {
			fq := 440 * math.Pow(2, float64(p-69)/12) * float64(h+1)
			kLo[p-lo][h] = max(1, int(math.Floor(fq*math.Pow(2, -1/24.0)/binHz)))
			kHi[p-lo][h] = max(kLo[p-lo][h]+1, int(math.Ceil(fq*math.Pow(2, 1/24.0)/binHz)))
		}
	}
	re, im := make([]float64, N), make([]float64, N)
	mag, peak := make([]float64, N/2), make([]float64, N/2)
	mid, level, sal := make([]float64, frames), make([]float64, frames), make([]float64, frames)
	for f := 0; f < frames; f++ {
		s := y[f*hop : f*hop+N]
		e := 0.0
		for i, v := range s {
			re[i] = float64(v) * win[i]
			im[i] = 0
			e += float64(v * v)
		}
		level[f] = math.Sqrt(e / N)
		fft(re, im)
		for k := range mag {
			mag[k] = math.Sqrt(math.Sqrt(re[k]*re[k] + im[k]*im[k]))
		}
		for k := 1; k < N/2-1; k++ {
			peak[k] = 0
			if mag[k] > mag[k-1] && mag[k] >= mag[k+1] {
				peak[k] = mag[k]
			}
		}
		best, bp := 0.0, 0
		for p := range kLo {
			sum, w := 0.0, 1.0
			for h := 0; h < harm && kHi[p][h] < N/2-1; h++ {
				m := 0.0
				for k := kLo[p][h]; k <= kHi[p][h]; k++ {
					m = max(m, peak[k])
				}
				sum += w * m
				w *= 0.8
			}
			if sum > best {
				best, bp = sum, p+lo
			}
		}
		sal[f], mid[f] = best, float64(bp)
	}
	// quiet or weakly pitched frames are rests, and so are frames whose best pitch is the
	// lowest candidate: that is bass from below the range
	gate, sgate := 0.1*percentile(level, 0.9), 0.4*percentile(sal, 0.9)
	for f := range mid {
		if level[f] <= gate || sal[f] <= sgate || mid[f] == lo {
			mid[f] = 0
		}
	}
	return segment(mid, level, 3, hop/float64(sr), N/2.0/float64(sr))
}

func fft(re, im []float64) {
	n := len(re)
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
	for size := 2; size <= n; size <<= 1 {
		ang := -2 * math.Pi / float64(size)
		wr, wi := math.Cos(ang), math.Sin(ang)
		for i := 0; i < n; i += size {
			cr, ci := 1.0, 0.0
			for k := 0; k < size/2; k++ {
				a, b := i+k, i+k+size/2
				xr, xi := re[b]*cr-im[b]*ci, re[b]*ci+im[b]*cr
				re[b], im[b] = re[a]-xr, im[a]-xi
				re[a] += xr
				im[a] += xi
				cr, ci = cr*wr-ci*wi, cr*wi+ci*wr
			}
		}
	}
}

// frame pitches (MIDI, 0 = rest) to notes: a median over the voiced frames nearby
// removes single-frame octave jumps, then runs of one pitch become notes
func segment(mid, level []float64, halfWin int, fs, t0 float64) []note {
	frames := len(mid)
	loud := percentile(level, 0.95) + 1e-9
	med := make([]float64, frames)
	for f := range med {
		if mid[f] == 0 {
			continue
		}
		var w []float64
		for k := max(0, f-halfWin); k <= min(frames-1, f+halfWin); k++ {
			if mid[k] > 0 {
				w = append(w, mid[k])
			}
		}
		sort.Float64s(w)
		med[f] = w[len(w)/2]
	}

	var notes []note
	start, pitch, vsum := -1, 0, 0.0
	for f := 0; f <= frames; f++ {
		on := f < frames && med[f] > 0
		same := on && start >= 0 && math.Abs(med[f]-float64(pitch)) < 0.75
		if start >= 0 && !same {
			if n := f - start; n >= 4 {
				q := note{Start: float64(start)*fs + t0, Dur: float64(n) * fs, Pitch: pitch}
				q.Vel = max(40, min(127, int(127*math.Sqrt(vsum/float64(n)/loud))))
				// join a note to the previous one if it continues the same pitch
				if k := len(notes) - 1; k >= 0 && notes[k].Pitch == q.Pitch && q.Start-notes[k].end() < 2.5*fs {
					notes[k].Dur = q.end() - notes[k].Start
				} else {
					notes = append(notes, q)
				}
			}
			start = -1
		}
		if on && start < 0 {
			start, pitch, vsum = f, int(math.RoundToEven(med[f])), 0
		}
		if on {
			vsum += level[f]
		}
	}
	return notes
}

// windowed-sinc FIR, 63 taps, then keep every dec-th sample
func lowpass(x []float32, rate int, cut float64, dec int) []float32 {
	const T = 63
	var h [T]float64
	fc, sum := cut/float64(rate), 0.0
	for i := range h {
		m := float64(i) - (T-1)/2.0
		s := 2 * fc
		if m != 0 {
			s = math.Sin(2*math.Pi*fc*m) / (math.Pi * m)
		}
		h[i] = s * (0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/(T-1)))
		sum += h[i]
	}
	if len(x) < T {
		return nil
	}
	y := make([]float32, (len(x)-T)/dec+1)
	for j := range y {
		acc := 0.0
		for i, v := range x[j*dec : j*dec+T] {
			acc += h[i] * float64(v)
		}
		y[j] = float32(acc / sum)
	}
	return y
}

func highpass(x []float32, rate int, cut float64) []float32 {
	rc, dt := 1/(2*math.Pi*cut), 1/float64(rate)
	a := rc / (rc + dt)
	y := make([]float32, len(x))
	py, px := 0.0, 0.0
	for i, v := range x {
		py = a * (py + float64(v) - px)
		px = float64(v)
		y[i] = float32(py)
	}
	return y
}
