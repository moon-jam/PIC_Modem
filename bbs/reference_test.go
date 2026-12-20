package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The BBS was first written in C#. testdata/csharp.txt is what that version makes of the files
// in testdata/midi: the lines on the wire have to stay the same, or an old client and a new
// server no longer understand each other. To compare with more files, name another reference:
// BBS_REF=ref.txt BBS_MIDI=folder [BBS_VIDEO=x.mp4 BBS_MUSIC=x.mid BBS_RECORDING=x.m4a] go test -run Reference -v
func TestReference(t *testing.T) {
	env := func(name, otherwise string) string {
		if v := os.Getenv(name); v != "" {
			return v
		}
		return otherwise
	}
	text, err := os.ReadFile(env("BBS_REF", filepath.Join("testdata", "csharp.txt")))
	if err != nil {
		t.Fatal(err)
	}
	logSink = func(s string) { t.Log(s) }
	got := describe(t, env("BBS_MIDI", filepath.Join("testdata", "midi")), os.Getenv("BBS_VIDEO"), os.Getenv("BBS_MUSIC"), os.Getenv("BBS_RECORDING"))
	want := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n"), "\n")
	// songs of the music section go with all their instruments now, as ~T and ~P lines
	want = slices.DeleteFunc(want, func(l string) bool { return strings.HasPrefix(l, "lines ") })
	same := 0
	for i := range max(len(got), len(want)) {
		g, w := "(nothing)", "(nothing)"
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			t.Errorf("line %d\n got %.300s\nwant %.300s", i+1, g, w)
		} else {
			same++
		}
	}
	t.Logf("%d of %d results the same as the C# version's", same, len(want))
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func noteText(n []note) string {
	var r []string
	for _, q := range n {
		r = append(r, fmt.Sprintf("%d,%d,%d,%d,%d", ticks(q.Start), ticks(q.Dur), q.Pitch, q.Vel, q.Ch))
	}
	return strings.Join(r, " ")
}

func describe(t *testing.T, midi, video, music, recording string) (out []string) {
	put := func(name, v string) { out = append(out, name+"\t"+v) }
	plans := func(name string, c *clip, n []note, prog int, fps float64) {
		for _, s := range sizes(fps) {
			p := makePlan(c, n, prog, s, 29)
			lines := []string{p.header}
			for _, l := range p.lines {
				lines = append(lines, l.text)
			}
			lines = append(lines, seal("E"))
			put(fmt.Sprintf("%s %v@%v", name, s, fps), fmt.Sprintf("%s %d %d %.0f %s", p.header, len(p.lines), p.chars, p.preroll, hash(strings.Join(lines, "\n"))))
			if s.w == 16 {
				var sb strings.Builder
				for i := 0; i < min(60, len(p.pictures)-1); i++ {
					for _, b := range between(p.pictures[i], p.pictures[i+1], s.w, s.h) {
						fmt.Fprint(&sb, map[bool]string{true: "1", false: "0"}[b])
					}
				}
				put(name+" between", sb.String())
			}
		}
	}
	lib, err := newLibrary(&args{midi: midi, firstNote: -1})
	if err != nil {
		t.Fatal(err)
	}
	var tune []note // of the first
	for k, s := range lib.scan() {
		k++
		put(fmt.Sprint("song ", k), s.name)
		notes, _, err := midiNotes(s.path, timing{-1, true})
		if err != nil || len(notes) == 0 {
			put(fmt.Sprint("error ", k), "yes")
			continue
		}
		if tune == nil {
			tune = notes
		}
		n := noteText(notes)
		if len(n) >= 4000 {
			n = hash(n)
		}
		put(fmt.Sprint("notes ", k), n)
	}
	plans("demo", demoClip(40), tune, 5, 5)
	plans("demo", demoClip(40), nil, 0, 10)
	for _, s := range []string{"plain", "a\tb\tcd\te", "\x1b[31mred\x1b[0m text", "\x1b]0;title\aafter", "10%\r20%\r30%", "~tilde",
		string([]rune{0x2018, 'q', 0x2019, ' ', 0x201c, 'd', 0x201d, ' ', 0x2013, ' ', 0x2500, 0x2502, 0x250c, 0x3000, 'x'}),
		string([]rune{0xff21, 0xff42, 0xff01}), string([]rune{0x3042, 0x1f600, 'z'}), "trail   \r"} {
		put("clean", clean(s))
	}
	for _, s := range []string{"abc", "C++", "夜に駆ける", strings.Repeat("x", 70), strings.Repeat("歌", 30)} {
		put("name", packName(s))
	}
	if video != "" {
		c, err := readClip(video)
		if err != nil {
			t.Fatal(err)
		}
		put("clip", fmt.Sprintf("%d %.4f %s", len(c.frames), c.length, hash(string(joinFrames(c)))))
		n, prog := loadMusic(&args{music: music, firstNote: -1}, c)
		plans("video", c, n, prog, 5)
		n, _ = loadMusic(&args{music: recording}, c)
		put("melody", noteText(n))
	}
	return
}

func joinFrames(c *clip) (b []byte) {
	for _, f := range c.frames {
		b = append(b, f...)
	}
	return
}
