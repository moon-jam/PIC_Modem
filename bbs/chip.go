package main

// An 8-bit sound chip in software, after the NES but with as many channels as the music has
// parts: the lead on a 25% pulse wave with vibrato, the other parts on pulse waves whose width and
// envelope follow their instrument (plucked, held, soft), the bass on a triangle wave of 16
// steps, which gives it the chip's buzz, and the drums from noise and falling tones. Mixed and
// cut down to 8-bit samples at 22050 Hz. It takes the same MIDI messages as the system synth, so
// the player drives either. The sound output is in sound_*.go.

import (
	"io"
	"math"
	"sync"
)

const synthRate = 22050

// Which part is what, for the chip; the server works it out from the whole song.
type score struct {
	parts      map[int]part
	lead, bass channels // a part can go on on another channel, after a key change say
	shift      int      // halftones the bass goes up (or down) by to sound like one
	gm         bool     // for the General MIDI synth, not the chip
}

// a set of channels
type channels uint16

func (c channels) has(ch int) bool { return c>>ch&1 == 1 }

// How loud the parts between lead and bass are: the fewer, the louder.
func (s score) filling() float64 {
	n := 0
	for ch := range s.parts {
		if ch != drumChannel && !s.lead.has(ch) && !s.bass.has(ch) {
			n++
		}
	}
	return 2 * math.Sqrt(3/float64(max(3, n)))
}

// the video's music when it comes as a tune and a bass
func tuneAndBass(prog int) score {
	return score{parts: map[int]part{0: {prog, 127, 64}, 1: {38, 127, 64}}, lead: 1 << 0, bass: 1 << 1}
}

type wave uint8

const (
	pulse wave = iota
	triangle
	drum
)

// how an instrument sounds on the chip
type patch struct {
	wave    wave
	duty    float64 // of a pulse
	attack  float64 // seconds
	decay   float64 // seconds to fall to sustain
	sustain float64
	release float64
	vibrato bool
	level   float64
}

var (
	leadPatch = patch{pulse, 0.25, 0, 0.3, 0.6, 0.04, true, 1}
	bassPatch = patch{triangle, 0, 0, 1, 1, 0.04, false, 1.1}
)

// a part that is neither lead nor bass, by its General MIDI instrument
func patchOf(prog int) patch {
	switch prog / 8 {
	case 0, 1: // piano, bells
		return patch{pulse, 0.25, 0, 0.5, 0.12, 0.05, false, 0.42}
	case 2: // organ
		return patch{pulse, 0.5, 0, 1, 1, 0.03, false, 0.28}
	case 3: // guitar
		return patch{pulse, 0.125, 0, 0.35, 0.3, 0.04, false, 0.5}
	case 4: // bass
		return patch{triangle, 0, 0, 1, 1, 0.04, false, 0.7}
	case 5, 6, 11: // strings, choirs, pads
		return patch{pulse, 0.5, 0.05, 1, 0.8, 0.1, true, 0.3}
	case 7, 8: // brass, reeds
		return patch{pulse, 0.25, 0.01, 0.2, 0.75, 0.05, true, 0.4}
	case 9: // flutes
		return patch{triangle, 0, 0.02, 1, 1, 0.05, true, 0.55}
	case 10: // synth leads
		return patch{pulse, 0.125, 0, 0.3, 0.6, 0.04, false, 0.42}
	}
	return patch{pulse, 0.5, 0, 0.3, 0.4, 0.05, false, 0.34}
}

// a drum: a tone that falls from one pitch to another, and noise, both dying away
type drumSound struct {
	from, to, fall float64 // Hz, Hz, seconds
	tone           float64 // how loud
	noise, rate    float64 // how loud, and how often it changes (Hz)
	length         float64 // seconds to a tenth
	soft           float64 // Hz above which the noise is filtered out; 0: not at all
	ease           float64 // seconds the noise takes to come in
}

