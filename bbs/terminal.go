package main

// A terminal in memory: it reads what a full-screen program writes (xterm's control sequences)
// and keeps the screen that a person would see. The server runs one for each such program, and
// sends the caller what changes on it.

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Colours and attributes of a character: foreground and background in 5 bits each (0: the
// terminal's own, 1..16: the sixteen colours), then one bit each.
type style uint16

const (
	styleBold style = 1 << (10 + iota)
	styleDim
	styleUnderline
	styleReverse
	styleBits = 14
)

func (s style) fg() int { return int(s & 31) }
func (s style) bg() int { return int(s >> 5 & 31) }

func (s style) with(fg, bg int) style { return s&^1023 | style(fg) | style(bg)<<5 }

// the sequence that sets it
func (s style) ansi() string {
	out := "\x1b[0"
	for i, n := range []int{1, 2, 4, 7} {
		if s&(styleBold<<i) != 0 {
			out += ";" + strconv.Itoa(n)
		}
	}
	colour := func(c, low, high int) {
		switch {
		case c > 8:
			out += ";" + strconv.Itoa(high+c-9)
		case c > 0:
			out += ";" + strconv.Itoa(low+c-1)
		}
	}
	colour(s.fg(), 30, 90)
	colour(s.bg(), 40, 100)
	return out + "m"
}

// A character and its style. The second half of a wide character has ch 0.
type cell struct {
	ch rune
	st style
}

var blankCell = cell{ch: ' '}

type grid struct {
	w, h   int
	cells  []cell
	x, y   int // the cursor
	cursor bool
}

func newGrid(w, h int) *grid {
	g := &grid{w: w, h: h, cells: make([]cell, w*h), cursor: true}
	for i := range g.cells {
		g.cells[i] = blankCell
	}
	return g
}

func (g *grid) row(y int) []cell { return g.cells[y*g.w : (y+1)*g.w] }

// rows top..bottom move up by n (down if n < 0); what comes in is blank
func (g *grid) scroll(top, bottom, n int, fill cell) {
	for i := range bottom - top + 1 {
		y := top + i
		if n < 0 {
			y = bottom - i
		}
		if from := y + n; from >= top && from <= bottom {
			copy(g.row(y), g.row(from))
		} else {
			for x := range g.row(y) {
				g.row(y)[x] = fill
			}
		}
	}
}

func (g *grid) clone() *grid {
	c := *g
	c.cells = append([]cell(nil), g.cells...)
	return &c
}

func (g *grid) text(y int) string {
	var sb strings.Builder
	for _, c := range g.row(y) {
		if c.ch != 0 {
			sb.WriteRune(c.ch)
		}
	}
	return strings.TrimRight(sb.String(), " ")
}

type savedCursor struct {
	x, y int
	st   style
}

type terminal struct {
	*grid
	main        *grid // what is under the alternate screen, while that is up
	st          style
	top, bottom int  // the part that scrolls
	wrap        bool // the last column is full: the next character goes to the next line
	saved       savedCursor
	lines       bool           // the line-drawing character set is on
	appKeys     bool           // arrows as ESC O A instead of ESC [ A
	reply       func(s string) // answers to the program's questions
	buf         []byte         // a sequence or character that is not complete yet
}

func newTerminal(w, h int, reply func(string)) *terminal {
	return &terminal{grid: newGrid(w, h), bottom: h - 1, reply: reply}
}

func (t *terminal) write(b []byte) {
	b = append(t.buf, b...)
	for len(b) > 0 {
		n := t.take(b)
		if n == 0 {
			break
		}
		b = b[n:]
	}
	if len(b) > 1<<16 { // an endless sequence: not one
		b = nil
	}
	t.buf = append([]byte(nil), b...)
}

// one character or sequence; how long it was, 0 if the rest has yet to come
func (t *terminal) take(b []byte) int {
	c := b[0]
	switch {
	case c == 27:
		return t.escape(b)
	case c < 32 || c == 127:
		t.control(c)
		return 1
	case c < 128:
		t.put(rune(c))
		return 1
	}
	if !utf8.FullRune(b) {
		return 0
	}
	r, n := utf8.DecodeRune(b)
	t.put(r)
	return n
}

func (t *terminal) control(c byte) {
	switch c {
	case '\r':
		t.x, t.wrap = 0, false
	case '\n', 11, 12:
		t.down()
	case '\b':
		t.x, t.wrap = max(0, t.x-1), false
	case '\t':
		t.x, t.wrap = min(t.w-1, t.x|7+1), false
	case 14:
		t.lines = true
	case 15:
		t.lines = false
	}
}

func (t *terminal) down() {
	t.wrap = false
	if t.y == t.bottom {
		t.scroll(t.top, t.bottom, 1, t.blank())
	} else if t.y < t.h-1 {
		t.y++
	}
}

// what erasing leaves: a space on the current background
func (t *terminal) blank() cell { return cell{' ', style(0).with(0, t.st.bg())} }

var lineDrawing = map[rune]rune{'j': 0x2518, 'k': 0x2510, 'l': 0x250C, 'm': 0x2514, 'n': 0x253C, 'q': 0x2500, 't': 0x251C,
	'u': 0x2524, 'v': 0x2534, 'w': 0x252C, 'x': 0x2502, 'a': 0x2592, '`': 0x25C6, '~': 0xB7}

func (t *terminal) put(r rune) {
	if t.lines {
		if l, ok := lineDrawing[r]; ok {
			r = l
		}
	}
	n := columns(r)
	if n == 0 || r == 0xFEFF {
		return // accents and the like: the cell holds one character
	}
	if t.wrap || t.x+n > t.w {
		t.x = 0
		t.down()
	}
	t.set(t.x, cell{r, t.st})
	if n == 2 {
		t.set(t.x+1, cell{0, t.st})
	}
	if t.x+n >= t.w {
		t.x, t.wrap = t.w-1, true
	} else {
		t.x += n
	}
}

// writes a cell of the cursor's row; half a wide character that loses the other half goes
func (t *terminal) set(x int, c cell) {
	row := t.row(t.y)
	if row[x].ch == 0 && x > 0 && c.ch != 0 {
		row[x-1].ch = ' '
	}
	if x+1 < t.w && row[x+1].ch == 0 {
		row[x+1].ch = ' '
	}
	row[x] = c
}

func (t *terminal) escape(b []byte) int {
	if len(b) < 2 {
		return 0
	}
	switch b[1] {
	case '[':
		for i := 2; i < len(b); i++ {
			if b[i] >= 0x40 && b[i] <= 0x7E {
				t.csi(string(b[2:i]), b[i])
				return i + 1
			}
		}
		return 0
	case ']', 'P', '_', '^', 'X': // titles and other strings: up to BEL or ESC \
		for i := 2; i < len(b); i++ {
			if b[i] == 7 {
				return i + 1
			}
			if b[i] == 27 && i+1 < len(b) {
				return i + 2
			}
		}
		return 0
	case '(', ')', '*', '+', '#', '%', ' ':
		if len(b) < 3 {
			return 0
		}
		if b[1] == '(' {
			t.lines = b[2] == '0'
		}
		return 3
	case '7':
		t.saved = savedCursor{t.x, t.y, t.st}
	case '8':
		t.x, t.y, t.st, t.wrap = t.saved.x, t.saved.y, t.saved.st, false
	case 'D':
		t.down()
	case 'E':
		t.x = 0
		t.down()
	case 'M':
		if t.wrap = false; t.y == t.top {
			t.scroll(t.top, t.bottom, -1, t.blank())
		} else {
			t.y = max(0, t.y-1)
		}
	case 'c':
		*t = *newTerminal(t.w, t.h, t.reply)
	}
	return 2
}

func (t *terminal) csi(params string, final byte) {
	private := ""
	if params != "" && strings.ContainsRune("?>=<!", rune(params[0])) {
		private, params = params[:1], params[1:]
	}
	var p []int
	for _, f := range strings.FieldsFunc(params, func(r rune) bool { return r == ';' || r == ':' }) {
		n, _ := strconv.Atoi(f)
		p = append(p, n)
	}
	arg := func(i, otherwise int) int {
		if i < len(p) && p[i] > 0 {
			return min(p[i], 9999)
		}
		return otherwise
	}
	if private != "" {
		t.mode(private, p, final)
		return
	}
	n := arg(0, 1)
	row := t.row(t.y)
	fill := func(cells []cell) {
		for i := range cells {
			cells[i] = t.blank()
		}
	}
	if !strings.ContainsRune("mn", rune(final)) {
		t.wrap = false
	}
	switch final {
	case 'A':
		limit := 0
		if t.y >= t.top {
			limit = t.top
		}
		t.y = max(limit, t.y-n)
	case 'B', 'e':
		limit := t.h - 1
		if t.y <= t.bottom {
			limit = t.bottom
		}
		t.y = min(limit, t.y+n)
	case 'C', 'a':
		t.x = min(t.w-1, t.x+n)
	case 'D':
		t.x = max(0, t.x-n)
	case 'E':
		t.x, t.y = 0, min(t.h-1, t.y+n)
	case 'F':
		t.x, t.y = 0, max(0, t.y-n)
	case 'G', '`':
		t.x = min(t.w, n) - 1
	case 'd':
		t.y = min(t.h, n) - 1
	case 'H', 'f':
		t.y, t.x = min(t.h, n)-1, min(t.w, arg(1, 1))-1
	case 'J':
		at := t.y*t.w + t.x
		switch arg(0, 0) {
		case 0:
			fill(t.cells[at:])
		case 1:
			fill(t.cells[:at+1])
		default:
			fill(t.cells)
		}
	case 'K':
		switch arg(0, 0) {
		case 0:
			fill(row[t.x:])
		case 1:
			fill(row[:t.x+1])
		default:
			fill(row)
		}
	case 'X':
		fill(row[t.x:min(t.w, t.x+n)])
	case 'P':
		n = min(n, t.w-t.x)
		copy(row[t.x:], row[t.x+n:])
		fill(row[t.w-n:])
	case '@':
		n = min(n, t.w-t.x)
		copy(row[t.x+n:], row[t.x:])
		fill(row[t.x : t.x+n])
	case 'L', 'M':
		if t.y >= t.top && t.y <= t.bottom {
			n = min(n, t.bottom-t.y+1)
			if final == 'L' {
				n = -n
			}
			t.scroll(t.y, t.bottom, n, t.blank())
		}
	case 'S':
		t.scroll(t.top, t.bottom, min(n, t.h), t.blank())
	case 'T':
		t.scroll(t.top, t.bottom, -min(n, t.h), t.blank())
	case 'b': // the last character again
		if t.x > 0 {
			r := row[t.x-1].ch
			for range min(n, t.w*t.h) {
				t.put(max(r, ' '))
			}
		}
	case 'r':
		top, bottom := arg(0, 1)-1, min(t.h, arg(1, t.h))-1
		if top < bottom {
			t.top, t.bottom, t.x, t.y = top, bottom, 0, 0
		}
	case 's':
		t.saved = savedCursor{t.x, t.y, t.st}
	case 'u':
		t.x, t.y, t.st = t.saved.x, t.saved.y, t.saved.st
	case 'm':
		t.sgr(p)
	case 'n':
		switch arg(0, 0) {
		case 5:
			t.reply("\x1b[0n")
		case 6:
			t.reply(fmt.Sprintf("\x1b[%d;%dR", t.y+1, t.x+1))
		}
	case 'c':
		t.reply("\x1b[?62;22c") // a VT220 with colour
	case 't':
		if arg(0, 0) == 18 {
			t.reply(fmt.Sprintf("\x1b[8;%d;%dt", t.h, t.w))
		}
	}
}

func (t *terminal) mode(private string, p []int, final byte) {
	if private == ">" && final == 'c' {
		t.reply("\x1b[>0;10;0c")
		return
	}
	if private != "?" || final != 'h' && final != 'l' {
		return
	}
	on := final == 'h'
	for _, m := range p {
		switch m {
		case 1:
			t.appKeys = on
		case 25:
			t.cursor = on
		case 47, 1047, 1049:
			switch {
			case on && t.main == nil:
				t.saved = savedCursor{t.x, t.y, t.st}
				t.main = t.grid
				t.grid = newGrid(t.w, t.h)
				t.x, t.y = t.main.x, t.main.y
			case !on && t.main != nil:
				t.grid, t.main = t.main, nil
				t.x, t.y, t.st = t.saved.x, t.saved.y, t.saved.st
			}
			t.top, t.bottom, t.wrap = 0, t.h-1, false
		}
	}
}

func (t *terminal) sgr(p []int) {
	if len(p) == 0 {
		p = []int{0}
	}
	for i := 0; i < len(p); i++ {
		fg, bg := t.st.fg(), t.st.bg()
		switch n := p[i]; {
		case n == 0:
			t.st = 0
			continue
		case n == 1:
			t.st |= styleBold
		case n == 2:
			t.st |= styleDim
		case n == 4:
			t.st |= styleUnderline
		case n == 7:
			t.st |= styleReverse
		case n == 22:
			t.st &^= styleBold | styleDim
		case n == 24:
			t.st &^= styleUnderline
		case n == 27:
			t.st &^= styleReverse
		case n >= 30 && n <= 37:
			fg = n - 29
		case n == 39:
			fg = 0
		case n >= 40 && n <= 47:
			bg = n - 39
		case n == 49:
			bg = 0
		case n >= 90 && n <= 97:
			fg = n - 81
		case n >= 100 && n <= 107:
			bg = n - 91
		case (n == 38 || n == 48) && i+1 < len(p):
			c := 0
			if p[i+1] == 5 && i+2 < len(p) {
				c, i = nearest256(p[i+2]), i+2
			} else if p[i+1] == 2 && i+4 < len(p) {
				c, i = nearest(p[i+2], p[i+3], p[i+4]), i+4
			}
			if n == 38 {
				fg = c
			} else {
				bg = c
			}
		}
		t.st = t.st.with(fg, bg)
	}
}

// ---- 256 and 16 million colours as the closest of the sixteen

func nearest256(n int) int {
	switch {
	case n < 16:
		return n + 1
	case n < 232:
		level := func(v int) int {
			if v == 0 {
				return 0
			}
			return 55 + 40*v
		}
		n -= 16
		return nearest(level(n/36), level(n/6%6), level(n%6))
	}
	g := 8 + 10*(n-232)
	return nearest(g, g, g)
}

func nearest(r, g, b int) int {
	hi, lo := max(r, g, b), min(r, g, b)
	if hi-lo < 40 { // a grey
		switch {
		case hi < 50:
			return 1
		case hi < 150:
			return 9
		case hi < 225:
			return 8
		}
		return 16
	}
	c := 0
	for i, v := range []int{r, g, b} {
		if v > (hi+lo)/2 {
			c |= 1 << i
		}
	}
	if hi > 170 {
		return c + 9
	}
	return c + 1
}
