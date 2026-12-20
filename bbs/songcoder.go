package main

// Compression for songs with many instruments (the music section's ~P lines and the
// video's ~O lines).
//
// Music repeats itself: after the same three notes the same one tends to follow. So the coder
// keeps what came after every three notes so far, and most notes cost one cheap "as before"
// bit (and a little for the time step, which is rounded to 10 ms and so varies by one). The
// others are spelled out: time step, channel, pitch, length and velocity, each through adaptive
// probabilities. Lengths are in steps of 12% and velocities in steps of 8, which nobody hears.

import "math"

const (
	songKeyEvery = 32 // lines; the models start over then, so a line that never came is not the end
	songLineMost = 64 // notes a line
)

// a note as it is sent
type event struct {
	dt, ch, pitch, dur, vel int
}

// a length in seconds as one of 64 steps, 20 ms to 25 s
func durStep(s float64) int {
	return max(0, min(63, int(math.RoundToEven(math.Log(max(s, 0.02)/0.02)/math.Log(1.12)))))
}

func stepDur(d int) float64 { return 0.02 * math.Pow(1.12, float64(d)) }

func velStep(v int) int { return max(0, min(15, v>>3)) }

func stepVel(v int) int { return v<<3 | 4 }

// what the coder can tell apart: one side codes with it, the other follows
type bitCoder interface {
	put(p *uint16, bit int) int // codes the bit, or gives the one that comes
}

func (e *rangeEncoder) put(p *uint16, bit int) int { e.bit(p, bit); return bit }
func (d *rangeDecoder) put(p *uint16, _ int) int   { return d.bit(p) }

func codeTree(c bitCoder, p []uint16, nbits, v int) int {
	node := 1
	for b := nbits - 1; b >= 0; b-- {
		node = node<<1 | c.put(&p[node], v>>b&1)
	}
	return node - 1<<nbits
}

type songModel struct {
	ready  bool
	follow map[[3]int]event // what came after these three notes
	recent [3]int           // channel and pitch of the last three
	hits   int              // whether the last three were as before, as bits

	same                 []uint16
	jitter               [2][]uint16
	step                 [2][]uint16
	far                  []uint16
	channel              [32][]uint16
	lastPitch            [16]int
	pitch, dur, vel      [16][]uint16
	oldDur, oldVel       [16 * 128]int // the last of this note, plus one
	sameDur, sameVel     [16]uint16
	lastCh, lastStepZero int
}

func (m *songModel) reset() {
	*m = songModel{ready: true, follow: map[[3]int]event{}, same: newProbs(8), far: newProbs(16)}
	for i := range m.step {
		m.step[i], m.jitter[i] = newProbs(256), newProbs(4)
	}
	for i := range m.channel {
		m.channel[i] = newProbs(16)
	}
	for i := range m.pitch {
		m.pitch[i], m.dur[i], m.vel[i] = newProbs(128), newProbs(64), newProbs(16)
		m.sameDur[i], m.sameVel[i] = probHalf, probHalf
		m.lastPitch[i] = 60
	}
}

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

// one note, coded or decoded: both sides do exactly the same
func (m *songModel) note(c bitCoder, n event) event {
	guess, known := m.follow[m.recent]
	asBefore := 0
	if known {
		d := n.dt - guess.dt
		fits := d >= -1 && d <= 1 && n.dt >= 0 && n.ch == guess.ch && n.pitch == guess.pitch && n.dur == guess.dur && n.vel == guess.vel
		asBefore = c.put(&m.same[m.hits], bit(fits))
		m.hits = (m.hits<<1 | asBefore) & 7
	}
	if asBefore == 1 {
		n.dt = guess.dt + codeTree(c, m.jitter[bit(guess.dt == 0)], 2, n.dt-guess.dt+1) - 1
		n.ch, n.pitch, n.dur, n.vel = guess.ch, guess.pitch, guess.dur, guess.vel
	} else {
		m.spell(c, &n)
	}
	m.follow[m.recent] = n
	m.recent = [3]int{m.recent[1], m.recent[2], n.ch<<7 | n.pitch + 1}
	m.lastCh, m.lastStepZero = n.ch, bit(n.dt == 0)
	m.lastPitch[n.ch] = n.pitch
	m.oldDur[n.ch<<7|n.pitch], m.oldVel[n.ch<<7|n.pitch] = n.dur+1, n.vel+1
	return n
}