func drumOf(note int) drumSound {
	switch note {
	case 35, 36: // bass drum
		return drumSound{from: 165, to: 45, fall: 0.07, tone: 1.3, noise: 0.12, rate: 3000, length: 0.16}
	case 38, 40: // snares: more body than hiss, and a soft edge
		return drumSound{from: 240, to: 175, fall: 0.05, tone: 0.38, noise: 0.36, rate: 22050, length: 0.2, soft: 2600, ease: 0.004}
	case 37, 39: // stick, clap
		return drumSound{from: 320, to: 260, fall: 0.03, tone: 0.2, noise: 0.36, rate: 22050, length: 0.1, soft: 3500, ease: 0.002}
	case 42, 44: // closed hi-hat
		return drumSound{noise: 0.3, rate: 22050, length: 0.045}
	case 46: // open hi-hat
		return drumSound{noise: 0.32, rate: 22050, length: 0.28}
	case 49, 52, 55, 57: // crashes
		return drumSound{noise: 0.2, rate: 22050, length: 0.8, soft: 6000, ease: 0.003}
	case 51, 53, 59: // rides
		return drumSound{noise: 0.22, rate: 18000, length: 0.3}
	case 41, 43, 45, 47, 48, 50: // toms
		f := 80 * math.Pow(2, float64(note-41)/9)
		return drumSound{from: f * 1.7, to: f, fall: 0.12, tone: 1, noise: 0.08, rate: 4000, length: 0.22}
	case 54, 69, 70, 82: // shakers, tambourine
		return drumSound{noise: 0.2, rate: 16000, length: 0.07}
	}
	if note >= 60 && note <= 81 { // bongos, congas, blocks: short notes
		f := 200 * math.Pow(2, float64((note-60)%12)/12)
		return drumSound{from: f * 1.4, to: f, fall: 0.03, tone: 0.55, noise: 0.05, rate: 8000, length: 0.09}
	}
	return drumSound{noise: 0.3, rate: 12000, length: 0.12}
}

type voice struct {
	on          bool
	ch, note    int // what started it
	patch       patch
	drum        drumSound
	phase, freq float64
	vol         float64
	age         float64
	release     float64 // seconds since the key went up; below 0: it is down
	noise       uint16  // the shift register, as in the NES
	noiseAt     float64
	smooth      [2]float64 // the noise filter
}

type chipSynth struct {
	lock   sync.Mutex
	score  score
	voices [40]voice
	gain   [16]float64 // MIDI channel volume (controller 7)
	fill   float64
	level  float64 // of everything: less when there is a lot of it
	out    io.Closer
}

func newChip(sc score) *chipSynth {
	c := &chipSynth{score: sc, fill: sc.filling(), level: 0.27 * math.Sqrt(8/float64(max(8, len(sc.parts))))}
	for i := range c.gain {
		c.gain[i] = 1
	}
	return c
}

// the chip on the speakers
func newChipSynth(sc score) (*chipSynth, error) {
	c := newChip(sc)
	out, err := openSound(c.render)
	if err != nil {
		return nil, err
	}
	c.out = out
	return c, nil
}

func (c *chipSynth) close() {
	if c.out != nil {
		c.out.Close()
	}
}

func (c *chipSynth) send(msg int) {
	status, ch, n, vel := msg&0xF0, msg&15, msg>>8&127, msg>>16&127
	c.lock.Lock()
	defer c.lock.Unlock()
	switch {
	case status == 0x90 && vel > 0:
		c.lift(ch, n)
		loud := 0.3 + 0.7*float64(vel)/127
		p := patchOf(c.score.parts[ch].prog)
		p.level *= c.fill
		switch {
		case ch == drumChannel:
			v := c.start(ch, n, n, patch{wave: drum, level: 2}, loud)
			v.drum, v.noise = drumOf(n), 1
		case c.score.bass.has(ch):
			c.start(ch, n, n+c.score.shift, bassPatch, 1) // like the chip's, it has no volume
			if c.score.shift != 0 {                       // where it is written, too, but quietly
				p.level *= 0.4
				c.start(ch, n, n, p, loud)
			}
		case c.score.lead.has(ch):
			c.start(ch, n, n, leadPatch, loud)
		default:
			c.start(ch, n, n, p, loud)
		}
	case status == 0x80 || status == 0x90:
		c.lift(ch, n)
	case status == 0xB0 && n == 7:
		c.gain[ch] = float64(vel*vel) / (127 * 127) // the curve General MIDI synths use
	case status == 0xB0 && (n == 123 || n == 120):
		for i := range c.voices {
			c.voices[i].on = false
		}
	}
}

