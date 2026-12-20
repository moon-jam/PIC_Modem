package main

// What the notes are played on: the 8-bit chip (chip.go) or the system's General MIDI synth.

import (
	"math"
	"sort"
)

// Something that plays MIDI short messages (status | data1 << 8 | data2 << 16).
type synth interface {
	send(msg int)
	close()
}

func noteOn(n note) int           { return 0x90 | n.Ch | n.Pitch<<8 | n.Vel<<16 }
func noteOff(ch, pitch int) int   { return 0x80 | ch | pitch<<8 }
func program(ch, prog int) int    { return 0xC0 | ch | (prog&127)<<8 }
func control(ch, cc, val int) int { return 0xB0 | ch | cc<<8 | val<<16 }

// a sample as an unsigned byte, the way 8-bit sound cards and WAV files have it
func toByte(s float32) byte { return byte(128 + int(math.RoundToEven(float64(s)*127))) }

// the whole song as 8-bit unsigned samples, as the client would play it
func renderSong(notes []note, sc score) []byte {
	c := newChip(sc)
	type event struct {
		t   float64
		msg int
	}
	var ev []event
	for _, n := range notes {
		ev = append(ev, event{n.Start, noteOn(n)}, event{n.end(), noteOff(n.Ch, n.Pitch)})
	}
	sort.SliceStable(ev, func(i, j int) bool {
		if ev[i].t != ev[j].t {
			return ev[i].t < ev[j].t
		}
		return ev[i].msg&0xF0 < ev[j].msg&0xF0
	})
	total := synthRate
	if len(ev) > 0 {
		total += int(ev[len(ev)-1].t * synthRate)
	}
	pcm := make([]byte, 0, total)
	block := make([]float32, 64)
	for e := 0; len(pcm) < total; {
		for ; e < len(ev) && ev[e].t*synthRate <= float64(len(pcm)); e++ {
			c.send(ev[e].msg)
		}
		b := block[:min(len(block), total-len(pcm))]
		c.render(b)
		for _, s := range b {
			pcm = append(pcm, toByte(s))
		}
	}
	return pcm
}

// The synth that plays a score: the 8-bit chip or the system's General MIDI synth, the other if
// there is none. gm: --gm, the system's for everything.
func openSynth(sc score, gm bool) (synth, error) {
	if sc.gm || gm {
		m, err := newMidiSynth()
		if err == nil {
			return m, nil
		}
		logf("No General MIDI synth (%v); using the 8-bit sound", err)
		return newChipSynth(sc)
	}
	c, err := newChipSynth(sc)
	if err == nil {
		return c, nil
	}
	logf("No 8-bit sound (%v); using the MIDI synth", err)
	return newMidiSynth()
}
