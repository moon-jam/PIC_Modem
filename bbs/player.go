package main

// Plays notes on a synth as they come in, for the video and the music section. It keeps every
// note, so it can pause, seek and start over.

import (
	"math"
	"sync"
	"time"
)

type player struct {
	synth synth
	parts map[int]part // what plays on the synth's channels

	lock    sync.Mutex
	notes   []note  // in time order
	at      int     // the next note to start
	held    []note  // sounding now
	pos     float64 // seconds: the playhead, below 0 while it waits to start
	have    float64 // the last note that came
	allIn   bool    // no more notes will come
	paused  bool
	stalled bool // the line fell behind: waiting for more notes
	free    bool // the video: runs on whether notes have come or not
	frozen  bool // the video's pictures are not there yet

	quit chan struct{}
	done sync.WaitGroup
}

// Plays after wait seconds. free: the clock never waits for notes; late ones are left out.
func newPlayer(s synth, parts map[int]part, wait float64, free bool) *player {
	p := &player{synth: s, parts: parts, pos: -wait, free: free, quit: make(chan struct{})}
	for ch, q := range parts {
		s.send(program(ch, q.prog))
		s.send(control(ch, 10, q.pan))
	}
	p.done.Add(1)
	go p.run()
	return p
}

func (p *player) locked(f func()) {
	p.lock.Lock()
	defer p.lock.Unlock()
	f()
}

func (p *player) begin(wait float64) { p.locked(func() { p.pos = -wait }) }

func (p *player) position() (t float64) { p.locked(func() { t = p.pos }); return }

func (p *player) count() (n int) { p.locked(func() { n = len(p.notes) }); return }

func (p *player) isDone() (d bool) { p.locked(func() { d = p.over() }); return }

func (p *player) isPaused() (d bool) { p.locked(func() { d = p.paused }); return }

func (p *player) isStalled() (d bool) { p.locked(func() { d = p.stalled }); return }

func (p *player) hasAll() (d bool) { p.locked(func() { d = p.allIn }); return }

// the notes that sound now, and those that start within the next ahead seconds
func (p *player) around(ahead float64) (sounding, coming []note) {
	p.locked(func() {
		sounding = append(sounding, p.held...)
		for i := p.at; i < len(p.notes) && p.notes[i].Start < p.pos+ahead; i++ {
			coming = append(coming, p.notes[i])
		}
	})
	return
}

func (p *player) received() (t float64) { p.locked(func() { t = p.have }); return }

func (p *player) over() bool {
	return p.pos >= 0 && p.allIn && p.at == len(p.notes) && len(p.held) == 0
}

func (p *player) add(more []note) {
	p.locked(func() {
		p.notes = append(p.notes, more...)
		p.have = p.notes[len(p.notes)-1].Start
	})
}

func (p *player) end() { p.locked(func() { p.allIn = true }) }

func (p *player) volume(percent int) {
	for ch, q := range p.parts {
		p.synth.send(control(ch, 7, int(math.RoundToEven(float64(q.volume*percent)/100))))
	}
}

func (p *player) pause(on bool) {
	p.locked(func() {
		if p.paused == on {
			return
		}
		p.paused = on
		if on {
			p.silence()
		} else {
			p.resound()
		}
	})
}

// as far as the notes have come
func (p *player) seek(to float64) {
	p.locked(func() {
		if p.pos < 0 {
			return
		}
		p.silence()
		p.pos = math.Max(0, math.Min(to, p.have))
		for p.at = 0; p.at < len(p.notes) && p.notes[p.at].Start < p.pos; p.at++ {
		}
		p.stalled = false
		if !p.paused {
			p.resound()
		}
	})
}

// stops the clock, or lets it go on
func (p *player) freeze(on bool) {
	p.locked(func() {
		if p.frozen == on {
			return
		}
		p.frozen = on
		if on {
			p.silence()
		} else {
			p.resound()
		}
	})
}

func (p *player) silence() {
	for _, n := range p.held {
		p.synth.send(noteOff(n.Ch, n.Pitch))
	}
	p.held = nil
}

// after a pause or a jump: notes the playhead is in the middle of sound again
func (p *player) resound() {
	for _, n := range p.notes[:p.at] {
		if n.end() > p.pos+0.05 {
			p.start(n)
		}
	}
}

func (p *player) start(n note) {
	p.release(func(h note) bool { return h.Ch == n.Ch && h.Pitch == n.Pitch })
	p.synth.send(noteOn(n))
	p.held = append(p.held, n)
}

// ends the held notes that match
func (p *player) release(which func(note) bool) {
	var keep []note
	for _, h := range p.held {
		if which(h) {
			p.synth.send(noteOff(h.Ch, h.Pitch))
		} else {
			keep = append(keep, h)
		}
	}
	p.held = keep
}

// dt seconds go by
func (p *player) step(dt float64) {
	if p.pos < 0 && !p.free {
		// The wait runs on during a pause: notes keep coming. Nothing starts before the first note is here.
		p.pos += dt
		if p.allIn && len(p.notes) > 0 {
			p.pos = 0
		}
		if p.pos < 0 {
			return
		}
		p.pos, dt = 0, 0
	}
	if p.paused || p.frozen || !p.free && p.over() {
		return
	}
	if !p.free {
		if p.allIn {
			p.stalled = false
		} else {
			if p.stalled && p.have < p.pos+2 { // resume with a little in hand
				return
			}
			p.stalled = false
			if len(p.notes) == 0 || p.pos+dt > p.have {
				p.stalled = true
				p.silence()
				return
			}
		}
	}
	p.pos += dt
	p.release(func(h note) bool { return h.end() <= p.pos })
	for ; p.at < len(p.notes) && p.notes[p.at].Start <= p.pos; p.at++ {
		if n := p.notes[p.at]; !p.free || p.pos-n.Start <= 0.25 && n.end() > p.pos {
			p.start(n)
		}
	}
}

func (p *player) run() {
	defer p.done.Done()
	last := time.Now()
	for {
		select {
		case <-p.quit:
			return
		case <-time.After(2 * time.Millisecond):
		}
		now := time.Now()
		p.locked(func() { p.step(now.Sub(last).Seconds()) })
		last = now
	}
}

func (p *player) close() {
	close(p.quit)
	p.done.Wait()
	p.locked(p.silence)
	p.synth.close()
}
