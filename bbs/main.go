// ModemBBS: a telnet-style text service over the PIC modem link (V.23, ~120 characters/s,
// or V.21, ~30), with
// an ASCII video player (Bad Apple!!) and a MIDI jukebox that play in its own client.
//
// The session is plain text both ways: the server prints, the client types lines (the PIC
// sends a line when it sees Return). Video and sound go in lines that start with '~' and end
// with a checksum:
//
//	~B  header: width, height, frames/s x10, frames, instrument, buffer s x10, title
//	~W  frames: first frame number (3 symbols), sequence (1), key flag and count (1), code
//	~M  notes: sequence (1), fresh-start flag and count (1), first start in 10 ms (4), code
//	~G  play, after this wait (s x10)   ~E  end of the video   ~Q  the server hangs up
//	~I ~O  its music with all its parts, instead of ~M, see arrange.go and songcoder.go
//	~J ~L ~T ~P ~F ~X ~K  the music section, see library.go
//	~V ~U ~Z  a full-screen program of the shell, see fullscreen.go
//	!   from the client: send a line again, see resend.go
//
// A frame is a 1-bit picture, row by row, white = 1; frames share a line until its code is about
// 60 bytes. 5 frames a second are sent; the client makes one in between each pair. The code is
// an adaptive arithmetic code with context models (coder.go): each pixel is predicted from its
// neighbours and the previous frame, each note from the ones before it. Everything is scheduled
// by time; the buffer is the shortest wait after which no line arrives late, so playback then
// runs at full speed.
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"

	"go.bug.st/serial"
)

const usage = `ModemBBS server --port COM13 [--mode v23|v21]   1200 bit/s (default) or 300
                [--video badapple.mp4] [--music badapple.mid] [--size 28x21 | --max-wait s]
                [--fps 5] [--init ATcmd]
                [--first-note 1]            when a MIDI file's first note starts, in seconds
                [--shell --password <pw>]   (or set MODEMBBS_PASSWORD)
                [--midi folder]             MIDI files for the music section (default: the folder midi)
ModemBBS client --port COM15 [--auto "1;q"] [--log file] [--gm] [--vol 0..100]
server, client and loopback open a small window with the line's speed; --no-speed: they don't
ModemBBS loopback [server options] [client options]   both ends here, no modem
ModemBBS play --band [...]          the music with real instruments instead of 8-bit
ModemBBS plan|play|check [--video file] [--music file] [--size 28x21 | --max-wait s]
ModemBBS frames [--video file] [--size 28x21]
ModemBBS wav --music file --out song.wav
ModemBBS shell      try the remote shell in this window
ModemBBS ports      the serial ports (on a Mac: /dev/cu.usbserial-...)`

const defaultSize = "28x21"

type args struct {
	cmd, port, video, music, midi, auto, log, init, password, out string

	mode      *lineMode
	shell, gm bool
	noSpeed   bool    // no window with the line's speed
	at        string  // speed: where the call sends its counts
	band      bool    // play: with all the instruments
	size      string  // this picture size, whatever the wait
	maxWait   float64 // else the biggest size whose buffer fits; 0: the default size
	firstNote float64 // when a MIDI file's first note starts, in seconds
	fps       float64 // frames sent a second; the client shows twice as many below 8
}

func (a *args) newSynth(sc score) (synth, error) { return openSynth(sc, a.gm) }

