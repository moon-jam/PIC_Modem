// Fragmented MP4 (YouTube/DASH downloads: an empty index in moov, then moof+mdat pairs)
// rewritten as a plain MP4 with one index, which Media Foundation's file reader can play.
using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Text;

namespace ModemBBS
{
    static class Fmp4
    {
        struct Box
        {
            public string Type;
            public int Start, Body, End;            // file positions: the box, its contents, its end
        }

        class Sample
        {
            public int Pos, Size;
            public uint Dur, Flags;
            public int Cts;
        }

        class Track
        {
            public uint Id, DefDur, DefSize, DefFlags;
            public Box Trak;
            public uint Timescale;
            public readonly List<Sample> Samples = new List<Sample>();
        }

        static uint U32(byte[] d, int i) { return (uint)(d[i] << 24 | d[i + 1] << 16 | d[i + 2] << 8 | d[i + 3]); }
        static ulong U64(byte[] d, int i) { return (ulong)U32(d, i) << 32 | U32(d, i + 4); }

        static List<Box> Children(byte[] d, int from, int to)
        {
            List<Box> l = new List<Box>();
            int o = from;
            while (o + 8 <= to) {
                long size = U32(d, o);
                int head = 8;
                if (size == 1) { size = (long)U64(d, o + 8); head = 16; }
                else if (size == 0) size = to - o;
                if (size < head || o + size > to) break;
                l.Add(new Box { Type = Encoding.ASCII.GetString(d, o + 4, 4), Start = o, Body = o + head, End = (int)(o + size) });
                o += (int)size;
            }
            return l;
        }

        static Box? Child(byte[] d, Box b, string type)
        {
            foreach (Box c in Children(d, b.Body, b.End)) if (c.Type == type) return c;
            return null;
        }

        static Box? Path(byte[] d, Box b, params string[] types)
        {
            Box? cur = b;
            foreach (string t in types) {
                if (cur == null) return null;
                cur = Child(d, cur.Value, t);
            }
            return cur;
        }

