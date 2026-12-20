package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type client struct {
	port  port
	mode  *lineMode
	up    *uplink
	auto  []string // scripted commands, one each time the line has been quiet for 3 s
	log   func(string)
	synth func(score) (synth, error)
	keys  <-chan key // nil without a keyboard

	video, next *screen // playing or collecting; what comes while one plays
	music       *jukebox
	remote      *remoteScreen // a full-screen program of the remote shell
	input       []byte
	secret      bool // typing a password: show stars
	lastTalk    time.Time
	headerAsked time.Time
	startAt     time.Time // a video whose header is still missing was told to start then

	// after q: the video is gone here at once, but not yet on the line
	leftover  bool      // its lines may still come, until the next header
	stopping  bool      // the server has not ended it yet
	stopAsked time.Time // when it was last told to
	prompt    int       // the server's prompts that came unseen (1), or that we showed ahead (-1)
}

// messages go to the console (not over a full screen) and, with --log, to a file
func logToFile(name string) (logLine func(string), closeLog func(), err error) {
	logLine, closeLog = func(string) {}, func() {}
	if name != "" {
		f, err := os.Create(name)
		if err != nil {
			return nil, nil, err
		}
		logLine = func(s string) { fmt.Fprintln(f, time.Now().Format("15:04:05 ")+s) }
		closeLog = func() { f.Close() }
	}
	logSink = func(s string) {
		if !onScreen.Load() {
			fmt.Println(s)
		}
		logLine(s)
	}
	statusSink = logLine
	return
}

func runClient(a *args) error {
	if a.port == "" {
		return errors.New("--port COMn (the PIC modem)")
	}
	logLine, closeLog, err := logToFile(a.log)
	if err != nil {
		return err
	}
	defer closeLog()
	enableAnsi()
	m, err := openModem(a.port)
	if err != nil {
		return err
	}
	defer m.close()
	if !m.ok() {
		// the PIC may still think it is in the last call (it misses a remote hang-up)
		logf("No OK; leaving data mode with +++ ...")
		m.escape()
		if !m.ok() {
			return fmt.Errorf("no OK from the modem on %s", a.port)
		}
	}
	m.command("ATE0", 2*time.Second, "OK") // we echo what you type ourselves
	reply, ok, err := m.connect("ATD", 35*time.Second)
	if !ok {
		return err
	}
	mode := modeOfConnect(reply)
	logf("%s: %s", reply, mode.title)
	logf("Connected. Type a command and press Enter; q stops a video, Ctrl+] hangs up.")
	line, done := a.showSpeed(m, mode, false)
	defer done()
	c := newClient(line, mode, a, logLine)
	if c.run() {
		stopped.Store(false)
		m.hangup()
	}
	return nil
}

func newClient(p port, mode *lineMode, a *args, log func(string)) *client {
	auto := strings.FieldsFunc(a.auto, func(c rune) bool { return c == ';' })
	return &client{port: p, mode: mode, up: &uplink{port: p, cps: mode.up}, auto: auto, log: log, synth: a.newSynth}
}

// asks for a damaged line again
func (c *client) again(key string) { c.up.send(resendRequest(key)) }

// the call, with the keyboard; true when we have to hang up ourselves
func (c *client) run() bool {
	if isTerminal(os.Stdin) {
		defer rawKeys()() // Ctrl+C goes to the remote shell
		c.keys = readKeys()
	}
	defer c.closeAll()
	return c.talk()
}

func (c *client) closeMusic() {
	if c.music != nil {
		c.music.close()
		c.music = nil
	}
}

func (c *client) closeRemote() {
	if c.remote != nil {
		c.remote.close()
		c.remote = nil
	}
}

func (c *client) closeAll() {
	c.closeMusic()
	c.closeRemote()
	for _, s := range []*screen{c.video, c.next} {
		if s != nil {
			s.close()
		}
	}
	c.video, c.next = nil, nil
}

func (c *client) watching() bool { return c.video != nil && c.video.started }

func (c *client) finishVideo() {
	s := c.video.summary()
	c.video.close()
	c.video = c.next // what came in the background meanwhile
	c.next = nil
	logf("%s", s)
	if c.prompt == 1 { // the server's came while the picture was up
		fmt.Print("> ")
	}
	c.prompt = 0
}

