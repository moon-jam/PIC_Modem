package main

// The music section, client side: the song list, the player and its keys. The lines are
// described in library.go.
//
// The client keeps every note it got, so pause, seek, volume and replay happen on its side at
// once; only choosing a song goes over the line. A song starts as soon as the rest of it is
// sure to arrive in time.

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type listItem struct {
	name   string
	length int // seconds; 0 = can't be played
}

const (
	repeatOff = iota
	repeatSong
	repeatAll
)

// --vol; kept from song to song
var musicVolume = 100

type jukebox struct {
	items     []*listItem
	mode      *lineMode
	ask       func(cmd string) // a line to the server
	log       func(string)
	openSynth func(score) (synth, error)
	draws     bool

	player              *player
	music               songModel
	tones               *sequence // the song's lines, in order
	lastTone            int       // when its last line of notes started, in 10 ms
	header              string    // the last song's first line
	copies              bool      // nothing else came since
	ending              bool      // the server has sent all of it; lines may still be asked for
	playing, total      int       // the song that is on: its number, notes it should have
	instruments         int
	bad, lost           int
	length              float64
	title, message      string
	asked               string // what we wait for after play/next/prev
	askedAt             time.Time
	cancelled           bool // stopped before its answer came: drop the answer
	told                bool // this song's end has been dealt with
	cursor, top, repeat int
	shown               string
	closed              bool // the user left

	view      notesView
	hideNotes bool
	split     [3]int // the rows of the list and of falling notes, and the width, on the terminal
	drawnAt   time.Time

	seen    int         // the highest song number the list has got to
	listed  time.Time   // when it last grew, or we asked for an entry again
	askedOf map[int]int // how often we did
}

func newJukebox(body string, mode *lineMode, ask func(string), log func(string), openSynth func(score) (synth, error)) *jukebox {
	n, _ := strconv.Atoi(body[1:])
	j := &jukebox{items: make([]*listItem, max(0, min(mostSongs, n))), mode: mode, askedOf: map[int]int{}, ask: ask, log: log, openSynth: openSynth, draws: isTerminal(os.Stdout)}
	if j.draws {
		onScreen.Store(true)
		fmt.Print("\x1b[?1049h\x1b[2J\x1b[?25l")
	}
	j.say("Music: %d songs on the server", len(j.items))
	if len(j.items) == 0 {
		j.message = "No MIDI files on the server"
	}
	return j
}

// for scripts (--auto): nothing to wait for
func (j *jukebox) idle() bool {
	return j.asked == "" && (j.player == nil || j.player.isDone() || j.player.isPaused())
}

func (j *jukebox) say(format string, a ...any) {
	if j.draws {
		j.log("music: " + fmt.Sprintf(format, a...))
	} else {
		logf(format, a...)
	}
}

// One line from the server; false when it closed the section.
func (j *jukebox) line(body string) bool {
	if body[0] == 'K' {
		return false
	}
	if !safely(func() { j.read(body) }) {
		j.bad++
	}
	return true
}

func (j *jukebox) read(body string) {
	if body[0] != 'T' {
		j.copies = false
	}
	switch body[0] {
	case 'L':
		if n := val(body, 1, 2); n >= 1 && n <= len(j.items) {
			j.items[n-1] = &listItem{unpackName(body[5:]), val(body, 3, 2)}
			j.seen, j.listed = max(j.seen, n), time.Now()
		}
	case 'T':
		// the line comes three times; a copy must not pass for the answer to the next request
		if body == j.header && (j.asked == "" || j.copies) {
			return
		}
		j.header, j.copies = body, true
		if j.cancelled {
			j.cancelled = false
			return
		}
		number, length, total, wait := val(body, 1, 2), val(body, 3, 4), val(body, 7, 3), float64(val(body, 10, 3))/10
		parts, n := unpackParts(body[13:])
		title := unpackName(body[13+n:])
		j.drop()
		j.playing, j.length, j.total, j.title = number, float64(length)/100, total, title
		j.asked, j.message = "", ""
		if number >= 1 && number <= len(j.items) && j.items[number-1] == nil {
			j.items[number-1] = &listItem{title, int(math.RoundToEven(j.length))}
		}
		j.music = songModel{}
		j.tones = newSequence("P", j.mode, func(key string) { j.ask(resendRequest(key)) }, j.noteLine, func() { j.lost++; j.music.lost() })
		j.bad, j.lost, j.told, j.ending, j.lastTone = 0, 0, false, false, -1
		out, err := j.openSynth(score{parts: parts, gm: true})
		if err != nil {
			j.message = "No sound: " + err.Error()
			out = silent{}
		}
		j.player = newPlayer(out, parts, wait, false)
		j.player.volume(musicVolume)
		j.instruments = len(parts)
		j.view = notesView{score: score{parts: parts, gm: true}}
		j.say("Song %d %s: %d notes, %d instruments, %.0f s, starts in %.1f s", number, title, total, len(parts), j.length, wait)
	case 'P':
		if j.player != nil { // else: stopped meanwhile
			j.tones.line(val(body, 1, 1), val(body, 3, 4) > j.lastTone, body)
		}
	case 'F':
		switch {
		case j.player == nil || j.ending:
		case body == "F0":
			j.ending = true
		default: // cut short
			j.player.end()
		}
	case 'X':
		j.message = body[1:]
		j.say("server: %s", j.message)
		j.asked, j.cancelled = "", false
	}
}

