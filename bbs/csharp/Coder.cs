// Compression for the BBS's video and music: an adaptive binary arithmetic coder (the range
// coder of LZMA), with context models.
//
// Video: every pixel is coded with the probability of its value given its neighbours: in a
// key frame, ten pixels above and to the left; in the other frames, four of those plus the
// same spot and its four neighbours in the previous frame. A frame that did not change costs
// one cheap "unchanged" bit. The models keep learning from frame to frame and start over at
// each key frame, so a lost line only costs the pictures up to the next key frame.
//
// Notes (tune and bass): time since the last note and length (10 ms units), channel, the
// step in pitch, and the velocity, each coded through its own binary tree of adaptive probabilities.
//
// The coder's bytes go on the line as 6-bit symbols (Wire.A), 4 symbols for 3 bytes.
using System;
using System.Collections.Generic;
using ModemMusic;

namespace ModemBBS
{
    class RangeEncoder
    {
        ulong low;
        uint range = 0xFFFFFFFF;
        byte cache;
        long cacheSize = 1;
        bool first = true;
        readonly List<byte> bytes = new List<byte>();

        public void Bit(ref ushort p, int bit)
        {
            uint bound = (range >> Prob.Bits) * p;
            if (bit == 0) { range = bound; p += (ushort)((Prob.One - p) >> Prob.Shift); }
            else { low += bound; range -= bound; p -= (ushort)(p >> Prob.Shift); }
            while (range < 1u << 24) { range <<= 8; ShiftLow(); }
        }

        void ShiftLow()
        {
            if ((uint)low < 0xFF000000u || (low >> 32) != 0) {
                byte carry = (byte)(low >> 32), temp = cache;
                do {
                    if (first) first = false;       // always 0: the decoder supplies it
                    else bytes.Add((byte)(temp + carry));
                    temp = 0xFF;
                } while (--cacheSize != 0);
                cache = (byte)((uint)low >> 24);
            }
            cacheSize++;
            low = (low & 0x00FFFFFF) << 8;
        }

        // about how many bytes the code has so far
        public int Size { get { return bytes.Count + (int)cacheSize; } }

        // the code as line symbols; trailing zero bytes are left off (the decoder reads zeros)
        public string Finish()
        {
            for (int i = 0; i < 5; i++) ShiftLow();
            int n = bytes.Count;
            while (n > 0 && bytes[n - 1] == 0) n--;
            char[] s = new char[(n * 8 + 5) / 6];
            for (int i = 0; i < s.Length; i++) {
                int v = 0;
                for (int b = 0; b < 6; b++) {
                    int bit = i * 6 + b;
                    v = v << 1 | (bit / 8 < n ? bytes[bit / 8] >> (7 - bit % 8) & 1 : 0);
                }
                s[i] = Wire.A[v];
            }
            return new string(s);
        }
    }

    class RangeDecoder
    {
        readonly byte[] bytes;
        int pos;
        uint range = 0xFFFFFFFF, code;
        public bool Bad;                    // a symbol that is not in the alphabet

        public RangeDecoder(string syms)
        {
            bytes = new byte[syms.Length * 6 / 8];
            for (int i = 0; i < syms.Length; i++) {
                int v = Wire.A.IndexOf(syms[i]);
                if (v < 0) { Bad = true; v = 0; }
                for (int b = 0; b < 6; b++) {
                    int bit = i * 6 + b;
                    if (bit / 8 < bytes.Length && (v >> (5 - b) & 1) != 0) bytes[bit / 8] |= (byte)(0x80 >> (bit % 8));
                }
            }
            for (int i = 0; i < 4; i++) code = code << 8 | Next();
        }

        byte Next() { return pos < bytes.Length ? bytes[pos++] : (byte)0; }

        public int Bit(ref ushort p)
        {
            uint bound = (range >> Prob.Bits) * p;
            int bit;
            if (code < bound) { range = bound; p += (ushort)((Prob.One - p) >> Prob.Shift); bit = 0; }
            else { code -= bound; range -= bound; p -= (ushort)(p >> Prob.Shift); bit = 1; }
            while (range < 1u << 24) { range <<= 8; code = code << 8 | Next(); }
            return bit;
        }
    }

    static class Prob
    {
        public const int Bits = 12, Shift = 4;
        public const ushort One = 1 << Bits, Half = 1 << (Bits - 1);

        public static ushort[] New(int n)
        {
            ushort[] p = new ushort[n];
            for (int i = 0; i < n; i++) p[i] = Half;
            return p;
        }
    }

    // One side of the video stream (the encoder and the decoder keep identical models).
    class VideoModel
    {
        readonly int w, h;
        ushort[] key, delta, changed, motion;
        bool[] prev, refp;                  // the last frame, and it moved by this frame's shift
        bool lastChanged;
        const int Reach = 2;                // shifts of up to 2 pixels each way

        public VideoModel(int w, int h) { this.w = w; this.h = h; }

        public bool[] Last { get { return prev; } }

