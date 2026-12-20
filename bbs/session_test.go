package main

// The real server session and the real client over a simulated line, with a silent synth that
// records what it is told. Takes a few minutes: go test -short skips these.

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type recorder struct {
	lock   sync.Mutex
	t      []time.Time
	msg    []int
	closed bool
}

func (r *recorder) send(m int) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.t, r.msg = append(r.t, time.Now()), append(r.msg, m)
}

func (r *recorder) close() { r.closed = true }

// the notes started, when, and how many still sound
func (r *recorder) notes() (at []time.Time, pitch []int, sounding int) {
	r.lock.Lock()
	defer r.lock.Unlock()
	for i, m := range r.msg {
		switch m & 0xF0 {
		case 0x90:
			at, pitch = append(at, r.t[i]), append(pitch, m>>8&127)
			sounding++
		case 0x80:
			sounding--
		}
	}
	return
}

func (r *recorder) volume() (v int) {
	r.lock.Lock()
	defer r.lock.Unlock()
	for _, m := range r.msg {
		if m&0xF0 == 0xB0 {
			v = m >> 16
		}
	}
	return
}

type call struct {
	t        *testing.T
	c        *client
	srv      *server
	text     []string // what the client was shown
	synth    *recorder
	garble   func(string) string
	garbleUp func(string) string // what the client sends
	scores   []score             // what the synths were opened for
	line     *fakePort           // the client's end
	printed  []string            // on its terminal
	came     []arrival
}

// the port as the client sees it: lines can be damaged on the way
type noisyPort struct {
	port
	call *call
}

func (p noisyPort) send(s string) {
	if p.call.garbleUp != nil {
		s = p.call.garbleUp(s)
	}
	p.port.send(s)
}

func (p noisyPort) readLine(wait time.Duration) (string, bool) {
	l, ok := p.port.readLine(wait)
	if ok && p.call.garble != nil {
		l = p.call.garble(l)
	}
	if ok {
		p.call.came = append(p.call.came, arrival{time.Now(), l})
	}
	if ok && l[0] != '~' {
		p.call.text = append(p.call.text, l)
	}
	return l, ok
}

type arrival struct {
	at   time.Time
	line string
}

func dial(t *testing.T, a *args) *call {
	if testing.Short() {
		t.Skip("runs at the speed of the line")
	}
	t.Parallel()
	a.fps = 5
	if a.mode == nil {
		a.mode = v23
	}
	lib, err := newLibrary(a)
	if err != nil {
		t.Fatal(err)
	}
	tune, prog, err := midiNotes("testdata/midi/1 Short.mid", timing{})
	if err != nil {
		t.Fatal(err)
	}
	all, err := readArrangement("testdata/midi/1 Short.mid", 0)
	if err != nil {
		t.Fatal(err)
	}
	p := makePlan(demoClip(20), tune, prog, size{16, 12, 5}, a.mode.planCps())
	snd := allParts(all, 20)
	gmScore := *snd.score
	gmScore.gm = true
	gm := gmScore.line()
	if a.mode.noisy {
		p = snd.plan(demoClip(20), size{16, 12, 5}, a.mode.planCps())
	}
	if a.size != "" {
		if p, gm, err = prepare(a); err != nil {
			t.Fatal(err)
		}
	}
	srv := &server{mode: a.mode, plan: p, gm: gm, lib: lib, shell: a.password != "", password: a.password}
	ours, theirs := fakeLine(a.mode)
	go func() {
		l := &link{port: ours, mode: a.mode}
		srv.session(l)
		l.background = nil
		l.sayFirmly(seal("Q"))
		ours.hangUp()
	}()
	k := &call{t: t, srv: srv, line: theirs}
	k.c = newClient(noisyPort{theirs, k}, a.mode, a, func(s string) {
		if l, ok := strings.CutPrefix(s, "| "); ok {
			k.printed = append(k.printed, l)
		}
	})
	k.c.synth = func(sc score) (synth, error) {
		k.scores = append(k.scores, sc)
		return &recorder{}, nil // k.synth is the music section's
	}
	t.Cleanup(func() { k.c.closeAll(); theirs.hangUp() })
	return k
}

// the client's loop, until f or the time is over
func (k *call) until(secs float64, f func() bool) bool {
	k.t.Helper()
	for end := time.Now().Add(seconds(secs)); !f(); {
		if time.Now().After(end) {
			return false
		}
		if over, _ := k.c.turn(); over {
			return f()
		}
	}
	return true
}

func (k *call) pass(secs float64) { k.until(secs, func() bool { return false }) }

func (k *call) ok(good bool, format string, a ...any) {
	k.t.Helper()
	if good {
		k.t.Logf("ok: "+format, a...)
	} else {
		k.t.Errorf("FAILED: "+format, a...)
	}
}

func (k *call) typeLine(s string) {
	for _, c := range s + "\r" {
		k.c.key(c)
	}
}

func (k *call) showed(s string) func() bool {
	return func() bool { return slices.ContainsFunc(k.text, func(l string) bool { return strings.Contains(l, s) }) }
}

