// ModemBBS: a telnet-style text service over the PIC modem link (V.21, ~30 characters/s),
// with an ASCII video player (Bad Apple!!) that plays with sound in its own client.
//
//   ModemBBS server --port COM13 [--video badapple.mp4] [--music badapple.mid] [--size 28x21 | --max-wait s]
//   ModemBBS client --port COM15 [--auto "1"] [--log file] [--gm]   --gm: General MIDI, not 8-bit
//          [--shell --password <pw>]    menu item 4: a command prompt on this computer
//          [--midi folder]              menu item 5: its MIDI files, to play on the client (Jukebox.cs)
//   ModemBBS shell                     try the shell session here, no modem
//   ModemBBS plan  [--video file] [--music file] [--max-wait 180]   what would be sent, per quality
//   ModemBBS play  [--video file] [--music file] [--max-wait 180]   watch it here, no modem
//   ModemBBS wav   --music file --out song.wav                     the music as the client plays it
//   ModemBBS check [--video file] [--music file]                    encode, decode, compare
//
// Without --video the server plays a made-up test animation. Without --music it transcribes
// the melody from the video's soundtrack (MIDI is much better: give the song as a .mid).
//
// The session is plain text both ways: the server prints, the client types lines (the PIC
// sends a line when it sees Return). Video and sound go in lines that start with '~' and end
// with a checksum (ModemMusic's line format):
//   ~B  header: width, height, frames/s x10, frames, instrument, buffer s x10, title
//   ~W  frames: first frame number (3 symbols), sequence (1), key flag and count (1), code
//   ~M  notes: sequence (1), fresh-start flag and count (1), first start in 10 ms (4), code
//   ~E  end of the video    ~Q  the server hangs up
//   ~J ~L ~S ~N ~F ~X ~K  the music section, see Jukebox.cs
// A frame is a 1-bit picture, row by row, white = 1; frames share a line until its code is about
// 60 bytes. 5 frames a second are sent; the client makes one in between each pair (Morph.cs).
// The code is an adaptive arithmetic code with context models (see Coder.cs): each pixel is
// predicted from its neighbours and the previous frame, each note from the ones before it.
// Everything is scheduled by time; the buffer is the shortest wait after which no line
// arrives late, so playback then runs at full speed. The client plays the notes on an 8-bit
// pulse-wave synth (ChipSynth.cs).
using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Runtime.InteropServices;
using System.Text;
using System.Threading;
using ModemMusic;

namespace ModemBBS
{
    class Args
    {
        public string Cmd, Port, Video, Music, Midi, Auto, Log, Init, Password, Out;
        public bool Shell;
        public double MaxWait = 1200;               // with --max-wait: the biggest size whose buffer fits
        public bool ByWait;
        public const string DefaultSize = "28x21";
        public string Size;                         // "64x48": this picture size, whatever the wait
        public bool TrimIntro;                      // start the music at a MIDI file's first note (default: its own timing)
        public double Fps = 5;                      // frames sent a second; the client shows twice as many below 8

        public Args(string[] a)
        {
            Cmd = a.Length > 0 ? a[0].ToLowerInvariant() : "";
            for (int i = 1; i < a.Length; i++) {
                switch (a[i]) {
                    case "--port": Port = a[++i]; break;
                    case "--video": Video = a[++i]; break;
                    case "--music": Music = a[++i]; break;
                    case "--midi": Midi = a[++i]; break;
                    case "--vol": Jukebox.Volume = Math.Clamp(int.Parse(a[++i]), 0, 100); break;
                    case "--auto": Auto = a[++i]; break;
                    case "--log": Log = a[++i]; break;
                    case "--init": Init = a[++i]; break;
                    case "--gm": Sound.Gm = true; break;
                    case "--out": Out = a[++i]; break;
                    case "--size": Size = a[++i].ToLowerInvariant(); break;
                    case "--trim-intro": TrimIntro = true; break;
                    case "--fps": Fps = double.Parse(a[++i], System.Globalization.CultureInfo.InvariantCulture); break;
                    case "--shell": Shell = true; break;
                    case "--password": Password = a[++i]; break;
                    case "--max-wait": MaxWait = double.Parse(a[++i], System.Globalization.CultureInfo.InvariantCulture); ByWait = true; break;
                    default: throw new Exception("unknown option " + a[i]);
                }
            }
            if (Password == null) Password = Environment.GetEnvironmentVariable("MODEMBBS_PASSWORD");
        }
    }

    static class Program
    {
        static int Main(string[] argv)
        {
            Console.OutputEncoding = Encoding.UTF8;
            Console.CancelKeyPress += (s, e) => { e.Cancel = true; Ui.Stop = true; };
            try {
                Args a = new Args(argv);
                switch (a.Cmd) {
                    case "server": return BbsServer.Run(a);
                    case "client": return BbsClient.Run(a);
                    case "plan": Show(a); return 0;
                    case "play": return Local(a);
                    case "check": return Check(a);
                    case "frames": return Frames(a);
                    case "wav": return Wav(a);
                    case "loopback": return Loopback.Run(a);
                    case "ports":
                        foreach (string p in System.IO.Ports.SerialPort.GetPortNames()) Console.WriteLine(p);
                        return 0;
                    case "shell":
                        Shell.Cps = 0;
                        Shell.Run(new ConsoleLine());
                        return 0;
                }
                Console.WriteLine("ModemBBS server --port COM13 [--video badapple.mp4] [--music badapple.mid] [--size 28x21 | --max-wait s]");
                Console.WriteLine("                [--shell --password <pw>]   (or set MODEMBBS_PASSWORD)");
                Console.WriteLine("                [--midi folder]             MIDI files for the music section (default: the folder midi)");
                Console.WriteLine("ModemBBS client --port COM15 [--vol 0..100]");
                Console.WriteLine("ModemBBS plan|play [--video file] [--music file] [--max-wait 180]");
                Console.WriteLine("ModemBBS ports      the serial ports (on a Mac: /dev/cu.usbserial-...)");
                return 2;
            } catch (Exception e) {
                Console.Error.WriteLine("error: " + e.Message);
                return 1;
            }
        }

