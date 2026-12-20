package main

// A MIDI file with all its instruments, for the music section: every part with its own sound,
// loudness and place between left and right, and the drums.

import (
	"errors"
	"math"
	"sort"
	"strings"
)

const drumChannel = 9

// what one channel of the synth plays
type part struct {
	prog        int // General MIDI instrument; a drum kit on the drum channel
	volume, pan int // 0..127
}

type arrangement struct {
	notes []note // Ch is the synth's channel; in time order
	parts map[int]part
	names [16]string // the parts' tracks
}

// the tune and the bass only, for a line that can't carry more
func simpleArrangement(path string, first float64) (*arrangement, error) {
	n, prog, err := midiNotes(path, timing{first, true})
	if err != nil {
		return nil, err
	}
	a := &arrangement{notes: n, parts: map[int]part{0: {prog, 110, 64}}}
	if len(channel(n, 1)) > 0 {
		a.parts[1] = part{33, 110, 64} // electric bass
	}
	return a, nil
}

// All of it. first: when the first note starts, in seconds; below 0: as in the file.
func readArrangement(path string, first float64) (a *arrangement, err error) {
	evs, tracks, err := readMidiEvents(path)
	if err != nil {
		return nil, err
	}
	named := make([]instrument, len(tracks))
	for i, t := range tracks {
		named[i] = instrumentNamed(t)
	}
	type sounding struct {
		at     int  // in notes
		lifted bool // the key is up, the pedal holds it
	}
	type state struct {
		prog, volume, expression, pan int
		pedal                         bool
	}
	var chans [16]state
	for i := range chans {
		chans[i] = state{volume: 100, expression: 127, pan: 64}
	}
	a = &arrangement{parts: map[int]part{}}
	var loud []int // each note's channel volume
	on := map[int]*sounding{}
	slots := map[[3]int]int{} // channel, instrument and, if it has a name, track -> the synth's channel
	now := 0.0
	stop := func(key int) {
		if s := on[key]; s != nil {
			n := &a.notes[s.at]
			n.Dur = max(0.02, now-n.Start)
			delete(on, key)
		}
	}
	for _, e := range evs {
		now = e.sec
		ch := e.status & 15
		c := &chans[ch]
		key := e.track<<11 | ch<<7 | e.d1
		switch e.status & 0xF0 {
		case 0x90:
			if e.d2 == 0 {
				break // a note-off, below
			}
			stop(key)
			prog, pitch, own := c.prog, e.d1, 0
			if in := named[e.track]; in.drum != nil {
				ch, pitch = drumChannel, in.drum(pitch)
			} else if in.known && ch != drumChannel {
				if own = e.track + 1; prog/8 != in.prog/8 {
					prog = in.prog
				}
			}
			if ch == drumChannel {
				prog, own = 0, 0 // one kit
			}
			slot, ok := slots[[3]int{ch, prog, own}]
			if !ok {
				slot = a.freeChannel(ch)
				slots[[3]int{ch, prog, own}] = slot
				if _, there := a.parts[slot]; !there {
					a.parts[slot] = part{prog, 0, c.pan}
					a.names[slot] = tracks[e.track]
				}
			}
			n := note{Start: now, Dur: 0.1, Pitch: pitch, Vel: max(1, e.d2*c.expression/127), Ch: slot}
			a.notes = append(a.notes, n)
			loud = append(loud, c.volume)
			if ch != drumChannel { // a drum rings by itself
				on[key] = &sounding{at: len(a.notes) - 1}
			}
			continue
		case 0xC0:
			c.prog = e.d1
			continue
		case 0xB0:
			switch e.d1 {
			case 7:
				c.volume = e.d2
			case 10:
				c.pan = e.d2
			case 11:
				c.expression = e.d2
			case 64:
				if c.pedal = e.d2 >= 64; !c.pedal {
					for k, s := range on {
						if k>>7&15 == ch && s.lifted {
							stop(k)
						}
					}
				}
			}
			continue
		case 0x80:
		default:
			continue
		}
		if s := on[key]; s != nil { // note-off
			if c.pedal {
				s.lifted = true
			} else {
				stop(key)
			}
		}
	}
	for k := range on {
		stop(k)
	}
	if len(a.notes) == 0 {
		return nil, errors.New("no notes in it")
	}
	// a part's volume is its loudest; changes during the song go into the notes
	for i, n := range a.notes {
		p := a.parts[n.Ch]
		p.volume = max(p.volume, loud[i])
		a.parts[n.Ch] = p
	}
	for i := range a.notes {
		n := &a.notes[i]
		n.Vel = max(1, n.Vel*loud[i]/max(1, a.parts[n.Ch].volume))
	}
	a.tidy()
	if first >= 0 {
		by := first - a.notes[0].Start
		for i := range a.notes {
			a.notes[i].Start += by
		}
	}
	return a, nil
}