        // the name of a plain MP4 written to the temp folder, or null if the file is not fragmented
        public static string Defragment(string file)
        {
            FileInfo fi = new FileInfo(file);
            if (!fi.Exists || fi.Length > int.MaxValue) return null;
            byte[] d = File.ReadAllBytes(file);
            List<Box> top = Children(d, 0, d.Length);
            if (top.Count == 0 || top[0].Type != "ftyp" || !top.Any(b => b.Type == "moof")) return null;
            Box moov = top.First(b => b.Type == "moov");

            Dictionary<uint, Track> tracks = new Dictionary<uint, Track>();
            foreach (Box trak in Children(d, moov.Body, moov.End).Where(b => b.Type == "trak")) {
                Box tkhd = Child(d, trak, "tkhd").Value, mdhd = Path(d, trak, "mdia", "mdhd").Value;
                Track t = new Track { Trak = trak, Id = U32(d, tkhd.Body + (d[tkhd.Body] == 1 ? 20 : 12)) };
                t.Timescale = U32(d, mdhd.Body + (d[mdhd.Body] == 1 ? 20 : 12));
                tracks[t.Id] = t;
            }
            Box? mvex = Child(d, moov, "mvex");
            if (mvex != null)
                foreach (Box trex in Children(d, mvex.Value.Body, mvex.Value.End).Where(b => b.Type == "trex")) {
                    Track t;
                    if (!tracks.TryGetValue(U32(d, trex.Body + 4), out t)) continue;
                    t.DefDur = U32(d, trex.Body + 12);
                    t.DefSize = U32(d, trex.Body + 16);
                    t.DefFlags = U32(d, trex.Body + 20);
                }

            foreach (Box moof in top.Where(b => b.Type == "moof"))
                foreach (Box traf in Children(d, moof.Body, moof.End).Where(b => b.Type == "traf")) {
                    Box tfhd = Child(d, traf, "tfhd").Value;
                    uint tf = U32(d, tfhd.Body) & 0xFFFFFF;
                    Track t;
                    if (!tracks.TryGetValue(U32(d, tfhd.Body + 4), out t)) continue;
                    int p = tfhd.Body + 8;
                    long dataBase = moof.Start;
                    if ((tf & 0x1) != 0) { dataBase = (long)U64(d, p); p += 8; }
                    if ((tf & 0x2) != 0) p += 4;
                    uint dur = t.DefDur, size = t.DefSize, flags = t.DefFlags;
                    if ((tf & 0x8) != 0) { dur = U32(d, p); p += 4; }
                    if ((tf & 0x10) != 0) { size = U32(d, p); p += 4; }
                    if ((tf & 0x20) != 0) { flags = U32(d, p); p += 4; }

                    long pos = dataBase;
                    foreach (Box trun in Children(d, traf.Body, traf.End).Where(b => b.Type == "trun")) {
                        uint rf = U32(d, trun.Body) & 0xFFFFFF;
                        bool signedCts = d[trun.Body] == 1;
                        int n = (int)U32(d, trun.Body + 4), q = trun.Body + 8;
                        if ((rf & 0x1) != 0) { pos = dataBase + (int)U32(d, q); q += 4; }
                        uint first = flags;
                        bool hasFirst = (rf & 0x4) != 0;
                        if (hasFirst) { first = U32(d, q); q += 4; }
                        for (int i = 0; i < n; i++) {
                            Sample s = new Sample { Dur = dur, Size = (int)size, Flags = i == 0 && hasFirst ? first : flags };
                            if ((rf & 0x100) != 0) { s.Dur = U32(d, q); q += 4; }
                            if ((rf & 0x200) != 0) { s.Size = (int)U32(d, q); q += 4; }
                            if ((rf & 0x400) != 0) { s.Flags = U32(d, q); q += 4; }
                            if ((rf & 0x800) != 0) { uint c = U32(d, q); s.Cts = signedCts ? (int)c : (int)Math.Min(c, int.MaxValue); q += 4; }
                            s.Pos = (int)pos;
                            pos += s.Size;
                            if (s.Pos + s.Size <= d.Length) t.Samples.Add(s);
                        }
                    }
                }
            if (tracks.Values.All(t => t.Samples.Count == 0)) return null;

            // ftyp, then moov with full indexes, then all the samples in one mdat
            Box ftyp = top[0];
            byte[] moovBytes = Moov(d, moov, tracks, 0);
            int dataStart = (ftyp.End - ftyp.Start) + moovBytes.Length + 8;
            moovBytes = Moov(d, moov, tracks, dataStart);
            string outName = System.IO.Path.Combine(System.IO.Path.GetTempPath(), "modembbs-" + Guid.NewGuid().ToString("N") + ".mp4");
            using (FileStream f = File.Create(outName)) {
                f.Write(d, ftyp.Start, ftyp.End - ftyp.Start);
                f.Write(moovBytes, 0, moovBytes.Length);
                long total = 8 + tracks.Values.Sum(t => (long)t.Samples.Sum(s => (long)s.Size));
                Put32(f, (uint)total);
                f.Write(Encoding.ASCII.GetBytes("mdat"), 0, 4);
                foreach (Track t in tracks.Values)
                    foreach (Sample s in t.Samples) f.Write(d, s.Pos, s.Size);
            }
            return outName;
        }

        static void Put32(Stream s, uint v)
        {
            s.WriteByte((byte)(v >> 24)); s.WriteByte((byte)(v >> 16)); s.WriteByte((byte)(v >> 8)); s.WriteByte((byte)v);
        }

        static long Begin(MemoryStream m, string type)
        {
            long at = m.Position;
            Put32(m, 0);
            m.Write(Encoding.ASCII.GetBytes(type), 0, 4);
            return at;
        }

        static void End(MemoryStream m, long at)
        {
            long now = m.Position;
            m.Position = at;
            Put32(m, (uint)(now - at));
            m.Position = now;
        }

        static void Copy(MemoryStream m, byte[] d, Box b) { m.Write(d, b.Start, b.End - b.Start); }

        static byte[] Moov(byte[] d, Box moov, Dictionary<uint, Track> tracks, int dataStart)
        {
            MemoryStream m = new MemoryStream();
            long at = Begin(m, "moov");
            int pos = dataStart;
            foreach (Box c in Children(d, moov.Body, moov.End)) {
                if (c.Type == "mvex") continue;     // no fragments any more
                if (c.Type != "trak") { Copy(m, d, c); continue; }
                Track t = tracks.Values.First(x => x.Trak.Start == c.Start);
                Rewrite(m, d, c, t, ref pos);
            }
            End(m, at);
            return m.ToArray();
        }

