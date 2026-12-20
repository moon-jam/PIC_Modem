package main

// MIDI files as notes: the tune and the bass line, which is what the 8-bit synth plays.

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type note struct {
	Start, Dur float64 // seconds
	Pitch, Vel int     // MIDI note, velocity 1..127
	Ch         int     // MIDI channel (9 = drums); for what is sent: 0 tune, 1 bass
}

func (n note) end() float64 { return n.Start + n.Dur }

func isMidi(path string) bool {
	e := strings.ToLower(filepath.Ext(path))
	return e == ".mid" || e == ".midi"
}

func sortByStart(n []note) {
	sort.SliceStable(n, func(i, j int) bool { return n[i].Start < n[j].Start })
}

func filter(all []note, keep func(note) bool) []note {
	var r []note
	for _, n := range all {
		if keep(n) {
			r = append(r, n)
		}
	}
	return r
}

func channel(all []note, ch int) []note { return filter(all, func(n note) bool { return n.Ch == ch }) }

func averagePitch(n []note) float64 {
	sum := 0
	for _, q := range n {
		sum += q.Pitch
	}
	return float64(sum) / float64(len(n))
}

// something that happens in a MIDI file: a channel message, or a change of tempo (status 0xFF)
type midiEvent struct {
	sec            float64
	status, d1, d2 int
	tick, track    int
	usPerBeat      int
}

func (e midiEvent) isOn() bool  { return e.status&0xF0 == 0x90 && e.d2 > 0 }
func (e midiEvent) isOff() bool { return e.status&0xF0 == 0x80 || e.status&0xF0 == 0x90 && e.d2 == 0 }

// everything in a MIDI file in time order, and the names of its tracks
func readMidiEvents(path string) (evs []midiEvent, names []string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if recover() != nil { // a length or an event that runs past the end
			evs, names, err = nil, nil, errors.New("damaged MIDI file")
		}
	}()
	if string(b[:4]) != "MThd" {
		return nil, nil, errors.New("not a MIDI file")
	}
	p := 8
	be := func(n int) int {
		v := 0
		for i := 0; i < n; i++ {
			v = v<<8 | int(b[p])
			p++
		}
		return v
	}
	vlq := func() int {
		v := 0
		for {
			c := b[p]
			p++
			v = v<<7 | int(c&127)
			if c&128 == 0 {
				return v
			}
		}
	}
	be(2)
	ntrk, div := be(2), be(2)
	if div&0x8000 != 0 {
		return nil, nil, errors.New("SMPTE time MIDI files are not supported")
	}
	if div == 0 {
		return nil, nil, errors.New("damaged MIDI file")
	}
	p = 14
	for t := 0; t < ntrk && p+8 <= len(b); t++ {
		names = append(names, "")
		id := string(b[p : p+4])
		p += 4
		n := be(4)
		end := p + n
		if id != "MTrk" {
			p = end
			continue
		}
		tick, run, named := 0, 0, false
		for p < end {
			tick += vlq()
			st := int(b[p])
			if st < 0x80 {
				st = run
			} else {
				p++
			}
			switch {
			case st == 0xFF:
				typ := b[p]
				p++
				l := vlq()
				if typ == 0x51 && l == 3 {
					evs = append(evs, midiEvent{tick: tick, track: t, status: 0xFF, usPerBeat: int(b[p])<<16 | int(b[p+1])<<8 | int(b[p+2])})
				}
				if typ == 0x03 && !named {
					names[t], named = string(b[p:p+l]), true
				}
				p += l
			case st == 0xF0 || st == 0xF7:
				p += vlq()
			default:
				run = st
				e := midiEvent{tick: tick, track: t, status: st, d1: int(b[p])}
				p++
				if kind := st & 0xF0; kind != 0xC0 && kind != 0xD0 {
					e.d2 = int(b[p])
					p++
				}
				evs = append(evs, e)
			}
		}
		p = end
	}
	// by time; at the same time, notes end first and start last
	order := func(e midiEvent) int {
		switch {
		case e.isOff():
			return 0
		case e.isOn():
			return 2
		}
		return 1
	}
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].tick != evs[j].tick {
			return evs[i].tick < evs[j].tick
		}
		return order(evs[i]) < order(evs[j])
	})
	sec, tempo, last := 0.0, 500000.0, 0
	for i := range evs {
		e := &evs[i]
		sec += float64(float64(e.tick-last) * tempo / 1e6 / float64(div))
		last = e.tick
		e.sec = sec
		if e.status == 0xFF {
			tempo = float64(e.usPerBeat)
		}
	}
	return evs, names, nil
}

// a MIDI file's notes (without drums), its channels' first programs and the name of the first
// track that plays on each channel
type midiFile struct {
	notes []note
	first float64 // when its first note starts, drums included; -1: none
	progs [16]int
	names [16]string
}

