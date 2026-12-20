package main

// Compression for the BBS's video and music: an adaptive binary arithmetic coder (the range
// coder of LZMA), with context models.
//
// Video: every pixel is coded with the probability of its value given its neighbours: in a
// key frame, ten pixels above and to the left; in the other frames, four of those plus the
// same spot and its four neighbours in the previous frame. A frame that did not change costs
// one cheap "unchanged" bit. The models keep learning from frame to frame and start over at
// each key frame, so a lost line only costs the pictures up to the next key frame.
//
// Notes (tune and bass): time since the last note and length (10 ms units), channel, the
// step in pitch, and the velocity, each coded through its own binary tree of adaptive probabilities.
//
// The coder's bytes go on the line as 6-bit symbols, 4 symbols for 3 bytes.

import (
	"math"
	"math/bits"
)

const (
	probBits  = 12
	probShift = 4
	probOne   = 1 << probBits
	probHalf  = 1 << (probBits - 1)
)

func newProbs(n int) []uint16 {
	p := make([]uint16, n)
	for i := range p {
		p[i] = probHalf
	}
	return p
}

type rangeEncoder struct {
	low       uint64
	rng       uint32
	cache     byte
	cacheSize int
	started   bool
	bytes     []byte
}

func newRangeEncoder() *rangeEncoder { return &rangeEncoder{rng: 0xFFFFFFFF, cacheSize: 1} }

func (e *rangeEncoder) bit(p *uint16, bit int) {
	bound := (e.rng >> probBits) * uint32(*p)
	if bit == 0 {
		e.rng = bound
		*p += (probOne - *p) >> probShift
	} else {
		e.low += uint64(bound)
		e.rng -= bound
		*p -= *p >> probShift
	}
	for e.rng < 1<<24 {
		e.rng <<= 8
		e.shiftLow()
	}
}

func (e *rangeEncoder) shiftLow() {
	if uint32(e.low) < 0xFF000000 || e.low>>32 != 0 {
		carry, temp := byte(e.low>>32), e.cache
		for {
			if !e.started {
				e.started = true // always 0: the decoder supplies it
			} else {
				e.bytes = append(e.bytes, temp+carry)
			}
			temp = 0xFF
			if e.cacheSize--; e.cacheSize == 0 {
				break
			}
		}
		e.cache = byte(uint32(e.low) >> 24)
	}
	e.cacheSize++
	e.low = (e.low & 0x00FFFFFF) << 8
}

// about how many bytes the code has so far
func (e *rangeEncoder) size() int { return len(e.bytes) + e.cacheSize }

// the code as line symbols; trailing zero bytes are left off (the decoder reads zeros)
func (e *rangeEncoder) finish() string {
	for i := 0; i < 5; i++ {
		e.shiftLow()
	}
	n := len(e.bytes)
	for n > 0 && e.bytes[n-1] == 0 {
		n--
	}
	s := make([]byte, (n*8+5)/6)
	for i := range s {
		v := 0
		for b := 0; b < 6; b++ {
			at := i*6 + b
			v <<= 1
			if at/8 < n {
				v |= int(e.bytes[at/8]>>(7-at%8)) & 1
			}
		}
		s[i] = symbols[v]
	}
	return string(s)
}

type rangeDecoder struct {
	bytes []byte
	pos   int
	rng   uint32
	code  uint32
	bad   bool // a symbol that is not in the alphabet
}

func newRangeDecoder(syms string) *rangeDecoder {
	d := &rangeDecoder{bytes: make([]byte, len(syms)*6/8), rng: 0xFFFFFFFF}
	for i := 0; i < len(syms); i++ {
		v := symbolValue[syms[i]]
		if v < 0 {
			d.bad = true
			v = 0
		}
		for b := 0; b < 6; b++ {
			at := i*6 + b
			if at/8 < len(d.bytes) && v>>(5-b)&1 != 0 {
				d.bytes[at/8] |= 0x80 >> (at % 8)
			}
		}
	}
	for i := 0; i < 4; i++ {
		d.code = d.code<<8 | uint32(d.next())
	}
	return d
}

func (d *rangeDecoder) next() byte {
	if d.pos < len(d.bytes) {
		d.pos++
		return d.bytes[d.pos-1]
	}
	return 0
}

func (d *rangeDecoder) bit(p *uint16) int {
	bound := (d.rng >> probBits) * uint32(*p)
	bit := 0
	if d.code < bound {
		d.rng = bound
		*p += (probOne - *p) >> probShift
	} else {
		d.code -= bound
		d.rng -= bound
		*p -= *p >> probShift
		bit = 1
	}
	for d.rng < 1<<24 {
		d.rng <<= 8
		d.code = d.code<<8 | uint32(d.next())
	}
	return bit
}

