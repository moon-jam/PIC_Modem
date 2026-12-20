package main

import (
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func screenText(g *grid) string {
	var l []string
	for y := range g.h {
		l = append(l, g.text(y))
	}
	return strings.TrimRight(strings.Join(l, "\n"), "\n")
}

func TestTerminal(t *testing.T) {
	answer := ""
	for _, c := range []struct{ in, want string }{
		{"hello\r\nworld", "hello\nworld"},
		{"abcdefghijXY", "abcdefghij\nXY"},
		{"1\r\n2\r\n3\r\n4\r\n5", "2\n3\n4\n5"},
		{"aaa\x1b[1;2Hb\x1b[3;3Hc", "aba\n\n  c"},
		{"abcdef\x1b[1;3H\x1b[K", "ab"},
		{"abcdef\x1b[1;3H\x1b[2P", "abef"},
		{"abcdef\x1b[1;3H\x1b[2@x", "abx cdef"},
		{"1\r\n2\r\n3\x1b[2;3r\x1b[2;1H\x1b[L", "1\n\n2"},
		{"1\r\n2\r\n3\x1b[2;3r\x1b[2;1H\x1b[M", "1\n3"},
		{"main\x1b[?1049hother\x1b[?1049l", "main"},
		{"\x1b]0;title\x07x\x1b(0qqx\x1b(By", "x\u2500\u2500\u2502y"},
		{"\u591c\u306b\x1b[1;2Hz", " z\u306b"},
		{"\x1b[1;31mred\x1b[6n", "red"},
	} {
		term := newTerminal(10, 4, func(s string) { answer = s })
		for _, b := range []byte(c.in) { // in pieces, as it may come
			term.write([]byte{b})
		}
		if got := screenText(term.grid); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
	if answer != "\x1b[1;4R" {
		t.Errorf("cursor report %q", answer)
	}
	term := newTerminal(10, 1, nil)
	term.write([]byte("\x1b[1;38;5;196mA\x1b[0;44mB\x1b[38;2;250;250;250;7mC"))
	if r := term.row(0); r[0].st != styleBold|style(0).with(10, 0) || r[1].st != style(0).with(0, 5) || r[2].st != styleReverse|style(0).with(16, 5) {
		t.Errorf("styles %v %v %v", r[0].st, r[1].st, r[2].st)
	}
}

// screens of all sorts through the coder: the other side has to end up with the same
func TestScreenCoding(t *testing.T) {
	a, b := newScreenSync(80, 24), newScreenSync(80, 24)
	term := newTerminal(80, 24, func(string) {})
	words := strings.Fields("the quick brown fox error: cannot open file main.go \u591c\u306b\u99c6\u3051\u308b \u2500\u2500\u2500\u2500 func return 1234 [x] \u2502 ~~ C:\\Users")
	for i := range 400 {
		var sb strings.Builder
		for range rand.IntN(6) {
			switch rand.IntN(7) {
			case 0:
				sb.WriteString("\x1b[" + num10(rand.IntN(24)+1) + ";" + num10(rand.IntN(80)+1) + "H")
			case 1:
				sb.WriteString("\x1b[" + num10(30+rand.IntN(8)) + "m")
			case 2:
				sb.WriteString("\x1b[K")
			case 3:
				sb.WriteString("\r\n\n")
			case 4:
				sb.WriteString("\x1b[0m")
			default:
				for range rand.IntN(12) {
					sb.WriteString(words[rand.IntN(len(words))] + " ")
				}
			}
		}
		if i%50 == 49 {
			sb.WriteString("\x1b[2J")
		}
		term.write([]byte(sb.String()))
		for n := 0; !a.same(term.grid); n++ {
			e := newRangeEncoder()
			a.update(e, term.grid, func() bool { return e.size() >= 42 })
			b.update(newRangeDecoder(e.finish()), nil, nil)
			if !b.same(a.grid) {
				t.Fatalf("step %d: the two sides differ", i)
			}
			if n > 200 {
				t.Fatalf("step %d: no end", i)
			}
		}
	}
}

func num10(n int) string {
	return strings.TrimLeft(string([]byte{byte('0' + n/10), byte('0' + n%10)}), "0")
}

func TestKeyLines(t *testing.T) {
	all := "a`+ \x01\x1b\x7f\r\u00e9\x1b[A\x1b[5~\x1b[1;5C"
	packed := ""
	for _, k := range []string{"a", "`", "+", " ", "\x01", "\x1b", "\x7f", "\r", "\xc3", "\xa9", "\x1bOA", "\x1b[5~", "\x1b[1;5C"} {
		packed += packKey(k)
	}
	seq, keys, ok := readKeyLine(keyLine(5, packed))
	if !ok || seq != 5 || unpackKeys(keys, false) != all {
		t.Errorf("%v %d %q -> %q", ok, seq, packed, unpackKeys(keys, false))
	}
	if unpackKeys("`u`h", true) != "\x1bOA\x1bOH" {
		t.Error("application keys")
	}
	for _, c := range []struct {
		in, out string
		yes     bool
	}{{"nano a.txt", "nano a.txt", true}, {`"C:\x y\Nano.EXE" b`, `"C:\x y\Nano.EXE" b`, true}, {"python", "python", true}, {"python a.py", "python a.py", false},
		{"dir", "dir", false}, {"tty dir /p", "dir /p", true}, {"claude", "claude", true}, {"", "", false}} {
		if out, yes := needsTerminal(c.in); out != c.out || yes != c.yes {
			t.Errorf("%q: %q %v", c.in, out, yes)
		}
	}
}

// type a key line after line into what runs, as a person would
func (k *call) keys(s string) {
	for _, r := range s {
		k.c.remote.key(key{r, string(r)})
	}
}

func (k *call) screenHas(s string) func() bool {
	return func() bool { return k.c.remote != nil && strings.Contains(screenText(k.c.remote.grid), s) }
}

func (k *call) openShell() {
	k.until(20, k.showed("> "))
	k.typeLine("4")
	k.until(10, func() bool { return k.c.secret })
	k.typeLine("open sesame")
	k.ok(k.until(20, k.showed("Command shell on")), "the shell opens")
	k.until(20, func() bool { return len(k.text) > 0 && strings.HasSuffix(k.text[len(k.text)-1], "> ") })
}

// nano over the line, with the errors of the real one: write a file and save it
func TestNano(t *testing.T) {
	if _, err := exec.LookPath("nano"); err != nil {
		t.Skip("no nano here")
	}
	k := dial(t, &args{midi: "testdata/midi", password: "open sesame"})
	k.openShell()
	k.line.lock.Lock()
	k.line.errors = 2.0 / 1320
	k.line.lock.Unlock()
	dir := t.TempDir() // too long a path to type
	os.Setenv("NOTES", dir)
	file := filepath.Join(dir, "note.txt")
	typed := "nano %NOTES%/note.txt"
	if !onWindows {
		typed = "nano $NOTES/note.txt"
	}
	start := time.Now()
	k.typeLine(typed)
	k.ok(k.until(40, k.screenHas("Exit")), "nano is there after %.1f s", time.Since(start).Seconds())
	t.Logf("\n%s", screenText(k.c.remote.grid))
	start = time.Now()
	k.keys("Hello from the PIC modem\rsecond line")
	k.ok(k.until(30, k.screenHas("second line")), "typing shows; 36 keys in %.1f s", time.Since(start).Seconds())
	k.keys("\x0f\r\x18") // write out, yes to the name, exit
	k.ok(k.until(40, func() bool { return k.c.remote == nil }), "and it ends")
	b, err := os.ReadFile(file)
	k.ok(err == nil && strings.ReplaceAll(string(b), "\r", "") == "Hello from the PIC modem\nsecond line\n", "the file: %q", b)
	k.text = nil
	k.until(15, k.showed("> "))
	k.typeLine("echo still here")
	k.ok(k.until(15, k.showed("still here")), "the shell goes on")
}
