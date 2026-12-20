package main

// A test without modems: the real server and client sessions talking through a simulated
// line at the speeds of V.23 (1200 and 75 bit/s) or V.21 (300 both ways).

import (
	"math/rand/v2"
	"sync"
	"time"
)

type fakeChar struct {
	at time.Time
	c  byte
}

type fakePort struct {
	peer     *fakePort
	cps      float64 // what the line carries away from here
	lock     sync.Mutex
	incoming []fakeChar
	buf      []byte
	lines    []string
	closed   bool
	count    int       // characters taken from incoming
	lineFree time.Time // when the line towards us is free again
	errors   float64   // share of the characters towards us that come out wrong
}

// the two ends of a line: the server's and the client's
func fakeLine(m *lineMode) (a, b *fakePort) {
	a, b = &fakePort{cps: m.down}, &fakePort{cps: m.up}
	a.peer, b.peer = b, a
	return
}

func (p *fakePort) send(s string) {
	q := p.peer
	q.lock.Lock()
	defer q.lock.Unlock()
	if now := time.Now(); q.lineFree.Before(now) {
		q.lineFree = now
	}
	for i := 0; i < len(s); i++ {
		q.lineFree = q.lineFree.Add(seconds(1 / p.cps))
		c := s[i]
		if rand.Float64() < q.errors {
			c = byte(' ' + rand.IntN(95))
		}
		q.incoming = append(q.incoming, fakeChar{q.lineFree, c})
	}
}

func (p *fakePort) received() int {
	p.lock.Lock()
	defer p.lock.Unlock()
	n, now := p.count, time.Now()
	for _, c := range p.incoming {
		if c.at.After(now) {
			break
		}
		n++
	}
	return n
}

func (p *fakePort) hangUp() {
	p.peer.lock.Lock()
	p.peer.closed = true
	p.peer.lock.Unlock()
}

func (p *fakePort) readLine(wait time.Duration) (string, bool) {
	return waitLine(wait, func() (string, bool) {
		p.lock.Lock()
		defer p.lock.Unlock()
		now := time.Now()
		for len(p.incoming) > 0 && !p.incoming[0].at.After(now) {
			c := p.incoming[0].c
			p.incoming = p.incoming[1:]
			p.count++
			if c != '\r' && c != '\n' {
				p.buf = append(p.buf, c)
			} else if len(p.buf) > 0 {
				p.lines = append(p.lines, string(p.buf))
				p.buf = nil
			}
		}
		if len(p.lines) > 0 {
			l := p.lines[0]
			p.lines = p.lines[1:]
			return l, true
		}
		return noCarrier, p.closed && len(p.incoming) == 0
	})
}

func runLoopback(a *args) error {
	srv, err := newServer(a)
	if err != nil {
		return err
	}
	logLine, closeLog, err := logToFile(a.log)
	if err != nil {
		return err
	}
	defer closeLog()
	enableAnsi()
	ours, theirs := fakeLine(a.mode)
	over := make(chan bool)
	go func() {
		line, done := a.showSpeed(ours, a.mode, true)
		l := &link{port: line, mode: a.mode}
		srv.session(l)
		l.background = nil
		l.sayFirmly(seal("Q"))
		done()
		ours.hangUp()
		close(over)
	}()
	if a.auto == "" && a.midi == "" { // with --midi: type at it yourself
		a.auto = "h;1;q"
	}
	line, done := a.showSpeed(theirs, a.mode, false)
	newClient(line, a.mode, a, logLine).run()
	done()
	theirs.hangUp()
	select {
	case <-over:
	case <-time.After(5 * time.Second):
	}
	return nil
}