        public static Clip LoadClip(Args a)
        {
            if (a.Video == null) return Clip.Demo(40);
            Ui.Log("Reading " + Path.GetFileName(a.Video) + " ...");
            Clip c = Clip.Read(a.Video);
            Ui.Log(string.Format("  {0} frames, {1:F1} s", c.Frames.Count, c.Length));
            return c;
        }

        // the soundtrack as notes: a MIDI file's tune, or the video's audio transcribed
        public static List<Note> LoadMusic(Args a, Clip clip, out int prog)
        {
            prog = 0;
            string src = a.Music ?? a.Video;
            if (src == null) return new List<Note>();
            try {
                string ext = Path.GetExtension(src).ToLowerInvariant();
                List<Note> n = ext == ".mid" || ext == ".midi" ? MidiNotes(src, a.TrimIntro, out prog)
                                                               : ModemMusic.Program.LoadNotes(src, out prog);
                return n.Where(q => clip == null || q.Start < clip.Length).ToList();
            } catch (Exception e) {
                Ui.Log("No sound: " + e.Message);
                return new List<Note>();
            }
        }

        // a MIDI file's tune (channel 0) and bass (channel 1), in time order
        public static List<Note> MidiNotes(string src, bool trimIntro, out int prog)
        {
            List<Note> n = ModemMusic.Program.LoadNotes(src, out prog);
            List<Note> bass = Bass.Line(src, n.Count > 0 ? n[0].Ch : -1);
            n = n.Select(q => { q.Ch = 0; return q; }).Concat(bass).OrderBy(q => q.Start).ToList();
            // --trim-intro: start at the first note (drop a drums-only or silent opening)
            if (trimIntro && n.Count > 0 && n[0].Start > 0.05) {
                double lead = n[0].Start;
                Ui.Log(string.Format("Music starts at its first note ({0:F1} s earlier than in the file)", lead));
                n = n.Select(q => { q.Start -= lead; return q; }).ToList();
            }
            return n;
        }

        public static Plan Prepare(Args a, double cps)
        {
            Clip clip = LoadClip(a);
            int prog;
            List<Note> notes = LoadMusic(a, clip, out prog);
            Ui.Log(string.Format("{0} notes of music ({1} of them bass)", notes.Count, notes.Count(q => q.Ch == 1)));
            return Plan.Choose(clip, notes, prog, cps, a.MaxWait, a.Size ?? (a.ByWait ? null : Args.DefaultSize), a.Fps);
        }

        static void Show(Args a)
        {
            Clip clip = LoadClip(a);
            int prog;
            List<Note> notes = LoadMusic(a, clip, out prog);
            Console.WriteLine(string.Format("{0:F0} s of video, {1} notes; at 300 bit/s:", clip.Length, notes.Count));
            Console.WriteLine("  size    fps  frames  characters  airtime  buffer");
            foreach (Plan.Size s in Plan.Sizes(a.Fps)) {
                Plan p = Plan.Make(clip, notes, prog, s, 29);
                Console.WriteLine(string.Format("  {0,2}x{1,-3} {2,4}  {3,6}  {4,10}  {5,6:F0} s  {6,5:F0} s",
                    s.W, s.H, s.Fps, p.Frames, p.Chars, p.Chars / 29.0, p.Preroll));
            }
        }

        // encode every size, decode it again as the client does, compare pixel for pixel
        static int Check(Args a)
        {
            Clip clip = LoadClip(a);
            int prog;
            List<Note> notes = LoadMusic(a, clip, out prog).Where(q => q.Start >= 0).OrderBy(q => q.Start).ToList();
            int fail = 0;
            foreach (Plan.Size s in Plan.Sizes(a.Fps)) {
                Plan p = Plan.Make(clip, notes, prog, s, 29);
                VideoModel vm = new VideoModel(s.W, s.H);
                NoteModel nm = new NoteModel();
                int ok = 0, n = 0, nok = 0, nn = 0;
                foreach (var l in p.Lines) {
                    string body = Wire.Open(l.Value.Substring(1));
                    if (body[0] == 'W') {
                        int k = Wire.Val(body, 1, 3), kind = Wire.A.IndexOf(body[5]);
                        List<bool[]> got = vm.Decode(body.Substring(6), (kind & 31) + 1, (kind & 32) != 0);
                        for (int i = 0; i <= (kind & 31); i++) {
                            n++;
                            if (got != null && got[i].SequenceEqual(p.Pictures[k + i])) ok++;
                        }
                    } else if (body[0] == 'M') {
                        int kind = Wire.A.IndexOf(body[2]), t0 = Wire.Val(body, 3, 4);
                        List<Note> got = nm.Decode(body.Substring(7), (kind & 31) + 1, t0, (kind & 32) != 0);
                        for (int i = 0; got != null && i < got.Count; i++) {
                            Note w = notes[nn + i], g = got[i];
                            if (g.Pitch == w.Pitch && g.Vel == w.Vel && g.Ch == (w.Ch == 1 ? 1 : 0) && Math.Abs(g.Start - w.Start) <= 0.0051 &&
                                Math.Abs(g.Dur - Math.Max(0.01, Math.Round(w.Dur * 100) / 100)) < 1e-9) nok++;
                        }
                        nn += (kind & 31) + 1;
                    }
                }
                Console.WriteLine(string.Format("{0}x{1} {2} fps: {3}/{4} frames and {5}/{6} notes decode exactly; {7} characters ({9} music, {10} video lines), buffer {8} s",
                    s.W, s.H, s.Fps, ok, n, nok, nn, p.Chars, p.Preroll, p.NoteChars, p.VideoLines));
                if (ok != n || nok != nn) fail++;
            }
            return fail;
        }