// opens the music section; the number of a song by its name
func (k *call) openMusic() (*jukebox, func(string) int) {
	k.until(20, k.showed("> "))
	k.typeLine("5")
	if !k.until(10, func() bool { return k.c.music != nil }) {
		k.t.Fatal("the music section does not open")
	}
	k.c.music.openSynth = func(score) (synth, error) { k.synth = &recorder{}; return k.synth, nil }
	songs := k.srv.lib.scan()
	return k.c.music, func(name string) int {
		return 1 + slices.IndexFunc(songs, func(s *song) bool { return s.name == name })
	}
}

func (k *call) playing(n int) func() bool {
	return func() bool { j := k.c.music; return j.playing == n && j.asked == "" && j.player != nil }
}

func TestMusicList(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	k.until(20, k.showed("h help"))
	k.ok(k.showed("5 music (9 MIDI songs)")(), "the menu shows the songs")
	j, _ := k.openMusic()
	k.ok(k.until(30, func() bool { return !slices.Contains(j.items, nil) }), "the whole list arrives")
	for i, s := range k.srv.lib.scan() {
		k.ok(j.items[i] != nil && j.items[i].name == s.name, "%d %s", i+1, s.name)
	}
	j.key(keyDown)
	screen := j.render(72, 10)
	for _, l := range strings.Split(screen, "\r\n") {
		w := 0
		for _, c := range escapes.ReplaceAllString(l, "") {
			w += columns(c)
		}
		k.ok(w <= 72, "%2d columns: %s", w, escapes.ReplaceAllString(l, ""))
	}
	k.text = nil
	j.key('q')
	k.c.closeMusic()
	k.ok(k.until(15, k.showed("> ")), "Q: the BBS prompt returns")
	k.typeLine("3 hello")
	k.ok(k.until(15, k.showed("hello")), "the BBS still works")
	k.text = nil
	k.typeLine("2")
	k.ok(k.until(15, k.showed(time.Now().Format("2006-01-02"))), "the time")
}

// the video only goes out in the background while nothing else uses the line, and then slowly
func TestBackgroundIsPolite(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	k.until(20, k.showed("> "))
	k.pass(7)
	k.typeLine("2")
	k.pass(14)
	var last, busy time.Time // the last line of the conversation; when the last one was through
	stream, share, n := 0.0, 0.0, 0
	for _, a := range k.came {
		took := seconds(float64(len(a.line)+1) / v23.down)
		if a.line[0] != '~' {
			last, busy = a.at, time.Time{}
			continue
		}
		n++
		if !strings.HasPrefix(a.line, "~B") && a.at.Sub(last) < backgroundQuiet {
			t.Errorf("a line of video %.1f s after the last word", a.at.Sub(last).Seconds())
		}
		if !busy.IsZero() && a.line[1] != 'B' {
			stream += took.Seconds()
			share += a.at.Sub(busy).Seconds()
		}
		busy = a.at
	}
	k.ok(n > 6 && stream/share < 0.65, "%d background lines, using %.0f%% of the line", n, 100*stream/share)
}

func TestMusicPlays(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	j, number := k.openMusic()
	for _, name := range []string{"1 Short", "10 Rest", "sub/C+++ test"} {
		n := number(name)
		s := k.srv.lib.scan()[n-1]
		asked := time.Now()
		j.play(n)
		stalled := false
		k.until(20, k.playing(n))
		done := k.until(s.length+15, func() bool { stalled = stalled || j.player.isStalled(); return j.player.isDone() })
		at, pitch, sounding := k.synth.notes()
		k.ok(done && len(at) == len(s.music.notes) && !stalled && sounding == 0, "%s: %d of %d notes, no stall, none left sounding", name, len(at), len(s.music.notes))
		if len(at) != len(s.music.notes) {
			continue
		}
		worst := 0.0
		var want []int
		for i, q := range s.music.notes {
			worst = math.Max(worst, math.Abs(at[i].Sub(at[0]).Seconds()-(q.Start-s.music.notes[0].Start)))
			want = append(want, q.Pitch)
		}
		slices.Sort(want)
		slices.Sort(pitch)
		k.ok(slices.Equal(want, pitch) && worst < 0.04, "%s: right pitches, at most %.0f ms off; starts %.1f s after asking", name, worst*1000, at[0].Sub(asked).Seconds())
	}
	n := number("11 Dense") // more than the line can carry at once: it has to wait first
	j.play(n)
	k.until(20, k.playing(n))
	wait, stalled := -j.player.position(), false
	k.until(90, func() bool { stalled = stalled || j.player.isStalled(); return j.player.hasAll() })
	k.ok(!stalled, "a dense song waits %.0f s, then does not stall", wait)
	k.ok(k.until(120, func() bool { return k.c.video != nil && k.c.video.received == k.srv.plan.frames }), "the video goes on arriving in the background")
}