func readMidi(path string) (*midiFile, error) {
	evs, names, err := readMidiEvents(path)
	if err != nil {
		return nil, err
	}
	f := &midiFile{first: -1}
	var progSet [16]bool
	nameTrack := [16]int{}
	type sounding struct {
		start float64
		vel   int
	}
	on := map[int]sounding{}
	for _, e := range evs {
		ch := e.status & 15
		if f.first < 0 && e.isOn() {
			f.first = e.sec
		}
		if ch == drumChannel || e.status == 0xFF {
			continue
		}
		key := ch<<7 | e.d1
		switch {
		case e.isOn():
			if name := names[e.track]; name != "" && (f.names[ch] == "" || e.track < nameTrack[ch]) {
				f.names[ch], nameTrack[ch] = name, e.track
			}
			on[key] = sounding{e.sec, e.d2}
		case e.isOff():
			if o, ok := on[key]; ok {
				delete(on, key)
				if e.sec > o.start {
					f.notes = append(f.notes, note{o.start, e.sec - o.start, e.d1, o.vel, ch})
				}
			}
		case e.status&0xF0 == 0xC0 && !progSet[ch]:
			f.progs[ch], progSet[ch] = e.d1, true
		}
	}
	f.joinParts()
	return f, nil
}

// An instrument that goes on on another channel (after a key change, say) is one part: the
// channels of one track name that take turns belong to the first of them. For each channel, the
// one it belongs to.
func (f *midiFile) partOf() (of [16]int) {
	var from, to [16]float64
	for ch := range from {
		of[ch], from[ch], to[ch] = ch, math.MaxFloat64, -1
	}
	for _, n := range f.notes {
		from[n.Ch], to[n.Ch] = min(from[n.Ch], n.Start), max(to[n.Ch], n.end())
	}
	for ch := 1; ch < 16; ch++ {
		for a := 0; a < ch; a++ {
			if to[ch] < 0 || to[a] < 0 || f.names[a] == "" || f.names[a] != f.names[ch] || from[ch] < to[a]-0.1 && from[a] < to[ch]-0.1 {
				continue
			}
			of[ch] = a
			from[a], to[a], to[ch] = min(from[a], from[ch]), max(to[a], to[ch]), -1
			break
		}
	}
	return
}

func (f *midiFile) joinParts() {
	of := f.partOf()
	for i := range f.notes {
		f.notes[i].Ch = of[f.notes[i].Ch]
	}
}

// Where a MIDI file's music goes in time.
type timing struct {
	first float64 // seconds its first note starts at; below 0: as in the file
	heard bool    // the first note that is played, not the first in the file (which may be a drum)
}

// A MIDI file's tune (channel 0) and bass (channel 1), in time order, and the tune's instrument.
func midiNotes(path string, when timing) ([]note, int, error) {
	f, err := readMidi(path)
	if err != nil {
		return nil, 0, err
	}
	tune := mainChannel(f)
	prog, tuneCh := 0, -1
	if len(tune) > 0 {
		tuneCh = tune[0].Ch
		prog = f.progs[tuneCh]
	}
	if prog >= 52 && prog <= 54 {
		prog = 73 // a sung part: GM voices swell in too slowly, use a flute
	}
	for i := range tune {
		tune[i].Ch = 0
	}
	n := append(tune, bassLine(f, tuneCh)...)
	sortByStart(n)
	if when.first >= 0 && len(n) > 0 {
		by := when.first - f.first
		if when.heard {
			by = when.first - n[0].Start
		}
		for i := range n {
			n[i].Start += by
		}
	}
	return n, prog, nil
}

// The channel that carries the tune: one named for it (Vocal, Voice, Melody, Singer), else the
// most tuneful. -1 if there are no notes.
func tuneChannel(f *midiFile) int {
	var not channels // named for something else
	for ch, name := range f.names {
		n := strings.ToLower(name)
		if strings.Contains(n, "bass") || strings.Contains(n, "counter") {
			not |= 1 << ch
			continue
		}
		if ch != drumChannel && (strings.Contains(n, "vocal") || strings.Contains(n, "voice") || strings.Contains(n, "melod") || strings.Contains(n, "sing")) &&
			len(channel(f.notes, ch)) >= len(f.notes)/20 {
			return ch
		}
	}
	if best := tuneful(f.notes, not); best >= 0 {
		return best
	}
	return tuneful(f.notes, 0)
}

// The tune. Where it rests for 3 s or more (intro, solos), the next most tuneful channel plays.
// Top voice only.
func mainChannel(f *midiFile) []note {
	best := tuneChannel(f)
	second := tuneful(f.notes, 1<<max(best, 0))
	mel := skyline(channel(f.notes, best))
	if second >= 0 {
		type gap struct{ from, to float64 }
		var gaps []gap
		end := 0.0
		for _, n := range mel {
			if n.Start-end >= 3 {
				gaps = append(gaps, gap{end, n.Start})
			}
			end = max(end, n.end())
		}
		gaps = append(gaps, gap{end, math.MaxFloat64})
		for _, n := range skyline(channel(f.notes, second)) {
			for _, g := range gaps {
				if n.Start >= g.from+0.2 && n.Start < g.to-0.2 {
					n.Dur = min(n.Dur, g.to-0.1-n.Start)
					mel = append(mel, n)
					break
				}
			}
		}
		sortByStart(mel)
	}
	for i := range mel {
		mel[i].Ch = max(best, 0)
	}
	return mel
}

