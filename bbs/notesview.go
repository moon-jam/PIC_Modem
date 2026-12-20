package main

// The notes under the video and the music player: they fall onto a piano keyboard, a column for each key and a
// colour for each part, and the keys light up while they sound, with the notes' names under
// them. The notes are there anyway, a
// little ahead of their time, so this takes nothing from the line.

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	rollStep  = 0.09 // seconds a half row of falling notes stands for
	rollLeast = 4    // rows; with fewer it says nothing
	rollMost  = 12
	nameStays = 0.35 // seconds a name stays after its note, or the short ones can't be read
)

// colours from the 256: lead, bass, then the others in turn
const leadColour, bassColour = 226, 39

var partColours = []int{208, 120, 213, 51, 141, 203, 155, 180, 111, 223}

// what it needs to know about the music, and the names it shows
type notesView struct {
	score  score
	labels map[int]noteLabel // under the keyboard, by key
}

// the piano that fits: a whole one, or the middle of one; 0 keys if none does
func pianoFor(cols int) (keys, lowest int) {
	switch {
	case cols >= 88:
		return 88, 21
	case cols >= 61:
		return 61, 36
	case cols >= 49:
		return 49, 36
	}
	return 0, 0
}

// where things go on the terminal
type layout struct {
	tw, th   int
	pw, ph   int // the picture, in half rows and columns
	roll     int // rows of falling notes, 0: no notes shown
	rollTop  int // the row (from 0) of the first
	keys, lo int // how many keys, and the lowest
}

func (s *screen) place(tw, th int) layout {
	cols, rows := max(20, tw-1), max(10, th-2)
	scale := max(1, min(cols/s.w, rows*2/s.h))
	l := layout{tw: tw, th: th, pw: s.w * scale, ph: s.h * scale}
	if s.hideNotes || s.notes == 0 || rows < 16 || cols < 49 {
		return l
	}
	if rows-(l.ph+1)/2 < rollLeast+3 {
		// not enough room left: the picture gives way, in whole steps if that is no great loss
		ph := min(2*(rows-8), cols*s.h/s.w)
		if whole := ph / s.h * s.h; whole*100 >= ph*85 {
			ph = whole
		}
		l.pw, l.ph = ph*s.w/s.h, ph
	}
	l.rollTop = (l.ph+1)/2 + 1               // a row between them
	l.roll = min(rollMost, rows-l.rollTop-2) // the keyboard and the names take a row each
	l.keys, l.lo = pianoFor(cols)
	return l
}

// the picture stretched to the layout, two half rows to a character
func (s *screen) pictureText(l layout, pic []bool) string {
	var sb strings.Builder
	at := func(x, y int) bool { return y < l.ph && pic[y*s.h/l.ph*s.w+x*s.w/l.pw] }
	for r := 0; r < (l.ph+1)/2; r++ {
		fmt.Fprintf(&sb, "\x1b[%d;1H", r+1)
		for x := range l.pw {
			switch top, bottom := at(x, 2*r), at(x, 2*r+1); {
			case top && bottom:
				sb.WriteString("█")
			case top:
				sb.WriteString("▀")
			case bottom:
				sb.WriteString("▄")
			default:
				sb.WriteByte(' ')
			}
		}
	}
	return sb.String()
}

func (v *notesView) colourOf(ch int) int {
	switch {
	case v.score.lead.has(ch):
		return leadColour
	case v.score.bass.has(ch):
		return bassColour
	}
	var others []int
	for c := range v.score.parts {
		if c != drumChannel && !v.score.lead.has(c) && !v.score.bass.has(c) {
			others = append(others, c)
		}
	}
	slices.Sort(others)
	return partColours[max(0, slices.Index(others, ch))%len(partColours)]
}

var blackKey = [12]bool{1: true, 3: true, 6: true, 8: true, 10: true}

// a note's pitch as it is heard: the chip plays some basses lower than they are written
func (v *notesView) heard(n note) int {
	if v.score.bass.has(n.Ch) && !v.score.gm {
		return n.Pitch + v.score.shift
	}
	return n.Pitch
}

func noteName(pitch int) string {
	return [12]string{"C", "Db", "D", "Eb", "E", "F", "Gb", "G", "Ab", "A", "Bb", "B"}[pitch%12] + strconv.Itoa(pitch/12-1)
}