        // the music through the 8-bit synth into a WAV file (8-bit, 22050 Hz), to listen to
        static int Wav(Args a)
        {
            if (a.Music == null || a.Out == null) throw new Exception("wav --music file --out song.wav");
            int prog;
            List<Note> notes = LoadMusic(a, null, out prog);
            byte[] pcm = ChipSynth.RenderSong(notes);
            using (BinaryWriter w = new BinaryWriter(File.Create(a.Out))) {
                w.Write(Encoding.ASCII.GetBytes("RIFF")); w.Write(36 + pcm.Length); w.Write(Encoding.ASCII.GetBytes("WAVEfmt "));
                w.Write(16); w.Write((short)1); w.Write((short)1); w.Write(ChipSynth.Rate); w.Write(ChipSynth.Rate);
                w.Write((short)1); w.Write((short)8);
                w.Write(Encoding.ASCII.GetBytes("data")); w.Write(pcm.Length); w.Write(pcm);
            }
            Console.WriteLine(string.Format("{0} notes, {1:F1} s -> {2}", notes.Count, pcm.Length / (double)ChipSynth.Rate, a.Out));
            return 0;
        }

        // a still every 20 s, as # and . text: to see that the video reads the right way up
        static int Frames(Args a)
        {
            Clip clip = LoadClip(a);
            if (a.Size != null) {
                // a frame, the in-between the client makes, and the next frame (as sent at --fps)
                string[] wh = a.Size.Split('x');
                int w = int.Parse(wh[0]), h = int.Parse(wh[1]);
                for (double t = 10; t < clip.Length; t += 20) {
                    bool[] p = Codec.Picture(clip.At(t), w, h), q = Codec.Picture(clip.At(t + 1 / a.Fps), w, h);
                    bool[] m = Morph.Between(p, q, w, h);
                    Console.WriteLine(string.Format("-- {0:F1} s | in between | {1:F1} s", t, t + 1 / a.Fps));
                    for (int y = 0; y < h; y++) {
                        StringBuilder sb = new StringBuilder();
                        foreach (bool[] f in new[] { p, m, q }) {
                            for (int x = 0; x < w; x++) sb.Append(f[y * w + x] ? '.' : '#');
                            sb.Append("  ");
                        }
                        Console.WriteLine(sb.ToString());
                    }
                }
                return 0;
            }
            for (double t = 10; t < clip.Length; t += 20) {
                Console.WriteLine(string.Format("-- {0:F0} s", t));
                bool[] pic = Codec.Picture(clip.At(t), 48, 24);
                for (int y = 0; y < 24; y++) {
                    StringBuilder sb = new StringBuilder();
                    for (int x = 0; x < 48; x++) sb.Append(pic[y * 48 + x] ? '.' : '#');
                    Console.WriteLine(sb.ToString());
                }
            }
            return 0;
        }

        // decode and play every line here, as the client would, without a modem
        static int Local(Args a)
        {
            Plan p = Prepare(a, 29);
            using (Screen v = new Screen(null)) {
                foreach (string l in p.All()) v.Line(Wire.Open(l.Substring(1)), true);
                v.Line("G5", true);
                v.Ended();
                while (!v.Done && !Ui.Stop) {
                    v.Draw();
                    if (!Console.IsInputRedirected && Console.KeyAvailable && Console.ReadKey(true).KeyChar == 'q') break;
                    Thread.Sleep(10);
                }
                Console.WriteLine();
                Console.WriteLine(v.Summary());
            }
            return 0;
        }
    }

    // ---------------------------------------------------------------- video coding

    static class Codec
    {
        // the clip's luminance grid shrunk to w x h and thresholded: true = white
        public static bool[] Picture(byte[] lum, int w, int h) { return Picture(lum, w, h, null); }

        // with the previous picture: a cell near mid-grey keeps its old colour, so edges
        // don't flicker from frame to frame (flicker looks bad and costs bits)
        public const int Hysteresis = 44;

        public static bool[] Picture(byte[] lum, int w, int h, bool[] prev)
        {
            bool[] b = new bool[w * h];
            for (int y = 0; y < h; y++)
                for (int x = 0; x < w; x++) {
                    int x0 = x * Clip.GridW / w, x1 = Math.Max(x0 + 1, (x + 1) * Clip.GridW / w);
                    int y0 = y * Clip.GridH / h, y1 = Math.Max(y0 + 1, (y + 1) * Clip.GridH / h);
                    int s = 0, n = 0;
                    for (int gy = y0; gy < y1; gy++)
                        for (int gx = x0; gx < x1; gx++) { s += lum[gy * Clip.GridW + gx]; n++; }
                    int i = y * w + x;
                    b[i] = prev == null || Math.Abs(s - 128 * n) > Hysteresis * n ? s >= 128 * n : prev[i];
                }
            return b;
        }
    }

    // Notes as lines for the client: up to 32 notes or 4 s a line, the models starting over every
    // 8 lines. The video's notes are ~M lines, the music section's ~N lines.
    class NoteLine
    {
        public double Start, Last;                  // when its first and last note start
        public int Count;
        public string Text;