// q: away with the video, whatever the server still sends of it
func (c *client) stopVideo() {
	c.leftover = true
	if !c.video.ending {
		c.stopping, c.stopAsked = true, time.Now()
		c.up.sendNow("stop")
	}
	if c.prompt == 1 {
		c.finishVideo()
		return
	}
	c.prompt = 1
	c.finishVideo()
	c.prompt = -1
}

// A line of a video that was stopped here. The server may not have understood: then it is told
// again.
func (c *client) leftoverLine(body string) bool {
	if !c.leftover {
		return false
	}
	if !c.stopping {
		// between two videos only lines that are sent again come. "Go" belongs to the next one,
		// whose header got lost.
		c.leftover = body[0] != 'G'
		return c.leftover
	}
	if time.Since(c.stopAsked) > c.mode.patience() {
		c.stopAsked = time.Now()
		c.up.send("stop")
	}
	return true
}

func (c *client) talk() (hangUp bool) {
	c.lastTalk = time.Now()
	for !stopped.Load() {
		if over, hangUp := c.turn(); over {
			return hangUp
		}
	}
	return true
}

// once around: a line from the server, the screen, the keys
func (c *client) turn() (over, hangUp bool) {
	wait := 30 * time.Millisecond
	if c.watching() {
		wait = 2 * time.Millisecond
	}
	if got, ok := c.port.readLine(wait); ok {
		for _, l := range repair(got) {
			if l[0] != '~' {
				c.lastTalk = time.Now() // background video doesn't count as talk
			}
			if strings.HasPrefix(l, noCarrier) {
				c.closeMusic()
				c.closeRemote()
				logf("Line dropped")
				return true, false
			}
			if c.receive(l) {
				return true, true
			}
		}
	}
	c.up.pump()
	if c.up.busy() {
		c.lastTalk = time.Now()
	}
	for _, s := range []*screen{c.video, c.next} {
		if s != nil {
			s.poll()
		}
	}
	if c.watching() {
		c.video.draw()
		if c.video.done() {
			c.finishVideo()
		}
	}
	if c.music != nil {
		c.music.tick()
	}
	if c.remote != nil {
		c.remote.tick()
	}
	for more := true; more; {
		select {
		case k, ok := <-c.keys:
			if !ok {
				c.keys = nil // no more input
			} else if k.code == keyCtrlBracket { // hang up, as in telnet
				return true, true
			} else if c.remote != nil {
				c.remote.key(k)
			} else {
				c.key(k.code)
			}
		default:
			more = false
		}
	}
	if c.music != nil && !c.music.idle() {
		c.lastTalk = time.Now() // let the song end first
	}
	if !c.watching() && len(c.auto) > 0 && time.Since(c.lastTalk) > 3*time.Second {
		cmd := c.auto[0]
		c.auto = c.auto[1:]
		logf("> %s", cmd)
		if c.music == nil {
			c.up.send(cmd)
		} else if c.music.command(cmd); c.music.closed {
			c.closeMusic()
		}
		c.lastTalk = time.Now()
	}
	return false, false
}

