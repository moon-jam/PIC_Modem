package main

// What gets sent for one clip at one picture size: all lines in time order.

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

const (
	keyEvery  = 30 // seconds between key frames
	lineBytes = 60 // code per video line: about 80 symbols, under 3 s on the line
)

type size struct {
	w, h int
	fps  float64
}

func (s size) String() string { return fmt.Sprintf("%dx%d", s.w, s.h) }

// the picture sizes, biggest first, all at the given frame rate
func sizes(fps float64) []size {
	var r []size
	for _, d := range [][2]int{{64, 48}, {56, 42}, {48, 36}, {40, 30}, {32, 24}, {28, 21}, {24, 18}, {20, 15}, {16, 12}} {
		r = append(r, size{d[0], d[1], fps})
	}
	return r
}

type timedLine struct {
	at   float64 // when it is needed
	text string
}

type plan struct {
	size
	header            string
	parts             string // the line with the instruments, or "" for a tune and bass
	lines             []timedLine
	frames, notes     int
	noteChars, vLines int
	pictures          [][]bool // what was sent, frame by frame
	chars             int
	preroll           float64
}

// Notes as lines for the client: up to 32 notes or 4 s a line, the models starting over every
// 8 lines. The video's notes are ~M lines, the music section's ~N lines.
type noteLine struct {
	start, last float64 // when its first and last note start
	count       int
	text        string
}

func noteLines(notes []note, typ string) []noteLine {
	var r []noteLine
	var m noteModel
	s := filter(notes, func(n note) bool { return n.Start >= 0 })
	sortByStart(s)
	for i := 0; i < len(s); {
		n := 1
		for n < 32 && i+n < len(s) && s[i+n].Start-s[i].Start < 4 {
			n++
		}
		t0 := ticks(s[i].Start)
		key := len(r)%8 == 0
		body := typ + num(len(r), 1) + num(keyFlag(key)|(n-1), 1) + num(t0, 4) + m.encode(s[i:i+n], t0, key)
		r = append(r, noteLine{s[i].Start, s[i+n-1].Start, n, seal(body)})
		i += n
	}
	return r
}

func keyFlag(key bool) int {
	if key {
		return 32
	}
	return 0
}

// The given size, or the biggest whose full buffer fits maxWait (the client buffers in the
// background from the moment it connects, so the wait after choosing the video is shorter).
func choosePlan(c *clip, snd soundtrack, cps, maxWait float64, want string, fps float64) (*plan, error) {
	var p *plan
	var names []string
	for _, s := range sizes(fps) {
		names = append(names, s.String())
		if want != "" {
			if s.String() == want {
				p = snd.plan(c, s, cps)
			}
		} else if p = snd.plan(c, s, cps); p.preroll <= maxWait {
			break
		}
	}
	if p == nil {
		return nil, fmt.Errorf("--size: one of %s", strings.Join(names, ", "))
	}
	logf("Video: %v at %v frames/s, %d frames; %d characters = %.0f s on the line; all of it buffered after %.0f s",
		p.size, p.fps, p.frames, p.chars, float64(p.chars)/cps, p.preroll)
	return p, nil
}

// with a tune and bass
func makePlan(c *clip, notes []note, prog int, s size, cps float64) *plan {
	return planWith(c, noteLines(notes, "M"), prog, "", s, cps)
}

// a video's music: all the parts of a MIDI file, or a tune and bass
type soundtrack struct {
	notes []note
	lines []noteLine
	prog  int
	score *score // nil: a tune and bass
}

func (snd soundtrack) plan(c *clip, s size, cps float64) *plan {
	parts := ""
	if snd.score != nil {
		parts = snd.score.line()
	}
	return planWith(c, snd.lines, snd.prog, parts, s, cps)
}

func allParts(a *arrangement, length float64) soundtrack {
	notes := filter(a.notes, func(n note) bool { return n.Start >= 0 && n.Start < length })
	sc := a.score()
	return soundtrack{notes: notes, lines: songLines(notes, "O"), score: &sc}
}

func justTune(notes []note, prog int) soundtrack {
	return soundtrack{notes: notes, lines: noteLines(notes, "M"), prog: prog}
}

func planWith(c *clip, music []noteLine, prog int, parts string, s size, cps float64) *plan {
	p := &plan{size: s, parts: parts}
	// video: frames go into a line until its code reaches lineBytes (or 32 frames, or the
	// next key frame), so no line holds up the menu for long while buffering in the background
	vm := newVideoModel(s.w, s.h)
	var last []bool
	seq := 0
	total := int(math.Ceil(c.length*s.fps - 1e-9))
	every := int(math.RoundToEven(keyEvery * s.fps))
	for k := 0; k < total; {
		key := k%every == 0
		e := newRangeEncoder()
		n := 0
		for {
			last = picture(c.at(float64(k+n)/s.fps), s.w, s.h, last)
			p.pictures = append(p.pictures, last)
			vm.encodeFrame(e, last, n == 0 && key)
			n++
			if n >= 32 || k+n >= total || (k+n)%every == 0 || e.size() >= lineBytes {
				break
			}
		}
		body := "W" + num(k, 3) + num(seq, 1) + num(keyFlag(key)|(n-1), 1) + e.finish()
		seq++
		p.lines = append(p.lines, timedLine{float64(k) / s.fps, seal(body)})
		p.frames += n
		k += n
	}
	for _, l := range music {
		p.lines = append(p.lines, timedLine{l.start, l.text})
		p.notes += l.count
	}
	// stable: frames before notes at a tie
	sort.SliceStable(p.lines, func(i, j int) bool { return p.lines[i].at < p.lines[j].at })

	// the shortest buffer after which every line is in before its time
	pre := 2.0
	p.chars = 60 + len(parts)
	for _, l := range p.lines {
		p.chars += len(l.text) + 1
		if l.text[1] != 'W' {
			p.noteChars += len(l.text) + 1
		} else {
			p.vLines++
		}
		pre = math.Max(pre, float64(p.chars)/cps-l.at+0.5)
	}
	p.preroll = math.Ceil(pre)
	title := cleanTitle(c.title)
	p.header = seal(fmt.Sprintf("B%d,%d,%d,%d,%d,%d,%s", s.w, s.h, int(s.fps*10), p.frames, prog,
		int(p.preroll*10), title[:min(len(title), 20)]))
	return p
}
