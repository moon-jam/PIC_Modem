package main

// The music section, server side: it lists the server's MIDI files, the client asks for one,
// and it is sent as notes for the client to play (jukebox.go).
//
// Lines from the server (sealed like the video's):
//   ~J  music section opens: number of songs (decimal)
//   ~L  one song of the list: number (2 symbols), length in s (2), name
//   ~T  a song starts: number (2), length in 10 ms (4), notes (3), wait in 0.1 s (3), its parts
//       (see packParts), name
//   ~P  its notes, see songcoder.go
//   ~F  the song is over: "0" all of it was sent, "1" cut short
//   ~X  a message for the player screen
//   ~K  the music section closes
// A name is '-' and plain text, or '=' and UTF-8 bytes as 6-bit symbols (Japanese file names).
// From the client, plain lines: play <n>, next, prev, stop, back.

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const mostSongs = 999

type song struct {
	path, name string
	stamp      time.Time
	music      *arrangement // nil until loaded
	err        error
	length     float64
}

// all its parts; remembers a file that can't be read
func (s *song) load(first float64) {
	if s.music != nil || s.err != nil {
		return
	}
	a, err := readArrangement(s.path, first)
	switch {
	case err != nil:
		s.err = err
	case a.length() > 36000:
		s.err = errors.New("longer than 10 hours")
	default:
		s.music, s.length = a, a.length()
	}
}

// The MIDI files the server offers: a folder with its subfolders, and the --music file.
type library struct {
	folder, extra string
	first         float64 // seconds a song's first note starts at
	known         map[string]*song
}

// --midi folder, or the folder "midi" in the current folder or beside the program
func newLibrary(a *args) (*library, error) {
	lib := &library{folder: a.midi, first: a.firstNote, known: map[string]*song{}}
	if lib.folder != "" && !isDir(lib.folder) {
		return nil, fmt.Errorf("--midi: no folder %s", lib.folder)
	}
	if lib.folder == "" {
		places := []string{"midi"}
		if exe, err := os.Executable(); err == nil {
			places = append(places, filepath.Join(filepath.Dir(exe), "midi"))
		}
		for _, p := range places {
			if isDir(p) {
				lib.folder = p
				break
			}
		}
	}
	if lib.folder != "" {
		lib.folder, _ = filepath.Abs(lib.folder)
		if real, err := filepath.EvalSymlinks(lib.folder); err == nil {
			lib.folder = real
		}
	}
	if a.music != "" && isMidi(a.music) {
		lib.extra, _ = filepath.Abs(a.music)
	}
	if n := len(lib.scan()); n > 0 {
		where := ""
		if lib.folder != "" {
			where = " in " + lib.folder
		}
		logf("Music section: %d MIDI file%s%s", n, plural(n), where)
	}
	return lib, nil
}

// the files as they are now, sorted by name with numbers in order ("2" before "10")
func (lib *library) scan() []*song {
	var r []*song
	add := func(path, name string, stamp time.Time) {
		s := lib.known[path]
		if s == nil || !s.stamp.Equal(stamp) {
			s = &song{path: path, name: strings.TrimSuffix(name, filepath.Ext(name)), stamp: stamp}
			lib.known[path] = s
		}
		r = append(r, s)
	}
	extraThere := false
	if lib.folder != "" {
		filepath.WalkDir(lib.folder, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == lib.folder { // a folder that can't be read is skipped
				return nil
			}
			info, err := d.Info()
			rel, _ := filepath.Rel(lib.folder, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if err != nil || hidden(info) || strings.Count(rel, "/") >= 8 {
					return fs.SkipDir
				}
				return nil
			}
			if err != nil || hidden(info) || !isMidi(path) {
				return nil
			}
			add(path, rel, info.ModTime())
			extraThere = extraThere || path == lib.extra || onWindows && strings.EqualFold(path, lib.extra)
			if len(r) >= mostSongs {
				return fs.SkipAll
			}
			return nil
		})
	}
	if lib.extra != "" && !extraThere {
		if fi, err := os.Stat(lib.extra); err == nil {
			add(lib.extra, filepath.Base(lib.extra), fi.ModTime())
		}
	}
	sort.SliceStable(r, func(i, j int) bool { return sortKey(r[i].name) < sortKey(r[j].name) })
	return r[:min(len(r), mostSongs)]
}

var digits = regexp.MustCompile("[0-9]+")

func sortKey(name string) string {
	return digits.ReplaceAllStringFunc(strings.ToLower(name), func(n string) string { return strings.Repeat("0", max(0, 12-len(n))) + n })
}

// a song's name on the line: plain if it can be, at most 60 bytes of UTF-8, whole characters
func packName(s string) string {
	var cut []rune
	bytes, plain := 0, true
	for _, c := range s {
		if unicode.IsControl(c) {
			continue
		}
		if bytes += len(string(c)); bytes > 60 {
			break
		}
		if c > 126 || c == '+' {
			plain = false
		}
		cut = append(cut, c)
	}
	if plain {
		return "-" + string(cut)
	}
	return "=" + encodeBytes([]byte(string(cut)))
}

func unpackName(s string) string {
	if s[0] == '-' {
		return s[1:]
	}
	return strings.TrimRight(string(decodeBytes(s[1:])), "\x00")
}