func (c *chipSynth) lift(ch, note int) {
	for i := range c.voices {
		if v := &c.voices[i]; v.on && v.ch == ch && v.note == note && v.release < 0 && v.patch.wave != drum {
			v.release = 0
		}
	}
}

// a free voice, else the oldest of the released ones and drums, else the oldest
func (c *chipSynth) start(ch, note, pitch int, p patch, loud float64) *voice {
	var v *voice
	best := -1.0
	for i := range c.voices {
		x := &c.voices[i]
		if !x.on {
			v = x
			break
		}
		age := x.age
		if x.release >= 0 || x.patch.wave == drum {
			age += 1000
		}
		if age > best {
			v, best = x, age
		}
	}
	*v = voice{on: true, ch: ch, note: note, patch: p, freq: 440 * math.Pow(2, float64(pitch-69)/12), vol: loud * p.level, release: -1}
	return v
}

// a triangle of 16 steps: down 15..0, up 0..15
func steps(phase float64) float64 {
	step := int(phase * 32)
	level := step - 16
	if step < 16 {
		level = 15 - step
	}
	return float64(level)/7.5 - 1
}

// the voice's next sample; it goes off when it has ended
func (v *voice) next() float64 {
	const dt = 1.0 / synthRate
	if v.patch.wave == drum {
		d, out := &v.drum, 0.0
		if v.age > 3*d.length {
			v.on = false
		}
		if d.tone > 0 {
			f := d.to + (d.from-d.to)*math.Exp(-3*v.age/d.fall)
			v.phase += f * dt
			v.phase -= math.Floor(v.phase)
			out = steps(v.phase) * d.tone
		}
		for v.noiseAt += d.rate * dt; v.noiseAt >= 1; v.noiseAt-- {
			v.noise = v.noise>>1 | (v.noise^v.noise>>1)&1<<14
		}
		hiss := (float64(v.noise&1)*2 - 1) * d.noise
		if d.soft > 0 { // twice, for a slope that can be heard
			k := 1 - math.Exp(-2*math.Pi*d.soft*dt)
			v.smooth[0] += k * (hiss - v.smooth[0])
			v.smooth[1] += k * (v.smooth[0] - v.smooth[1])
			hiss = 2 * v.smooth[1] // the filter takes about half of it
		}
		if v.age < d.ease {
			hiss *= v.age / d.ease
		}
		out += hiss
		out *= math.Exp(-2.3*v.age/d.length) * v.vol
		v.age += dt
		return out
	}
	p := &v.patch
	env := 1 - (1-p.sustain)*min(v.age/p.decay, 1)
	if v.age < p.attack {
		env *= v.age / p.attack
	}
	if v.release >= 0 {
		env *= 1 - v.release/p.release
		if v.release += dt; v.release >= p.release {
			v.on = false
			return 0
		}
	}
	f := v.freq
	if p.vibrato && v.age > 0.25 {
		f *= 1 + 0.006*math.Sin(2*math.Pi*6*(v.age-0.25))
	}
	out := -1.0
	switch {
	case p.wave == triangle:
		out = steps(v.phase)
	case v.phase < p.duty:
		out = 1
	}
	v.phase += f * dt
	v.phase -= math.Floor(v.phase)
	v.age += dt
	return out * env * v.vol
}

// fills buf with samples, -1..1, already at 8-bit resolution
func (c *chipSynth) render(buf []float32) {
	c.lock.Lock()
	defer c.lock.Unlock()
	for i := range buf {
		s := 0.0
		for k := range c.voices {
			if v := &c.voices[k]; v.on {
				s += v.next() * c.gain[v.ch]
			}
		}
		s *= c.level
		if a := math.Abs(s); a > 0.6 { // many at once: round off instead of clipping
			s = math.Copysign(0.6+0.4*math.Tanh((a-0.6)/0.4), s)
		}
		buf[i] = float32(math.RoundToEven(s*127) / 127) // 8-bit
	}
}
