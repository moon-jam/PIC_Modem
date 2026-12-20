package main

// The speed window: a small window beside the program, on the server and on the client, that
// shows how fast characters go over the line both ways. It opens with a call and closes after
// it; closing it by hand does no harm.
//
// It is this program again, started as "speed --at address", with a window of its own:
// speed_windows.go, speed_darwin.go. The call sends it its counts over a connection within the
// computer, 4 times a second.
//
// What comes in is counted as it arrives. What goes out can't be seen: the modem takes it at
// 9600 bit/s and says nothing about when it is sent. So it counts as sent at the line's speed.

import (
	"bufio"
	"fmt"
	"math"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	speedEvery = 250 * time.Millisecond
	speedStays = 6 * time.Second // after the call, to read the totals
)

// ---------------------------------------------------------------- counting, in the call

// a port that knows how many characters came in
type countingPort interface{ received() int }

// A port that counts.
type meter struct {
	port
	rate  float64 // characters a second the line carries away from here
	added int     // characters the modem adds to what we send

	lock    sync.Mutex
	waiting float64 // in the modem, not on the line yet
	gone    float64
	since   time.Time
}

func (m *meter) send(s string) {
	m.sent()
	m.lock.Lock()
	m.waiting += float64(len(s) + m.added)
	m.lock.Unlock()
	m.port.send(s)
}

// the characters that have gone out so far
func (m *meter) sent() float64 {
	m.lock.Lock()
	defer m.lock.Unlock()
	now := time.Now()
	n := min(m.waiting, m.rate*now.Sub(m.since).Seconds())
	m.waiting -= n
	m.gone += n
	m.since = now
	return m.gone
}

// Opens the window for a call on p. Use the port returned for the call, and call done after it.
func (a *args) showSpeed(p port, mode *lineMode, server bool) (counted port, done func()) {
	in, counts := p.(countingPort)
	if a.noSpeed || !counts || !isTerminal(os.Stdout) {
		return p, func() {}
	}
	m := &meter{port: p, rate: mode.down, since: time.Now()}
	side, back := "server", mode.up
	if !server {
		side, m.rate, back = "client", mode.up, mode.down
		m.added = 1 // the PIC sends CR LF for our CR
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		if err = openWindow("speed", "--at", l.Addr().String()); err != nil {
			l.Close()
		}
	}
	if err != nil {
		logf("No speed window: %v", err)
		return p, func() {}
	}
	quit := make(chan bool)
	go func() {
		l.(*net.TCPListener).SetDeadline(time.Now().Add(20 * time.Second))
		c, err := l.Accept()
		l.Close()
		if err != nil {
			return
		}
		defer c.Close()
		fmt.Fprintf(c, "%s %g %g %s\n", side, m.rate, back, mode.title)
		start, before := time.Now(), in.received()
		tick := time.NewTicker(speedEvery)
		defer tick.Stop()
		for {
			if _, err := fmt.Fprintf(c, "%.3f %.2f %d\n", time.Since(start).Seconds(), m.sent(), in.received()-before); err != nil {
				return // the window was closed
			}
			select {
			case <-tick.C:
			case <-quit:
				return
			}
		}
	}()
	return m, sync.OnceFunc(func() { close(quit) })
}

// ---------------------------------------------------------------- the window

// the counts at a time, in seconds from the start
type speedSample struct{ at, sent, got float64 }

type speedView struct {
	server    bool
	out, back float64 // characters a second the line carries: from here, to here
	title     string
	samples   []speedSample
	ended     bool
}

// the counts at time t, between samples too
func (v *speedView) counts(t float64) (sent, got float64) {
	i := sort.Search(len(v.samples), func(i int) bool { return v.samples[i].at >= t })
	switch {
	case len(v.samples) == 0 || i == 0:
		return 0, 0
	case i == len(v.samples):
		s := v.samples[i-1]
		return s.sent, s.got
	}
	a, b := v.samples[i-1], v.samples[i]
	f := (t - a.at) / (b.at - a.at)
	return a.sent + f*(b.sent-a.sent), a.got + f*(b.got-a.got)
}

// characters a second between two times
func (v *speedView) rates(from, to float64) (sent, got float64) {
	from = max(0, from)
	if to <= from {
		return 0, 0
	}
	s0, g0 := v.counts(from)
	s1, g1 := v.counts(to)
	return (s1 - s0) / (to - from), (g1 - g0) / (to - from)
}

