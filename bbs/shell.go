package main

// The BBS's remote shell: a command prompt on this computer (cmd on Windows, /bin/sh on a Mac).
//
// Each command line runs as its own command in the shell's current folder, so one that runs
// away can be stopped (^C kills it and everything it started). cd, X:, set NAME=value and
// exit are handled here so they last from one line to the next. While a command runs, lines
// the caller types go to its input. Output is cut to printable ASCII (the link carries nothing
// else) and paced to the line speed, so a long listing takes a while: ^C stops it.

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	onWindows   = runtime.GOOS == "windows"
	idleMinutes = 15 // a caller quiet this long is hung up on
)

func userName() string {
	if onWindows {
		return os.Getenv("USERNAME")
	}
	return os.Getenv("USER")
}

// the console standing in for the caller: what they type, what they would see
type consoleLine struct {
	lock  sync.Mutex
	typed []string
	eof   bool
}

func newConsoleLine() *consoleLine {
	c := &consoleLine{}
	go func() {
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			c.lock.Lock()
			c.typed = append(c.typed, in.Text())
			c.lock.Unlock()
		}
		c.lock.Lock()
		c.eof = true
		c.lock.Unlock()
	}()
	return c
}

func (c *consoleLine) send(s string) {
	s = strings.TrimRight(s, "\r")
	if len(s) > 1 && strings.HasSuffix(s, " ") {
		fmt.Print(s)
	} else {
		fmt.Println(s)
	}
}

func (c *consoleLine) readLine(wait time.Duration) (string, bool) {
	return waitLine(wait, func() (string, bool) {
		c.lock.Lock()
		defer c.lock.Unlock()
		if len(c.typed) > 0 {
			l := c.typed[0]
			c.typed = c.typed[1:]
			return l, true
		}
		return noCarrier, c.eof
	})
}

type shell struct {
	m   port
	cps float64 // pacing of what we send; 0 = none
	dir string
	env []string // what the caller set
}

// one line to the caller; false only if we were stopped
func (sh *shell) say(s string) bool {
	sh.m.send(s + "\r")
	if sh.cps > 0 {
		time.Sleep(seconds(float64(len(s)+1) / sh.cps))
	}
	return !stopped.Load()
}

// false when the session is over (the caller hung up, went quiet, or we were stopped)
func runShell(m port, cps float64) bool {
	home, _ := os.UserHomeDir()
	sh := &shell{m: m, cps: cps, dir: home}
	logf("Shell started for the caller")
	host, _ := os.Hostname()
	if !sh.say(clean("Command shell on "+host+" as "+userName()+".")) || !sh.say("nano, vim, claude: full screen (others: tty <command>)") || !sh.say("exit: back to the menu  ^C or Ctrl+C: stop a command") {
		return false
	}
	for {
		prompt := "$ "
		if onWindows {
			prompt = "> "
		}
		sh.say(clean(sh.dir) + prompt)
		l, ok := "", false
		for idle := time.Now(); !ok; {
			if stopped.Load() {
				return false
			}
			if time.Since(idle) > idleMinutes*time.Minute {
				sh.say(fmt.Sprintf("idle for %d minutes, goodbye", idleMinutes))
				logf("Shell: caller idle, hanging up")
				return false
			}
			l, ok = m.readLine(300 * time.Millisecond)
		}
		if strings.HasPrefix(l, noCarrier) {
			logf("Caller hung up")
			return false
		}
		cmd := strings.TrimSpace(l)
		if cmd == "" || cmd == "^C" {
			continue
		}
		logf("$ %s", cmd)
		if low := strings.ToLower(cmd); low == "exit" || low == "logout" {
			return sh.say("back to the BBS")
		}
		reply, handled := sh.builtin(cmd)
		if handled {
			if reply != "" && !sh.say(reply) {
				return false
			}
		} else if line, yes := needsTerminal(cmd); yes {
			if l, ok := m.(*link); !ok {
				sh.say("full-screen programs need the BBS client")
			} else if !sh.fullScreen(l, line) {
				return false
			}
		} else if !sh.exec(cmd) {
			return false
		}
	}
}