func TestMusicControls(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	j, number := k.openMusic()
	rest, short, dense := number("10 Rest"), number("1 Short"), number("11 Dense")
	j.play(rest)
	k.until(20, func() bool { return k.playing(rest)() && j.player.hasAll() })
	k.until(20, func() bool { return j.player.position() > 1 })
	j.key(' ')
	before, _, sounding := k.synth.notes()
	pos := j.player.position()
	k.pass(2)
	after, _, _ := k.synth.notes()
	k.ok(len(before) == len(after) && sounding == 0 && j.player.position() == pos, "pause: silent, and the position stays")
	j.key(' ')
	k.pass(1)
	k.ok(math.Abs(j.player.position()-pos-1) < 0.2, "resume goes on from there")
	pos = j.player.position()
	j.key(keyRight)
	k.ok(math.Abs(j.player.position()-pos-10) < 0.2, "10 s ahead")
	j.key(keyLeft)
	k.ok(math.Abs(j.player.position()-pos) < 0.2, "10 s back")
	j.key('-')
	k.ok(k.synth.volume() == 93 && musicVolume == 90, "quieter: %d%%", musicVolume)
	j.key('+')
	k.until(5, func() bool { return j.player.position() > 3.2 })
	j.key('p')
	k.ok(j.player.position() < 0.2, "P later in a song: back to its start")
	was := k.synth
	j.key('s')
	_, _, sounding = was.notes()
	k.ok(j.player == nil && was.closed && sounding == 0, "stop")

	j.play(short)
	k.pass(0.2)
	j.key('s')
	k.pass(6)
	k.ok(j.player == nil, "stop before the song came: it does not start")
	j.key('n')
	k.ok(k.until(15, k.playing(short+1)), "N: the song after it")
	j.key('n')
	j.key('n')
	k.ok(k.until(15, k.playing(dense)), "N twice: two songs on")
	j.key('p')
	k.ok(k.until(15, k.playing(rest)), "P early in a song: the one before")

	j.play(number("broken"))
	k.until(15, func() bool { return j.asked == "" })
	k.ok(strings.Contains(j.message, "damaged"), "damaged file: %s", j.message)
	drums := number("drums only")
	j.key('n')
	k.ok(k.until(15, k.playing(drums)), "N goes on from there; a drums-only file plays")
	plusses := number("sub/C+++ test")
	j.key('n')
	k.ok(k.until(15, k.playing(plusses)), "N skips files that can't be played")

	j.key('r')
	was = k.synth
	k.until(20, func() bool { at, _, _ := was.notes(); return len(at) >= 20 })
	at, _, _ := was.notes()
	k.ok(len(at) >= 20 && k.synth == was, "repeat this song")
	j.key('r')
	k.ok(k.until(20, k.playing(number("夜に駆ける"))), "repeat all goes on to the next")
	j.key('r')
}

func TestDamagedLine(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	j, number := k.openMusic()
	n, lines := number("11 Dense"), 0
	k.garble = func(l string) string {
		if strings.HasPrefix(l, "~P") {
			if lines++; lines == 3 {
				return l[:12] + "#" + l[13:]
			}
		}
		return l
	}
	j.play(n)
	k.until(20, k.playing(n))
	k.until(90, func() bool { return j.player.hasAll() })
	want := len(k.srv.lib.scan()[n-1].music.notes)
	k.ok(j.player.count() == want && j.bad == 1 && j.lost == 0, "one damaged line is sent again: %d of %d notes", j.player.count(), want)

	// a line that never gets through: the song goes on without it
	lines = 0
	stuck := ""
	k.garble = func(l string) string {
		if strings.HasPrefix(l, "~P") {
			if lines++; lines == 3 {
				stuck = l[:3]
			}
			if stuck != "" && strings.HasPrefix(l, stuck) {
				return l[:12] + "#" + l[13:]
			}
		}
		return l
	}
	j.play(n)
	k.until(20, func() bool { return k.playing(n)() && j.player.count() < want })
	k.until(90, func() bool { return j.player.hasAll() })
	k.ok(j.player.count() > 0 && j.player.count() < want && j.lost == 1, "one that never gets through: %d of %d notes", j.player.count(), want)
}

// The errors measured on the real V.23 line: 2 characters in 1320. With a real video:
// BBS_VIDEO=x.mp4 BBS_MUSIC=x.mid go test -run BadLine -v
func TestBadLine(t *testing.T) {
	music := "testdata/midi/1 Short.mid"
	if m := os.Getenv("BBS_MUSIC"); m != "" {
		music = m
	}
	k := dial(t, &args{midi: "testdata/midi", size: "28x21", video: os.Getenv("BBS_VIDEO"), music: music})
	k.line.lock.Lock()
	k.line.errors = 2.0 / 1320
	k.line.lock.Unlock()
	k.until(10, k.showed("h help"))
	start := time.Now()
	for try := 0; try < 5 && !k.c.watching(); try++ {
		k.typeLine("1")
		k.until(15, k.c.watching)
	}
	s := k.c.video
	if s == nil {
		t.Fatal("no video")
	}
	k.t.Logf("%.0f s after choosing it, it starts in %.0f s", time.Since(start).Seconds(), -s.player.position())
	waits, longest, since := 0, 0.0, time.Time{}
	k.ok(k.until(600, func() bool {
		if s.waiting && since.IsZero() {
			waits, since = waits+1, time.Now()
		} else if !s.waiting {
			since = time.Time{}
		} else {
			longest = max(longest, time.Since(since).Seconds())
		}
		return s.done()
	}), "the video plays to the end, %.0f s after choosing it", time.Since(start).Seconds())
	k.ok(longest < 15, "it had to wait %d times, at most %.1f s", waits, longest)
	k.ok(s.bad > 0 && s.lost == 0 && s.received == s.frames && s.notes == k.srv.plan.notes, "%s", s.summary())
	for _, l := range k.printed {
		k.ok(!strings.Contains(l, "~") && !looksLikeStream(l), "on the screen: %s", l)
	}
}