        // copy the box, with a new stbl and the media duration filled in
        static void Rewrite(MemoryStream m, byte[] d, Box b, Track t, ref int pos)
        {
            if (b.Type == "stbl") { Stbl(m, d, b, t, ref pos); return; }
            if (b.Type == "mdhd") {
                byte[] copy = new byte[b.End - b.Start];
                Array.Copy(d, b.Start, copy, 0, copy.Length);
                ulong dur = (ulong)t.Samples.Sum(s => (long)s.Dur);
                int o = b.Body - b.Start;
                if (d[b.Body] == 1) for (int i = 0; i < 8; i++) copy[o + 24 + i] = (byte)(dur >> (56 - 8 * i));
                else for (int i = 0; i < 4; i++) copy[o + 16 + i] = (byte)(Math.Min(dur, uint.MaxValue) >> (24 - 8 * i));
                m.Write(copy, 0, copy.Length);
                return;
            }
            if (b.Type != "trak" && b.Type != "mdia" && b.Type != "minf") { Copy(m, d, b); return; }
            long at = Begin(m, b.Type);
            foreach (Box c in Children(d, b.Body, b.End)) Rewrite(m, d, c, t, ref pos);
            End(m, at);
        }

        static void Full(MemoryStream m, uint versionFlags) { Put32(m, versionFlags); }

        static void Stbl(MemoryStream m, byte[] d, Box stbl, Track t, ref int pos)
        {
            List<Sample> ss = t.Samples;
            long at = Begin(m, "stbl");
            Copy(m, d, Child(d, stbl, "stsd").Value);

            // durations, run-length coded
            List<KeyValuePair<int, uint>> runs = new List<KeyValuePair<int, uint>>();
            foreach (Sample s in ss) {
                if (runs.Count > 0 && runs[runs.Count - 1].Value == s.Dur)
                    runs[runs.Count - 1] = new KeyValuePair<int, uint>(runs[runs.Count - 1].Key + 1, s.Dur);
                else runs.Add(new KeyValuePair<int, uint>(1, s.Dur));
            }
            long b = Begin(m, "stts"); Full(m, 0); Put32(m, (uint)runs.Count);
            foreach (var r in runs) { Put32(m, (uint)r.Key); Put32(m, r.Value); }
            End(m, b);

            // presentation offsets (B-frames)
            if (ss.Any(s => s.Cts != 0)) {
                List<KeyValuePair<int, int>> cr = new List<KeyValuePair<int, int>>();
                foreach (Sample s in ss) {
                    if (cr.Count > 0 && cr[cr.Count - 1].Value == s.Cts)
                        cr[cr.Count - 1] = new KeyValuePair<int, int>(cr[cr.Count - 1].Key + 1, s.Cts);
                    else cr.Add(new KeyValuePair<int, int>(1, s.Cts));
                }
                b = Begin(m, "ctts"); Full(m, ss.Any(s => s.Cts < 0) ? 0x01000000u : 0); Put32(m, (uint)cr.Count);
                foreach (var r in cr) { Put32(m, (uint)r.Key); Put32(m, (uint)r.Value); }
                End(m, b);
            }

            // key frames: the samples not marked "non-sync"
            if (ss.Any(s => (s.Flags & 0x10000) != 0)) {
                List<int> sync = new List<int>();
                for (int i = 0; i < ss.Count; i++) if ((ss[i].Flags & 0x10000) == 0) sync.Add(i + 1);
                b = Begin(m, "stss"); Full(m, 0); Put32(m, (uint)sync.Count);
                foreach (int i in sync) Put32(m, (uint)i);
                End(m, b);
            }

            b = Begin(m, "stsc"); Full(m, 0); Put32(m, 1); Put32(m, 1); Put32(m, 1); Put32(m, 1); End(m, b);
            b = Begin(m, "stsz"); Full(m, 0); Put32(m, 0); Put32(m, (uint)ss.Count);
            foreach (Sample s in ss) Put32(m, (uint)s.Size);
            End(m, b);
            b = Begin(m, "stco"); Full(m, 0); Put32(m, (uint)ss.Count);   // one sample per chunk
            foreach (Sample s in ss) { Put32(m, (uint)pos); pos += s.Size; }
            End(m, b);
            End(m, at);
        }
    }
}