var (
	cdWindows = regexp.MustCompile(`(?i)^(?:cd|chdir)($|[\s\\./].*$)`)
	cdUnix    = regexp.MustCompile(`^cd($|\s.*$)`)
	cdSlashD  = regexp.MustCompile(`(?i)^\s*/d\s*`)
	driveOnly = regexp.MustCompile(`^([a-zA-Z]):$`)
	setVar    = regexp.MustCompile(`(?i)^set\s+([^=\s/][^=\s]*)=(.*)$`)
	exportVar = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(\S*)$`)
)

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// The commands that change the shell itself, and what they answer. False: run it as a command.
func (sh *shell) builtin(cmd string) (reply string, handled bool) {
	if onWindows {
		if g := cdWindows.FindStringSubmatch(cmd); g != nil {
			arg := unquote(cdSlashD.ReplaceAllString(g[1], ""))
			if arg == "" {
				return clean(sh.dir), true
			}
			to := arg
			if strings.HasPrefix(arg, `\`) && !strings.HasPrefix(arg, `\\`) {
				to = filepath.VolumeName(sh.dir) + arg
			} else if filepath.VolumeName(arg) == "" {
				to = filepath.Join(sh.dir, arg)
			}
			to, err := filepath.Abs(to)
			if err != nil || !isDir(to) {
				return "The system cannot find the path specified.", true
			}
			sh.dir = to
			return "", true
		}
		if g := driveOnly.FindStringSubmatch(cmd); g != nil {
			root := strings.ToUpper(g[1]) + `:\`
			if !isDir(root) {
				return "The system cannot find the drive specified.", true
			}
			sh.dir = root
			return "", true
		}
		if g := setVar.FindStringSubmatch(cmd); g != nil {
			sh.env = append(sh.env, g[1]+"="+g[2])
			return "", true
		}
		return "", strings.EqualFold(cmd, "cls")
	}
	if g := cdUnix.FindStringSubmatch(cmd); g != nil {
		arg := unquote(g[1])
		home, _ := os.UserHomeDir()
		to := arg
		switch {
		case arg == "" || arg == "~" || strings.HasPrefix(arg, "~/"):
			to = filepath.Join(home, strings.TrimPrefix(arg, "~"))
		case !filepath.IsAbs(arg):
			to = filepath.Join(sh.dir, arg)
		}
		if !isDir(to) {
			return clean("cd: " + arg + ": No such file or directory"), true
		}
		sh.dir = to
		return "", true
	}
	if g := exportVar.FindStringSubmatch(cmd); g != nil {
		sh.env = append(sh.env, g[1]+"="+strings.Trim(g[2], `"'`))
		return "", true
	}
	return "", cmd == "clear"
}

func unquote(s string) string { return strings.Trim(strings.TrimSpace(s), `"'`) }

// what a command printed and the caller hasn't got yet
type output struct {
	lock sync.Mutex
	data []byte
	last time.Time // when the last of it came
	open bool      // the command (or something it started) can still write
}

// A whole line, or what there is once it pauses. over: nothing more will come.
func (o *output) next(exited time.Time) (chunk string, ok, over bool) {
	o.lock.Lock()
	defer o.lock.Unlock()
	if nl := bytes.IndexByte(o.data, '\n'); nl >= 0 {
		chunk = string(o.data[:nl])
		o.data = o.data[nl+1:]
		return chunk, true, false
	}
	if len(o.data) > 0 && (!o.open || time.Since(o.last) > 700*time.Millisecond || len(o.data) > 400) {
		chunk = string(o.data)
		o.data = nil
		return chunk, true, false
	}
	// something it started may hold the pipe open: don't wait for that
	return "", false, len(o.data) == 0 && !exited.IsZero() && (!o.open || time.Since(exited) > time.Second)
}