        public static List<NoteLine> Make(List<Note> notes, char type)
        {
            List<NoteLine> r = new List<NoteLine>();
            NoteModel nm = new NoteModel();
            List<Note> sorted = notes.Where(q => q.Start >= 0).OrderBy(q => q.Start).ToList();
            for (int i = 0; i < sorted.Count; ) {
                int n = 1;
                while (n < 32 && i + n < sorted.Count && sorted[i + n].Start - sorted[i].Start < 4) n++;
                int t0 = (int)Math.Round(sorted[i].Start * 100);
                bool key = r.Count % 8 == 0;
                string body = type + "" + Wire.A[r.Count & 63] + Wire.A[(key ? 32 : 0) | (n - 1)] + Wire.Num(t0, 4) +
                              nm.Encode(sorted.GetRange(i, n), t0, key);
                r.Add(new NoteLine { Start = sorted[i].Start, Last = sorted[i + n - 1].Start, Count = n, Text = "~" + Wire.Seal(body) });
                i += n;
            }
            return r;
        }
    }

    // What gets sent for one clip at one picture size: all lines in time order.
    class Plan
    {
        public struct Size
        {
            public int W, H;
            public double Fps;
            public Size(int w, int h, double fps) { W = w; H = h; Fps = fps; }
        }

        // best first; the server takes the first whose buffer fits --max-wait
        static readonly int[,] Dims = { { 64, 48 }, { 56, 42 }, { 48, 36 }, { 40, 30 }, { 32, 24 }, { 28, 21 }, { 24, 18 }, { 20, 15 }, { 16, 12 } };

        // biggest first, all at the given frame rate
        public static Size[] Sizes(double fps)
        {
            Size[] r = new Size[Dims.GetLength(0)];
            for (int i = 0; i < r.Length; i++) r[i] = new Size(Dims[i, 0], Dims[i, 1], fps);
            return r;
        }
        const double KeyEvery = 30;                 // seconds between key frames
        const int LineBytes = 60;                   // code per video line: about 80 symbols, under 3 s on the line

        public Size S;
        public string Header;
        public List<KeyValuePair<double, string>> Lines = new List<KeyValuePair<double, string>>();
        public int Frames, Notes, NoteChars, VideoLines;
        public readonly List<bool[]> Pictures = new List<bool[]>();     // what was sent, frame by frame
        public long Chars;
        public double Preroll;

        public IEnumerable<string> All()
        {
            yield return Header;
            foreach (var l in Lines) yield return l.Value;
            yield return "~" + Wire.Seal("E");
        }

        // the given size, or the biggest whose full buffer fits maxWait (the client buffers in the
        // background from the moment it connects, so the wait after choosing the video is shorter)
        public static Plan Choose(Clip clip, List<Note> notes, int prog, double cps, double maxWait, string size, double fps)
        {
            Plan p = null;
            if (size != null) {
                foreach (Size s in Sizes(fps)) if (s.W + "x" + s.H == size) p = Make(clip, notes, prog, s, cps);
                if (p == null) throw new Exception("--size: one of " + string.Join(", ", Sizes(fps).Select(q => q.W + "x" + q.H)));
            } else
                foreach (Size s in Sizes(fps)) {
                    p = Make(clip, notes, prog, s, cps);
                    if (p.Preroll <= maxWait) break;
                }
            Ui.Log(string.Format("Video: {0}x{1} at {2} frames/s, {3} frames; {4} characters = {5:F0} s on the line; " +
                                 "all of it buffered after {6:F0} s", p.S.W, p.S.H, p.S.Fps, p.Frames, p.Chars, p.Chars / cps, p.Preroll));
            return p;
        }

        public static Plan Make(Clip clip, List<Note> notes, int prog, Size s, double cps)
        {
            Plan p = new Plan { S = s };
            // video: frames go into a line until its code reaches LineBytes (or 32 frames, or the
            // next key frame), so no line holds up the menu for long while buffering in the background
            VideoModel vm = new VideoModel(s.W, s.H);
            bool[] last = null;
            int seq = 0;
            int total = (int)Math.Ceiling(clip.Length * s.Fps - 1e-9), keyEvery = (int)Math.Round(KeyEvery * s.Fps);
            for (int k = 0; k < total; ) {
                bool key = k % keyEvery == 0;
                RangeEncoder rc = new RangeEncoder();
                int n = 0;
                do {
                    last = Codec.Picture(clip.At((k + n) / s.Fps), s.W, s.H, last);
                    p.Pictures.Add(last);
                    vm.EncodeFrame(rc, last, n == 0 && key);
                    n++;
                } while (n < 32 && k + n < total && (k + n) % keyEvery != 0 && rc.Size < LineBytes);
                string body = "W" + Wire.Num(k, 3) + Wire.A[seq++ & 63] + Wire.A[(key ? 32 : 0) | (n - 1)] + rc.Finish();
                p.Lines.Add(new KeyValuePair<double, string>(k / s.Fps, "~" + Wire.Seal(body)));
                p.Frames += n;
                k += n;
            }
            foreach (NoteLine l in NoteLine.Make(notes, 'M')) {
                p.Lines.Add(new KeyValuePair<double, string>(l.Start, l.Text));
                p.Notes += l.Count;
            }
            p.Lines = p.Lines.OrderBy(q => q.Key).ToList();    // stable: frames before notes at a tie

            // the shortest buffer after which every line is in before its time
            double chars = 60, pre = 2;
            foreach (var l in p.Lines) {
                chars += l.Value.Length + 1;
                if (l.Value[1] == 'M') p.NoteChars += l.Value.Length + 1; else p.VideoLines++;
                pre = Math.Max(pre, chars / cps - l.Key + 0.5);
            }
            p.Preroll = Math.Ceiling(pre);
            p.Chars = (long)chars;
            string title = Wire.Clean(clip.Title);
            if (title.Length > 20) title = title.Substring(0, 20);
            p.Header = "~" + Wire.Seal("B" + s.W + "," + s.H + "," + (int)(s.Fps * 10) + "," + p.Frames + "," + prog + "," +
                                        (int)(p.Preroll * 10) + "," + title);
            return p;
        }
    }

    // ---------------------------------------------------------------- server