func parseArgs(argv []string) (*args, error) {
	a := &args{fps: 5, mode: v23, firstNote: 1}
	if len(argv) > 0 {
		a.cmd = strings.ToLower(argv[0])
	}
	texts := map[string]*string{"--port": &a.port, "--video": &a.video, "--music": &a.music, "--midi": &a.midi, "--auto": &a.auto,
		"--log": &a.log, "--init": &a.init, "--password": &a.password, "--out": &a.out, "--size": &a.size, "--at": &a.at}
	flags := map[string]*bool{"--shell": &a.shell, "--gm": &a.gm, "--band": &a.band, "--no-speed": &a.noSpeed}
	for i := 1; i < len(argv); i++ {
		name := argv[i]
		if f := flags[name]; f != nil {
			*f = true
			continue
		}
		t := texts[name]
		if t == nil && name != "--fps" && name != "--max-wait" && name != "--vol" && name != "--mode" && name != "--first-note" {
			return nil, fmt.Errorf("unknown option %s", name)
		}
		if i++; i >= len(argv) {
			return nil, fmt.Errorf("%s needs a value", name)
		}
		if t != nil {
			*t = argv[i]
			continue
		}
		if name == "--mode" {
			m, err := modeNamed(argv[i])
			if err != nil {
				return nil, err
			}
			a.mode = m
			if a.cmd == "client" {
				logf("(--mode is for the server: the client follows what it hears)")
			}
			continue
		}
		v, err := strconv.ParseFloat(argv[i], 64)
		if err != nil {
			return nil, fmt.Errorf("%s %s: not a number", name, argv[i])
		}
		switch name {
		case "--fps":
			if v < 1 || v > 60 {
				return nil, errors.New("--fps: 1 to 60")
			}
			a.fps = v
		case "--first-note":
			if v < 0 || v > 600 {
				return nil, errors.New("--first-note: 0 to 600 seconds")
			}
			a.firstNote = v
		case "--max-wait":
			a.maxWait = math.Max(v, 1)
		case "--vol":
			musicVolume = max(0, min(100, int(v)))
		}
	}
	a.size = strings.ToLower(a.size)
	if a.size == "" && a.maxWait == 0 {
		a.size = defaultSize
	}
	if a.password == "" {
		a.password = os.Getenv("MODEMBBS_PASSWORD")
	}
	return a, nil
}