func TestShellOverTheLine(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi", password: "open sesame"})
	k.until(20, k.showed("> "))
	k.typeLine("4")
	k.until(10, func() bool { return k.c.secret })
	k.ok(k.c.secret, "the password shows as stars")
	k.typeLine("wrong")
	k.ok(k.until(15, k.showed("wrong password")), "a wrong password is refused")
	k.until(10, func() bool { return k.c.secret })
	k.typeLine("open sesame")
	k.ok(k.until(20, k.showed("Command shell on")), "the right one opens the shell")
	prompt := func() bool {
		l := k.text[max(0, len(k.text)-1):]
		return len(l) == 1 && (strings.HasSuffix(l[0], "> ") || strings.HasSuffix(l[0], "$ "))
	}
	waiting := true
	step := func(cmd, want string) {
		if waiting { // a line typed before the prompt goes to the command that still runs
			k.until(20, prompt)
		}
		waiting = !strings.HasSuffix(want, "?")
		k.text = nil
		k.typeLine(cmd)
		k.ok(k.until(25, k.showed(want)), "%s -> %s", cmd, want)
	}
	step("echo one& echo two", "two")
	step("nosuchcommand", "not")
	if onWindows {
		step("set FOO=b a r", "> ")
		step("echo [%FOO%]", "[b a r]")
		step(`cd \Windows`, `:\Windows> `)
		step("cd System32", `:\Windows\System32> `)
		step("cd nowhere", "cannot find the path")
		step("set /p X=name? & call echo hi %^X%", "name?")
		step("Ann", "hi Ann")
		k.until(20, prompt)
		k.text = nil
		k.typeLine("ping -n 60 127.0.0.1")
		k.until(15, k.showed("Pinging"))
	} else {
		step("export FOO=bar", "$ ")
		step("echo [$FOO]", "[bar]")
		step("cd /usr", "/usr$ ")
		k.until(20, prompt)
		k.text = nil
		k.typeLine("echo Pinging; sleep 60")
		k.until(15, k.showed("Pinging"))
	}
	k.text = nil
	start := time.Now()
	k.c.key(keyCtrlC)
	k.ok(k.until(20, k.showed("^C")) && time.Since(start) < 15*time.Second, "Ctrl+C stops a command")
	step("exit", "back to the BBS")
	k.text = nil
	k.typeLine("q")
	k.ok(k.until(10, k.showed("Bye")), "q")
}

func TestVideoOverTheLine(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	k.until(20, k.showed("> "))
	k.typeLine("1")
	k.ok(k.until(60, func() bool { return k.c.watching() }), "the video starts")
	s := k.c.video
	k.ok(k.until(60, func() bool { return s.done() }), "and ends")
	k.ok(s.received == k.srv.plan.frames && s.bad+s.lost == 0, "%s", s.summary())
	for i, pic := range k.srv.plan.pictures {
		if !samePicture(s.shown[2*i].pic, pic) { // every other one is made up
			k.t.Fatalf("frame %d is wrong", i)
		}
	}
}

// the PIC takes 64 characters and sends them at 75 bit/s; more than that has to wait
func TestUplinkWaitsForRoom(t *testing.T) {
	near, far := fakeLine(v23)
	u := &uplink{port: far, cps: v23.up}
	long := strings.Repeat("x", 50)
	u.send(long)
	u.send(long)
	u.send("y")
	if len(u.queue) != 2 {
		t.Errorf("%d lines wait, want 2", len(u.queue))
	}
	u.sendNow("^C")
	if len(u.queue) != 0 {
		t.Error("^C has to wait")
	}
	if l, ok := near.readLine(10 * time.Second); !ok || l != long {
		t.Errorf("got %q", l)
	}
	if l, ok := near.readLine(2 * time.Second); !ok || l != "^C" {
		t.Errorf("got %q", l)
	}
}

