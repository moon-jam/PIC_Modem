package main

import (
	"fmt"
	"strings"
	"time"
)

// How the two modems talk. The answering one (the server's) decides: the PIC hears which
// carrier it gets and follows.
type lineMode struct {
	name  string
	title string
	down  float64 // characters a second the line carries to the caller
	up    float64 // and back
	cps   float64 // what the server sends a second: a little less
	setup string  // the commercial modem's settings (TNG1428E2; it has no AT+MS)
	// Its lines get damaged now and then: send the short ones that everything hangs on three times,
	// and leave room for sending others again.
	noisy bool
	slack float64 // seconds the modems and programs at both ends may take over an answer
}

// how long to wait for a line that was asked for: the request (7 characters with CR LF), a
// line the server is in the middle of, the line itself
func (m *lineMode) patience() time.Duration { return seconds(7/m.up + 200/m.down + m.slack) }

var (
	// 1200 bit/s to the caller and 75 bit/s back, which suits a BBS: it does the talking
	v23 = &lineMode{name: "v23", title: "V.23 1200 bit/s", down: 120, up: 7.5, cps: 118, setup: `AT\Q0N0B2%B1200\N0%C0`, noisy: true, slack: 1.5}
	v21 = &lineMode{name: "v21", title: "V.21 300 bit/s", down: 30, up: 30, cps: 29, setup: `AT\Q0N0B0%B300\N0%C0`, slack: 1.5}
)

func modeNamed(s string) (*lineMode, error) {
	switch strings.ReplaceAll(strings.ToLower(s), ".", "") {
	case "", "v23", "23":
		return v23, nil
	case "v21", "21":
		return v21, nil
	}
	return nil, fmt.Errorf("--mode %s: v23 (1200 bit/s, the default) or v21 (300 bit/s)", s)
}

// the caller's side: what the PIC says it got, "CONNECT 1200/75" or "CONNECT 300"
func modeOfConnect(reply string) *lineMode {
	if strings.Contains(reply, "1200/75") {
		return v23
	}
	return v21
}

// The rate to plan waits with. On the real V.23 line 2 characters in 1320 came out wrong: that
// damages 1 line in 8, and each of those goes twice.
func (m *lineMode) planCps() float64 {
	if m.noisy {
		return m.cps * 0.86
	}
	return m.cps
}

// what to wait on top of that, so that a line has the time to be asked for again
func (m *lineMode) margin() float64 {
	if m.noisy {
		return m.patience().Seconds()
	}
	return 0
}
