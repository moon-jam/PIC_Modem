package main

// The video player: decodes the '~' lines of one video, plays its notes and draws its frames
// on time, two pixels to a character.

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
)

type shownFrame struct {
	at  float64
	pic []bool
}

type screen struct {
	w, h, frames int
	fps          float64
	player       *player
	video        *videoModel
	music        noteModel
	header       string
	pics, tones  *sequence // the two streams' lines, in order
	upTo         int       // frames that came or were given up
	lastTone     int       // when the last line of notes started, in 10 ms
	shown        []shownFrame
	at, drawn    int
	told         bool // that it waits

	bad, lost, notes, received int

	ending   bool // the server has sent everything; lines may still be asked for
	ended    bool
	stopping bool // the user pressed q
	waiting  bool // for the line
	started  bool // "go" came: playing (before that it only collects)
	draws    bool
	newSynth func(score) (synth, error)
	how      string // the line about the music: which parts, for the chip or the MIDI synth
	band     bool   // it has all its parts (~O lines), not just a tune and bass
	song     songModel
	log      func(string)
	mode     *lineMode
	ask      func(string)
}

// ask: requests a line again
func newScreen(newSynth func(score) (synth, error), mode *lineMode, log, ask func(string)) *screen {
	s := &screen{at: -1, drawn: -1, lastTone: -1, newSynth: newSynth, mode: mode, ask: ask, draws: isTerminal(os.Stdout), log: log}
	s.pics = newSequence("W", mode, ask, s.frameLine, func() { s.lost++; s.video.lost() }) // wait for a key frame
	s.tones = newSequence("M", mode, ask, s.noteLine, func() { s.lost++; s.music.lost() }) // wait for a fresh start
	return s
}

// the server has sent it all: once what is missing has come, it is over
func (s *screen) end() {
	if s.ending {
		return
	}
	s.ending = true
	if s.stopping || s.player == nil {
		s.finish()
		return
	}
}

// call often: lines to ask for again
func (s *screen) poll() {
	s.pics.poll()
	s.tones.poll()
	if s.started && s.player != nil {
		s.player.freeze(s.behind())
	}
	if s.ending && !s.ended && s.pics.complete() && s.tones.complete() {
		if s.upTo == s.frames {
			s.tones.anyMore()
			s.finish()
		} else if !s.pics.needLast() {
			s.lost++
			s.finish()
		}
	}
}

func (s *screen) done() bool {
	if s.player == nil {
		return s.ended
	}
	last := 0.0
	if len(s.shown) > 0 {
		last = s.shown[len(s.shown)-1].at
	}
	return s.ended && s.player.isDone() && s.player.position() > last+1/s.fps
}

// The line can't keep up (lines had to be sent again): better to wait a moment than to lose
// pictures or notes. Goes on with a little in hand.
func (s *screen) behind() bool {
	if s.ended {
		s.waiting = false
		return false
	}
	ahead := float64(s.upTo)/s.fps - s.player.position()
	if s.upTo == s.frames {
		ahead = math.Inf(1)
	}
	if !s.tones.complete() { // notes are missing, from some time after the last that came
		ahead = min(ahead, s.player.received()-s.player.position())
	}
	s.waiting = ahead < 0 || s.waiting && ahead < 1.5
	return s.waiting
}

// nothing more will come
func (s *screen) finish() {
	s.ended = true
	if s.player != nil {
		s.player.end()
	}
}

// one line of the video
func (s *screen) line(body string) {
	if !safely(func() { s.read(body) }) {
		s.bad++
	}
}

func (s *screen) read(body string) {
	switch body[0] {
	case 'B':
		s.header = body
		f := strings.SplitN(body[1:], ",", 7)
		var n [6]int
		for i := range n {
			var err error
			if n[i], err = strconv.Atoi(f[i]); err != nil {
				panic(err)
			}
		}
		if n[0] < 1 || n[1] < 2 || n[0]*n[1] > 1<<16 || n[2] < 1 {
			panic("bad video header")
		}
		s.w, s.h, s.fps, s.frames = n[0], n[1], float64(n[2])/10, n[3]
		s.video = newVideoModel(s.w, s.h)
		s.setMusic(tuneAndBass(n[4]))
		s.log(fmt.Sprintf("video %dx%d %v fps, %d frames, buffer %v s, \"%s\"", s.w, s.h, s.fps, s.frames, float64(n[5])/10, f[6]))
	case 'I': // the music has all its parts; may come again to change how it is played
		if s.player != nil && !s.started && body != s.how {
			s.how = body
			s.allParts()
			s.setMusic(readScore(body))
		}
	case 'O':
		if s.player == nil {
			return
		}
		s.allParts()
		s.tones.line(val(body, 1, 1), val(body, 3, 4) > s.lastTone, body)
	case 'G': // go: playback starts after the given wait
		if s.player == nil || s.started {
			return
		}
		wait, err := strconv.Atoi(body[1:])
		if err != nil {
			panic(err)
		}
		s.started = true
		s.player.begin(float64(wait) / 10)
		if s.draws {
			fmt.Print("\x1b[2J\x1b[?25l")
		}
	case 'W':
		if s.video == nil {
			return
		}
		s.pics.line(val(body, 4, 1), val(body, 1, 3) >= s.upTo, body)
	case 'M':
		if s.player == nil {
			return
		}
		s.tones.line(val(body, 1, 1), val(body, 3, 4) > s.lastTone, body)
	}
}