// one line from the server; true when it hung up
func (c *client) receive(l string) bool {
	if c.mode.noisy && l[0] != '~' && looksLikeStream(l) {
		c.log("? " + l)
		l = "~" + l[1:]
	}
	if l[0] != '~' {
		if c.remote != nil {
			if !strings.HasSuffix(l, "> ") && !strings.HasSuffix(l, "$ ") {
				c.log("| " + l) // line noise
				return false
			}
			c.closeRemote() // the shell's prompt: the closing line got lost
		}
		if c.music != nil {
			if strings.TrimSpace(l) != ">" {
				c.log("| " + l) // line noise: not for the music screen
				return false
			}
			c.closeMusic() // the server's prompt: the closing line got lost
		}
		isPrompt := strings.TrimSpace(l) == ">"
		switch {
		case c.watching():
			if isPrompt {
				c.prompt = 1
			}
		case c.stopping && !isPrompt: // line noise: the server says nothing before it has stopped
			c.log("| " + l)
		case isPrompt && c.prompt == -1: // it is there already
			c.stopping, c.prompt = false, 0
		default:
			c.stopping, c.prompt = false, 0
			c.print(l)
		}
		return false
	}
	body, ok := open(l)
	if !ok || body == "" {
		if c.video != nil {
			c.video.bad++
		}
		if c.music != nil {
			c.music.bad++
		}
		if c.remote != nil {
			c.remote.bad++
		}
		return false
	}
	switch body[0] {
	case 'J':
		if c.music == nil {
			c.music = newJukebox(body, c.mode, c.up.send, c.log, c.synth)
		}
	case 'L', 'T', 'P', 'F', 'X', 'K':
		if c.music != nil {
			if !c.music.line(body) {
				c.closeMusic()
			}
		} else if body[0] == 'X' {
			fmt.Println(body[1:])
		}
	case 'V': // a full-screen program starts, or its screen starts over
		safely(func() {
			if c.remote == nil {
				c.remote = newRemoteScreen(body, c.mode, c.up)
			} else {
				c.remote.start(body)
			}
		})
	case 'U':
		if c.remote != nil {
			c.remote.line(body)
		}
	case 'Z':
		c.closeRemote()
	case 'Q':
		c.closeMusic()
		c.closeRemote()
		if c.watching() {
			c.video.finish()
			c.finishVideo()
		}
		logf("Server hung up")
		return true
	case 'B': // a video starts coming, in the background
		was := c.video
		if c.watching() {
			was = c.next
		}
		if was != nil && !was.started && was.header == body && was.received == 0 {
			return false // the line's second copy
		}
		c.leftover, c.stopping = false, false
		s := newScreen(c.synth, c.mode, c.log, c.again)
		if c.watching() { // one is playing: collect the next beside it
			if c.next != nil {
				c.next.close()
			}
			c.next = s
		} else {
			if c.video != nil {
				c.video.close()
			}
			c.video = s
		}
		s.line(body)
		if !c.startAt.IsZero() {
			s.line(fmt.Sprintf("G%d", max(1, int(time.Until(c.startAt).Seconds()*10))))
			c.startAt = time.Time{}
		}
	case 'E':
		c.stopping = false
		if c.video != nil {
			c.video.end()
		}
	default:
		if c.leftoverLine(body) {
			return false
		}
		if c.next != nil { // the one being collected
			c.next.line(body)
		} else if c.video != nil {
			c.video.line(body)
		} else if c.mode.noisy {
			// a video is coming and its header got lost; the lines until then are asked for later
			if wait, err := strconv.Atoi(body[1:]); body[0] == 'G' && err == nil {
				c.startAt = time.Now().Add(seconds(float64(wait) / 10))
			}
			if time.Since(c.headerAsked) > c.mode.patience() {
				c.headerAsked = time.Now()
				c.again("B")
			}
		}
	}
	return false
}

func (c *client) print(l string) {
	trimmed := strings.TrimSpace(l)
	switch {
	case len(l) > 1 && strings.HasSuffix(l, " ") && trimmed != "":
		fmt.Print(l) // a line ending in a space is a prompt: the cursor stays after it
	case l == ">":
		fmt.Print("> ")
	case trimmed == "":
		fmt.Println()
	default:
		fmt.Println(l)
	}
	c.secret = strings.HasSuffix(strings.ToLower(trimmed), "password:")
	c.log("| " + l)
}

// type a line, Enter sends it; q during a video stops it
func (c *client) key(k rune) {
	switch {
	case c.music != nil:
		c.music.key(k)
		if c.music.closed {
			c.closeMusic()
		}
	case c.watching():
		if k == 'q' || k == keyCtrlC {
			c.stopVideo()
		} else {
			c.video.key(k)
		}
	case k == keyCtrlC:
		fmt.Println("^C")
		c.up.sendNow("^C") // the server's shell stops the command
		c.input, c.secret = nil, false
	case k == keyEnter:
		fmt.Println()
		c.up.send(string(c.input))
		c.input, c.secret = nil, false
	case k == keyBackspace || k == keyDelete:
		if len(c.input) > 0 {
			c.input = c.input[:len(c.input)-1]
			fmt.Print("\b \b")
		}
	case k >= ' ' && k < 127 && len(c.input) < 60:
		// the line goes out whole, so a '+' in it can't look like the +++ escape
		c.input = append(c.input, byte(k))
		if c.secret {
			k = '*'
		}
		fmt.Print(string(k))
	}
}
