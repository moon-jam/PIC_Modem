package main

// Fragmented MP4 (YouTube/DASH downloads: an empty index in moov, then moof+mdat pairs)
// rewritten as a plain MP4 with one index, which Media Foundation's file reader can play.

import (
	"encoding/binary"
	"math"
	"os"
)

type box struct {
	typ              string
	start, body, end int // file positions: the box, its contents, its end
}

type sample struct {
	pos, size  int
	dur, flags uint32
	cts        int32
}

type track struct {
	id, defDur, defSize, defFlags uint32
	trak                          box
	samples                       []sample
}

type mp4 []byte

func (d mp4) u32(i int) uint32 { return binary.BigEndian.Uint32(d[i:]) }
func (d mp4) u64(i int) uint64 { return binary.BigEndian.Uint64(d[i:]) }

func (d mp4) children(from, to int, types ...string) []box {
	var l []box
	for o := from; o+8 <= to; {
		size, head := int(d.u32(o)), 8
		if size == 1 {
			if o+16 > to {
				break
			}
			size, head = int(d.u64(o+8)), 16
		} else if size == 0 {
			size = to - o
		}
		if size < head || size > to-o {
			break
		}
		b := box{string(d[o+4 : o+8]), o, o + head, o + size}
		if len(types) == 0 || b.typ == types[0] {
			l = append(l, b)
		}
		o += size
	}
	return l
}

// the box at the end of a path of types; panics if there is none
func (d mp4) find(b box, types ...string) box {
	for _, t := range types {
		b = d.children(b.body, b.end, t)[0]
	}
	return b
}

// the name of a plain MP4 written to the temp folder, or "" if the file is not a fragmented
// one (or makes no sense: the decoder will say so)
func defragment(file string) (out string) {
	fi, err := os.Stat(file)
	if err != nil || fi.Size() > math.MaxInt32 {
		return ""
	}
	d, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()
	plain := mp4(d).plain()
	if plain == nil {
		return ""
	}
	f, err := os.CreateTemp("", "modembbs-*.mp4")
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err := f.Write(plain); err != nil {
		f.Close()
		os.Remove(f.Name())
		return ""
	}
	return f.Name()
}

func (d mp4) plain() []byte {
	top := d.children(0, len(d))
	moofs := d.children(0, len(d), "moof")
	if len(top) == 0 || top[0].typ != "ftyp" || len(moofs) == 0 {
		return nil
	}
	moov := d.children(0, len(d), "moov")[0]
	var tracks []*track
	byId := func(id uint32) *track {
		for _, t := range tracks {
			if t.id == id {
				return t
			}
		}
		return nil
	}
	for _, trak := range d.children(moov.body, moov.end, "trak") {
		tkhd := d.find(trak, "tkhd")
		at := tkhd.body + 12
		if d[tkhd.body] == 1 {
			at = tkhd.body + 20
		}
		tracks = append(tracks, &track{id: d.u32(at), trak: trak})
	}
	for _, mvex := range d.children(moov.body, moov.end, "mvex") {
		for _, trex := range d.children(mvex.body, mvex.end, "trex") {
			if t := byId(d.u32(trex.body + 4)); t != nil {
				t.defDur, t.defSize, t.defFlags = d.u32(trex.body+12), d.u32(trex.body+16), d.u32(trex.body+20)
			}
		}
	}
	for _, moof := range moofs {
		for _, traf := range d.children(moof.body, moof.end, "traf") {
			d.fragment(moof, traf, byId)
		}
	}
	total := 8
	any := false
	for _, t := range tracks {
		for _, s := range t.samples {
			total += s.size
			any = true
		}
	}
	if !any {
		return nil
	}

	// ftyp, then moov with full indexes, then all the samples in one mdat
	ftyp := d[top[0].start:top[0].end]
	index := d.moov(moov, tracks, 0)
	index = d.moov(moov, tracks, len(ftyp)+len(index)+8)
	out := make([]byte, 0, len(ftyp)+len(index)+total)
	out = append(append(out, ftyp...), index...)
	out = put32(out, uint32(total))
	out = append(out, "mdat"...)
	for _, t := range tracks {
		for _, s := range t.samples {
			out = append(out, d[s.pos:s.pos+s.size]...)
		}
	}
	return out
}