func (j *jukebox) noteLine(body string) {
	j.lastTone = val(body, 3, 4)
	if got := j.music.decode(body); len(got) > 0 {
		j.player.add(got)
	}
}

// what got lost on the line: ask for it again
func (j *jukebox) poll() {
	if j.player != nil {
		j.tones.poll()
		if j.ending && j.tones.complete() && !(j.player.count() < j.total && j.tones.needLast()) {
			j.player.end()
		}
	}
	// holes in the list, once nothing of it has come for a while
	if time.Since(j.listed) > 4*time.Second {
		for n := 1; n < j.seen; n++ {
			if j.items[n-1] == nil && j.askedOf[n] < askTimes {
				j.askedOf[n]++
				j.listed = time.Now()
				j.ask(resendRequest("L" + num(n, 2)))
				break
			}
		}
	}
}

func (j *jukebox) drop() {
	if j.player == nil {
		return
	}
	j.say("-- %d of %d notes, %d damaged lines, %d lost --", j.player.count(), j.total, j.bad, j.lost)
	j.player.close()
	j.player = nil
}

func (j *jukebox) request(cmd, what string) {
	j.asked, j.askedAt, j.cancelled, j.message = what, time.Now(), false, ""
	j.ask(cmd)
}

// a whole typed command, from a script
func (j *jukebox) command(c string) {
	switch c {
	case "back", "q":
		j.leave()
	case "stop":
		j.stop()
	default:
		j.request(c, c)
	}
}

func (j *jukebox) play(n int) {
	if n >= 1 && n <= len(j.items) {
		j.request(fmt.Sprintf("play %d", n), fmt.Sprintf("song %d", n))
	}
}

func (j *jukebox) next() { j.request("next", "the next song") }

// as on a CD player: early in the song, the one before; later, back to its start
func (j *jukebox) previous() {
	if j.player != nil && j.player.position() > 3 {
		j.player.seek(0)
		j.told = false
	} else {
		j.request("prev", "the song before")
	}
}

func (j *jukebox) pauseOrResume() {
	switch {
	case j.player == nil:
	case j.player.isDone():
		j.player.seek(0)
		j.player.pause(false)
		j.told = false
	default:
		j.player.pause(!j.player.isPaused())
	}
}

func (j *jukebox) jump(by float64) {
	if j.player != nil {
		j.player.seek(j.player.position() + by)
		j.told = false
	}
}

func (j *jukebox) louder(by int) {
	musicVolume = max(0, min(100, musicVolume+by))
	if j.player != nil {
		j.player.volume(musicVolume)
	}
}

func (j *jukebox) stop() {
	sending := j.asked != "" || j.player != nil && !j.player.hasAll()
	j.drop()
	j.cancelled = j.asked != ""
	j.asked, j.playing = "", 0
	if sending {
		j.ask("stop")
	}
}

func (j *jukebox) leave() {
	j.drop()
	j.ask("back")
	j.closed = true
}

func (j *jukebox) move(by int) {
	if len(j.items) > 0 {
		j.cursor = max(0, min(len(j.items)-1, j.cursor+by))
	}
}