    // The caller's line, for the BBS: lines we send are paced to the link, lines the caller types
    // queue up (none is lost while we send), and while we wait for the caller, the video goes
    // out in the background.
    class Link : ILine
    {
        readonly IPort m;
        readonly Queue<string> typed = new Queue<string>();
        public bool Gone;                           // the caller hung up
        public Showing Background;                  // video to send while idle, or null

        public Link(IPort m) { this.m = m; }

        public void Send(string s) { m.Send(s); }

        // one line, paced; false if the caller is gone
        public bool Say(string s)
        {
            m.Send(s + "\r");
            Thread.Sleep((int)((s.Length + 1) * 1000 / BbsServer.Cps));
            Drain();
            return !Gone && !Ui.Stop;
        }

        void Drain()
        {
            string r;
            while ((r = m.ReadLine(0)) != null) {
                if (r.StartsWith("NO CARRIER")) Gone = true;
                else typed.Enqueue(r);
            }
        }

        // the next typed line, "NO CARRIER", or null after timeoutMs. Waiting (timeoutMs > 0)
        // is idle time: background video goes out then, a line at a time.
        public string ReadLine(int timeoutMs)
        {
            Stopwatch sw = Stopwatch.StartNew();
            for (;;) {
                Drain();
                if (typed.Count > 0) return typed.Dequeue();
                if (Gone) return "NO CARRIER";
                if (timeoutMs > 0 && Background != null && Background.SendNext(this)) continue;
                if (sw.ElapsedMilliseconds >= timeoutMs || Ui.Stop) return null;
                Thread.Sleep(10);
            }
        }

        // a typed line waiting, without blocking (for "stop" during the video)
        public string Peek()
        {
            Drain();
            return typed.Count > 0 ? typed.Dequeue() : null;
        }
    }

    // One showing of the video on one call: how many of its lines the client already has.
    class Showing
    {
        readonly List<string> lines = new List<string>();
        readonly List<double> times = new List<double>();
        public int Sent;

        public Showing(Plan plan)
        {
            lines.Add(plan.Header); times.Add(0);
            foreach (var l in plan.Lines) { lines.Add(l.Value); times.Add(l.Key); }
        }

        public int Count { get { return lines.Count; } }
        public double Share { get { return Sent / (double)lines.Count; } }

        public bool SendNext(Link l)
        {
            if (Sent >= lines.Count) return false;
            l.Say(lines[Sent++]);
            if (Sent % 25 == 0 || Sent == lines.Count)
                Ui.Status(string.Format("background: {0}/{1} video lines sent", Sent, lines.Count));
            return true;
        }

        // the shortest wait from now after which every remaining line arrives before its time
        public double Wait(double cps, int goChars)
        {
            double chars = goChars, pre = 1;
            for (int j = Math.Max(Sent, 1); j < lines.Count; j++) {
                chars += lines[j].Length + 1;
                pre = Math.Max(pre, chars / cps - times[j] + 0.5);
            }
            return Math.Ceiling(pre);
        }

        // header first if it hasn't gone, then "go" with the wait, then the rest; false if the caller left
        public bool Play(Link l, double cps)
        {
            if (Sent == 0 && !l.Say(lines[Sent++])) return false;
            double wait = Wait(cps, 12);
            Ui.Log(string.Format("Playing: the client has {0}/{1} lines; it starts in {2:F0} s", Sent, lines.Count, wait));
            if (!l.Say("~" + Wire.Seal("G" + (int)(wait * 10)))) return false;
            while (Sent < lines.Count) {
                if (!l.Say(lines[Sent++])) return false;
                string r = l.Peek();
                if (r != null && r.Trim().ToLowerInvariant() == "stop" || Ui.Stop) {
                    Ui.Log("Caller stopped the video");
                    break;
                }
                if (Sent % 20 == 0) Ui.Status(string.Format("sent {0}/{1} lines", Sent, lines.Count));
            }
            Ui.Log("Video over");
            return l.Say("~" + Wire.Seal("E"));
        }
    }

    static class BbsServer
    {
        public const double Cps = 29;

        public static int Run(Args a)
        {
            if (a.Port == null) throw new Exception("--port COMn (the commercial modem)");
            if (a.Shell && string.IsNullOrEmpty(a.Password))
                throw new Exception("--shell needs --password <pw> (or MODEMBBS_PASSWORD): anyone who calls could use it");
            if (a.Shell) Ui.Log("Shell is on: callers with the password get a command prompt as " + Environment.UserName);
            Library lib = new Library(a);
            Plan plan = Program.Prepare(a, Cps);
            while (!Ui.Stop) {
                Modem m = Server.Answer(a.Port, a.Init);
                if (m == null) break;
                Link link = new Link(m);
                try {
                    Session(link, plan, a, lib);
                } finally {
                    Ui.Stop = false;
                    link.Background = null;
                    link.Say("~" + Wire.Seal("Q"));     // the PIC may not notice our hang-up
                    Ui.Log("Hanging up");
                    m.Hangup();
                    m.Dispose();
                }
                Thread.Sleep(2000);
            }
            return 0;
        }

        static string[] Menu(Args a, Showing video, Library lib)
        {
            string have = video.Sent >= video.Count ? "ready" : string.Format("{0:F0}% buffered", 100 * video.Share);
            List<string> l = new List<string> { "PIC MODEM BBS  V.21 300 bit/s", "1 Bad Apple!! (video, sound) " + have, "2 time   3 echo <text>" };
            if (a.Shell) l.Add("4 shell on this computer");
            int songs = lib.Scan().Count;
            if (songs > 0) l.Add("5 music (" + songs + " MIDI song" + (songs == 1 ? ")" : "s)"));
            l.Add("h help   q hang up");
            return l.ToArray();
        }