// The most tuneful of the channels with at least a tenth of the notes: a tune keeps making new
// figures where a riff or an arpeggio repeats a few, it moves mostly in small steps where they
// jump and repeat notes, and it tends to sit high (5% off per semitone below the highest).
func tuneful(all []note, except channels) int {
	var parts [16][]note
	top := 0.0
	for ch := range parts {
		if c := channel(all, ch); ch != drumChannel && !except.has(ch) && len(c) > 0 && len(c) >= len(all)/10 {
			parts[ch] = skyline(c)
			top = max(top, averagePitch(c))
		}
	}
	best, bestScore := -1, 0.0
	for ch, c := range parts {
		if c == nil {
			continue
		}
		figures := map[[4]int]bool{} // four steps in pitch
		for i := 4; i < len(c); i++ {
			figures[[4]int{c[i-3].Pitch - c[i-4].Pitch, c[i-2].Pitch - c[i-3].Pitch, c[i-1].Pitch - c[i-2].Pitch, c[i].Pitch - c[i-1].Pitch}] = true
		}
		small := 0
		for i := 1; i < len(c); i++ {
			if d := c[i].Pitch - c[i-1].Pitch; d != 0 && d >= -4 && d <= 4 {
				small++
			}
		}
		score := float64(1+len(figures)) * (0.1 + float64(small)/float64(len(c))) * max(0.1, 1-0.05*(top-averagePitch(c)))
		if score > bestScore {
			best, bestScore = ch, score
		}
	}
	return best
}

// Keep the top voice: a note goes when a higher one starts within 40 ms of it,
// and a lower note is cut short when a higher one starts while it sounds.
func skyline(all []note) []note {
	return oneVoice(all, func(a, b note) bool { return a.Pitch > b.Pitch })
}

// of notes starting together the first in order stays; a note ends when the next begins
func oneVoice(all []note, first func(a, b note) bool) []note {
	s := append([]note(nil), all...)
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].Start != s[j].Start {
			return s[i].Start < s[j].Start
		}
		return first(s[i], s[j])
	})
	var r []note
	for _, n := range s {
		if len(r) > 0 {
			p := &r[len(r)-1]
			if n.Start-p.Start < 0.04 {
				continue
			}
			if p.end() > n.Start {
				p.Dur = max(0.02, n.Start-p.Start)
			}
		}
		r = append(r, n)
	}
	return r
}

// The channel of the bass: one named "bass" (the lowest of them), else the lowest that plays
// enough notes; and the halftones to move it by: up whole octaves if it sits below C2 (small
// speakers can't play it). If no channel is low (some arrangements write the bass riff high),
// the lowest of the busy ones, to come down. tuneCh is not a candidate. -1 if there is none.
func bassChannel(f *midiFile, tuneCh int) (ch, shift int) {
	best, bestNamed, bestAvg := -1, false, math.MaxFloat64
	high, highNamed, highAvg := -1, false, math.MaxFloat64
	for ch := 0; ch < 16; ch++ {
		if ch == 9 || ch == tuneCh {
			continue
		}
		c := channel(f.notes, ch)
		if len(c) == 0 || len(c) < len(f.notes)/20 {
			continue
		}
		avg := averagePitch(c)
		if avg >= 60 {
			is := strings.Contains(strings.ToLower(f.names[ch]), "bass")
			if is && !highNamed || is == highNamed && avg < highAvg && (is || len(c) >= len(f.notes)/10) {
				high, highAvg, highNamed = ch, avg, is
			}
			continue
		}
		named := strings.Contains(strings.ToLower(f.names[ch]), "bass") || f.progs[ch] >= 32 && f.progs[ch] <= 39
		if named && !bestNamed || named == bestNamed && avg < bestAvg {
			best, bestAvg, bestNamed = ch, avg, named
		}
	}
	if best < 0 {
		best = high
	}
	if best < 0 {
		return -1, 0
	}
	r := lowestVoice(f, best)
	pitches := make([]int, len(r))
	for i, n := range r {
		pitches[i] = n.Pitch
	}
	sort.Ints(pitches)
	low := pitches[len(pitches)/10]
	for low+shift < 36 {
		shift += 12
	}
	if best == high {
		for low+shift >= 48 {
			shift -= 12
		}
	}
	return best, shift
}

func lowestVoice(f *midiFile, ch int) []note {
	return oneVoice(channel(f.notes, ch), func(a, b note) bool { return a.Pitch < b.Pitch })
}

// the bass line by itself, as channel 1
func bassLine(f *midiFile, tuneCh int) []note {
	ch, shift := bassChannel(f, tuneCh)
	if ch < 0 {
		return nil
	}
	r := lowestVoice(f, ch)
	for i := range r {
		r[i].Pitch = max(0, min(127, r[i].Pitch+shift))
		r[i].Ch = 1
	}
	return r
}