// the samples one track has in one fragment
func (d mp4) fragment(moof, traf box, byId func(uint32) *track) {
	tfhd := d.find(traf, "tfhd")
	tf := d.u32(tfhd.body) & 0xFFFFFF
	t := byId(d.u32(tfhd.body + 4))
	if t == nil {
		return
	}
	p := tfhd.body + 8
	take := func(p *int) uint32 { *p += 4; return d.u32(*p - 4) }
	base := moof.start
	if tf&0x1 != 0 {
		base = int(d.u64(p))
		p += 8
	}
	if tf&0x2 != 0 {
		p += 4
	}
	dur, size, flags := t.defDur, t.defSize, t.defFlags
	if tf&0x8 != 0 {
		dur = take(&p)
	}
	if tf&0x10 != 0 {
		size = take(&p)
	}
	if tf&0x20 != 0 {
		flags = take(&p)
	}

	pos := base
	for _, trun := range d.children(traf.body, traf.end, "trun") {
		rf := d.u32(trun.body) & 0xFFFFFF
		signed := d[trun.body] == 1
		n, q := int(d.u32(trun.body+4)), trun.body+8
		if rf&0x1 != 0 {
			pos = base + int(int32(take(&q)))
		}
		first := flags
		if rf&0x4 != 0 {
			first = take(&q)
		}
		for i := 0; i < n; i++ {
			s := sample{dur: dur, size: int(size), flags: flags}
			if i == 0 {
				s.flags = first
			}
			if rf&0x100 != 0 {
				s.dur = take(&q)
			}
			if rf&0x200 != 0 {
				s.size = int(take(&q))
			}
			if rf&0x400 != 0 {
				s.flags = take(&q)
			}
			if rf&0x800 != 0 {
				c := take(&q)
				if !signed {
					c = min(c, math.MaxInt32)
				}
				s.cts = int32(c)
			}
			s.pos = pos
			pos += s.size
			if s.pos >= 0 && s.pos+s.size <= len(d) {
				t.samples = append(t.samples, s)
			}
		}
	}
}

func put32(b []byte, v ...uint32) []byte {
	for _, x := range v {
		b = binary.BigEndian.AppendUint32(b, x)
	}
	return b
}

// a box around what f appends
func inBox(b []byte, typ string, f func([]byte) []byte) []byte {
	at := len(b)
	b = f(append(put32(b, 0), typ...))
	binary.BigEndian.PutUint32(b[at:], uint32(len(b)-at))
	return b
}

func (d mp4) moov(moov box, tracks []*track, dataStart int) []byte {
	pos := dataStart
	return inBox(nil, "moov", func(m []byte) []byte {
		for _, c := range d.children(moov.body, moov.end) {
			switch c.typ {
			case "mvex": // no fragments any more
			case "trak":
				for _, t := range tracks {
					if t.trak.start == c.start {
						m = d.rewrite(m, c, t, &pos)
					}
				}
			default:
				m = append(m, d[c.start:c.end]...)
			}
		}
		return m
	})
}

// copy the box, with a new stbl and the media duration filled in
func (d mp4) rewrite(m []byte, b box, t *track, pos *int) []byte {
	switch b.typ {
	case "stbl":
		return d.stbl(m, b, t, pos)
	case "mdhd":
		var dur uint64
		for _, s := range t.samples {
			dur += uint64(s.dur)
		}
		at := len(m) + b.body - b.start
		m = append(m, d[b.start:b.end]...)
		if d[b.body] == 1 {
			binary.BigEndian.PutUint64(m[at+24:], dur)
		} else {
			binary.BigEndian.PutUint32(m[at+16:], uint32(min(dur, math.MaxUint32)))
		}
		return m
	case "trak", "mdia", "minf":
		return inBox(m, b.typ, func(m []byte) []byte {
			for _, c := range d.children(b.body, b.end) {
				m = d.rewrite(m, c, t, pos)
			}
			return m
		})
	}
	return append(m, d[b.start:b.end]...)
}

func (d mp4) stbl(m []byte, b box, t *track, pos *int) []byte {
	// a value per sample, run-length coded
	runs := func(m []byte, value func(sample) uint32) []byte {
		var r [][2]uint32
		for _, s := range t.samples {
			if v := value(s); len(r) > 0 && r[len(r)-1][1] == v {
				r[len(r)-1][0]++
			} else {
				r = append(r, [2]uint32{1, v})
			}
		}
		m = put32(m, uint32(len(r)))
		for _, x := range r {
			m = put32(m, x[0], x[1])
		}
		return m
	}
	hasCts, negCts := false, false
	var sync []uint32
	for i, s := range t.samples {
		hasCts = hasCts || s.cts != 0
		negCts = negCts || s.cts < 0
		if s.flags&0x10000 == 0 { // not marked "non-sync": a key frame
			sync = append(sync, uint32(i+1))
		}
	}
	count := uint32(len(t.samples))
	stsd := d.find(b, "stsd")
	return inBox(m, "stbl", func(m []byte) []byte {
		m = append(m, d[stsd.start:stsd.end]...)
		m = inBox(m, "stts", func(m []byte) []byte {
			return runs(put32(m, 0), func(s sample) uint32 { return s.dur })
		})
		if hasCts { // presentation offsets (B-frames)
			m = inBox(m, "ctts", func(m []byte) []byte {
				version := uint32(0)
				if negCts {
					version = 0x01000000
				}
				return runs(put32(m, version), func(s sample) uint32 { return uint32(s.cts) })
			})
		}
		if len(sync) < len(t.samples) {
			m = inBox(m, "stss", func(m []byte) []byte { return put32(put32(m, 0, uint32(len(sync))), sync...) })
		}
		m = inBox(m, "stsc", func(m []byte) []byte { return put32(m, 0, 1, 1, 1, 1) })
		m = inBox(m, "stsz", func(m []byte) []byte {
			m = put32(m, 0, 0, count)
			for _, s := range t.samples {
				m = put32(m, uint32(s.size))
			}
			return m
		})
		return inBox(m, "stco", func(m []byte) []byte { // one sample per chunk
			m = put32(m, 0, count)
			for _, s := range t.samples {
				m = put32(m, uint32(*pos))
				*pos += s.size
			}
			return m
		})
	})
}
