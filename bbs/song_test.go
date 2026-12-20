package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// Every part of a MIDI file through the coder and back. More files: BBS_MIDI=folder.
func TestSongCoding(t *testing.T) {
	dir := os.Getenv("BBS_MIDI")
	if dir == "" {
		dir = filepath.Join("testdata", "midi")
	}
	lib, err := newLibrary(&args{midi: dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range lib.scan() {
		a, err := readArrangement(s.path, 1)
		if err != nil {
			t.Logf("%-24.24s %v", s.name, err)
			continue
		}
		var got []note
		var m songModel
		chars, wait, due := 0, 1.0, 0.0
		for _, l := range songLines(a.notes, "P") {
			body, ok := open(l.text)
			if !ok {
				t.Fatal("a bad line")
			}
			got = append(got, m.decode(body)...)
			chars += len(l.text) + 1
			wait, due = math.Max(wait, float64(chars)/v23.planCps()-due), l.last
		}
		if len(got) != len(a.notes) {
			t.Errorf("%s: %d of %d notes", s.name, len(got), len(a.notes))
			continue
		}
		for i, w := range a.notes {
			g := got[i]
			if g.Ch != w.Ch || g.Pitch != w.Pitch || ticks(g.Start) != ticks(w.Start) || math.Abs(float64(g.Vel-w.Vel)) > 8 ||
				w.Ch != drumChannel && w.Dur < 20 && (g.Dur > w.Dur*1.07+0.01 || g.Dur < w.Dur/1.07-0.01) {
				t.Errorf("%s, note %d: got %+v, want %+v", s.name, i, g, w)
				break
			}
		}
		t.Log(fmt.Sprintf("%-24.24s %5d notes, %2d parts, %3.0f s: %.1f bits a note, %5d characters = %3.0f s at 1200 bit/s, wait %.0f s",
			s.name, len(got), len(a.parts), a.length(), float64(chars*6)/float64(len(got)), chars, float64(chars)/v23.cps, wait))
	}
}
