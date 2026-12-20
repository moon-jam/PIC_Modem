package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"math"
	"strings"
	"time"
)

// The caller's line, for the BBS: lines we send are paced to the link, lines the caller types
// queue up (none is lost while we send), and while nothing else uses the line, the video goes
// out in the background.
type link struct {
	port       port
	mode       *lineMode
	typed      []string
	keys       bool              // a full-screen program is on: lines of keys mean something
	gone       bool              // the caller hung up
	background *showing          // video to send while idle, or nil
	recent     map[string]string // what the caller can ask for again, by lineKey
	hold       time.Time         // no new background video before this: it would replace what is in recent
	free       time.Time         // the background may use the line from then on
}

// The background waits until the line has been quiet this long, and takes it only half the
// time, so that it never gets in the way of what the caller does.
const backgroundQuiet = 4 * time.Second

func (l *link) send(s string) { l.port.send(s) }

// one line, paced; false if the caller is gone
func (l *link) say(s string) bool {
	l.remember(s)
	l.transmit(s)
	l.free = time.Now().Add(backgroundQuiet)
	l.drain()
	return !l.gone && !stopped.Load()
}

func (l *link) transmit(s string) {
	l.port.send(s + "\r")
	time.Sleep(seconds(float64(len(s)+1) / l.mode.cps))
}

// A line that everything after it hangs on: three times on a line with errors. The client
// ignores the copies.
func (l *link) sayFirmly(s string) bool {
	return l.say(s) && (!l.mode.noisy || l.say(s) && l.say(s))
}

// the caller may still be asking for lines of the last video
func (l *link) holdBackground() { l.hold = time.Now().Add(l.mode.patience() + 2*time.Second) }

func (l *link) remember(s string) {
	if len(s) < 4 || s[0] != '~' {
		return
	}
	if l.recent == nil {
		l.recent = map[string]string{}
	}
	// a new video, song or list: its numbers start over
	if old := map[byte]string{'B': "WMO", 'T': "P", 'J': "L", 'V': "U"}[s[1]]; old != "" {
		for k := range l.recent {
			if strings.Contains(old, k[:1]) {
				delete(l.recent, k)
			}
		}
	}
	if key := lineKey(s[1 : len(s)-2]); key != "" {
		l.recent[key] = s
	}
}

func (l *link) drain() {
	for !l.gone {
		s, ok := l.port.readLine(0)
		if !ok {
			return
		}
		if strings.HasPrefix(s, noCarrier) {
			l.gone = true
		} else if key, ok := readRequest(s); ok {
			l.holdBackground()
			if again := l.recent[key]; again != "" {
				statusf("sending line %s again", key)
				l.transmit(again)
			}
		} else {
			if _, _, late := readKeyLine(s); late && !l.keys {
				continue // typed just before the program ended
			}
			l.typed = append(l.typed, s)
			l.free = time.Now().Add(backgroundQuiet)
		}
	}
}

// The next typed line, or NO CARRIER. Waiting (wait > 0) is when background video may go out,
// a line at a time.
func (l *link) readLine(wait time.Duration) (string, bool) {
	start := time.Now()
	for {
		if s, ok := l.peek(); ok {
			return s, true
		}
		if l.gone {
			return noCarrier, true
		}
		if wait > 0 && l.background != nil && time.Now().After(l.free) && (l.background.sent > 0 || time.Now().After(l.hold)) {
			began := time.Now()
			if l.background.sendNext(l) {
				if len(l.typed) == 0 {
					l.free = time.Now().Add(time.Since(began))
				}
				continue
			}
		}
		if time.Since(start) >= wait || stopped.Load() {
			return "", false
		}
		sleepMs(10)
	}
}

// a typed line that is there already (for "stop" during the video)
func (l *link) peek() (string, bool) {
	l.drain()
	if len(l.typed) == 0 {
		return "", false
	}
	s := l.typed[0]
	l.typed = l.typed[1:]
	return s, true
}

// One showing of the video on one call: how many of its lines the client already has.
type showing struct {
	firm  int // the first lines, that everything after them hangs on
	lines []timedLine
	sent  int
}

