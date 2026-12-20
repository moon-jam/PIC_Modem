package main

// The screen of a full-screen program over a slow line: each ~U line says what is different
// from the screen the other side has by now. What changed and changed back in the meantime is
// never sent, so a busy program can't get ahead of the line.
//
// A line is made of: a part of the screen that scrolled; runs of new characters, and row ends
// to clear; the cursor. Everything goes through an adaptive arithmetic coder. Characters are
// predicted from the ones to the left and above by several models of different reach, mixed by
// how well each has done lately (as in the paq compressors), all in integers so that both sides
// agree to the last bit. The models start out having seen a bit of typical text.

import "unicode/utf8"

// ---------------------------------------------------------------- mixing

// probabilities are of a 1, in 12 bits; stretch(p) = ln(p / (1 - p)) in 1/256
func squash(d int) int {
	if d > 2047 {
		return 4095
	}
	if d < -2047 {
		return 1
	}
	t := [33]int{1, 2, 3, 6, 10, 16, 27, 45, 73, 120, 194, 310, 488, 747, 1101, 1546, 2047, 2549, 2994, 3348, 3607, 3785, 3901, 3975,
		4022, 4050, 4068, 4079, 4085, 4089, 4092, 4093, 4094}
	w := d & 127
	i := d>>7 + 16
	return (t[i]*(128-w) + t[i+1]*w + 64) >> 7
}

var stretchOf = func() (t [4096]int) {
	p := 0
	for d := -2047; d <= 2047; d++ {
		for v := squash(d); p <= v; p++ {
			t[p] = d
		}
	}
	for ; p < 4096; p++ {
		t[p] = 2047
	}
	return
}()

// a probability that learns fast at first
type counter struct {
	p uint16 // of a 1, 16 bits
	n uint8
}

const mostInputs = 6

type mixer struct {
	table   []counter
	weights [][mostInputs]int32
	at      [mostInputs]*counter
	st      [mostInputs]int
}

func newMixer() *mixer {
	m := &mixer{table: make([]counter, 1<<18), weights: make([][mostInputs]int32, 512)}
	for i := range m.table {
		m.table[i].p = 1 << 15
	}
	for i := range m.weights {
		for k := range m.weights[i] {
			m.weights[i][k] = 1 << 14
		}
	}
	return m
}

// one bit, predicted from each of the contexts; set chooses the weights
func (m *mixer) bit(c bitCoder, v int, set int, contexts ...uint32) int {
	w := &m.weights[set]
	sum := 0
	for i, h := range contexts {
		h *= 0x9E3779B1
		m.at[i] = &m.table[h>>14]
		m.st[i] = stretchOf[m.at[i].p>>4]
		sum += int(w[i]) * m.st[i]
	}
	p := max(1, min(4095, squash(sum>>16)))
	zero := uint16(4096 - p)
	v = c.put(&zero, v)

	err := (v<<12 - p) * 10
	for i := range contexts {
		w[i] += int32((m.st[i]*err + 1<<13) >> 14)
		a := m.at[i]
		target := v * 65535
		a.p = uint16(int(a.p) + (target-int(a.p))*2/(2*int(a.n)+3))
		if a.n < 24 {
			a.n++
		}
	}
	return v
}

// ---------------------------------------------------------------- the screen on both sides

type screenSync struct {
	*grid        // what the other side has
	m            *mixer
	recentStyles [8]style
}

func newScreenSync(w, h int) *screenSync {
	s := &screenSync{grid: newGrid(w, h), m: newMixer()}
	// a screen of typical text, coded to nobody
	lesson := newGrid(120, len(screenLesson))
	for y, l := range screenLesson {
		x := 0
		for _, r := range l[:min(len(l), lesson.w)] {
			lesson.row(y)[x].ch = r
			x++
		}
	}
	s.grid = newGrid(lesson.w, lesson.h)
	s.update(nobody{}, lesson, func() bool { return false })
	s.grid = newGrid(w, h)
	s.recentStyles = [8]style{}
	return s
}

var screenLesson = []string{
	"The quick brown fox jumps over the lazy dog, and then this one is for you: what would you like to do with it?",
	"  GNU nano 8.1                       New Buffer                                  Modified",
	"^G Help      ^O Write Out ^W Where Is  ^K Cut       ^T Execute   ^C Location  M-U Undo",
	"^X Exit      ^R Read File ^\\ Replace   ^U Paste     ^J Justify   ^/ Go To Line M-E Redo",
	"import (\"fmt\" \"os\") func main() { for i := 0; i < 10; i++ { if err != nil { return err } } }",
	"C:\\Users\\name> cd Documents   drwxr-xr-x  1 user group   4096 Dec 16 19:36 src/  README.md",
	"#include <stdio.h>  int main(void) { printf(\"hello world\\n\"); return 0; }  // comment here",
	"The file was not found. Please check the name and try again. Press Enter to continue, Esc to cancel.",
	"Claude Code   Welcome back!   Tips for getting started   Recent activity   ? for shortcuts",
	"- Updated the function that reads the line and returns the next number; all tests pass now.",
	"1. Yes   2. No, and tell Claude what to do differently   Do you want to make this edit to main.go?",
	"total 24   12:34:56 up 3 days,  load average: 0.12, 0.10, 0.09   PID USER  PR NI  VIRT  RES  SHR S  %CPU",
}