func TestRepair(t *testing.T) {
	a, b := seal("W0000"+strings.Repeat("k", 30)), seal("M0Z0000abc")
	for _, c := range [][]string{
		{a, a}, {"plain text", "plain text"}, {"a~b", "a~b"}, {"> " + a, "> ", a}, {a + "x" + b, a + "x", b}, {a + b, a, b},
		{"?" + a[1:], a}, {"#" + b[1:], b}, {"W", "W"}, {"~", "~"},
	} {
		if got := repair(c[0]); !slices.Equal(got, c[1:]) {
			t.Errorf("%q: %q", c[0], got)
		}
	}
}

func TestKeys(t *testing.T) {
	bytes, keys := make(chan byte, 99), make(chan key, 99)
	go parseKeys(bytes, keys)
	for _, b := range []byte("a\x1b[A\x1b[6~\x1bOD\x1b[1;5C\r\x7f\x03\x1d") {
		bytes <- b
	}
	bytes <- 27
	var got []rune
	raw := ""
	for range 10 {
		select {
		case k := <-keys:
			got = append(got, k.code)
			raw += k.raw
		case <-time.After(time.Second):
		}
	}
	want := []rune{'a', keyUp, keyPageDown, keyLeft, keyRight, keyEnter, keyDelete, keyCtrlC, keyCtrlBracket, keyEscape}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if raw != "a\x1b[A\x1b[6~\x1bOD\x1b[1;5C\r\x7f\x03\x1d\x1b" {
		t.Errorf("bytes %q", raw)
	}
}

func TestSynthPitch(t *testing.T) {
	for ch, pitch := range []int{69, 45} { // A4 on the pulse voice, A2 on the triangle
		pcm := renderSong([]note{{0, 1, pitch, 100, ch}}, tuneAndBass(0))
		ups := 0
		for i := 1; i < synthRate/5; i++ { // before the vibrato
			if pcm[i-1] < 128 && pcm[i] >= 128 {
				ups++
			}
		}
		want := 440 * math.Pow(2, float64(pitch-69)/12) / 5
		if math.Abs(float64(ups)-want) > 2 {
			t.Errorf("channel %d: %d waves in 0.2 s, want %.0f", ch, ups, want)
		}
	}
}

func TestMidiTiming(t *testing.T) {
	for _, c := range []struct {
		when  timing
		start float64
	}{{timing{first: -1}, 0}, {timing{first: 1}, 1}, {timing{2.5, true}, 2.5}} {
		n, _, err := midiNotes("testdata/midi/1 Short.mid", c.when)
		if err != nil || math.Abs(n[0].Start-c.start) > 1e-9 {
			t.Errorf("%+v: first note at %v, %v", c.when, n[0].Start, err)
		}
	}
}

// a riff that sits higher and has more notes is not the tune, and comes down for the bass
func TestTuneIsNotTheRiff(t *testing.T) {
	f := &midiFile{}
	tune := []int{63, 65, 66, 68, 70, 75, 73, 70, 63, 70, 68, 66, 65, 63, 65, 66, 68, 70, 68, 66, 65, 63, 65, 66, 65, 63, 62, 65}
	for i := range 200 {
		f.notes = append(f.notes, note{float64(i) * .5, .4, tune[i%len(tune)], 90, 3})
	}
	for i := range 400 {
		f.notes = append(f.notes, note{float64(i) * .25, .2, []int{63, 63, 75, 75, 73, 75}[i%6], 90, 1})
	}
	if ch := tuneful(f.notes, 0); ch != 3 {
		t.Errorf("channel %d is the tune, want 3", ch)
	}
	if b := bassLine(f, 3); len(b) != 400 || b[0].Pitch != 39 {
		t.Errorf("%d notes of bass from %+v", len(b), b[0])
	}
}

// the video with all the music's instruments
func TestBandVideo(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	k.until(20, k.showed("> "))
	k.ok(k.showed("6 Bad Apple!! with real instruments")(), "the menu offers it")
	k.typeLine("6")
	k.ok(k.until(30, k.c.watching), "it starts")
	s := k.c.video
	k.ok(k.until(60, func() bool { return s.done() }), "and ends")
	at, _, sounding := s.player.synth.(*recorder).notes()
	want := len(k.srv.plan.pictures)
	k.ok(s.band && s.received == want && s.notes == k.srv.plan.notes && len(at) == s.notes && sounding == 0, "%s", s.summary())
	k.ok(len(k.scores) >= 3 && !k.scores[1].gm && k.scores[2].gm && k.scores[1].bass == 1<<1, "first for the chip, then the MIDI synth: %+v", k.scores)
}