// The synth's channel for a new sound: its own number if that is free, else another; when all
// are taken it shares its own.
func (a *arrangement) freeChannel(ch int) int {
	if _, taken := a.parts[ch]; !taken || ch == drumChannel {
		return ch
	}
	for i := 0; i < 16; i++ {
		if _, taken := a.parts[i]; !taken && i != drumChannel {
			return i
		}
	}
	return ch
}

// In the order they are sent: by time (in 10 ms), channel and pitch. Of the same note twice at
// once (two tracks that double each other on one channel) one stays.
func (a *arrangement) tidy() {
	n := a.notes
	sort.SliceStable(n, func(i, j int) bool {
		if x, y := ticks(n[i].Start), ticks(n[j].Start); x != y {
			return x < y
		}
		if n[i].Ch != n[j].Ch {
			return n[i].Ch < n[j].Ch
		}
		return n[i].Pitch < n[j].Pitch
	})
	out := n[:0]
	for _, q := range n {
		if k := len(out) - 1; k >= 0 && out[k].Ch == q.Ch && out[k].Pitch == q.Pitch && ticks(out[k].Start) == ticks(q.Start) {
			out[k].Dur = math.Max(out[k].Dur, q.Dur)
			out[k].Vel = max(out[k].Vel, q.Vel)
		} else {
			out = append(out, q)
		}
	}
	a.notes = out
}

func (a *arrangement) length() (t float64) {
	for _, n := range a.notes {
		t = max(t, n.end())
	}
	return
}

// who leads and who plays the bass, for the 8-bit chip
func (a *arrangement) score() score {
	f := &midiFile{names: a.names, notes: filter(a.notes, func(n note) bool { return n.Ch != drumChannel })}
	for ch, p := range a.parts {
		f.progs[ch] = p.prog
	}
	of := f.partOf()
	f.joinParts()
	lead := tuneChannel(f)
	bass, shift := bassChannel(f, lead)
	s := score{parts: a.parts, shift: shift}
	for ch := range a.parts {
		switch {
		case ch == drumChannel:
		case of[ch] == lead:
			s.lead |= 1 << ch
		case of[ch] == bass:
			s.bass |= 1 << ch
		}
	}
	return s
}

// The line that says how a video's music is played: for the chip (0) or the General MIDI synth
// (1), the lead's channels and the bass's (3 each, a bit for each channel), the bass's shift in
// halftones + 48 (2), the parts (see packParts).
func (s score) line() string {
	return seal("I" + num(bit(s.gm), 1) + num(int(s.lead), 3) + num(int(s.bass), 3) + num(s.shift+48, 2) + packParts(s.parts))
}

func readScore(body string) score {
	parts, _ := unpackParts(body[10:])
	return score{parts, channels(val(body, 2, 3)), channels(val(body, 5, 3)), val(body, 8, 2) - 48, val(body, 1, 1) == 1}
}

// Some files (ensemble arrangements for game characters, mostly) name every track by its
// instrument and leave any numbers in the instrument changes; on the drum channel they write each
// drum as if it had pitches. There the name is right.
type instrument struct {
	known bool
	prog  int                 // General MIDI
	drum  func(pitch int) int // or the drum it is, for a written pitch
}

func oneDrum(n int) func(int) int { return func(int) int { return n } }

var instruments = func() map[string]instrument {
	m := map[string]instrument{
		"bassdrum":  {drum: oneDrum(36)},
		"snaredrum": {drum: oneDrum(38)},
		"snare":     {drum: oneDrum(38)},
		"cymbal":    {drum: oneDrum(49)},
		"hihat":     {drum: oneDrum(42)},
		"bongo": {drum: func(pitch int) int { // high or low
			if pitch >= 66 {
				return 60
			}
			return 61
		}},
	}
	for name, prog := range map[string]int{"piano": 0, "grandpiano": 0, "harp": 46, "lute": 24, "fiddle": 45, "flute": 73, "oboe": 68,
		"clarinet": 71, "fife": 72, "panpipes": 75, "timpani": 47, "trumpet": 56, "trombone": 57, "tuba": 58, "horn": 60, "saxophone": 65,
		"violin": 40, "viola": 41, "cello": 42, "doublebass": 43, "electricguitar": 29, "electricguitaroverdriven": 29,
		"electricguitarclean": 27, "electricguitarmuted": 28, "electricguitarpowerchords": 30, "electricguitarspecial": 31} {
		m[name] = instrument{known: true, prog: prog}
	}
	return m
}()

// the instrument a track is named for, if its whole name is one
func instrumentNamed(track string) instrument {
	n := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(track)), "program:")
	n = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r
		}
		return -1 // spaces, numbers
	}, n)
	return instruments[n]
}
