package main

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// The video's and the notes' lines over a line 30 times as fast, with errors. At the rate
// measured on the real line everything has to arrive. At twice that a line can be out of luck
// five times in a row, or have errors that the checksum misses (1 in 4000 of the lines with two
// or more): that is only reported.
func TestResendStress(t *testing.T) {
	fast := &lineMode{name: "fast", down: 3600, up: 225, cps: 3480, noisy: true, slack: 0.1}
	lib, _ := newLibrary(&args{midi: "testdata/midi"})
	tune, _, _ := midiNotes(lib.scan()[3].path, timing{})
	p := makePlan(demoClip(120), tune, 0, size{28, 21, 5}, fast.cps)
	for _, rate := range []float64{1.5e-3, 3e-3} {
		for run := range 12 {
			t.Run(fmt.Sprintf("%v/%d", rate, run), func(t *testing.T) {
				t.Parallel()
				ours, theirs := fakeLine(fast)
				theirs.errors = rate
				done := make(chan bool)
				go func() {
					l := &link{port: ours, mode: fast}
					v := newShowing(p, fast)
					for v.sendNext(l) {
					}
					l.sayFirmly(seal("E"))
					for {
						select {
						case <-done:
							return
						default:
							l.readLine(5 * time.Millisecond)
						}
					}
				}()
				c := newClient(theirs, fast, &args{}, func(string) {})
				c.synth = func(score) (synth, error) { return silent{}, nil }
				for end := time.Now().Add(60 * time.Second); time.Now().Before(end) && (c.video == nil || !c.video.ended || !c.video.tones.complete()); {
					c.turn()
				}
				close(done)
				s := c.video
				if s == nil {
					t.Fatal("the video's header never came")
				}
				wrong := 0
				for _, f := range s.shown {
					k := f.at * s.fps
					if k == math.Trunc(k) && !samePicture(f.pic, p.pictures[int(k)]) { // not a made-up one
						wrong++
					}
				}
				whole := s.received == s.frames && s.notes == p.notes
				if rate > 2e-3 {
					t.Logf("%s; %d frames wrong", s.summary(), wrong)
				} else if wrong > 0 || s.lost > 0 || !whole {
					t.Errorf("%s of %d notes; %d frames wrong, up to %d", s.summary(), p.notes, wrong, s.upTo)
				} else {
					t.Log(s.summary())
				}
				c.closeAll()
			})
		}
	}
}

// all copies of the video's header lost: it is asked for
func TestLostHeader(t *testing.T) {
	k := dial(t, &args{midi: "testdata/midi"})
	lost := 0
	k.garble = func(l string) string {
		if strings.HasPrefix(l, "~B") && lost < 3 {
			lost++
			return "~B#" + l[3:]
		}
		return l
	}
	k.until(20, k.showed("> "))
	k.typeLine("1")
	k.ok(k.until(30, k.c.watching), "the header came and the video starts after %d damaged ones", lost)
	s := k.c.video
	k.ok(s != nil && k.until(60, func() bool { return s.done() }) && s.received == s.frames, "and the whole video")
}