func newShowing(p *plan, m *lineMode) *showing {
	s := &showing{firm: 1, lines: []timedLine{{0, p.header}}}
	if p.parts != "" {
		s.firm, s.lines = 2, append(s.lines, timedLine{0, p.parts})
	}
	s.lines = append(s.lines, p.lines...)
	if m.noisy { // nothing shows that the last notes got lost: those two lines go twice
		var notes []timedLine
		for _, l := range p.lines {
			if l.text[1] == 'M' || l.text[1] == 'O' {
				notes = append(notes, timedLine{math.Inf(1), l.text})
			}
		}
		s.lines = append(s.lines, notes[max(0, len(notes)-2):]...)
	}
	return s
}

func (s *showing) sendNext(l *link) bool {
	if s.sent >= len(s.lines) {
		return false
	}
	s.sent++
	if s.sent <= s.firm {
		l.sayFirmly(s.lines[s.sent-1].text)
	} else {
		l.say(s.lines[s.sent-1].text)
	}
	if s.sent%25 == 0 || s.sent == len(s.lines) {
		statusf("background: %d/%d video lines sent", s.sent, len(s.lines))
	}
	return true
}

// the shortest wait from now after which every remaining line arrives before its time
func (s *showing) wait(goChars int, cps float64) float64 {
	chars, pre := goChars, 1.0
	for _, l := range s.lines[max(s.sent, 1):] {
		chars += len(l.text) + 1
		pre = math.Max(pre, float64(chars)/cps-l.at+0.5)
	}
	return math.Ceil(pre)
}

// how: a line about the music, or "". The header first if it hasn't gone, then "go" with the wait, then the rest; false if the caller left
func (s *showing) play(l *link, how string) bool {
	for s.sent < s.firm {
		s.sent++
		if !l.sayFirmly(s.lines[s.sent-1].text) {
			return false
		}
	}
	if how != "" && !l.sayFirmly(how) {
		return false
	}
	wait := math.Ceil(s.wait(36, l.mode.planCps()) + l.mode.margin())
	logf("Playing: the client has %d/%d lines; it starts in %.0f s", s.sent, len(s.lines), wait)
	if !l.sayFirmly(seal(fmt.Sprintf("G%d", int(wait*10)))) {
		return false
	}
	for s.sent < len(s.lines) {
		s.sent++
		if !l.say(s.lines[s.sent-1].text) {
			return false
		}
		if r, ok := l.peek(); ok && strings.EqualFold(strings.TrimSpace(r), "stop") {
			logf("Caller stopped the video")
			break
		}
		if s.sent%20 == 0 {
			statusf("sent %d/%d lines", s.sent, len(s.lines))
		}
	}
	logf("Video over")
	return l.sayFirmly(seal("E"))
}

// what the server offers
type server struct {
	mode     *lineMode
	plan     *plan
	gm       string // the line that has its music played with real instruments, or ""
	lib      *library
	shell    bool
	password string
}

func runServer(a *args) error {
	if a.port == "" {
		return fmt.Errorf("--port COMn (the commercial modem)")
	}
	if a.shell && a.password == "" {
		return fmt.Errorf("--shell needs --password <pw> (or MODEMBBS_PASSWORD): anyone who calls could use it")
	}
	if a.shell {
		logf("Shell is on: callers with the password get a command prompt as %s", userName())
	}
	srv, err := newServer(a)
	if err != nil {
		return err
	}
	for !stopped.Load() {
		m, err := answer(a.port, a.mode, a.init)
		if m == nil {
			return err
		}
		line, done := a.showSpeed(m, a.mode, true)
		l := &link{port: line, mode: a.mode}
		srv.session(l)
		stopped.Store(false)
		l.background = nil
		l.sayFirmly(seal("Q")) // the PIC may not notice our hang-up
		done()
		logf("Hanging up")
		m.hangup()
		m.close()
		sleepMs(2000)
	}
	return nil
}

func newServer(a *args) (*server, error) {
	lib, err := newLibrary(a)
	if err != nil {
		return nil, err
	}
	p, gm, err := prepare(a)
	if err != nil {
		return nil, err
	}
	return &server{mode: a.mode, plan: p, gm: gm, lib: lib, shell: a.shell, password: a.password}, nil
}