        internal static void Session(Link m, Plan plan, Args a, Library lib)
        {
            Ui.Log("Caller connected; sending the video in the background");
            Showing video = new Showing(plan);
            m.Background = video;
            foreach (string s in Menu(a, video, lib)) if (!m.Say(s)) return;
            if (!m.Say("> ")) return;
            while (!Ui.Stop) {
                string l = m.ReadLine(300);
                if (l == null) continue;
                if (l.StartsWith("NO CARRIER")) { Ui.Log("Caller hung up"); return; }
                string cmd = l.Trim();
                Ui.Log("< " + cmd);
                string low = cmd.ToLowerInvariant();
                if (low == "1" || low.StartsWith("play") || low.StartsWith("bad")) {
                    m.Background = null;
                    if (!video.Play(m, Cps)) return;
                    video = new Showing(plan);          // for another showing, in the background again
                    m.Background = video;
                } else if (low == "2" || low == "time")
                    m.Say(DateTime.Now.ToString("yyyy-MM-dd HH:mm:ss"));
                else if (low.StartsWith("3") || low.StartsWith("echo"))
                    m.Say(cmd.Substring(low.StartsWith("3") ? 1 : 4).Trim());
                else if (a.Shell && (low == "4" || low == "shell" || low == "cmd")) {
                    if (!Login(m, a.Password)) return;
                    if (!Shell.Run(m)) return;
                } else if (low == "5" || low == "music" || low == "midi") {
                    if (lib.Scan().Count == 0) m.Say("No MIDI files on this server");
                    else if (!MusicServer.Run(m, lib)) return;
                } else if (low == "h" || low == "help" || low == "?")
                    foreach (string s in Menu(a, video, lib)) m.Say(s);
                else if (low == "q" || low == "quit" || low == "bye") {
                    m.Say("Bye");
                    return;
                } else if (cmd.Length > 0)
                    m.Say("? type h for help");
                if (m.Gone || !m.Say("> ")) return;
            }
        }

        // three tries; false ends the call
        static bool Login(Link m, string password)
        {
            byte[] want = Encoding.UTF8.GetBytes(password);
            for (int i = 0; i < 3; i++) {
                if (!m.Say("password: ")) return false;
                string l = null;
                for (int t = 0; t < 200 && l == null && !Ui.Stop; t++) l = m.ReadLine(300);
                if (l == null || l.StartsWith("NO CARRIER")) return false;
                if (System.Security.Cryptography.CryptographicOperations.FixedTimeEquals(Encoding.UTF8.GetBytes(l.Trim()), want))
                    return true;
                Ui.Log("Shell: wrong password");
                Thread.Sleep(2000);
                if (!m.Say("wrong password")) return false;
            }
            Ui.Log("Shell: three wrong passwords, hanging up");
            m.Say("goodbye");
            return false;
        }
    }

    // ---------------------------------------------------------------- client

    static class BbsClient
    {
        public static int Run(Args a)
        {
            if (a.Port == null) throw new Exception("--port COMn (the PIC modem)");
            TextWriter log = a.Log != null ? new StreamWriter(a.Log, false) { AutoFlush = true } : null;
            Action<string> logl = s => { if (log != null) lock (log) log.WriteLine(DateTime.Now.ToString("HH:mm:ss ") + s); };
            Ui.LogSink = s => { if (!Jukebox.OnScreen) Console.WriteLine(s); logl(s); };
            Ui.StatusSink = s => logl(s);
            Terminal.EnableAnsi();
            using (Modem m = new Modem(a.Port)) {
                if (m.Command("AT", 2000, "OK") == null) {
                    // the PIC may still think it is in the last call (it misses a remote hang-up)
                    Ui.Log("No OK; leaving data mode with +++ ...");
                    Thread.Sleep(1200);
                    m.Send("+++");
                    Thread.Sleep(1500);
                    if (m.Command("AT", 2000, "OK") == null) throw new Exception("no OK from the modem on " + a.Port);
                }
                m.Command("ATE0", 2000, "OK");      // we echo what you type ourselves
                if (m.Connect("ATD", 35000) == null) return 1;
                Ui.Log("Connected. Type a command and press Enter; q stops a video, Ctrl+] hangs up.");
                Queue<string> auto = new Queue<string>((a.Auto ?? "").Split(';').Where(s => s.Length > 0));
                bool interactive = !Console.IsInputRedirected;
                if (interactive) Console.TreatControlCAsInput = true;   // Ctrl+C goes to the remote shell
                bool hangup;
                try { hangup = Session(m, auto, logl); } finally { if (interactive) Console.TreatControlCAsInput = false; }
                if (hangup) { Ui.Stop = false; m.Hangup(); }
            }
            if (log != null) log.Dispose();
            return 0;
        }

        static Jukebox music;                       // the music section, while it is open

        static void CloseMusic()
        {
            if (music != null) music.Dispose();
            music = null;
        }

        // true when we have to hang up ourselves
        internal static bool Session(IPort m, Queue<string> auto, Action<string> log)
        {
            try { return Talk(m, auto, log); } finally { CloseMusic(); }     // puts the terminal back
        }