// a name under the keyboard
type noteLabel struct {
	ch    int
	pitch int
	until float64
}

// the names of what sounds, each under its key; the lead's and the bass's come first where there
// is no room for all. Marks for the octaves in between.
func (v *notesView) namesText(l layout, pos float64, sounding []note, key func(note) int) string {
	for _, n := range sounding {
		if n.Ch != drumChannel {
			if v.labels == nil {
				v.labels = map[int]noteLabel{}
			}
			k := key(n)
			if old, ok := v.labels[k]; !ok || old.until < pos+nameStays || v.score.lead.has(n.Ch) {
				v.labels[k] = noteLabel{n.Ch, v.heard(n), pos + nameStays}
			}
		}
	}
	type text struct {
		at     int
		s      string
		colour int
	}
	var put []text
	free := make([]bool, l.keys+2) // with a space between two names
	for i := range free {
		free[i] = true
	}
	place := func(k int, name string, colour int) {
		at := max(0, min(l.keys-len(name), k-len(name)/2))
		for i := at; i <= at+len(name); i++ {
			if !free[i] {
				return
			}
		}
		for i := max(0, at-1); i <= at+len(name); i++ {
			free[i] = false
		}
		put = append(put, text{at, name, colour})
	}
	for rank := range 3 { // lead, bass, the others
		for k := range l.keys {
			b, ok := v.labels[k]
			if ok && b.until < pos || b.until > pos+nameStays+1 {
				delete(v.labels, k)
				continue
			}
			r := 2
			if v.score.lead.has(b.ch) {
				r = 0
			} else if v.score.bass.has(b.ch) {
				r = 1
			}
			if ok && r == rank {
				place(k, noteName(b.pitch), v.colourOf(b.ch))
			}
		}
	}
	for p := l.lo; p < l.lo+l.keys; p++ {
		if p%12 == 0 {
			place(p-l.lo, noteName(p), 240)
		}
	}
	slices.SortFunc(put, func(a, b text) int { return a.at - b.at })
	var sb strings.Builder
	fmt.Fprintf(&sb, "\x1b[%d;1H\x1b[0m", l.rollTop+l.roll+2)
	x := 0
	for _, t := range put {
		fmt.Fprintf(&sb, "%s\x1b[38;5;%dm%s", strings.Repeat(" ", t.at-x), t.colour, t.s)
		x = t.at + len(t.s)
	}
	return sb.String() + "\x1b[0m" + strings.Repeat(" ", l.keys-x)
}

// the falling notes, the keyboard and the names, at time pos
func (v *notesView) rollText(l layout, pos float64, sounding, coming []note) string {
	key := func(n note) int {
		p := v.heard(n)
		for p < l.lo {
			p += 12
		}
		for p >= l.lo+l.keys {
			p -= 12
		}
		return p - l.lo
	}
	high := 2 * l.roll
	air := make([]int, high*l.keys) // colours, from the keyboard up
	keys := make([]int, l.keys)
	paint := func(notes []note, lead bool) {
		for _, n := range notes {
			if n.Ch == drumChannel || v.score.lead.has(n.Ch) != lead {
				continue
			}
			k, c := key(n), v.colourOf(n.Ch)
			from := max(0, int((n.Start-pos)/rollStep))
			to := int(math.Ceil((n.end()-pos)/rollStep - 0.5)) // a gap between notes on the same key
			for y := from; y < min(high, max(to, from+1)); y++ {
				air[y*l.keys+k] = c
			}
			if n.Start <= pos {
				keys[k] = c
			}
		}
	}
	for _, lead := range []bool{false, true} { // the lead on top
		paint(coming, lead)
		paint(sounding, lead)
	}

	var sb strings.Builder
	fg, bg := -1, -1
	colour := func(f, b int) { // -1: the terminal's own
		if f == fg && b == bg {
			return
		}
		sb.WriteString("\x1b[0")
		if f >= 0 {
			fmt.Fprintf(&sb, ";38;5;%d", f)
		}
		if b >= 0 {
			fmt.Fprintf(&sb, ";48;5;%d", b)
		}
		sb.WriteByte('m')
		fg, bg = f, b
	}
	for r := range l.roll {
		colour(-1, -1)
		fmt.Fprintf(&sb, "\x1b[%d;1H", l.rollTop+r+1)
		for k := range l.keys {
			top, bottom := air[(high-1-2*r)*l.keys+k], air[(high-2-2*r)*l.keys+k]
			switch {
			case top == 0 && bottom == 0:
				colour(-1, -1)
				sb.WriteByte(' ')
			case top == bottom:
				colour(top, -1)
				sb.WriteString("█")
			case bottom == 0:
				colour(top, -1)
				sb.WriteString("▀")
			case top == 0:
				colour(bottom, -1)
				sb.WriteString("▄")
			default:
				colour(top, bottom)
				sb.WriteString("▀")
			}
		}
	}
	// the keyboard: black keys take the upper half
	colour(-1, -1)
	fmt.Fprintf(&sb, "\x1b[%d;1H", l.rollTop+l.roll+1)
	for k, c := range keys {
		switch black := blackKey[(l.lo+k)%12]; {
		case black && c != 0:
			colour(c, 255)
		case black:
			colour(234, 255)
		case c != 0:
			colour(c, c)
		default:
			colour(255, 255)
		}
		sb.WriteString("▀")
	}
	return sb.String() + v.namesText(l, pos, sounding, key)
}

