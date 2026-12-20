package main

// Full-screen programs (nano, vim, claude, ...) in the remote shell.
//
// The server runs the program in a terminal of 80 x 24 and sends the caller its screen:
//   ~V  a screen starts: columns (2), rows (2), number of this start (1), program
//   ~U  changes: sequence (1), the last keys that came (1), code (screencoder.go)
//   ~Z  the program ended
// Lines that got damaged are asked for again like the video's; if one never comes, the client
// asks for a fresh start with !Z.
// The client sends what is typed in lines of their own: K, sequence (1), keys (see packKeys),
// checksum (2). It sends them again until a ~U line says they came.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const screenW, screenH = 80, 24

// when the last update goes again, after it was sent
var repeats = []time.Duration{time.Second, 3 * time.Second, 7 * time.Second}

// programs that take over the screen
var fullScreenPrograms = strings.Fields(`nano pico vim vi nvim view vimdiff emacs micro hx helix edit joe ne less more most man
	top htop btop atop watch claude codex gemini copilot aider lazygit tig gitui ranger nnn mc far yazi ssh telnet ftp sftp tmux screen
	sqlite3 mysql psql w3m lynx links`)

// and these only by themselves, without a script or command to run
var interactivePrograms = strings.Fields("python python3 py ipython node irb lua ghci powershell pwsh cmd bash sh zsh fish wsl")

var firstWord = regexp.MustCompile(`^\s*(?:"([^"]+)"|(\S+))\s*(.*)$`)