func (j *jukebox) key(k rune) {
	switch unicode.ToLower(k) {
	case keyUp:
		j.move(-1)
	case keyDown:
		j.move(1)
	case keyPageUp:
		j.move(-j.rows())
	case keyPageDown:
		j.move(j.rows())
	case keyHome:
		j.move(-len(j.items))
	case keyEnd:
		j.move(len(j.items))
	case keyLeft:
		j.jump(-10)
	case keyRight:
		j.jump(10)
	case keyEnter:
		j.play(j.cursor + 1)
	case ' ':
		j.pauseOrResume()
	case 'n':
		if len(j.items) > 0 {
			j.next()
		}
	case 'p':
		if len(j.items) > 0 {
			j.previous()
		}
	case 's':
		j.stop()
	case 'r':
		j.repeat = (j.repeat + 1) % 3
	case '+', '=':
		j.louder(10)
	case '-', '_':
		j.louder(-10)
	case 'v':
		j.hideNotes = !j.hideNotes
	case 'q', keyEscape, keyCtrlC:
		j.leave()
	}
}

// call often: what happens at a song's end, and the screen
func (j *jukebox) tick() {
	j.poll()
	if j.player != nil && !j.told && j.player.isDone() {
		j.told = true
		switch j.repeat {
		case repeatSong:
			j.player.seek(0)
			j.told = false
		case repeatAll:
			j.next()
		default:
			j.say("-- end of song: %d of %d notes, %d damaged lines, %d lost --", j.player.count(), j.total, j.bad, j.lost)
		}
	}
	// the request or its answer got lost on the line
	if time.Since(j.askedAt) > 20*time.Second {
		j.cancelled = false
		if j.asked != "" {
			j.asked, j.message = "", "No answer from the server; try again"
		}
	}
	if j.draws {
		j.draw()
	}
}

// ---------------------------------------------------------------- its screen

// how many songs of the list show, and how many rows of falling notes under them (0: none)
func (j *jukebox) shares(w, h int) (list, roll int) {
	if keys, _ := pianoFor(w - 1); j.player == nil || j.hideNotes || keys == 0 || h-12 < 4+rollLeast {
		return max(3, h-10), 0
	}
	both := h - 12 // a gap, the keyboard and the names take three rows
	roll = min(rollMost, both-max(4, min(both*2/5, len(j.items))))
	return both - roll, roll
}

func (j *jukebox) rows() int {
	list, _ := j.shares(terminalSize())
	return list
}

// everything on a terminal that big, as text with escapes
func (j *jukebox) picture(w, h int) string {
	list, roll := j.shares(w, h)
	s := j.render(max(40, min(100, w-1)), list)
	if roll > 0 {
		l := layout{roll: roll, rollTop: list + 10}
		l.keys, l.lo = pianoFor(w - 1)
		sounding, coming := j.player.around(float64(2*roll) * rollStep)
		s = strings.TrimSuffix(s, "\x1b[J") + fmt.Sprintf("\x1b[%d;1H%s\x1b[K", l.rollTop, drumLights(sounding)) + j.view.rollText(l, j.player.position(), sounding, coming)
	}
	return s
}

func (j *jukebox) draw() {
	if j.player != nil && time.Since(j.drawnAt) < 50*time.Millisecond {
		return
	}
	j.drawnAt = time.Now()
	w, h := terminalSize()
	list, roll := j.shares(w, h)
	s := j.picture(w, h)
	if now := [3]int{list, roll, w}; now != j.split {
		j.split = now
		s = "\x1b[2J" + s
	} else if s == j.shown {
		return
	}
	fmt.Print(s)
	j.shown = strings.TrimPrefix(s, "\x1b[2J")
}