// which drums sound, as lights
func drumLights(sounding []note) string {
	names := []string{"kick", "snare", "hat", "tom", "cymbal", "other"}
	on := make([]bool, len(names))
	for _, n := range sounding {
		if n.Ch != drumChannel {
			continue
		}
		switch n.Pitch {
		case 35, 36:
			on[0] = true
		case 37, 38, 39, 40:
			on[1] = true
		case 42, 44, 46:
			on[2] = true
		case 41, 43, 45, 47, 48, 50:
			on[3] = true
		case 49, 51, 52, 53, 55, 57, 59:
			on[4] = true
		default:
			on[5] = true
		}
	}
	out := ""
	for i, n := range names {
		if on[i] {
			out += " \x1b[7m " + n + " \x1b[0m"
		} else {
			out += " \x1b[2m " + n + " \x1b[0m"
		}
	}
	return out
}

// call often: the picture when it changes, the notes 20 times a second
func (s *screen) draw() {
	if s.player == nil {
		return
	}
	pos := s.player.position()
	for s.at+1 < len(s.shown) && s.shown[s.at+1].at <= pos {
		s.at++
	}
	if !s.draws {
		return
	}
	if pos < 0 {
		s.status(fmt.Sprintf("buffering: starts in %.0f s  (%d frames, %d notes in)   ", -pos, len(s.shown), s.notes))
		return
	}
	tw, th := terminalSize()
	l := s.place(tw, th)
	var sb strings.Builder
	if l != s.placed {
		s.placed, s.drawn = l, -1
		sb.WriteString("\x1b[2J")
	}
	fresh := s.at >= 0 && s.at != s.drawn
	if fresh {
		s.drawn = s.at
		sb.WriteString(s.pictureText(l, s.shown[s.at].pic))
	}
	if !fresh && time.Since(s.rolled) < 50*time.Millisecond {
		return
	}
	s.rolled = time.Now()
	hint := "q stops"
	lights := ""
	if s.notes > 0 {
		hint += "  v notes"
	}
	if l.roll > 0 {
		sounding, coming := s.player.around(float64(2*l.roll) * rollStep)
		sb.WriteString(s.view.rollText(l, pos, sounding, coming))
		if tw >= 95 { // beside the longest text
			lights = drumLights(sounding)
		}
	}
	what := fmt.Sprintf("%dx%d", s.w, s.h)
	if s.waiting {
		what = "waiting for the line"
	}
	fmt.Print(sb.String())
	s.status(fmt.Sprintf("%6.1f s  %-20s  %s ", pos, what, hint) + lights)
}

func (s *screen) status(text string) {
	if _, h := terminalSize(); text != s.statusText || h != s.statusAt {
		s.statusText, s.statusAt = text, h
		fmt.Printf("\x1b[%d;1H\x1b[0m\x1b[2K%s", max(10, h-1), text)
	}
}

// a key while the video plays; false if it means nothing here
func (s *screen) key(k rune) bool {
	if k == 'v' {
		s.hideNotes = !s.hideNotes
		return true
	}
	return false
}
