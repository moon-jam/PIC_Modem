package main

// Lines that get damaged on the way are asked for again.
//
// The lines that belong to a stream (~W ~M ~P by their sequence number, ~L by its song number)
// are remembered by the server. A client that finds one missing sends "!", the kind, the
// number and a checksum: !W5xx. The server sends that line again at once, between the others.
// The client keeps the lines behind the missing one until it is there, or until it gives up.

import (
	"strings"
	"time"
)

// what a stream's line is remembered by: kind and number; "" for other lines
func lineKey(body string) string {
	switch {
	case len(body) > 4 && body[0] == 'W':
		return "W" + body[4:5]
	case len(body) > 1 && (body[0] == 'M' || body[0] == 'P' || body[0] == 'O' || body[0] == 'U'):
		return body[:2]
	case len(body) > 2 && body[0] == 'L':
		return body[:3]
	case body[0] == 'B': // the video's header, for a client that gets a video without one
		return "B"
	}
	return ""
}

func resendRequest(key string) string { return "!" + key + checksum("!"+key) }

// the key of a request; false if it is something the caller typed
func readRequest(line string) (key string, ok bool) {
	line = strings.TrimSpace(line)
	if len(line) < 4 || line[0] != '!' || !strings.Contains("WMPOLBU", line[1:2]) {
		return "", false
	}
	body := line[:len(line)-2]
	return body[1:], checksum(body) == line[len(line)-2:]
}

// ---------------------------------------------------------------- client

const askTimes = 5

// One stream of numbered lines (0..63 and around) on the client: hands them on in order.
type sequence struct {
	kind     string
	ask      func(key string)  // requests a line again
	deliver  func(body string) // the next line, in order
	skip     func()            // a line never came
	patience time.Duration     // how long an answer may take

	next int            // the line to hand on next
	end  int            // what needLast asked for, or -1
	held map[int]string // came before one that is missing
	want map[int]*wanted
}

type wanted struct {
	asked time.Time
	times int
}

func newSequence(kind string, m *lineMode, ask, deliver func(string), skip func()) *sequence {
	return &sequence{kind: kind, ask: ask, deliver: deliver, skip: skip, patience: m.patience(), end: -1, held: map[int]string{}, want: map[int]*wanted{}}
}

// newer: the line is from after everything handed on so far
func (q *sequence) line(seq int, newer bool, body string) {
	ahead := (seq - q.next) & 63
	if !newer || q.held[seq] != "" { // there already
		return
	}
	if ahead >= 32 { // so long an outage that the numbers went around: start again from here
		q.skip()
		q.held, q.want, q.next, ahead = map[int]string{}, map[int]*wanted{}, seq, 0
	}
	delete(q.want, seq)
	q.held[seq] = body
	q.handOn()
	for i := 0; i < ahead; i++ {
		q.need((q.next + i) & 63)
	}
}

// what can be handed on in order
func (q *sequence) handOn() {
	for q.held[q.next] != "" {
		body := q.held[q.next]
		delete(q.held, q.next)
		q.next = (q.next + 1) & 63
		if body == givenUp {
			q.skip()
		} else {
			q.deliver(body)
		}
	}
}

func (q *sequence) need(seq int) {
	ahead := (seq - q.next) & 63
	if ahead < 32 && q.held[seq] == "" && q.want[seq] == nil {
		q.want[seq] = &wanted{time.Now(), 1}
		q.ask(q.kind + num(seq, 1))
	}
}

// Nothing more will come by itself, but the last line is not here: ask for what is next.
// False if that was no use already.
func (q *sequence) needLast() bool {
	if q.want[q.next] != nil {
		return true
	}
	if q.end == q.next {
		return false
	}
	q.end = q.next
	q.want[q.next] = &wanted{time.Now(), 1}
	q.ask(q.kind + num(q.next, 1))
	return true
}

func (q *sequence) complete() bool { return len(q.want) == 0 }

// Asks once whether there is another line, for a stream that does not tell how long it is.
// Nothing waits for the answer.
func (q *sequence) anyMore() {
	if q.end != q.next && q.want[q.next] == nil {
		q.needLast()
		q.want[q.next].times = askTimes - 1
	}
}

// call often: asks again, and gives up on a line that does not come
func (q *sequence) poll() {
	for seq, w := range q.want {
		if time.Since(w.asked) < q.patience {
			continue
		}
		if w.times < askTimes {
			w.times++
			w.asked = time.Now()
			q.ask(q.kind + num(seq, 1))
			continue
		}
		delete(q.want, seq)
		if seq == q.end && len(q.held) == 0 {
			continue
		}
		q.held[seq] = givenUp
		q.handOn()
	}
}

const givenUp = "\x00" // held in place of a line that never came

// ---------------------------------------------------------------- what the client sends

// The PIC sends a line when it sees its Return, from a buffer of 64 characters, and drops what
// is typed while that is full. At 75 bit/s it takes 8 s to empty: lines wait here for room.
type uplink struct {
	port  port
	cps   float64
	queue []string
	free  time.Time // when the PIC will have sent everything it has
}

const picBuffer = 62

func (u *uplink) send(line string) {
	u.queue = append(u.queue, line)
	u.pump()
}

// first in the queue, ahead of everything that has not gone yet
func (u *uplink) sendNow(line string) {
	u.queue = nil
	u.send(line)
}

func (u *uplink) pump() {
	for len(u.queue) > 0 {
		now := time.Now()
		if u.free.Before(now) {
			u.free = now
		}
		n := len(u.queue[0]) + 2 // the PIC adds CR LF
		waiting := u.free.Sub(now).Seconds() * u.cps
		if waiting > 0 && waiting+float64(n) > picBuffer {
			return
		}
		u.port.send(u.queue[0] + "\r")
		u.free = u.free.Add(seconds(float64(n) / u.cps))
		u.queue = u.queue[1:]
	}
}

func (u *uplink) busy() bool { return len(u.queue) > 0 || time.Now().Before(u.free) }