// the whole screen, w columns with rows songs, as text with escapes
func (j *jukebox) render(w, rows int) string {
	if j.cursor < j.top {
		j.top = j.cursor
	}
	if j.cursor >= j.top+rows {
		j.top = j.cursor - rows + 1
	}
	j.top = max(0, min(j.top, len(j.items)-rows))
	var sb strings.Builder
	row := func(style, text string) { sb.WriteString(style + text + "\x1b[0m\x1b[K\r\n") }
	const plain, bold, dim, inverse = "", "\x1b[1m", "\x1b[2m", "\x1b[7m"

	sb.WriteString("\x1b[H")
	row(inverse, fit(" PIC MODEM BBS   MUSIC", fmt.Sprintf("%d songs ", len(j.items)), w))
	row(plain, "")
	for i := j.top; i < j.top+rows; i++ {
		if i >= len(j.items) {
			row(plain, "")
			continue
		}
		name, length := "...", ""
		if it := j.items[i]; it != nil {
			name, length = it.name, "--:-- "
			if it.length > 0 {
				length = minutes(float64(it.length)) + " "
			}
		}
		mark, style := "  ", plain
		if i+1 == j.playing {
			mark, style = " *", bold
		}
		if i == j.cursor {
			style = inverse
		}
		row(style, fit(fmt.Sprintf("%s%4d  %s", mark, i+1, name), length, w))
	}
	if len(j.items) > rows {
		row(plain, fmt.Sprintf("  %d-%d of %d", j.top+1, min(len(j.items), j.top+rows), len(j.items)))
	} else {
		row(plain, "")
	}

	state, bar, count := "", "", ""
	if p := j.player; p != nil {
		pos := p.position()
		switch {
		case p.isDone():
			state, pos = "Finished", j.length
		case p.isPaused():
			state = "Paused"
		case pos < 0:
			state = fmt.Sprintf("Starts in %.0f s", math.Ceil(-pos))
		case p.isStalled():
			state = "Waiting for the line"
		default:
			state = "Playing"
		}
		state += ": " + j.title
		count = fmt.Sprintf("%d instrument%s ", j.instruments, plural(j.instruments))
		pos = max(0, pos)
		times := " " + minutes(pos) + " / " + minutes(math.RoundToEven(j.length))
		cells := w - len(times) - 4
		cell := func(t float64) int { return max(0, min(cells, int(t/max(j.length, 0.01)*float64(cells)))) }
		played, here := cell(pos), cells
		if !p.hasAll() {
			here = max(played, cell(p.received()))
		}
		bar = " [" + strings.Repeat("#", played) + strings.Repeat("-", here-played) + strings.Repeat(" ", cells-here) + "]" + times
	}
	if j.asked != "" {
		state, count = "Asking for "+j.asked+" ...", ""
	}
	row(bold, fit(" "+state, count, w))
	row(plain, bar)
	settings := fmt.Sprintf(" Volume %d%%   Repeat %s", musicVolume, [...]string{"off", "this song", "all songs"}[j.repeat])
	if j.bad+j.lost > 0 {
		settings += fmt.Sprintf("   %d lines lost", max(j.bad, j.lost))
	}
	row(plain, fit(settings, "", w))
	row(plain, fit(" "+j.message, "", w))
	row(dim, fit(" Enter play  Space pause  Left/Right 10 s  +/- volume  S stop", "", w))
	row(dim, fit(" N next  P previous  R repeat  V notes  Up/Down choose  Q back", "", w))
	sb.WriteString("\x1b[J")
	return sb.String()
}

func minutes(t float64) string {
	s := int(t + 1e-6)
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// left text cut to fit, right text (ASCII) at the edge, w columns in all
func fit(left, right string, w int) string {
	room := w - len(right)
	gap := 0
	if right != "" {
		gap = 1
	}
	var sb strings.Builder
	used := 0
	for _, c := range left {
		if used+columns(c) > room-gap {
			break
		}
		sb.WriteRune(c)
		used += columns(c)
	}
	return sb.String() + strings.Repeat(" ", room-used) + right
}

// characters two terminal columns wide: Chinese, Japanese, Korean, full-width forms, emoji
var wide = [][2]rune{{0x1100, 0x115F}, {0x2E80, 0xA4CF}, {0xAC00, 0xD7A3}, {0xF900, 0xFAFF}, {0xFE30, 0xFE6F},
	{0xFF00, 0xFF60}, {0xFFE0, 0xFFE6}, {0x1F300, 0x1FAFF}, {0x20000, 0x3FFFD}}

func columns(c rune) int {
	if unicode.Is(unicode.Mn, c) {
		return 0
	}
	for _, r := range wide {
		if c >= r[0] && c <= r[1] {
			return 2
		}
	}
	return 1
}

func (j *jukebox) close() {
	j.drop()
	if j.draws {
		fmt.Print("\x1b[0m\x1b[?25h\x1b[?1049l")
		onScreen.Store(false)
	}
}