// run one command line, relaying its output until it ends or the caller stops it
func (sh *shell) exec(cmd string) bool {
	c := shellCommand(cmd)
	c.Dir = sh.dir
	// no color escapes, please; later ones win over what the program itself has
	c.Env = append(append(append(os.Environ(), c.Env...), sh.env...), "NO_COLOR=1", "TERM=dumb")
	in, err := c.StdinPipe()
	if err != nil {
		return sh.say(clean("cannot run: " + err.Error()))
	}
	// a pipe of our own, not exec's: waiting for the command must not wait for what it left running
	r, w, err := os.Pipe()
	if err != nil {
		return sh.say(clean("cannot run: " + err.Error()))
	}
	defer r.Close()
	c.Stdout, c.Stderr = w, w
	err = c.Start()
	w.Close()
	if err != nil {
		return sh.say(clean("cannot run: " + err.Error()))
	}
	defer in.Close()

	out := &output{last: time.Now(), open: true}
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := r.Read(b)
			out.lock.Lock()
			out.data = append(out.data, b[:n]...)
			out.last = time.Now()
			out.open = err == nil
			out.lock.Unlock()
			if err != nil {
				return
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()

	blank := false
	var exited time.Time
	var result error
	newline := "\n"
	if onWindows {
		newline = "\r\n"
	}
	for {
		if exited.IsZero() {
			select {
			case result = <-done:
				exited = time.Now()
			default:
			}
		}
		// the caller: ^C stops it, other lines are its input
		l, ok := sh.m.readLine(0)
		switch {
		case stopped.Load() || ok && strings.HasPrefix(l, noCarrier):
			if exited.IsZero() {
				killTree(c.Process)
			}
			if !stopped.Load() {
				logf("Caller hung up")
			}
			return false
		case ok && strings.TrimSpace(l) == "^C":
			if exited.IsZero() {
				killTree(c.Process)
			}
			logf("  stopped by the caller")
			return sh.say("^C")
		case ok:
			in.Write([]byte(l + newline))
		}

		chunk, ok, over := out.next(exited)
		if over {
			break
		}
		if !ok {
			sleepMs(20)
			continue
		}
		if s := clean(chunk); s != "" {
			sh.say(s)
			blank = false
		} else {
			if !blank {
				sh.say(" ") // an empty line would not show at all
			}
			blank = true
		}
	}
	var code *exec.ExitError
	if errors.As(result, &code) {
		logf("  exit code %d", code.ExitCode())
	}
	return true
}

var escapes = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)?|\x1b.")

// printable ASCII only: tabs to spaces, a bare CR (progress bars) starts the line over
func clean(s string) string {
	s = escapes.ReplaceAllString(strings.TrimRight(s, "\r"), "")
	var b []byte
	for _, c := range s {
		switch {
		case c == '\r':
			b = b[:0]
		case c == '\t':
			b = append(b, ' ')
			for len(b)%8 != 0 {
				b = append(b, ' ')
			}
		case c >= ' ' && c <= '~':
			b = append(b, byte(c))
		case c < ' ' || c == 0xFEFF: // byte order mark
		default:
			b = append(b, ascii(c))
		}
	}
	o := strings.TrimRight(string(b), " ")
	if strings.HasPrefix(o, "~") { // '~' starts the BBS's own lines
		return " " + o
	}
	return o
}

func ascii(c rune) byte {
	switch c {
	case 0x2018, 0x2019: // curly quotes
		return '\''
	case 0x201C, 0x201D: // curly double quotes
		return '"'
	case 0x2013, 0x2014, 0x2500, 0x2550: // dashes, horizontal lines
		return '-'
	case 0x2502, 0x2551: // vertical lines
		return '|'
	case 0x00A0, 0x3000: // other spaces
		return ' '
	}
	if c >= 0x2500 && c <= 0x257F { // box drawing
		return '+'
	}
	if c >= 0xFF01 && c <= 0xFF5E { // full-width ASCII
		return byte(c - 0xFEE0)
	}
	return '?'
}