        static bool Talk(IPort m, Queue<string> auto, Action<string> log)
        {
            StringBuilder input = new StringBuilder();
            Screen video = null, next = null;
            bool interactive = !Console.IsInputRedirected;
            Stopwatch idle = Stopwatch.StartNew();
            bool secret = false;                    // typing a password: show stars
            while (!Ui.Stop) {
                bool playing = video != null && video.Started;
                string l = m.ReadLine(playing ? 2 : 30);
                if (l != null) {
                    if (l[0] != '~') idle.Restart();       // background video doesn't count as talk
                    if (l.StartsWith("NO CARRIER")) { CloseMusic(); Ui.Log("Line dropped"); return false; }
                    // the server's prompt while the music screen is up: the closing line got lost
                    if (music != null && l.Trim() == ">") CloseMusic();
                    if (l[0] == '~') {
                        string body = Wire.Open(l.Substring(1));
                        if (body == null) {
                            if (video != null) video.Bad();
                            if (music != null) music.Bad();
                        } else if ("JLSNFXK".IndexOf(body[0]) >= 0) {
                            if (body[0] == 'J') {
                                if (music == null) music = new Jukebox(body, s => m.Send(s + "\r"), log, Sound.Make);
                            } else if (music != null) {
                                if (!music.Line(body)) CloseMusic();
                            } else if (body[0] == 'X') Console.WriteLine(body.Substring(1));
                        } else if (body[0] == 'Q') {
                            CloseMusic();
                            if (video != null && video.Started) { video.Ended(); Finish(ref video, log); }
                            else if (video != null) { video.Dispose(); video = null; }
                            if (next != null) { next.Dispose(); next = null; }
                            Ui.Log("Server hung up");
                            return true;
                        } else if (body[0] == 'B') {        // a video starts coming, in the background
                            Screen s = new Screen(log);
                            if (video != null && video.Started) {   // one is playing: collect the next beside it
                                if (next != null) next.Dispose();
                                next = s;
                            } else {
                                if (video != null) video.Dispose();
                                video = s;
                            }
                            s.Line(body, false);
                        } else if (body[0] == 'E') {
                            if (video != null) video.Ended();
                        } else {
                            Screen to = next ?? video;      // the one being collected
                            if (to != null) to.Line(body, false);
                        }
                    } else if (music != null) {
                        log("| " + l);                      // line noise: not for the music screen
                    } else if (video == null || !video.Started) {
                        // a line ending in a space is a prompt: the cursor stays after it
                        if (l.Length > 1 && l.EndsWith(" ")) Console.Write(l);
                        else if (l == ">") Console.Write("> ");
                        else Console.WriteLine(l.Trim().Length == 0 ? "" : l);
                        secret = l.TrimEnd().ToLowerInvariant().EndsWith("password:");
                        log("| " + l);
                    }
                }
                if (video != null && video.Started) {
                    video.Draw();
                    if (video.Done) {
                        Finish(ref video, log);
                        video = next;                       // what came in the background meanwhile
                        next = null;
                    }
                }
                if (music != null) music.Tick();
                // keys: type a line, Enter sends it; q during a video sends stop
                while (interactive && Console.KeyAvailable) {
                    ConsoleKeyInfo k = Console.ReadKey(true);
                    bool ctrlC = k.Key == ConsoleKey.C && (k.Modifiers & ConsoleModifiers.Control) != 0;
                    if (k.KeyChar == '\x1d') return true;      // Ctrl+]: hang up, as in telnet
                    if (music != null) {
                        music.Key(k);
                        if (music.Closed) CloseMusic();
                    } else if (video != null && video.Started) {
                        if ((k.KeyChar == 'q' || ctrlC) && !video.Stopping) { m.Send("stop\r"); video.Stopping = true; }
                    } else if (ctrlC) {
                        Console.WriteLine("^C");
                        m.Send("^C\r");                         // the server's shell stops the command
                        input.Length = 0;
                        secret = false;
                    } else if (k.Key == ConsoleKey.Enter) {
                        Console.WriteLine();
                        m.Send(input + "\r");
                        input.Length = 0;
                        secret = false;
                    } else if (k.Key == ConsoleKey.Backspace) {
                        if (input.Length > 0) { input.Length--; Console.Write("\b \b"); }
                    } else if (k.KeyChar >= ' ' && k.KeyChar < 127 && input.Length < 60) {
                        // the line goes out whole, so a '+' in it can't look like the +++ escape
                        input.Append(k.KeyChar);
                        Console.Write(secret ? '*' : k.KeyChar);
                    }
                }
                // scripted commands (--auto "1;2"): one each time the line has been quiet for 3 s
                if (music != null && !music.Idle) idle.Restart();       // let the song end first
                if ((video == null || !video.Started) && auto.Count > 0 && idle.ElapsedMilliseconds > 3000) {
                    string c = auto.Dequeue();
                    Ui.Log("> " + c);
                    if (music == null) m.Send(c + "\r");
                    else { music.Command(c); if (music.Closed) CloseMusic(); }
                    idle.Restart();
                }
            }
            return true;
        }

        static void Finish(ref Screen video, Action<string> log)
        {
            string s = video.Summary();
            video.Dispose();
            video = null;
            Ui.Log(s);
        }
    }

    // ---------------------------------------------------------------- the player

    // Decodes the '~' lines of one video, plays its notes and draws its frames on time.
    class Screen : IDisposable
    {
        int w, h, prog, frames;
        double fps, preroll;
        Player player;
        VideoModel vm;
        readonly NoteModel nm = new NoteModel();
        int seq = -1, nseq = -1;            // line numbers of the two streams: a gap means a lost line
        readonly List<KeyValuePair<double, bool[]>> shown = new List<KeyValuePair<double, bool[]>>();
        int at = -1, drawn = -1, bad, lost, notes, received;
        bool ended;
        readonly Action<string> log;
        readonly bool draw = !Console.IsOutputRedirected;
        public bool Stopping;
        public bool Started;                        // "go" came: playing (before that it only collects)

        public Screen(Action<string> log) { this.log = log; }

        public bool Done
        {
            get {
                if (!ended || player == null) return ended && player == null;
                double lastT = shown.Count > 0 ? shown[shown.Count - 1].Key : 0;
                return player.Done && player.Position > lastT + 1 / fps;
            }
        }

        public void Bad() { bad++; }        // the gap in its stream shows which one it was

        public void Ended() { ended = true; if (player != null) player.EndOfSong(); }