func main() {
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	go func() {
		for range interrupt {
			stopped.Store(true)
		}
	}()
	a, err := parseArgs(os.Args[1:])
	if err == nil {
		err = run(a)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(a *args) error {
	switch a.cmd {
	case "server":
		return runServer(a)
	case "client":
		return runClient(a)
	case "loopback":
		return runLoopback(a)
	case "speed": // the window that a call opens, not for people
		return runSpeed(a)
	case "plan":
		return showPlans(a)
	case "play":
		return playHere(a)
	case "check":
		return check(a)
	case "frames":
		return printFrames(a)
	case "wav":
		return writeWav(a)
	case "ports":
		ports, err := serial.GetPortsList()
		for _, p := range ports {
			fmt.Println(p)
		}
		return err
	case "shell":
		runShell(newConsoleLine(), 0)
		return nil
	}
	fmt.Println(usage)
	return nil
}

// ---------------------------------------------------------------- video and music files

func loadClip(a *args) (*clip, error) {
	if a.video == "" {
		return demoClip(40), nil
	}
	logf("Reading %s ...", filepath.Base(a.video))
	c, err := readClip(a.video)
	if err == nil {
		logf("  %d frames, %.1f s", len(c.frames), c.length)
	}
	return c, err
}

// the soundtrack as notes: a MIDI file's tune and bass, or the melody of a recording
func loadMusic(a *args, c *clip) ([]note, int) {
	src := a.music
	if src == "" {
		src = a.video
	}
	if src == "" {
		return nil, 0
	}
	var n []note
	var prog int
	var err error
	if isMidi(src) {
		n, prog, err = midiNotes(src, timing{first: a.firstNote})
	} else {
		logf("Decoding %s ...", filepath.Base(src))
		var pcm []float32
		var rate int
		if pcm, rate, err = decodeAudio(src); err == nil {
			logf("  %.1f s at %d Hz; tracking the melody ...", float64(len(pcm))/float64(rate), rate)
			n, prog = trackMelody(pcm, rate), 73 // flute: a clean single-voice sound for a pitch-tracked tune
		}
	}
	if err != nil {
		logf("No sound: %v", err)
		return nil, 0
	}
	return filter(n, func(q note) bool { return c == nil || q.Start < c.length }), prog
}

func load(a *args) (*clip, soundtrack, error) {
	c, err := loadClip(a)
	if err != nil {
		return nil, soundtrack{}, err
	}
	if isMidi(a.music) && a.mode.noisy { // V.23 is fast enough for all of it
		all, err := readArrangement(a.music, a.firstNote)
		if err == nil {
			snd := allParts(all, c.length)
			logf("%d notes of music in %d parts", len(snd.notes), len(all.parts))
			return c, snd, nil
		}
		logf("No sound: %v", err)
	}
	n, prog := loadMusic(a, c)
	logf("%d notes of music (%d of them bass)", len(n), len(channel(n, 1)))
	return c, justTune(n, prog), nil
}

// the video, and the line that has the client play its music with real instruments ("" if the
// music is only a tune)
func prepare(a *args) (p *plan, gm string, err error) {
	c, snd, err := load(a)
	if err != nil {
		return nil, "", err
	}
	if snd.score != nil {
		sc := *snd.score
		sc.gm = true
		gm = sc.line()
	}
	p, err = choosePlan(c, snd, a.mode.planCps(), a.maxWait, a.size, a.fps)
	return p, gm, err
}

// ---------------------------------------------------------------- commands without a modem

// what would be sent, per size
func showPlans(a *args) error {
	c, snd, err := load(a)
	if err != nil {
		return err
	}
	fmt.Printf("%.0f s of video, %d notes; with %s:\n", c.length, len(snd.notes), a.mode.title)
	fmt.Println("  size    fps  frames  characters  airtime  buffer")
	for _, s := range sizes(a.fps) {
		p := snd.plan(c, s, a.mode.planCps())
		fmt.Printf("  %2dx%-3d %4v  %6d  %10d  %5.0f s  %4.0f s\n", s.w, s.h, s.fps, p.frames, p.chars, float64(p.chars)/a.mode.cps, p.preroll)
	}
	return nil
}

// encode every size, decode it again as the client does, compare pixel for pixel
func check(a *args) error {
	c, snd, err := load(a)
	if err != nil {
		return err
	}
	notes := filter(snd.notes, func(n note) bool { return n.Start >= 0 })
	sortByStart(notes)
	failed := 0
	for _, s := range sizes(a.fps) {
		p := snd.plan(c, s, a.mode.planCps())
		frames, framesOk, count, notesOk := p.verify(notes)
		fmt.Printf("%v %v fps: %d/%d frames and %d/%d notes decode exactly; %d characters (%d music, %d video lines), buffer %.0f s\n",
			s, s.fps, framesOk, frames, notesOk, count, p.chars, p.noteChars, p.vLines, p.preroll)
		if framesOk != frames || notesOk != count || count != len(notes) {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d sizes do not decode exactly", failed)
	}
	return nil
}

func (p *plan) verify(notes []note) (frames, framesOk, count, notesOk int) {
	vm, nm, sm := newVideoModel(p.w, p.h), &noteModel{}, &songModel{}
	for _, l := range p.lines {
		body, ok := open(l.text)
		if !ok {
			continue
		}
		switch body[0] {
		case 'W':
			k, kind := val(body, 1, 3), val(body, 5, 1)
			got := vm.decode(body[6:], kind&31+1, kind&32 != 0)
			for i := 0; i <= kind&31; i++ {
				frames++
				if got != nil && samePicture(got[i], p.pictures[k+i]) {
					framesOk++
				}
			}
		case 'O':
			got := sm.decode(body)
			for i, g := range got {
				if w := notes[count+i]; g.Pitch == w.Pitch && g.Ch == w.Ch && ticks(g.Start) == ticks(w.Start) && velStep(g.Vel) == velStep(w.Vel) {
					notesOk++
				}
			}
			count += len(got)
		case 'M':
			kind, t0 := val(body, 2, 1), val(body, 3, 4)
			for i, g := range nm.decode(body[7:], kind&31+1, t0, kind&32 != 0) {
				w := notes[count+i]
				if g.Pitch == w.Pitch && g.Vel == w.Vel && g.Ch == w.Ch && math.Abs(g.Start-w.Start) <= 0.0051 && ticks(g.Dur) == max(1, ticks(w.Dur)) {
					notesOk++
				}
			}
			count += kind&31 + 1
		}
	}
	return
}

func samePicture(a, b []bool) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return len(a) == len(b)
}

// the music through the 8-bit synth into a WAV file (8-bit, 22050 Hz), to listen to
func writeWav(a *args) error {
	if a.music == "" || a.out == "" {
		return errors.New("wav --music file --out song.wav")
	}
	var notes []note
	sc := tuneAndBass(0)
	if isMidi(a.music) {
		all, err := readArrangement(a.music, a.firstNote)
		if err != nil {
			return err
		}
		notes, sc = all.notes, all.score()
	} else {
		notes, _ = loadMusic(a, nil)
	}
	pcm := renderSong(notes, sc)
	b := []byte("RIFF")
	b = binary.LittleEndian.AppendUint32(b, uint32(36+len(pcm)))
	b = append(b, "WAVEfmt "...)
	b = binary.LittleEndian.AppendUint32(b, 16)
	for _, v := range []uint16{1, 1, synthRate, 0, synthRate, 0, 1, 8} { // PCM, mono, rate, bytes/s, block, bits
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(pcm)))
	if err := os.WriteFile(a.out, append(b, pcm...), 0o644); err != nil {
		return err
	}
	fmt.Printf("%d notes, %.1f s -> %s\n", len(notes), float64(len(pcm))/synthRate, a.out)
	return nil
}

// Every 20 s a frame, the in-between the client makes, and the next frame, as # and . text:
// to see that the video reads the right way up and how the size looks.
func printFrames(a *args) error {
	c, err := loadClip(a)
	if err != nil {
		return err
	}
	for _, s := range sizes(a.fps) {
		if s.String() != a.size {
			continue
		}
		for t := 10.0; t < c.length; t += 20 {
			p, q := picture(c.at(t), s.w, s.h, nil), picture(c.at(t+1/s.fps), s.w, s.h, nil)
			fmt.Printf("-- %.1f s | in between | %.1f s\n", t, t+1/s.fps)
			for y := 0; y < s.h; y++ {
				for _, f := range [][]bool{p, between(p, q, s.w, s.h), q} {
					for _, white := range f[y*s.w : (y+1)*s.w] {
						if white {
							fmt.Print(".")
						} else {
							fmt.Print("#")
						}
					}
					fmt.Print("  ")
				}
				fmt.Println()
			}
		}
		return nil
	}
	return fmt.Errorf("--size %s: not one of the sizes", a.size)
}

// decode and play every line here, as the client would
func playHere(a *args) error {
	p, gm, err := prepare(a)
	if err != nil {
		return err
	}
	if a.band && gm == "" {
		return errors.New("--band needs --music file.mid")
	}
	enableAnsi()
	s := newScreen(a.newSynth, a.mode, func(string) {}, func(string) {})
	defer func() {
		s.close()
		fmt.Println(s.summary())
	}()
	lines := newShowing(p, a.mode).lines
	if a.band {
		lines = append(lines, timedLine{text: gm})
	}
	for _, l := range append(lines, timedLine{text: seal("G5")}) {
		if body, ok := open(l.text); ok {
			s.line(body)
		}
	}
	s.finish()
	var keys <-chan key
	if isTerminal(os.Stdin) {
		defer rawKeys()()
		keys = readKeys()
	}
	for !s.done() && !stopped.Load() {
		s.draw()
		select {
		case k := <-keys:
			if k.code == 'q' || k.code == keyCtrlC {
				return nil
			}
			s.key(k.code)
		default:
			sleepMs(10)
		}
	}
	return nil
}