// a number through a binary tree of probabilities, high bit first
func putTree(e *rangeEncoder, p []uint16, nbits, v int) {
	node := 1
	for b := nbits - 1; b >= 0; b-- {
		bit := v >> b & 1
		e.bit(&p[node], bit)
		node = node<<1 | bit
	}
}

func getTree(d *rangeDecoder, p []uint16, nbits int) int {
	node := 1
	for b := 0; b < nbits; b++ {
		node = node<<1 | d.bit(&p[node])
	}
	return node - 1<<nbits
}

// ---------------------------------------------------------------- video

const (
	reach  = 2           // shifts of up to 2 pixels each way
	shifts = 2*reach + 1 // in each direction
)

// One side of the video stream (the encoder and the decoder keep identical models).
type videoModel struct {
	w, h                        int
	key, delta, changed, motion []uint16
	prev, ref                   []bool // the last frame, and it moved by this frame's shift
	lastChanged                 int
}

func newVideoModel(w, h int) *videoModel { return &videoModel{w: w, h: h} }

func (m *videoModel) reset() {
	// start from a guess instead of 50/50: a pixel is likely what its neighbours are
	// (and, between frames, what it was), so the models need little learning after a key frame
	m.key = make([]uint16, 1<<10)
	for c := range m.key {
		m.key[c] = guess(float64(bits.OnesCount(uint(c))) / 10)
	}
	m.delta = make([]uint16, 1<<9)
	for c := range m.delta {
		m.delta[c] = guess(float64(4*(c>>4&1)+bits.OnesCount(uint(c&0x1EF))) / 12)
	}
	m.changed = newProbs(2)
	m.motion = newProbs(32)
	m.prev = nil
	m.lastChanged = 1
}

// probability of a 0 when the share of white around is share
func guess(share float64) uint16 {
	p1 := float64(0.92*share) + 0.04
	return uint16(math.RoundToEven((1 - p1) * probOne))
}

func (m *videoModel) px(f []bool, x, y int) int {
	if x < 0 || y < 0 || x >= m.w || y >= m.h || !f[y*m.w+x] {
		return 0
	}
	return 1
}

func (m *videoModel) keyCtx(f []bool, x, y int) int {
	return m.px(f, x-1, y) | m.px(f, x-2, y)<<1 |
		m.px(f, x-2, y-1)<<2 | m.px(f, x-1, y-1)<<3 | m.px(f, x, y-1)<<4 |
		m.px(f, x+1, y-1)<<5 | m.px(f, x+2, y-1)<<6 |
		m.px(f, x-1, y-2)<<7 | m.px(f, x, y-2)<<8 | m.px(f, x+1, y-2)<<9
}

func (m *videoModel) deltaCtx(f []bool, x, y int) int {
	return m.px(f, x-1, y) | m.px(f, x-1, y-1)<<1 | m.px(f, x, y-1)<<2 | m.px(f, x+1, y-1)<<3 |
		m.px(m.ref, x, y)<<4 | m.px(m.ref, x-1, y)<<5 | m.px(m.ref, x+1, y)<<6 |
		m.px(m.ref, x, y-1)<<7 | m.px(m.ref, x, y+1)<<8
}

// Motion: the previous frame moved by (dx, dy), edges repeated, is what the next one is
// predicted from. The encoder picks the shift that leaves the fewest pixels different.
func (m *videoModel) shifted(code int) []bool {
	dx, dy := code%shifts-reach, code/shifts-reach
	r := make([]bool, m.w*m.h)
	for y := 0; y < m.h; y++ {
		sy := min(max(y-dy, 0), m.h-1)
		for x := 0; x < m.w; x++ {
			r[y*m.w+x] = m.prev[sy*m.w+min(max(x-dx, 0), m.w-1)]
		}
	}
	return r
}

func (m *videoModel) bestShift(f []bool) int {
	best, bestDiff := 0, math.MaxInt
	for code := 0; code < shifts*shifts; code++ {
		d := 0
		for i, v := range m.shifted(code) {
			if v != f[i] {
				d++
			}
		}
		if code != reach*shifts+reach {
			d += 2 // a shift has to earn its keep
		}
		if d < bestDiff {
			best, bestDiff = code, d
		}
	}
	return best
}

// one frame into the line's code; a key frame starts the models over
func (m *videoModel) encodeFrame(e *rangeEncoder, f []bool, asKey bool) {
	if asKey {
		m.reset()
	} else {
		changed := 0
		for i := range f {
			if f[i] != m.prev[i] {
				changed = 1
				break
			}
		}
		e.bit(&m.changed[m.lastChanged], changed)
		m.lastChanged = changed
		if changed == 0 {
			return
		}
		s := m.bestShift(f)
		putTree(e, m.motion, 5, s)
		m.ref = m.shifted(s)
	}
	for y := 0; y < m.h; y++ {
		for x := 0; x < m.w; x++ {
			bit := 0
			if f[y*m.w+x] {
				bit = 1
			}
			if asKey {
				e.bit(&m.key[m.keyCtx(f, x, y)], bit)
			} else {
				e.bit(&m.delta[m.deltaCtx(f, x, y)], bit)
			}
		}
	}
	m.prev = f
}