        void Reset()
        {
            // start from a guess instead of 50/50: a pixel is likely what its neighbours are
            // (and, between frames, what it was), so the models need little learning after a key frame
            key = new ushort[1 << 10];
            for (int c = 0; c < key.Length; c++) key[c] = Guess(System.Numerics.BitOperations.PopCount((uint)c) / 10.0);
            delta = new ushort[1 << 9];
            for (int c = 0; c < delta.Length; c++)
                delta[c] = Guess((4 * (c >> 4 & 1) + System.Numerics.BitOperations.PopCount((uint)(c & 0x1EF))) / 12.0);
            changed = Prob.New(2);
            motion = Prob.New(32);
            prev = null;
            lastChanged = true;
        }

        // probability of a 0 when the share of white around is share
        static ushort Guess(double share)
        {
            double p1 = 0.04 + 0.92 * share;
            return (ushort)Math.Round((1 - p1) * Prob.One);
        }

        static int Px(bool[] f, int w, int h, int x, int y) { return x < 0 || y < 0 || x >= w || y >= h ? 0 : f[y * w + x] ? 1 : 0; }

        int KeyCtx(bool[] f, int x, int y)
        {
            return Px(f, w, h, x - 1, y) | Px(f, w, h, x - 2, y) << 1
                 | Px(f, w, h, x - 2, y - 1) << 2 | Px(f, w, h, x - 1, y - 1) << 3 | Px(f, w, h, x, y - 1) << 4
                 | Px(f, w, h, x + 1, y - 1) << 5 | Px(f, w, h, x + 2, y - 1) << 6
                 | Px(f, w, h, x - 1, y - 2) << 7 | Px(f, w, h, x, y - 2) << 8 | Px(f, w, h, x + 1, y - 2) << 9;
        }

        int DeltaCtx(bool[] f, int x, int y)
        {
            return Px(f, w, h, x - 1, y) | Px(f, w, h, x - 1, y - 1) << 1 | Px(f, w, h, x, y - 1) << 2 | Px(f, w, h, x + 1, y - 1) << 3
                 | Px(refp, w, h, x, y) << 4 | Px(refp, w, h, x - 1, y) << 5 | Px(refp, w, h, x + 1, y) << 6
                 | Px(refp, w, h, x, y - 1) << 7 | Px(refp, w, h, x, y + 1) << 8;
        }

        // Motion: the previous frame moved by (dx, dy), edges repeated, is what the next one is
        // predicted from. The encoder picks the shift that leaves the fewest pixels different.
        bool[] Shifted(int dx, int dy)
        {
            bool[] r = new bool[w * h];
            for (int y = 0; y < h; y++) {
                int sy = Math.Clamp(y - dy, 0, h - 1);
                for (int x = 0; x < w; x++) r[y * w + x] = prev[sy * w + Math.Clamp(x - dx, 0, w - 1)];
            }
            return r;
        }

        int BestShift(bool[] f)
        {
            int best = 2 * Reach * (2 * Reach + 1) + 2 * Reach - 2 * Reach * 0, bestDiff = int.MaxValue;
            for (int dy = -Reach; dy <= Reach; dy++)
                for (int dx = -Reach; dx <= Reach; dx++) {
                    bool[] r = Shifted(dx, dy);
                    int d = 0;
                    for (int i = 0; i < f.Length; i++) if (f[i] != r[i]) d++;
                    if (dx != 0 || dy != 0) d += 2;         // a shift has to earn its keep
                    if (d < bestDiff) { bestDiff = d; best = (dy + Reach) * (2 * Reach + 1) + dx + Reach; }
                }
            return best;
        }

        void Tree(RangeEncoder rc, ushort[] p, int bits, int v)
        {
            int node = 1;
            for (int b = bits - 1; b >= 0; b--) { int bit = v >> b & 1; rc.Bit(ref p[node], bit); node = node << 1 | bit; }
        }

        int Tree(RangeDecoder rc, ushort[] p, int bits)
        {
            int node = 1;
            for (int b = 0; b < bits; b++) node = node << 1 | rc.Bit(ref p[node]);
            return node - (1 << bits);
        }

        // one frame into the line's code; a key frame starts the models over
        public void EncodeFrame(RangeEncoder rc, bool[] f, bool asKey)
        {
            if (asKey) Reset();
            else {
                int same = 1;
                for (int k = 0; k < f.Length; k++) if (f[k] != prev[k]) { same = 0; break; }
                rc.Bit(ref changed[lastChanged ? 1 : 0], 1 - same);
                lastChanged = same == 0;
                if (same == 1) return;
                int m = BestShift(f);
                Tree(rc, motion, 5, m);
                refp = Shifted(m % (2 * Reach + 1) - Reach, m / (2 * Reach + 1) - Reach);
            }
            for (int y = 0; y < h; y++)
                for (int x = 0; x < w; x++) {
                    int bit = f[y * w + x] ? 1 : 0;
                    if (asKey) rc.Bit(ref key[KeyCtx(f, x, y)], bit);
                    else rc.Bit(ref delta[DeltaCtx(f, x, y)], bit);
                }
            prev = f;
        }