// A synth for this music; what has come of it already moves over. Nothing plays until the go line.
func (s *screen) setMusic(sc score) {
	out, err := s.newSynth(sc)
	if err != nil {
		s.log("no sound: " + err.Error())
		out = silent{}
	}
	before := s.player
	s.player = newPlayer(out, sc.parts, 1e9, true)
	s.player.volume(musicVolume)
	if before != nil {
		before.close()
		if len(before.notes) > 0 {
			s.player.add(before.notes)
		}
	}
}

// the music comes as ~O lines
func (s *screen) allParts() {
	if !s.band {
		s.band = true
		s.tones = newSequence("O", s.mode, s.ask, s.noteLine, func() { s.lost++; s.song.lost() })
	}
}

func (s *screen) frameLine(body string) {
	k, kind := val(body, 1, 3), val(body, 5, 1)
	s.upTo = k + kind&31 + 1
	pics := s.video.decode(body[6:], kind&31+1, kind&32 != 0)
	if pics == nil {
		s.video.lost()
		return
	}
	for i, pic := range pics {
		t := float64(k+i) / s.fps
		// below 8 frames/s, a frame halfway between this one and the last is made up
		if n := len(s.shown); s.fps < 8 && n > 0 && math.Abs(t-s.shown[n-1].at-1/s.fps) < 1e-6 {
			s.shown = append(s.shown, shownFrame{t - 0.5/s.fps, between(s.shown[n-1].pic, pic, s.w, s.h)})
		}
		s.shown = append(s.shown, shownFrame{t, pic})
		s.received++
	}
}

func (s *screen) noteLine(body string) {
	kind, t0 := val(body, 2, 1), val(body, 3, 4)
	s.lastTone = t0
	var got []note
	if s.band {
		got = s.song.decode(body)
	} else {
		got = s.music.decode(body[7:], kind&31+1, t0, kind&32 != 0)
	}
	if len(got) > 0 {
		s.player.add(got)
		s.notes += len(got)
	}
}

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
	if s.waiting && !s.told {
		s.told = true
		s.status(fmt.Sprintf("%.1f s  waiting for the line  q stops   ", pos))
	}
	if s.at < 0 || s.at == s.drawn {
		return
	}
	s.drawn = s.at
	pic := s.shown[s.at].pic
	tw, th := terminalSize()
	cols, rows := max(20, tw-1), max(10, th-2)
	scale := max(1, min(cols/s.w, rows*2/s.h))
	sb := strings.Builder{}
	sb.WriteString("\x1b[H")
	for r := 0; r < s.h*scale/2; r++ {
		for c := 0; c < s.w*scale; c++ {
			top, bottom := pic[(2*r/scale)*s.w+c/scale], pic[((2*r+1)/scale)*s.w+c/scale]
			switch {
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
		sb.WriteByte('\n')
	}
	fmt.Print(sb.String())
	fps := s.fps
	if fps < 8 {
		fps *= 2
	}
	s.status(fmt.Sprintf("%.1f s  %dx%d %v fps  q stops   ", pos, s.w, s.h, fps))
	s.told = false
}

func (s *screen) status(text string) {
	_, h := terminalSize()
	fmt.Printf("\x1b[%d;1H\x1b[2K%s", max(10, h-1), text)
}

func (s *screen) summary() string {
	return fmt.Sprintf("-- end of video: %d of %d frames, %d notes, %d damaged lines, %d lost --",
		s.received, s.frames, s.notes, s.bad, s.lost)
}

func (s *screen) close() {
	if s.player != nil {
		s.player.close()
	}
	if s.draws && s.started {
		fmt.Print("\x1b[?25h\x1b[2J\x1b[H")
	}
}

// for a computer without sound
type silent struct{}

func (silent) send(int) {}
func (silent) close()   {}
