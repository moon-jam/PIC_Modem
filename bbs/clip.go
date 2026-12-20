package main

// The video as the encoder sees it: every frame shrunk to a small luminance grid, and the
// black-and-white pictures made from that. Also the in-between frames the client makes up.

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const gridW, gridH = 64, 48 // 4:3, like Bad Apple's 480 x 360

type clip struct {
	frames [][]byte // luminance, 0 = black, 255 = white
	times  []float64
	length float64
	title  string
}

// luminance of the frame showing at time t
func (c *clip) at(t float64) []byte {
	i := sort.Search(len(c.times), func(i int) bool { return c.times[i] > t })
	return c.frames[max(0, i-1)]
}

// the length follows from the last frame's time
func (c *clip) finish(name string) error {
	n := len(c.times)
	if n == 0 {
		return fmt.Errorf("no video frames in %s", name)
	}
	step := 1 / 30.0
	if n > 1 {
		step = (c.times[n-1] - c.times[0]) / float64(n-1)
	}
	c.length = c.times[n-1] + step
	c.title = fileTitle(name)
	return nil
}

func fileTitle(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}

func readClip(path string) (*clip, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	// Media Foundation stops at the end of a fragmented MP4's (empty) index: make it a plain
	// MP4 (on any system: it costs little)
	if flat := defragment(path); flat != "" {
		defer os.Remove(flat)
		return decodeVideo(flat, path)
	}
	return decodeVideo(path, path)
}

// A made-up black-and-white animation for testing: an apple-ish disc bouncing
// across a white screen, a black sun growing and shrinking, and a wipe.
func demoClip(secs float64) *clip {
	c := &clip{title: "demo", length: secs}
	sq := func(v float64) float64 { return v * v }
	for f := 0; float64(f) < secs*30; f++ {
		t := float64(f) / 30
		g := make([]byte, gridW*gridH)
		ax := 8 + (gridW-16)*(0.5+0.5*math.Sin(t*1.3))
		ay := gridH - 10 - math.Abs(math.Sin(t*3))*28
		sr := 6 + 5*math.Sin(t*0.7)
		wipe := math.Mod(t, 8) / 8 * gridW
		for y := 0; y < gridH; y++ {
			for x := 0; x < gridW; x++ {
				fx, fy := float64(x), float64(y)
				black := sq(fx-ax)+sq(fy-ay) < 49 ||
					sq(fx-ax-1)+sq(fy-ay+8) < 3 ||
					sq(fx-52)+sq(fy-10) < sr*sr ||
					y > gridH-4 ||
					math.Mod(t, 16) >= 8 && fx < wipe && y < 6
				if !black {
					g[y*gridW+x] = 255
				}
			}
		}
		c.frames = append(c.frames, g)
		c.times = append(c.times, t)
	}
	return c
}

// A 32-bit BGRx frame as the grid: average luminance over each cell (sampling every other
// pixel). rows gives the pixels of line y.
func shrink(w, h int, row func(y int) []byte) []byte {
	var sum [gridW * gridH]int
	var cnt [gridW * gridH]int
	for y := 0; y < h; y += 2 {
		r := row(y)
		gy := y * gridH / h
		for x := 0; x < w; x += 2 {
			i := x * 4
			c := gy*gridW + x*gridW/w
			sum[c] += (int(r[i])*29 + int(r[i+1])*150 + int(r[i+2])*77) >> 8
			cnt[c]++
		}
	}
	g := make([]byte, gridW*gridH)
	for i := range g {
		if cnt[i] > 0 {
			g[i] = byte(sum[i] / cnt[i])
		}
	}
	return g
}

// With the previous picture: a cell near mid-grey keeps its old colour, so edges
// don't flicker from frame to frame (flicker looks bad and costs bits).
const hysteresis = 44

// the luminance grid shrunk to w x h and thresholded: true = white
func picture(lum []byte, w, h int, prev []bool) []bool {
	b := make([]bool, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			x0, y0 := x*gridW/w, y*gridH/h
			x1, y1 := max(x0+1, (x+1)*gridW/w), max(y0+1, (y+1)*gridH/h)
			s, n := 0, 0
			for gy := y0; gy < y1; gy++ {
				for gx := x0; gx < x1; gx++ {
					s += int(lum[gy*gridW+gx])
					n++
				}
			}
			i := y*w + x
			if d := s - 128*n; prev == nil || d > hysteresis*n || -d > hysteresis*n {
				b[i] = d >= 0
			} else {
				b[i] = prev[i]
			}
		}
	}
	return b
}

// ---------------------------------------------------------------- in-between frames

// The server sends 5 pictures a second and the client shows 10, making each missing one
// halfway between its neighbours. Each picture becomes a signed distance map (how far each
// pixel is inside a white shape, negative outside); the halfway picture is where the average
// of the two maps is inside. Shapes then move and change smoothly instead of jumping. At a
// cut (most of the picture changes) it just holds.
func between(a, b []bool, w, h int) []bool {
	changed := 0
	for i := range a {
		if a[i] != b[i] {
			changed++
		}
	}
	if changed == 0 || changed > len(a)*35/100 {
		return a
	}
	sa, sb := signedDistance(a, w, h), signedDistance(b, w, h)
	m := make([]bool, len(a))
	for i := range m {
		s := sa[i] + sb[i]
		m[i] = s > 0 || s == 0 && a[i]
	}
	return m
}

// inside white: distance to the nearest black; inside black: minus the distance to the nearest white
func signedDistance(f []bool, w, h int) []int {
	toBlack, toWhite := distance(f, w, h, false), distance(f, w, h, true)
	for i := range f {
		if !f[i] {
			toBlack[i] = -toWhite[i]
		}
	}
	return toBlack
}

// chamfer distance (3 across, 4 diagonal) to the nearest pixel of the given colour
func distance(f []bool, w, h int, colour bool) []int {
	d := make([]int, len(f))
	for i := range d {
		if f[i] != colour {
			d[i] = 3 * (w + h)
		}
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*w + x
			v := d[i]
			if x > 0 {
				v = min(v, d[i-1]+3)
			}
			if y > 0 {
				v = min(v, d[i-w]+3)
				if x > 0 {
					v = min(v, d[i-w-1]+4)
				}
				if x < w-1 {
					v = min(v, d[i-w+1]+4)
				}
			}
			d[i] = v
		}
	}
	for y := h - 1; y >= 0; y-- {
		for x := w - 1; x >= 0; x-- {
			i := y*w + x
			v := d[i]
			if x < w-1 {
				v = min(v, d[i+1]+3)
			}
			if y < h-1 {
				v = min(v, d[i+w]+3)
				if x < w-1 {
					v = min(v, d[i+w+1]+4)
				}
				if x > 0 {
					v = min(v, d[i+w-1]+4)
				}
			}
			d[i] = v
		}
	}
	return d
}
