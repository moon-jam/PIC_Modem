// The bass line of a MIDI file, for the 8-bit synth's triangle channel (sent as channel 1).
using System;
using System.Collections.Generic;
using System.Linq;
using ModemMusic;

namespace ModemBBS
{
    static class Bass
    {
        // A track named "bass" (the lowest of them), else the lowest channel that plays enough
        // notes; its bottom voice, moved up whole octaves if it sits below C2 (small speakers
        // can't play it). Empty if there is none. tuneCh: the tune's channel, not a candidate.
        public static List<Note> Line(string path, int tuneCh)
        {
            int[] progs;
            string[] names;
            List<Note> all = Smf.Read(path, out progs, false, out names);
            int best = -1;
            bool bestNamed = false;
            double bestAvg = double.MaxValue;
            for (int ch = 0; ch < 16; ch++) {
                if (ch == 9 || ch == tuneCh) continue;
                List<Note> c = all.Where(q => q.Ch == ch).ToList();
                if (c.Count == 0 || c.Count < all.Count / 20) continue;
                double avg = c.Average(q => q.Pitch);
                if (avg >= 60) continue;
                bool named = (names[ch] ?? "").ToLowerInvariant().Contains("bass") || progs[ch] >= 32 && progs[ch] <= 39;
                if (named && !bestNamed || named == bestNamed && avg < bestAvg) { best = ch; bestAvg = avg; bestNamed = named; }
            }
            if (best < 0) return new List<Note>();

            // bottom voice: of notes starting together keep the lowest; a note ends when the next begins
            List<Note> s = all.Where(q => q.Ch == best).OrderBy(q => q.Start).ThenBy(q => q.Pitch).ToList();
            List<Note> r = new List<Note>();
            foreach (Note n in s) {
                if (r.Count > 0) {
                    Note p = r[r.Count - 1];
                    if (n.Start - p.Start < 0.04) continue;
                    if (p.Start + p.Dur > n.Start) { p.Dur = Math.Max(0.02, n.Start - p.Start); r[r.Count - 1] = p; }
                }
                r.Add(n);
            }
            int[] pitches = r.Select(q => q.Pitch).OrderBy(q => q).ToArray();
            int low = pitches[pitches.Length / 10], shift = 0;
            while (low + shift < 36) shift += 12;
            for (int i = 0; i < r.Count; i++) {
                Note n = r[i];
                n.Pitch = Math.Min(127, n.Pitch + shift);
                n.Ch = 1;
                r[i] = n;
            }
            return r;
        }
    }
}