// whether a command line needs a terminal; "tty <command>" says so for any
func needsTerminal(line string) (command string, yes bool) {
	g := firstWord.FindStringSubmatch(line)
	if g == nil {
		return line, false
	}
	name := strings.ToLower(filepath.Base(strings.ReplaceAll(g[1]+g[2], `\`, "/")))
	if i := strings.LastIndexByte(name, '.'); i > 0 && slices.Contains([]string{"exe", "cmd", "bat", "com"}, name[i+1:]) {
		name = name[:i]
	}
	if name == "tty" && g[3] != "" {
		return g[3], true
	}
	return line, slices.Contains(fullScreenPrograms, name) || g[3] == "" && slices.Contains(interactivePrograms, name)
}

// ---------------------------------------------------------------- keys

// what a key line carries: printable characters as they are; ` and a letter for the others
var keyNames = map[string]string{"\x1b[A": "u", "\x1b[B": "d", "\x1b[C": "r", "\x1b[D": "l", "\x1b[H": "h", "\x1b[F": "e",
	"\x1b[5~": "p", "\x1b[6~": "n", "\x1b[3~": "k"}

func packKey(raw string) string {
	if strings.HasPrefix(raw, "\x1bO") && len(raw) == 3 {
		raw = "\x1b[" + raw[2:]
	}
	if n := keyNames[raw]; n != "" {
		return "`" + n
	}
	var sb strings.Builder
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == '`':
			sb.WriteString("``")
		case c < 32:
			sb.WriteString("`" + string(rune(c+64)))
		case c == 127:
			sb.WriteString("`?")
		case c > 127:
			fmt.Fprintf(&sb, "`x%02x", c)
		default:
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

func unpackKeys(s string, appKeys bool) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '`' || i+1 >= len(s) {
			sb.WriteByte(s[i])
			continue
		}
		i++
		switch c := s[i]; {
		case c == '`':
			sb.WriteByte('`')
		case c == '?':
			sb.WriteByte(127)
		case c == 'x' && i+2 < len(s):
			var b byte
			fmt.Sscanf(s[i+1:i+3], "%02x", &b)
			sb.WriteByte(b)
			i += 2
		case c >= '@' && c <= '_':
			sb.WriteByte(c - 64)
		default:
			for raw, n := range keyNames {
				if n == string(rune(c)) {
					if appKeys && strings.Contains("udrlhe", n) {
						raw = "\x1bO" + raw[2:]
					}
					sb.WriteString(raw)
				}
			}
		}
	}
	return sb.String()
}

func keyLine(seq int, keys string) string {
	body := "K" + num(seq, 1) + keys
	return body + checksum(body)
}

func readKeyLine(l string) (seq int, keys string, ok bool) {
	if len(l) < 4 || l[0] != 'K' || symbolValue[l[1]] < 0 || checksum(l[:len(l)-2]) != l[len(l)-2:] {
		return 0, "", false
	}
	return symbolValue[l[1]], l[2 : len(l)-2], true
}

// ---------------------------------------------------------------- server

// Runs a program for the caller until it ends; false if the caller is gone.
func (sh *shell) fullScreen(m *link, command string) bool {
	env := slices.DeleteFunc(append(os.Environ(), sh.env...), func(e string) bool { return strings.HasPrefix(e, "NO_COLOR=") })
	p, err := startPty(command, sh.dir, append(env, "TERM=xterm-256color", "COLORTERM="), screenW, screenH)
	if err != nil {
		return sh.say(clean("cannot run: " + err.Error()))
	}
	defer p.close()

	var lock sync.Mutex
	var last time.Time // when it last wrote
	term := newTerminal(screenW, screenH, func(s string) { p.in.Write([]byte(s)) })
	go func() {
		b := make([]byte, 1<<15)
		for {
			n, err := p.out.Read(b)
			lock.Lock()
			term.write(b[:n])
			last = time.Now()
			lock.Unlock()
			if err != nil {
				return
			}
		}
	}()

	name, _, _ := strings.Cut(command, " ")
	lastLine, again := "", len(repeats)
	var there *screenSync // what the caller sees
	starts, seq, keySeq, ackDue := 0, 0, 0, false
	start := func() bool {
		there, seq = newScreenSync(screenW, screenH), 0
		again = len(repeats)
		starts++
		return m.sayFirmly(seal("V" + num(screenW, 2) + num(screenH, 2) + num(starts, 1) + cleanTitle(filepath.Base(name))))
	}
	if !start() {
		return false
	}
	idle := time.Now()
	var ended, sent time.Time
	m.keys = true
	defer func() { m.keys = false }()
	for {
		// the caller's keys
		for {
			l, ok := m.peek()
			if !ok {
				break
			}
			if n, keys, ok := readKeyLine(l); ok {
				idle, ackDue = time.Now(), true
				if n == keySeq {
					keySeq = (keySeq + 1) & 63
					lock.Lock()
					app := term.appKeys
					lock.Unlock()
					p.in.Write([]byte(unpackKeys(keys, app)))
				}
			} else if strings.HasPrefix(l, "!Z") {
				logf("The caller asks for the whole screen again")
				if !start() {
					return false
				}
			}
		}
		if m.gone || stopped.Load() {
			logf("Caller hung up")
			return false
		}
		if time.Since(idle) > idleMinutes*time.Minute {
			logf("Shell: caller idle, hanging up")
			return false
		}
		select {
		case <-p.done:
			if ended.IsZero() {
				ended = time.Now()
			}
		default:
		}

		lock.Lock()
		want := term.clone()
		quiet := time.Since(last) > 40*time.Millisecond // it has finished drawing, most likely
		lock.Unlock()
		changed := !there.same(want)
		if !ended.IsZero() && time.Since(ended) > 300*time.Millisecond && (!changed || time.Since(ended) > 10*time.Second) {
			break
		}
		if !ackDue && (!changed || !quiet && time.Since(sent) < 250*time.Millisecond) {
			// Nothing follows the last line, so nothing shows the caller that it got lost: it goes
			// again a few times once the screen is still.
			if !changed && again < len(repeats) && time.Since(sent) > repeats[again] {
				again++
				if !m.say(lastLine) {
					return false
				}
				continue
			}
			sleepMs(10)
			continue
		}
		e := newRangeEncoder()
		there.update(e, want, func() bool { return e.size() >= 42 }) // half a second on the line
		lastLine, again = seal("U"+num(seq, 1)+num(keySeq, 1)+e.finish()), 0
		if !m.say(lastLine) {
			return false
		}
		seq, ackDue, sent = (seq+1)&63, false, time.Now()
	}
	return m.sayFirmly(seal("Z"))
}

// ---------------------------------------------------------------- client

type sentKeys struct {
	seq  int
	keys string
}

// The client's side: shows the screen and sends the keys.
type remoteScreen struct {
	*screenSync
	header  string
	mode    *lineMode
	up      *uplink
	updates *sequence
	shown   *grid // on the user's terminal
	draws   bool
	title   string
	bad     int

	typed   string     // not sent yet
	sent    []sentKeys // not confirmed yet
	sentAt  time.Time
	nextSeq int
	asked   time.Time // for a fresh start
}

func newRemoteScreen(body string, mode *lineMode, up *uplink) *remoteScreen {
	r := &remoteScreen{mode: mode, up: up, draws: isTerminal(os.Stdout)}
	if r.draws {
		onScreen.Store(true)
		fmt.Print("\x1b[?1049h\x1b[2J")
	}
	r.start(body)
	return r
}

// a ~V line: from a blank screen
func (r *remoteScreen) start(body string) {
	if body == r.header { // a copy
		return
	}
	r.header = body
	r.screenSync = newScreenSync(min(128, val(body, 1, 2)), min(64, val(body, 3, 2)))
	r.title = body[6:]
	r.shown = nil
	r.updates = newSequence("U", r.mode, func(key string) { r.up.send(resendRequest(key)) }, r.apply, func() {
		if time.Since(r.asked) > r.mode.patience() { // the screen is not right any more
			r.asked = time.Now()
			r.up.send("!Z")
		}
	})
}

func (r *remoteScreen) line(body string) {
	if !safely(func() {
		seq := val(body, 1, 1)
		r.confirm(val(body, 2, 1))
		r.updates.line(seq, (seq-r.updates.next)&63 < 32, body)
	}) {
		r.bad++
	}
}

func (r *remoteScreen) apply(body string) {
	r.update(newRangeDecoder(body[3:]), nil, nil)
}

// the server has the keys before number next
func (r *remoteScreen) confirm(next int) {
	for i, k := range r.sent {
		if (k.seq+1)&63 == next {
			r.sent = r.sent[i+1:]
			r.sentAt = time.Now()
			return
		}
	}
}

func (r *remoteScreen) key(k key) { r.typed += packKey(k.raw) }

// call often: sends keys, asks for lines again, draws
func (r *remoteScreen) tick() {
	r.updates.poll()
	if !r.up.busy() {
		switch {
		case r.typed != "" && len(r.sent) < 16:
			n := min(len(r.typed), 40)
			for n < len(r.typed) && n > 1 && strings.Contains(r.typed[max(0, n-3):n], "`") { // not inside an escape
				n--
			}
			k := sentKeys{r.nextSeq, r.typed[:n]}
			r.typed, r.nextSeq = r.typed[n:], (r.nextSeq+1)&63
			if len(r.sent) == 0 {
				r.sentAt = time.Now()
			}
			r.sent = append(r.sent, k)
			r.up.send(keyLine(k.seq, k.keys))
		case len(r.sent) > 0 && time.Since(r.sentAt) > r.mode.patience():
			r.sentAt = time.Now()
			r.up.send(keyLine(r.sent[0].seq, r.sent[0].keys)) // the server takes them in order
		}
	}
	if r.draws {
		r.draw()
	}
}

func (r *remoteScreen) draw() {
	tw, th := terminalSize()
	w, h := min(r.w, tw), min(r.h, th)
	var sb strings.Builder
	if r.shown == nil {
		sb.WriteString("\x1b[0m\x1b[2J")
		if th > r.h {
			hint := fmt.Sprintf(" %s  -  %s, %dx%d  -  Ctrl+] hangs up", r.title, r.mode.title, r.w, r.h)
			fmt.Fprintf(&sb, "\x1b[%d;1H\x1b[2m%s\x1b[0m", r.h+1, fit(hint, "", min(tw-1, r.w)))
		}
	}
	for y := range h {
		row := r.row(y)
		if r.shown != nil && slices.Equal(row, r.shown.row(y)) {
			continue
		}
		fmt.Fprintf(&sb, "\x1b[%d;1H", y+1)
		st := style(0)
		sb.WriteString(st.ansi())
		for _, c := range row[:w] {
			if c.ch == 0 {
				continue
			}
			if c.st != st {
				st = c.st
				sb.WriteString(st.ansi())
			}
			sb.WriteRune(c.ch)
		}
	}
	if sb.Len() == 0 && r.shown != nil && r.shown.x == r.x && r.shown.y == r.y && r.shown.cursor == r.cursor {
		return
	}
	cursor := "l"
	if r.cursor {
		cursor = "h"
	}
	fmt.Printf("\x1b[?25l%s\x1b[0m\x1b[%d;%dH\x1b[?25%s", sb.String(), min(r.y+1, th), min(r.x+1, tw), cursor)
	r.shown = r.grid.clone()
}

func (r *remoteScreen) close() {
	if r.draws {
		fmt.Print("\x1b[0m\x1b[?25h\x1b[?1049l")
		onScreen.Store(false)
	}
}