        public void Line(string body, bool local)
        {
            if (body == null) { Bad(); return; }
            switch (body[0]) {
                case 'B': {
                    string[] f = body.Substring(1).Split(new[] { ',' }, 7);
                    w = int.Parse(f[0]); h = int.Parse(f[1]); fps = int.Parse(f[2]) / 10.0;
                    frames = int.Parse(f[3]); prog = int.Parse(f[4]); preroll = int.Parse(f[5]) / 10.0;
                    vm = new VideoModel(w, h);
                    player = new Player(Sound.Make(), prog);
                    player.Program(1, 38);              // the bass, for --gm (synth bass); the 8-bit chip has its triangle
                    player.Begin(1e9);                  // nothing plays until the go line
                    if (log != null) log(string.Format("video {0}x{1} {2} fps, {3} frames, buffer {4} s, \"{5}\"", w, h, fps, frames, preroll, f.Length > 6 ? f[6] : ""));
                    break;
                }
                case 'G': {                             // go: playback starts after the given wait
                    if (player == null || Started) break;
                    Started = true;
                    player.Begin(local ? 0.5 : int.Parse(body.Substring(1)) / 10.0);
                    if (draw) Console.Write("\x1b[2J\x1b[?25l");
                    break;
                }
                case 'W': {
                    if (vm == null) break;
                    int k = Wire.Val(body, 1, 3), s = Wire.A.IndexOf(body[4]), kind = Wire.A.IndexOf(body[5]);
                    if (seq >= 0 && s != ((seq + 1) & 63)) { lost++; vm.Lost(); }      // wait for a key frame
                    seq = s;
                    List<bool[]> pics = vm.Decode(body.Substring(6), (kind & 31) + 1, (kind & 32) != 0);
                    if (pics == null) { vm.Lost(); break; }
                    for (int i = 0; i < pics.Count; i++) {
                        double t = (k + i) / fps;
                        // below 8 frames/s, a frame halfway between this one and the last is made up
                        if (fps < 8 && shown.Count > 0 && Math.Abs(t - shown[shown.Count - 1].Key - 1 / fps) < 1e-6)
                            shown.Add(new KeyValuePair<double, bool[]>(t - 0.5 / fps, Morph.Between(shown[shown.Count - 1].Value, pics[i], w, h)));
                        shown.Add(new KeyValuePair<double, bool[]>(t, pics[i]));
                        received++;
                    }
                    break;
                }
                case 'M': {
                    if (player == null) break;
                    int s = Wire.A.IndexOf(body[1]), kind = Wire.A.IndexOf(body[2]), t0 = Wire.Val(body, 3, 4);
                    if (nseq >= 0 && s != ((nseq + 1) & 63)) { lost++; nm.Lost(); }    // wait for a fresh start
                    nseq = s;
                    List<Note> got = nm.Decode(body.Substring(7), (kind & 31) + 1, t0, (kind & 32) != 0);
                    if (got != null) foreach (Note n in got) { player.Add(n); notes++; }
                    break;
                }
            }
        }

        public void Draw()
        {
            if (player == null) return;
            double pos = player.Position;
            while (at + 1 < shown.Count && shown[at + 1].Key <= pos) at++;
            if (!draw) { drawn = at; return; }
            if (pos < 0) {
                Status(string.Format("buffering: starts in {0:F0} s  ({1} frames, {2} notes in)   ", -pos, shown.Count, notes));
                return;
            }
            if (at < 0 || at == drawn) return;
            drawn = at;
            bool[] pic = shown[at].Value;
            int cols = Math.Max(20, Terminal.Width - 1), rows = Math.Max(10, Terminal.Height - 2);
            int sc = Math.Max(1, Math.Min(cols / w, rows * 2 / h));
            StringBuilder sb = new StringBuilder("\x1b[H");
            for (int r = 0; r < h * sc / 2; r++) {
                for (int c = 0; c < w * sc; c++) {
                    bool top = pic[(2 * r / sc) * w + c / sc], bottom = pic[((2 * r + 1) / sc) * w + c / sc];
                    sb.Append(top ? bottom ? '█' : '▀' : bottom ? '▄' : ' ');
                }
                sb.Append('\n');
            }
            Console.Write(sb.ToString());
            Status(string.Format("{0:F1} s  {1}x{2} {3} fps  q stops   ", pos, w, h, fps < 8 ? fps * 2 : fps));
        }

        void Status(string s)
        {
            if (!draw) return;
            Console.Write("\x1b[" + (Math.Max(10, Terminal.Height - 1)) + ";1H\x1b[2K" + s);
        }

        public string Summary()
        {
            return string.Format("-- end of video: {0} of {1} frames, {2} notes, {3} damaged lines, {4} lost --",
                received, frames, notes, bad, lost);
        }

        public void Dispose()
        {
            if (player != null) player.Dispose();
            if (draw && Started) Console.Write("\x1b[?25h\x1b[2J\x1b[H");
        }
    }

    static class Terminal
    {
        public static int Width { get { try { return Console.WindowWidth; } catch (IOException) { return 80; } } }
        public static int Height { get { try { return Console.WindowHeight; } catch (IOException) { return 25; } } }

        [DllImport("kernel32.dll")] static extern IntPtr GetStdHandle(int n);
        [DllImport("kernel32.dll")] static extern bool GetConsoleMode(IntPtr h, out int mode);
        [DllImport("kernel32.dll")] static extern bool SetConsoleMode(IntPtr h, int mode);

        // let the classic Windows console understand ANSI escapes (Windows Terminal already does)
        public static void EnableAnsi()
        {
            if (!OperatingSystem.IsWindows()) return;
            IntPtr hOut = GetStdHandle(-11);
            int mode;
            if (GetConsoleMode(hOut, out mode)) SetConsoleMode(hOut, mode | 4);
        }
    }
}