// what a window shows of one direction
type speedGraph struct {
	what                       string
	most, rate, total, average float64
	seconds                    []float64 // the rate in each of the last seconds
}

func (g *speedGraph) speed() string {
	return fmt.Sprintf("%.*f characters/s  %3.0f%%", decimals(g.most), g.rate, min(100, 100*g.rate/g.most))
}

func (g *speedGraph) totals() string {
	return fmt.Sprintf("%.0f so far, %.1f a second on average", g.total, g.average)
}

// now, and sending and receiving in the last n whole seconds
func (v *speedView) graphs(n int) (now float64, g [2]speedGraph) {
	if n := len(v.samples); n > 0 {
		now = v.samples[n-1].at
	}
	other := "the BBS"
	if v.server {
		other = "the caller"
	}
	g[0] = speedGraph{what: "Sending to " + other, most: v.out, seconds: make([]float64, n)}
	g[1] = speedGraph{what: "Receiving from " + other, most: v.back, seconds: make([]float64, n)}
	g[0].total, g[1].total = v.counts(now)
	if !v.ended {
		g[0].rate, g[1].rate = v.rates(now-2, now)
	}
	for i := range n {
		if end := math.Floor(now) - float64(n-1-i); end >= 1 {
			g[0].seconds[i], g[1].seconds[i] = v.rates(end-1, end)
		}
	}
	for i := range g {
		g[i].average = g[i].total / max(now, 1)
	}
	return
}

// the whole window, for a terminal
func (v *speedView) text(w, h int) string {
	var sb strings.Builder
	row := func(style, text string) { sb.WriteString(style + text + "\x1b[0m\x1b[K\r\n") }
	const plain, dim, inverse = "", "\x1b[2m", "\x1b[7m"
	w = max(40, w-1)
	high := max(2, (h-8)/2) // rows of each graph
	now, graphs := v.graphs(w - 6)
	side := "CLIENT"
	if v.server {
		side = "SERVER"
	}
	sb.WriteString("\x1b[H")
	row(inverse, fit(" LINE SPEED  "+side+"  "+v.title, minutes(now)+" ", w))
	for i, g := range graphs {
		colour := [...]int{120, 39}[i]
		row(plain, "")
		row(fmt.Sprintf("\x1b[1;38;5;%dm", colour), fit(" "+g.what, g.speed()+" ", w))
		for y := high - 1; y >= 0; y-- {
			label := ""
			switch y {
			case high - 1:
				label = fmt.Sprintf("%g", g.most)
			case 0:
				label = "0"
			}
			line := fmt.Sprintf("\x1b[2m%5s\x1b[0m\x1b[38;5;%d;48;5;235m", label, colour)
			for _, rate := range g.seconds { // two steps to a row
				b := min(2*high, int(math.Round(rate/g.most*float64(2*high))))
				if rate > 0 {
					b = max(1, b)
				}
				switch {
				case b >= 2*y+2:
					line += "█"
				case b == 2*y+1:
					line += "▄"
				default:
					line += " "
				}
			}
			row(plain, line)
		}
		row(dim, fit("      "+g.totals(), "", w))
	}
	last := fmt.Sprintf(" The last %d seconds", w-6)
	if v.ended {
		last = " The call is over"
	}
	sb.WriteString(dim + last + "\x1b[0m\x1b[K\x1b[J") // no new line: it would scroll
	return sb.String()
}

// one decimal where the line carries only a few characters a second
func decimals(most float64) int {
	if most < 20 {
		return 1
	}
	return 0
}

// the window's program
func runSpeed(a *args) error {
	c, err := net.DialTimeout("tcp", a.at, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	in := bufio.NewScanner(c)
	v := &speedView{}
	if !in.Scan() {
		return in.Err()
	}
	head := strings.SplitN(in.Text(), " ", 4)
	if len(head) < 4 {
		return fmt.Errorf("not a ModemBBS call at %s", a.at)
	}
	v.server, v.title = head[0] == "server", head[3]
	fmt.Sscan(head[1], &v.out)
	fmt.Sscan(head[2], &v.back)
	if v.out <= 0 || v.back <= 0 {
		return fmt.Errorf("not a ModemBBS call at %s", a.at)
	}
	samples := make(chan speedSample, 64)
	go func() {
		defer close(samples)
		for in.Scan() {
			var s speedSample
			if n, _ := fmt.Sscan(in.Text(), &s.at, &s.sent, &s.got); n == 3 {
				samples <- s
			}
		}
	}()
	return v.show(samples)
}