type nobody struct{}

func (nobody) put(_ *uint16, bit int) int { return bit }

// kinds of things in a line, for their contexts and weights
const (
	kindScroll = iota
	kindMore
	kindRow
	kindColumn
	kindClear
	kindCellMore
	kindStyle
	kindStyleNew
	kindCursor
	kindChar = 64
)

func (s *screenSync) flag(c bitCoder, kind, context int, v bool) bool {
	h := uint32(kind)<<24 | uint32(context)&0xFFFF
	return s.m.bit(c, bit(v), kind, h, uint32(kind)<<24|1<<23) == 1
}

// a number of n bits, high ones first
func (s *screenSync) num(c bitCoder, kind, context, n, v int) int {
	node := 1
	for b := n - 1; b >= 0; b-- {
		h := uint32(kind)<<24 | uint32(node)
		node = node<<1 | s.m.bit(c, v>>b&1, kind+32, h|1<<23, h^uint32(context)*0x10001<<10)
	}
	return node - 1<<n
}

// Coding, want is the screen to bring the other side closer to; it stops when full says so.
// Decoding, want is nil. Either way s is then what the other side has.
func (s *screenSync) update(c bitCoder, want *grid, full func() bool) {
	top, bottom, n := 0, 0, 0
	if want != nil {
		top, bottom, n = s.findScroll(want)
	}
	if s.flag(c, kindScroll, 0, n != 0) {
		down := s.flag(c, kindScroll, 1, n < 0)
		top = min(s.num(c, kindScroll, 1, 6, top), s.h-1)
		bottom = min(s.num(c, kindScroll, 2, 6, bottom), s.h-1)
		n = s.num(c, kindScroll, 3, 6, max(n, -n))
		if down {
			n = -n
		}
		if top < bottom {
			s.scroll(top, bottom, n, blankCell)
		}
	}
	lastRow := 0
	if want != nil {
		lastRow = want.y
	}
	row := 0
	for {
		var r change
		more := false
		if want != nil {
			if r, more = s.nextRun(want, lastRow); full() {
				more = false
			}
		}
		if !s.flag(c, kindMore, 0, more) {
			break
		}
		// most runs are on the row after the last one, or the same
		next := min(row+1, s.h-1)
		switch {
		case s.flag(c, kindRow, 0, r.y == next):
			row = next
		case s.flag(c, kindRow, 1, r.y == row):
		default:
			row = min(s.num(c, kindRow, 2, 6, r.y), s.h-1)
		}
		lastRow = row
		x := min(s.num(c, kindColumn, 0, 7, r.from), s.w-1)
		if s.flag(c, kindClear, 0, r.clear) {
			for i := x; i < s.w; i++ {
				s.row(row)[i] = blankCell
			}
			continue
		}
		last := style(0) // the styles of a run start from the plain one
		for ; ; x++ {
			var v cell
			if want != nil {
				v = want.row(row)[x]
			}
			v = s.cell(c, row, x, v, last)
			last = v.st
			s.row(row)[x] = v
			if x == s.w-1 {
				break
			}
			ctx := bit(v.ch == ' ')<<2 | bit(x > 0 && s.row(row)[max(0, x-1)].ch == ' ')<<1 | bit(s.row(row)[x+1] == blankCell)
			if !s.flag(c, kindCellMore, ctx, x+1 < r.to) {
				break
			}
		}
	}
	cx, cy, on := 0, 0, false
	if want != nil {
		cx, cy, on = want.x, want.y, want.cursor
	}
	if s.flag(c, kindCursor, 0, cx != s.x || cy != s.y || on != s.cursor) {
		s.cursor = s.flag(c, kindCursor, 1, on)
		if !s.flag(c, kindCursor, 2, cy == s.y) {
			s.y = min(s.num(c, kindCursor, 3, 6, cy), s.h-1)
		}
		s.x = min(s.num(c, kindCursor, 4, 7, cx), s.w-1)
	}
}

// is the other side's screen the wanted one?
func (s *screenSync) same(want *grid) bool {
	if s.x != want.x || s.y != want.y || s.cursor != want.cursor {
		return false
	}
	for i, c := range want.cells {
		if s.cells[i] != c {
			return false
		}
	}
	return true
}

// cells from..to-1 of row y are new; or all from from on are blank
type change struct {
	y, from, to int
	clear       bool
}