func TestArrangement(t *testing.T) {
	// two channels, an instrument change, the pedal, volumes, a doubled note and drums
	track := []byte{
		0, 0xC0, 5, 0, 0xC1, 40, 0, 0xB1, 7, 50, 0, 0xB1, 10, 20,
		0, 0x90, 60, 100, 0, 0x90, 60, 90, 0, 0x91, 64, 100, 0, 0x99, 36, 110, 0, 0xB0, 64, 127,
		96, 0x80, 60, 0, 0, 0x81, 64, 0, 0, 0xC0, 9,
		96, 0xB0, 64, 0, 0, 0x90, 67, 80, 96, 0x80, 67, 0, 0, 0xFF, 0x2F, 0,
	}
	b := append([]byte("MThd\x00\x00\x00\x06\x00\x00\x00\x01\x00\x60MTrk\x00\x00\x00"), byte(len(track)))
	path := filepath.Join(t.TempDir(), "a.mid")
	if err := os.WriteFile(path, append(b, track...), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := readArrangement(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	// half a second a beat; channel 0 has two sounds, so the second gets a channel of its own
	want := []note{{1, 1, 60, 100, 0}, {1, .5, 64, 100, 1}, {1, .1, 36, 110, 9}, {2, .5, 67, 80, 2}}
	if !slices.EqualFunc(a.notes, want, func(x, y note) bool {
		return math.Abs(x.Start-y.Start)+math.Abs(x.Dur-y.Dur) < 1e-6 && x.Pitch == y.Pitch && x.Vel == y.Vel && x.Ch == y.Ch
	}) {
		t.Errorf("got %+v", a.notes)
	}
	if p := a.parts; len(p) != 4 || p[0].prog != 5 || p[2].prog != 9 || p[1] != (part{40, 50, 20}) {
		t.Errorf("parts %+v", p)
	}
	got, n := unpackParts(packParts(a.parts) + "x")
	if n != 17 || len(got) != 4 || got[1].prog != 40 || got[1].volume != 55 || got[1].pan != 16 || got[9].volume != 103 {
		t.Errorf("%d %+v", n, got)
	}
}

// the parts of a song on the chip: a lead and a bass that change channel, others, and drums
func TestChipScore(t *testing.T) {
	a := &arrangement{parts: map[int]part{0: {30, 100, 64}, 1: {65, 100, 64}, 2: {65, 100, 64}, 3: {0, 100, 64}, drumChannel: {0, 100, 64}}}
	a.names[1], a.names[2] = "Sax", "Sax"
	tune := []int{63, 65, 66, 68, 70, 75, 73, 70, 63, 70, 68, 66, 65, 63, 65, 66, 68, 70, 68, 66, 65, 63, 65, 66, 65, 63, 62, 65}
	for i := range 200 {
		at := float64(i) * .5
		a.notes = append(a.notes, note{at, .4, tune[i%len(tune)], 90, 1 + i/150}, note{at, .2, []int{63, 75}[i%2], 90, 0},
			note{at, .4, 70 + i%2, 70, 3}, note{at, .1, 36, 90, drumChannel})
	}
	sc := a.score()
	if sc.lead != 1<<1|1<<2 || sc.bass != 1<<0 || sc.shift != -24 {
		t.Errorf("lead %b bass %b shift %d", sc.lead, sc.bass, sc.shift)
	}
	body, _ := open(sc.line())
	if got := readScore(body); got.lead != sc.lead || got.bass != sc.bass || got.shift != sc.shift || len(got.parts) != 5 || got.gm {
		t.Errorf("read back %+v", got)
	}
	pcm := renderSong(a.notes, sc)
	if len(pcm) < 99*synthRate || slices.Max(pcm) < 180 {
		t.Errorf("%d samples, loudest %d", len(pcm), slices.Max(pcm))
	}
}

func TestNamedInstruments(t *testing.T) {
	for name, want := range map[string]int{"Saxophone": 65, "Horn 2": 60, "Program:ElectricGuitar": 29, "Cello": 42} {
		if in := instrumentNamed(name); !in.known || in.prog != want {
			t.Errorf("%s: %+v", name, in)
		}
	}
	for _, name := range []string{"", "Guitar: Midi made in 2025", "Vocals", "Bass", "Piano roll by me"} {
		if in := instrumentNamed(name); in.known || in.drum != nil {
			t.Errorf("%s is taken for an instrument", name)
		}
	}
	if in := instrumentNamed("BassDrum"); in.drum == nil || in.drum(54) != 36 {
		t.Error("bass drum")
	}
}

func TestNotesView(t *testing.T) {
	s := &screen{w: 28, h: 21, notes: 1, view: notesView{score: score{parts: map[int]part{0: {}, 1: {}, 2: {}}, lead: 1 << 0, bass: 1 << 1, shift: -24}}}
	for _, c := range []struct{ tw, th int }{{120, 30}, {100, 50}, {80, 24}, {62, 40}, {200, 60}} {
		l := s.place(c.tw, c.th)
		if l.roll < rollLeast || l.rollTop+l.roll+2 > c.th-2 || l.pw > c.tw || l.keys > c.tw || l.ph < s.h {
			t.Errorf("%dx%d: %+v", c.tw, c.th, l)
		}
		if l.rollTop != (l.ph+1)/2+1 || math.Abs(float64(l.pw)/float64(l.ph)-28.0/21) > 0.05 {
			t.Errorf("%dx%d: the picture is %dx%d", c.tw, c.th, l.pw, l.ph)
		}
	}
	if l := s.place(80, 16); l.roll != 0 {
		t.Errorf("a small window: %+v", l)
	}
	// a lead note now, a bass note (two octaves down) in half a second, a drum
	l := s.place(120, 30)
	text := s.view.rollText(l, 10, []note{{9.9, 1, 60, 100, 0}}, []note{{10.5, .3, 60, 100, 1}, {10.5, .1, 36, 100, drumChannel}})
	term := newTerminal(120, 30, nil)
	term.write([]byte(text))
	keyRow, above := term.row(l.rollTop+l.roll), term.row(l.rollTop+l.roll-1)
	if keyRow[60-21].st == keyRow[62-21].st {
		t.Error("middle C is not lit")
	}
	if above[60-21].ch == ' ' || above[36-21].ch != ' ' {
		t.Errorf("just above the keys: %q at C4, %q at C2", above[60-21].ch, above[36-21].ch)
	}
	if names := term.text(l.rollTop + l.roll + 1); !strings.Contains(names, " C4 ") || term.row(l.rollTop + l.roll + 1)[60-21-1].ch != 'C' {
		t.Errorf("names: %q", names)
	}
	found := false
	for y := l.rollTop; y < l.rollTop+l.roll-1; y++ {
		found = found || term.row(y)[36-21].ch != ' '
	}
	if !found {
		t.Error("the bass note does not fall")
	}
	if n := s.view.colourOf(2); n == leadColour || n == bassColour {
		t.Error("the third part has no colour of its own")
	}
}

func TestNoteNames(t *testing.T) {
	for p, want := range map[int]string{60: "C4", 69: "A4", 63: "Eb4", 39: "Eb2", 21: "A0", 108: "C8"} {
		if got := noteName(p); got != want {
			t.Errorf("%d: %s, want %s", p, got, want)
		}
	}
	// neighbours don't run into each other: the lead's name wins
	s := &screen{w: 28, h: 21, notes: 1, view: notesView{score: score{parts: map[int]part{0: {}, 2: {}}, lead: 1 << 0}}}
	l := s.place(120, 40)
	term := newTerminal(120, 40, nil)
	term.write([]byte(s.view.rollText(l, 10, []note{{9.9, 1, 63, 100, 0}, {9.9, 1, 64, 100, 2}, {9.9, 1, 75, 100, 2}}, nil)))
	names := term.text(l.rollTop + l.roll + 1)
	if !strings.Contains(names, "Eb4") || strings.Contains(names, "E4 ") || !strings.Contains(names, "Eb5") {
		t.Errorf("%q", names)
	}
	// and they go away
	term.write([]byte(s.view.rollText(l, 11, nil, nil)))
	if names := term.text(l.rollTop + l.roll + 1); strings.Contains(names, "Eb") || !strings.Contains(names, "C4") {
		t.Errorf("a second later: %q", names)
	}
}

func TestMusicNotes(t *testing.T) {
	p := newPlayer(&recorder{}, nil, 0, false)
	defer p.close()
	p.add([]note{{0, 30, 60, 100, 0}, {0.3, 30, 72, 100, 1}, {40, 1, 64, 100, 0}})
	j := &jukebox{items: make([]*listItem, 12), player: p, title: "a song", length: 40, log: func(string) {},
		view: notesView{score: score{parts: map[int]part{0: {}, 1: {}}, gm: true}}}
	for _, c := range [][2]int{{120, 30}, {80, 24}, {100, 60}, {200, 80}} {
		list, roll := j.shares(c[0], c[1])
		if list < 4 || roll < rollLeast || list+10+roll+2 > c[1] {
			t.Errorf("%v: %d songs, %d rows of notes", c, list, roll)
		}
	}
	if list, roll := j.shares(80, 18); list != 8 || roll != 0 {
		t.Errorf("a small window: %d %d", list, roll)
	}
	// the drum lights have a row of their own, whatever else there is to say
	j.lost = 12
	for _, c := range [][2]int{{120, 30}, {80, 24}, {52, 40}} {
		term := newTerminal(c[0], c[1], nil)
		term.write([]byte(j.picture(c[0], c[1])))
		list, _ := j.shares(c[0], c[1])
		if lights := term.text(list + 9); !strings.Contains(lights, " kick ") || !strings.Contains(lights, " other") {
			t.Errorf("%v: %q instead of the drum lights", c, lights)
		}
		if !strings.Contains(term.text(list+5), "12 lines lost") || !strings.Contains(term.text(list+8), " N next") {
			t.Errorf("%v: %q, %q", c, term.text(list+5), term.text(list+8))
		}
	}
	// stopped right after the notes were shown
	playing := j.player
	j.split, j.player = [3]int{10, 8, 100}, nil
	j.draw()
	j.player = playing
	if j.hideNotes = true; j.rows() < 3 {
		t.Error("no list")
	}
	if _, roll := j.shares(120, 30); roll != 0 {
		t.Error("V does not hide the notes")
	}
}

func TestSpeedView(t *testing.T) {
	// 50 characters a second out for 10 s, then nothing; 7.5 in all the time
	v := &speedView{server: true, out: 120, back: 7.5, title: "V.23"}
	for i := 0; i <= 82; i++ { // uneven samples
		at := float64(i)*0.25 + 0.05*float64(i%3)
		v.samples = append(v.samples, speedSample{at, 50 * min(10, at), 7.5 * at})
	}
	near := func(what string, got, want float64) {
		if math.Abs(got-want) > 0.01 {
			t.Errorf("%s: %.3f, want %.3f", what, got, want)
		}
	}
	s, g := v.rates(3, 4)
	near("sending", s, 50)
	near("receiving", g, 7.5)
	s, _ = v.rates(15, 16)
	near("sending later", s, 0)
	for _, c := range [][2]int{{54, 17}, {80, 24}, {120, 50}, {45, 14}} {
		term := newTerminal(c[0], c[1], nil)
		term.write([]byte(v.text(c[0], c[1])))
		all := ""
		for y := range c[1] {
			all += term.text(y) + "\n"
		}
		if !strings.HasPrefix(all, " LINE SPEED  SERVER  V.23") || !strings.Contains(all, "7.5 characters/s  100%") || !strings.Contains(all, " The last ") {
			t.Errorf("%v:\n%s", c, all)
		}
	}
}

// what the modem still holds does not count as sent
func TestMeter(t *testing.T) {
	a, b := fakeLine(v23)
	m := &meter{port: a, rate: v23.down, since: time.Now()}
	start := time.Now()
	m.send(strings.Repeat("x", 59) + "\r")
	if n := m.sent(); n > 10 {
		t.Errorf("%.0f characters gone at once", n)
	}
	sleepMs(250)
	want := 120 * time.Since(start).Seconds()
	if n := m.sent(); math.Abs(n-want) > 8 {
		t.Errorf("%.0f characters gone, want %.0f", n, want)
	}
	if n := float64(b.received()); math.Abs(n-want) > 8 {
		t.Errorf("%.0f characters came, want %.0f", n, want)
	}
	sleepMs(500)
	if l, ok := b.readLine(time.Second); !ok || len(l) != 59 || m.sent() != 60 || b.received() != 60 {
		t.Errorf("in the end: %.0f gone, %d came", m.sent(), b.received())
	}
}

// q closes a video at once; what still comes of it is not shown, and the BBS goes on
func TestStopVideo(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	k.until(20, k.showed("> "))
	k.typeLine("1")
	k.ok(k.until(60, func() bool { return k.c.watching() }), "the video starts")
	k.text, k.printed = nil, nil
	began := time.Now()
	k.c.key('q')
	k.ok(!k.c.watching() && k.c.video == nil && time.Since(began) < 300*time.Millisecond, "gone after %.0f ms", time.Since(began).Seconds()*1000)
	k.ok(k.until(8, k.showed(">")), "the server has stopped")
	k.ok(len(k.printed) == 0, "nothing else on the screen: %q", k.printed)
	k.typeLine("3 hello")
	k.ok(k.until(8, k.showed("hello")), "the BBS goes on")
	k.ok(slices.Contains(k.printed, "hello") && !slices.ContainsFunc(k.printed, func(l string) bool { return strings.Contains(l, "help") }), "printed: %q", k.printed)
	k.ok(k.until(30, func() bool { return k.c.video != nil && k.c.video.received > 0 }), "the next one comes in the background")
	k.typeLine("1")
	k.ok(k.until(60, func() bool { return k.c.watching() }), "and plays")
	s := k.c.video
	k.ok(k.until(60, s.done) && s.received == k.srv.plan.frames && s.lost == 0, "to its end: %s", s.summary())
}

// the line damages the "stop": the client says it again
func TestStopGetsLost(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi", size: "28x21"})
	k.until(20, k.showed("> "))
	k.typeLine("1")
	k.ok(k.until(90, func() bool { return k.c.watching() }), "the video starts")
	if k.c.video.ending {
		t.Fatal("the demo is too short")
	}
	sent := 0
	k.garbleUp = func(s string) string {
		if s == "stop\r" {
			if sent++; sent == 1 {
				return "st@p\r"
			}
		}
		return s
	}
	k.text, k.printed = nil, nil
	k.c.key('q')
	k.ok(k.until(20, k.showed(">")) && sent == 2, "the server stops all the same, told %d times", sent)
	k.ok(len(k.printed) == 0, "nothing on the screen meanwhile: %q", k.printed)
}

func TestLeavePassword(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi", password: "open sesame"})
	k.until(20, k.showed("> "))
	for _, typed := range []string{"", "open"} {
		k.typeLine("4")
		k.ok(k.until(10, func() bool { return k.c.secret }), "asks for the password")
		for _, c := range typed {
			k.c.key(c)
		}
		k.text = nil
		k.c.key(keyCtrlC)
		k.ok(k.until(10, k.showed("> ")) && !k.c.secret && len(k.c.input) == 0, "Ctrl+C after %q: the menu's prompt", typed)
		k.ok(!k.showed("wrong")(), "not taken for a password")
	}
	k.text = nil
	k.typeLine("3 hello")
	k.ok(k.until(8, k.showed("hello")), "the menu works")
}