func (m *songModel) spell(c bitCoder, n *event) {
	// the time step: up to 254, or 255 and 16 more bits
	s := codeTree(c, m.step[m.lastStepZero], 8, min(n.dt, 255))
	if s == 255 {
		s = 0
		for b := 15; b >= 0; b-- {
			s = s<<1 | c.put(&m.far[b], min(n.dt, 65535)>>b&1)
		}
	}
	n.dt = s
	n.ch = codeTree(c, m.channel[m.lastCh<<1|bit(s == 0)], 4, n.ch)
	if n.ch == drumChannel { // which drum, not how far from the last
		n.pitch = codeTree(c, m.pitch[n.ch], 7, n.pitch)
	} else {
		n.pitch = (m.lastPitch[n.ch] + codeTree(c, m.pitch[n.ch], 7, (n.pitch-m.lastPitch[n.ch]+64)&127) - 64) & 127
	}
	at := n.ch<<7 | n.pitch
	if n.ch == drumChannel {
		n.dur = 0
	} else if old := m.oldDur[at]; old > 0 && c.put(&m.sameDur[n.ch], bit(n.dur == old-1)) == 1 {
		n.dur = old - 1
	} else {
		n.dur = codeTree(c, m.dur[n.ch], 6, n.dur)
	}
	if old := m.oldVel[at]; old > 0 && c.put(&m.sameVel[n.ch], bit(n.vel == old-1)) == 1 {
		n.vel = old - 1
	} else {
		n.vel = codeTree(c, m.vel[n.ch], 4, n.vel)
	}
}

// The notes (in the order of tidy) as ~P or ~O lines: sequence (1), notes - 1 (1), when the first one
// starts in 10 ms (4), code. A line ends when its code is long enough, or after 4 s of music, but
// not within a chord if it can: each starts later than the one before, which tells them apart.
func songLines(notes []note, typ string) []noteLine {
	var r []noteLine
	var m songModel
	before := -1
	for i := 0; i < len(notes); {
		if len(r)%songKeyEvery == 0 {
			m.reset()
		}
		e := newRangeEncoder()
		t0 := max(ticks(notes[i].Start), before+1)
		before = t0
		t, n := t0, 0
		for n < songLineMost && i+n < len(notes) {
			q := notes[i+n]
			if ticks(q.Start) > t && (n >= songLineMost*2/3 || e.size() >= lineBytes || q.Start-notes[i].Start >= 4) {
				break
			}
			ev := event{max(0, ticks(q.Start)-t), q.Ch, q.Pitch, durStep(q.Dur), velStep(q.Vel)}
			if q.Ch == drumChannel {
				ev.dur = 0
			}
			m.note(e, ev)
			t += ev.dt
			n++
		}
		r = append(r, noteLine{notes[i].Start, notes[i+n-1].Start, n, seal(typ + num(len(r), 1) + num(n-1, 1) + num(t0, 4) + e.finish())})
		i += n
	}
	return r
}

// a line's notes; nil if the models are not in step (a line before it never came)
func (m *songModel) decode(body string) []note {
	if val(body, 1, 1)%songKeyEvery == 0 {
		m.reset()
	}
	d := newRangeDecoder(body[7:])
	if !m.ready || d.bad {
		m.ready = false
		return nil
	}
	var r []note
	t := val(body, 3, 4)
	for range val(body, 2, 1) + 1 {
		e := m.note(d, event{})
		t += e.dt
		n := note{float64(t) / 100, stepDur(e.dur), e.pitch, stepVel(e.vel), e.ch}
		if e.ch == drumChannel {
			n.Dur = 0.1
		}
		r = append(r, n)
	}
	return r
}

func (m *songModel) lost() { m.ready = false }

// The parts as symbols: how many (1), then 4 each: channel, instrument, volume and place in
// steps of 8.
func packParts(parts map[int]part) string {
	s, n := "", 0
	for ch := 0; ch < 16; ch++ {
		if p, ok := parts[ch]; ok {
			s += num(ch<<15|(p.prog&127)<<8|(p.volume&127)>>3<<4|(p.pan&127)>>3, 4)
			n++
		}
	}
	return num(n, 1) + s
}

// the parts at the start of s, and how long they are
func unpackParts(s string) (map[int]part, int) {
	parts := map[int]part{}
	n := val(s, 0, 1)
	for i := 0; i < n; i++ {
		v := val(s, 1+4*i, 4)
		parts[v>>15&15] = part{v >> 8 & 127, min(127, v>>4&15<<3|7), v & 15 << 3}
	}
	return parts, 1 + 4*n
}