func (srv *server) menu(video *showing) []string {
	have := "ready"
	if video.sent < len(video.lines) {
		have = fmt.Sprintf("%.0f%% buffered", 100*float64(video.sent)/float64(len(video.lines)))
	}
	m := []string{"PIC MODEM BBS  " + srv.mode.title, "1 Bad Apple!! (video, 8-bit sound) " + have, "2 time   3 echo <text>"}
	if srv.shell {
		m = append(m, "4 shell on this computer")
	}
	if n := len(srv.lib.scan()); n > 0 {
		m = append(m, fmt.Sprintf("5 music (%d MIDI song%s)", n, plural(n)))
	}
	if srv.gm != "" {
		m = append(m, "6 Bad Apple!! with real instruments")
	}
	return append(m, "h help   q hang up")
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// one call, until the caller leaves
func (srv *server) session(m *link) {
	logf("Caller connected; the video goes out in the background while the line is free")
	video := newShowing(srv.plan, srv.mode)
	m.background = video
	again := func() { // for another showing, in the background again
		m.holdBackground()
		video = newShowing(srv.plan, srv.mode)
		m.background = video
	}
	for _, s := range srv.menu(video) {
		if !m.say(s) {
			return
		}
	}
	if !m.say("> ") {
		return
	}
	for !stopped.Load() {
		l, ok := m.readLine(300 * time.Millisecond)
		if !ok {
			continue
		}
		if strings.HasPrefix(l, noCarrier) {
			logf("Caller hung up")
			return
		}
		cmd := strings.TrimSpace(l)
		logf("< %s", cmd)
		low := strings.ToLower(cmd)
		switch {
		case low == "1" || strings.HasPrefix(low, "play") || strings.HasPrefix(low, "bad"):
			m.background = nil
			if !video.play(m, "") {
				return
			}
			again()
		case srv.gm != "" && (low == "6" || low == "band"):
			m.background = nil
			if !video.play(m, srv.gm) {
				return
			}
			again()
		case low == "2" || low == "time":
			m.say(time.Now().Format("2006-01-02 15:04:05"))
		case strings.HasPrefix(low, "3"):
			m.say(strings.TrimSpace(cmd[1:]))
		case strings.HasPrefix(low, "echo"):
			m.say(strings.TrimSpace(cmd[4:]))
		case srv.shell && (low == "4" || low == "shell" || low == "cmd"):
			in, stay := login(m, srv.password)
			if !stay || in && !runShell(m, m.mode.cps) {
				return
			}
		case low == "5" || low == "music" || low == "midi":
			if len(srv.lib.scan()) == 0 {
				m.say("No MIDI files on this server")
			} else if !srv.lib.serve(m) {
				return
			}
		case low == "h" || low == "help" || low == "?":
			for _, s := range srv.menu(video) {
				m.say(s)
			}
		case low == "q" || low == "quit" || low == "bye":
			m.say("Bye")
			return
		case low == "stop": // the video was over when it came
			continue
		case cmd != "" && !isCtrlC(cmd):
			m.say("? type h for help")
		}
		if !m.say("> ") {
			return
		}
	}
}

func isCtrlC(l string) bool { return strings.TrimSpace(l) == "^C" }

// Three tries. Ctrl+C goes back to the menu; stay false ends the call.
func login(m *link, password string) (in, stay bool) {
	want := sha256.Sum256([]byte(password))
	for i := 0; i < 3; i++ {
		if !m.say("password: ") {
			return false, false
		}
		l, ok := "", false
		for t := 0; t < 200 && !ok && !stopped.Load(); t++ {
			l, ok = m.readLine(300 * time.Millisecond)
		}
		if !ok || strings.HasPrefix(l, noCarrier) {
			return false, false
		}
		if isCtrlC(l) {
			logf("Shell: back to the menu")
			return false, true
		}
		if got := sha256.Sum256([]byte(strings.TrimSpace(l))); subtle.ConstantTimeCompare(got[:], want[:]) == 1 {
			return true, true
		}
		logf("Shell: wrong password")
		sleepMs(2000)
		if !m.say("wrong password") {
			return false, false
		}
	}
	logf("Shell: three wrong passwords, hanging up")
	m.say("goodbye")
	return false, false
}