// a line's frames; nil if the models are not in step (no key frame yet) or the symbols are bad
func (m *videoModel) decode(syms string, count int, isKey bool) [][]bool {
	if !isKey && m.prev == nil {
		return nil
	}
	d := newRangeDecoder(syms)
	if d.bad {
		return nil
	}
	var out [][]bool
	for i := 0; i < count; i++ {
		asKey := i == 0 && isKey
		if asKey {
			m.reset()
		} else {
			m.lastChanged = d.bit(&m.changed[m.lastChanged])
			if m.lastChanged == 0 {
				out = append(out, m.prev)
				continue
			}
			s := getTree(d, m.motion, 5)
			if s >= shifts*shifts {
				return nil
			}
			m.ref = m.shifted(s)
		}
		f := make([]bool, m.w*m.h)
		for y := 0; y < m.h; y++ {
			for x := 0; x < m.w; x++ {
				if asKey {
					f[y*m.w+x] = d.bit(&m.key[m.keyCtx(f, x, y)]) == 1
				} else {
					f[y*m.w+x] = d.bit(&m.delta[m.deltaCtx(f, x, y)]) == 1
				}
			}
		}
		m.prev = f
		out = append(out, f)
	}
	return out
}

func (m *videoModel) lost() { m.prev = nil }

// ---------------------------------------------------------------- notes

// The notes stream: tune (channel 0) and bass (channel 1) in one time order. The time step
// is shared; channel, length, pitch step and velocity have models per channel. The models
// are carried from line to line and start over on lines marked key.
type noteModel struct {
	dt, chn        []uint16
	dur, step, vel [2][]uint16
	lastPitch      [2]int
	lastCh         int
	ready          bool
}

func (m *noteModel) reset() {
	m.dt, m.chn = newProbs(512), newProbs(2)
	for c := range m.dur {
		m.dur[c], m.step[c], m.vel[c] = newProbs(512), newProbs(256), newProbs(128)
	}
	m.lastPitch = [2]int{72, 40}
	m.lastCh = 0
	m.ready = true
}

// 0..254 in the tree; 255 escapes to 16 more bits at even odds
func putNum(e *rangeEncoder, p []uint16, v int) {
	if v < 255 {
		putTree(e, p, 8, v)
		return
	}
	putTree(e, p, 8, 255)
	for b := 15; b >= 0; b-- {
		half := uint16(probHalf)
		e.bit(&half, min(v, 65535)>>b&1)
	}
}

func getNum(d *rangeDecoder, p []uint16) int {
	v := getTree(d, p, 8)
	if v < 255 {
		return v
	}
	v = 0
	for b := 0; b < 16; b++ {
		half := uint16(probHalf)
		v = v<<1 | d.bit(&half)
	}
	return v
}

// seconds in 10 ms units
func ticks(s float64) int { return int(math.RoundToEven(s * 100)) }

// notes as (start, length) in 10 ms units from t0, channel, pitch, velocity
func (m *noteModel) encode(notes []note, t0 int, isKey bool) string {
	if isKey {
		m.reset()
	}
	e := newRangeEncoder()
	t := t0
	for _, n := range notes {
		c := 0
		if n.Ch == 1 {
			c = 1
		}
		s := max(t, ticks(n.Start))
		putNum(e, m.dt, s-t)
		e.bit(&m.chn[m.lastCh], c)
		putNum(e, m.dur[c], max(1, ticks(n.Dur)))
		putTree(e, m.step[c], 8, (n.Pitch-m.lastPitch[c]+128)&255)
		putTree(e, m.vel[c], 7, n.Vel&127)
		m.lastPitch[c] = n.Pitch
		m.lastCh = c
		t = s
	}
	return e.finish()
}

// nil if the models are not in step
func (m *noteModel) decode(syms string, count, t0 int, isKey bool) []note {
	if isKey {
		m.reset()
	}
	if !m.ready {
		return nil
	}
	d := newRangeDecoder(syms)
	if d.bad {
		m.ready = false
		return nil
	}
	var out []note
	t := t0
	for i := 0; i < count; i++ {
		t += getNum(d, m.dt)
		c := d.bit(&m.chn[m.lastCh])
		n := note{Start: float64(t) / 100, Ch: c}
		n.Dur = float64(getNum(d, m.dur[c])) / 100
		n.Pitch = (m.lastPitch[c] + getTree(d, m.step[c], 8) - 128) & 127
		n.Vel = getTree(d, m.vel[c], 7)
		m.lastPitch[c] = n.Pitch
		m.lastCh = c
		out = append(out, n)
	}
	return out
}

func (m *noteModel) lost() { m.ready = false }