        // a line's frames; null if the models are not in step (no key frame yet) or the symbols are bad
        public List<bool[]> Decode(string syms, int count, bool isKey)
        {
            if (!isKey && prev == null) return null;
            RangeDecoder rc = new RangeDecoder(syms);
            if (rc.Bad) return null;
            List<bool[]> outp = new List<bool[]>();
            for (int i = 0; i < count; i++) {
                bool asKey = i == 0 && isKey;
                if (asKey) Reset();
                else {
                    int ch = rc.Bit(ref changed[lastChanged ? 1 : 0]);
                    lastChanged = ch == 1;
                    if (ch == 0) { outp.Add(prev); continue; }
                    int m = Tree(rc, motion, 5);
                    if (m >= (2 * Reach + 1) * (2 * Reach + 1)) return null;
                    refp = Shifted(m % (2 * Reach + 1) - Reach, m / (2 * Reach + 1) - Reach);
                }
                bool[] f = new bool[w * h];
                for (int y = 0; y < h; y++)
                    for (int x = 0; x < w; x++)
                        f[y * w + x] = (asKey ? rc.Bit(ref key[KeyCtx(f, x, y)]) : rc.Bit(ref delta[DeltaCtx(f, x, y)])) == 1;
                prev = f;
                outp.Add(f);
            }
            return outp;
        }

        public void Lost() { prev = null; }
    }

    // The notes stream: tune (channel 0) and bass (channel 1) in one time order. The time step
    // is shared; channel, length, pitch step and velocity have models per channel. The models
    // are carried from line to line and start over on lines marked key.
    class NoteModel
    {
        ushort[] dt, chan;
        ushort[][] dur = new ushort[2][], step = new ushort[2][], vel = new ushort[2][];
        int[] lastPitch = new int[2];
        int lastCh;
        bool ready;

        void Reset()
        {
            dt = Prob.New(512); chan = Prob.New(2);
            for (int c = 0; c < 2; c++) {
                dur[c] = Prob.New(512); step[c] = Prob.New(256); vel[c] = Prob.New(128);
                lastPitch[c] = c == 0 ? 72 : 40;
            }
            lastCh = 0;
            ready = true;
        }

        static void Tree(RangeEncoder rc, ushort[] p, int bits, int v)
        {
            int node = 1;
            for (int b = bits - 1; b >= 0; b--) {
                int bit = v >> b & 1;
                rc.Bit(ref p[node], bit);
                node = node << 1 | bit;
            }
        }

        static int Tree(RangeDecoder rc, ushort[] p, int bits)
        {
            int node = 1;
            for (int b = 0; b < bits; b++) node = node << 1 | rc.Bit(ref p[node]);
            return node - (1 << bits);
        }

        // 0..254 in the tree; 255 escapes to 16 more bits at even odds
        static void Num(RangeEncoder rc, ushort[] p, int v)
        {
            if (v < 255) { Tree(rc, p, 8, v); return; }
            Tree(rc, p, 8, 255);
            for (int b = 15; b >= 0; b--) { ushort half = Prob.Half; rc.Bit(ref half, Math.Min(v, 65535) >> b & 1); }
        }

        static int Num(RangeDecoder rc, ushort[] p)
        {
            int v = Tree(rc, p, 8);
            if (v < 255) return v;
            v = 0;
            for (int b = 0; b < 16; b++) { ushort half = Prob.Half; v = v << 1 | rc.Bit(ref half); }
            return v;
        }

        // notes as (start, length) in 10 ms units from t0, channel, pitch, velocity
        public string Encode(List<Note> notes, int t0, bool isKey)
        {
            if (isKey) Reset();
            RangeEncoder rc = new RangeEncoder();
            int t = t0;
            foreach (Note n in notes) {
                int c = n.Ch == 1 ? 1 : 0;
                int s = Math.Max(t, (int)Math.Round(n.Start * 100));
                Num(rc, dt, s - t);
                rc.Bit(ref chan[lastCh], c);
                Num(rc, dur[c], Math.Max(1, (int)Math.Round(n.Dur * 100)));
                Tree(rc, step[c], 8, (n.Pitch - lastPitch[c] + 128) & 255);
                Tree(rc, vel[c], 7, n.Vel & 127);
                lastPitch[c] = n.Pitch;
                lastCh = c;
                t = s;
            }
            return rc.Finish();
        }

        public List<Note> Decode(string syms, int count, int t0, bool isKey)
        {
            if (isKey) Reset();
            if (!ready) return null;
            RangeDecoder rc = new RangeDecoder(syms);
            if (rc.Bad) { ready = false; return null; }
            List<Note> outp = new List<Note>();
            int t = t0;
            for (int i = 0; i < count; i++) {
                t += Num(rc, dt);
                int c = rc.Bit(ref chan[lastCh]);
                Note n;
                n.Start = t / 100.0;
                n.Dur = Num(rc, dur[c]) / 100.0;
                n.Pitch = (lastPitch[c] + Tree(rc, step[c], 8) - 128) & 127;
                n.Vel = Tree(rc, vel[c], 7);
                n.Ch = c;
                lastPitch[c] = n.Pitch;
                lastCh = c;
                outp.Add(n);
            }
            return outp;
        }

        public void Lost() { ready = false; }
    }
}