// The whole song as lines, header first. The wait in the header is the shortest after which
// playback never catches up with the line: each line is in before the last note of the line
// before it starts, because the client can't know what follows until then. extra: characters
// sent in between.
func (s *song) lines(number int, cps float64, extra int, a *arrangement) (lines []string, wait float64) {
	end := seal("F0")
	chars, due := extra, 0.0
	wait = 1
	var body []string
	for _, l := range songLines(a.notes, "P") {
		chars += len(l.text) + 1
		wait = math.Max(wait, float64(chars)/cps-due+0.5)
		due = l.last
		body = append(body, l.text)
	}
	wait = math.Max(wait, float64(chars+len(end)+1)/cps-due+0.5)
	head := seal("T" + num(number, 2) + num(ticks(a.length()), 4) + num(len(a.notes), 3) +
		num(int(math.Ceil(wait*10)), 3) + packParts(a.parts) + packName(s.name))
	return append(append([]string{head}, body...), end), wait
}

// One call's visit to the music section; false if the caller is gone.
func (lib *library) serve(m *link) bool {
	songs := lib.scan()
	logf("Music section: %d songs", len(songs))
	// twice: without this line the client can't show anything (it ignores the second)
	for i := 0; i < 2; i++ {
		if !m.say(seal("J" + strconv.Itoa(len(songs)))) {
			return false
		}
	}
	listed, cur := 0, -1
	next, have := "", false
	for !stopped.Load() {
		// the list goes out a song at a time, so a command never waits for all of it
		l := next
		if !have {
			wait := 300 * time.Millisecond
			if listed < len(songs) {
				wait = 0
			}
			l, have = m.readLine(wait)
		}
		if !have {
			if listed < len(songs) {
				s := songs[listed]
				s.load(lib.first)
				listed++
				length := int(min(4095, math.RoundToEven(s.length)))
				entry := seal("L" + num(listed, 2) + num(length, 2) + packName(s.name))
				// no line after the last one shows that it got lost
				if !m.say(entry) || listed == len(songs) && m.mode.noisy && !m.say(entry) {
					return false
				}
			}
			continue
		}
		have = false
		if strings.HasPrefix(l, noCarrier) {
			logf("Caller hung up")
			return false
		}
		cmd := strings.ToLower(strings.TrimSpace(l))
		logf("< %s", cmd)
		if cmd == "back" || cmd == "q" {
			break
		}
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(cmd, "play")))
		switch {
		case cmd == "" || cmd == "stop": // "stop" that came after the last line
			continue
		case len(songs) > 0 && (cmd == "next" || cmd == "prev"):
			// around the list, past files that can't be played
			step := 1
			if cmd == "prev" {
				step = len(songs) - 1
				cur = max(cur, 0)
			}
			for range songs {
				cur = (cur + step) % len(songs)
				if songs[cur].load(lib.first); songs[cur].err == nil {
					break
				}
			}
		case err == nil && n >= 1 && n <= len(songs):
			cur = n - 1
		default:
			if !m.say(seal("Xmusic section: play <number>, next, prev, stop, back")) {
				return false
			}
			continue
		}
		alive := false
		if next, have, alive = lib.sendSong(m, songs[cur], cur+1); !alive {
			return false
		}
	}
	return m.sayFirmly(seal("K"))
}

// sends one song; a line typed meanwhile ends it and comes back as next
func (lib *library) sendSong(m *link, s *song, number int) (next string, have, alive bool) {
	s.load(lib.first)
	if s.err != nil {
		logf("Can't play %s: %v", s.name, s.err)
		return "", false, m.say(seal("X" + cleanTitle(fmt.Sprintf("can't play %d: %v", number, s.err))))
	}
	extra := 0
	if m.mode.noisy {
		extra = 300 // the header goes three times
	}
	a, cps := s.music, m.mode.planCps()*0.98 // sleeps overshoot a little
	lines, wait := s.lines(number, cps, extra, a)
	if wait > 30 { // more than the line can carry: the tune and the bass
		if b, err := simpleArrangement(s.path, lib.first); err == nil && len(b.notes) > 0 {
			if l, w := s.lines(number, cps, extra, b); w < wait {
				logf("All %d parts would take %.0f s of buffering: sending the tune and the bass", len(a.parts), wait)
				lines, a = l, b
			}
		}
	}
	chars := 0
	for _, l := range lines {
		chars += len(l) + 1
	}
	logf("Sending %d %s: %d notes in %d parts, %.0f s of music, %.0f s on the line", number, s.name, len(a.notes), len(a.parts),
		a.length(), float64(chars)/m.mode.cps)
	for i, l := range lines {
		send := m.say
		if i == 0 || i == len(lines)-1 {
			send = m.sayFirmly
		}
		if !send(l) {
			return "", false, false
		}
		if i%10 == 0 {
			statusf("sent %d/%d lines", i+1, len(lines))
		}
		if i+1 < len(lines) {
			if next, have = m.peek(); have {
				logf("Stopped sending: the caller wants something else")
				return next, true, m.sayFirmly(seal("F1"))
			}
		}
	}
	return "", false, true
}