// the next difference: first on the cursor's row, then around the screen from there
func (s *screenSync) nextRun(want *grid, start int) (change, bool) {
	for i := range s.h {
		y := (start + i) % s.h
		have, w := s.row(y), want.row(y)
		from := 0
		for from < s.w && have[from] == w[from] {
			from++
		}
		if from == s.w {
			continue
		}
		// a new half of a wide character takes the other along
		if from > 0 && w[from].ch == 0 {
			from--
		}
		end := s.w // where the row's text ends
		for end > 0 && w[end-1] == blankCell {
			end--
		}
		if from >= end {
			return change{y, from, s.w, true}, true
		}
		to, same := from+1, 0
		for x := from + 1; x < s.w && same < 5; x++ {
			if have[x] != w[x] {
				to, same = x+1, 0
			} else {
				same++
			}
		}
		if blanks := to - end; blanks > 4 { // clearing is cheaper, in a run of its own
			to = end
		}
		if to < s.w && w[to].ch == 0 {
			to++
		}
		return change{y, from, to, false}, true
	}
	return change{}, false
}

// whether a part of the screen moved up or down: the move that puts the most rows in place
func (s *screenSync) findScroll(want *grid) (top, bottom, n int) {
	rowHash := func(cells []cell) (h uint64, filled bool) {
		h = 14695981039346656037
		for _, c := range cells {
			h = (h ^ uint64(c.ch)<<16 ^ uint64(c.st)) * 1099511628211
			filled = filled || c != blankCell
		}
		return
	}
	have, wanted := make([]uint64, s.h), make([]uint64, s.h)
	filled := make([]bool, s.h)
	for y := range s.h {
		have[y], _ = rowHash(s.row(y))
		wanted[y], filled[y] = rowHash(want.row(y))
	}
	best := 2 // a move has to save more than this many rows
	for d := -(s.h - 1); d < s.h; d++ {
		if d == 0 {
			continue
		}
		gain, first, last := 0, -1, -1
		for y := range s.h {
			if from := y + d; from >= 0 && from < s.h && wanted[y] == have[from] && filled[y] && wanted[y] != have[y] {
				gain++
				if first < 0 {
					first = y
				}
				last = y
			}
		}
		if gain == 0 {
			continue
		}
		a, b := first, last // with the rows they come from
		if d > 0 {
			b = min(s.h-1, last+d)
		} else {
			a = max(0, first+d)
		}
		for y := a; y <= b; y++ { // rows that were right already and would move away
			if wanted[y] == have[y] && filled[y] {
				gain--
			}
		}
		if gain > best {
			best, top, bottom, n = gain, a, b, d
		}
	}
	return
}

func (s *screenSync) cell(c bitCoder, y, x int, v cell, last style) cell {
	row := s.row(y)
	left := func(i int) uint32 {
		if x-i < 0 {
			return 1
		}
		return uint32(row[x-i].ch)
	}
	above := uint32(1)
	if y > 0 {
		above = uint32(s.row(y - 1)[x].ch)
	}
	old := uint32(row[x].ch)

	// the style: as the cell before, or one of the last few, or spelled out
	if s.flag(c, kindStyle, int(last)&0x3FF, v.st == last) {
		v.st = last
	} else {
		at := len(s.recentStyles) - 1
		for i, r := range s.recentStyles[:at] {
			if r == v.st {
				at = i
				break
			}
		}
		if at = s.num(c, kindStyle, 0, 3, at); at < len(s.recentStyles)-1 {
			v.st = s.recentStyles[at]
		} else {
			v.st = style(s.num(c, kindStyleNew, 0, styleBits, int(v.st)))
		}
		copy(s.recentStyles[1:at+1], s.recentStyles[:at])
		s.recentStyles[0] = v.st
	}

	// the character as UTF-8 bytes
	l1, l2, l3 := left(1), left(2), left(3)
	h1 := l1 * 0x2F0B4C47
	h2 := (h1 + l2) * 0x3C6EF372
	h3 := (h2 + l3) * 0x1B873593
	word := uint32(0)
	for i := 1; i < 12 && left(i) > ' ' && left(i) < 127; i++ {
		word = (word + left(i)) * 0x2C1B3C6D
	}
	var b [4]byte
	n := utf8.EncodeRune(b[:], v.ch)
	seen := uint32(0)
	for i := 0; i < n; i++ {
		node := uint32(1)
		for k := 7; k >= 0; k-- {
			at := node | seen<<8
			node = node<<1 | uint32(s.m.bit(c, int(b[i]>>k&1), kindChar+int(node), at|1<<31, at*31+h1, at*37+h2+1, at*41+h3+2, at*43+above*0x9E35+3,
				at*47+word+old*0x77+4))
		}
		b[i] = byte(node)
		seen = seen*0x1F + node
		if i == 0 { // decoding, the first byte tells the length
			switch {
			case b[0] < 0xC0:
				n = 1
			case b[0] < 0xE0:
				n = 2
			case b[0] < 0xF0:
				n = 3
			default:
				n = 4
			}
		}
	}
	v.ch, _ = utf8.DecodeRune(b[:n])
	return v
}
