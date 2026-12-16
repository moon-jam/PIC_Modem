// ModemMusic: send music over the PIC modem link (V.21, 300 bit/s = ~30 characters/s).
//
//   ModemMusic server  --port COM13 [song.mp3|song.mid] [--file] [--prog N] [--init ATcmd]
//   ModemMusic client  --port COM15 [--out DIR]
//   ModemMusic transcribe song.mp3 [out.mid]       MP3 melody -> MIDI file, no modem
//   ModemMusic preview song.mp3|song.mid           play what would be streamed, no modem
//
// Server answers (ATA). For each song it turns MP3 into a melody (pitch tracker) or
// reads a MIDI file, thins it to what fits in 30 characters/s, and streams it as
// printable text lines with checksums. With --file it sends the file itself in
// blocks and resends any the client reports damaged.
// Client dials (ATD), plays notes through the Windows MIDI synth as they arrive
// (after a few seconds of buffer), or saves a received file and plays it.
//
// Only printable characters go over the link: the PIC turns CR/LF into CR LF on the
// way to the PC, so lines end in CR and the payload never contains CR or LF.
// Build: build.cmd (C# 5, .NET Framework, no packages).
using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.IO.Ports;
using System.Linq;
using System.Runtime.InteropServices;
using System.Text;
using System.Threading;

namespace ModemMusic
{
    struct Note
    {
        public double Start, Dur;   // seconds
        public int Pitch, Vel;      // MIDI note, velocity 1..127
        public int Ch;              // MIDI channel (9 = drums)
    }

    enum SendMode { Melody, Full, File }

    class Opts
    {
        public string Cmd, Port, File, Out = ".", Init;
        public SendMode Mode = SendMode.Melody;
        public int Prog = -1;
        public double Preroll = 4.0;

        public Opts(string[] a)
        {
            Cmd = a[0].ToLowerInvariant();
            for (int i = 1; i < a.Length; i++) {
                string s = a[i];
                if (s == "--port") Port = a[++i];
                else if (s == "--out") Out = a[++i];
                else if (s == "--init") Init = a[++i];
                else if (s == "--file") Mode = SendMode.File;
                else if (s == "--full") Mode = SendMode.Full;
                else if (s == "--prog") Prog = int.Parse(a[++i]);
                else if (s == "--preroll") Preroll = double.Parse(a[++i], System.Globalization.CultureInfo.InvariantCulture);
                else if (s.StartsWith("--")) throw new Exception("unknown option " + s);
                else if (File == null) File = s;
                else Out = s;
            }
        }
    }

    // Where messages go: the console, or the GUI's log and status line.
    static class Ui
    {
        public static volatile bool Stop;   // Ctrl+C, or the GUI's stop / hang up button
        static bool statusShown;

        public static Action<string> LogSink = delegate(string s) {
            if (statusShown) { Console.WriteLine(); statusShown = false; }
            Console.WriteLine(s);
        };
        public static Action<string> StatusSink = delegate(string s) {
            Console.Write("\r" + s + "   ");
            statusShown = true;
        };

        public static void Log(string s) { LogSink(s); }
        public static void Status(string s) { StatusSink(s); }
    }

    static class Program
    {
#if !GUI && !NOMAIN

        static int Main(string[] args)
        {
            if (args.Length == 0) { Usage(); return 2; }
            try {
                Opts o = new Opts(args);
                Console.CancelKeyPress += delegate(object s, ConsoleCancelEventArgs e) { e.Cancel = true; Ui.Stop = true; };
                switch (o.Cmd) {
                    case "server": return Server.Run(o);
                    case "client": return Client.Run(o);
                    case "transcribe": return Transcribe(o);
                    case "preview": return Preview(o);
                }
                Usage();
                return 2;
            } catch (Exception e) {
                Console.Error.WriteLine("error: " + e.Message);
                return 1;
            }
        }

        static void Usage()
        {
            Console.WriteLine("ModemMusic server --port COM13 [song.mp3|song.mid] [--full|--file] [--prog N] [--init ATcmd]");
            Console.WriteLine("ModemMusic client --port COM15 [--out DIR]");
            Console.WriteLine("ModemMusic transcribe song.mp3 [out.mid]");
            Console.WriteLine("ModemMusic preview song.mp3|song.mid");
        }
#endif

        // Notes for a song file: MIDI is read, anything else is decoded and pitch-tracked.
        public static List<Note> LoadNotes(string path, out int prog)
        {
            string ext = Path.GetExtension(path).ToLowerInvariant();
            if (ext == ".mid" || ext == ".midi") {
                return Smf.Read(path, out prog);       // the tune's channel, top voice
            }
            int rate;
            Ui.Log("Decoding " + Path.GetFileName(path) + " ...");
            float[] pcm = Mf.DecodeMono(path, out rate);
            Ui.Log(string.Format("  {0:F1} s at {1} Hz; tracking the melody ...", pcm.Length / (double)rate, rate));
            prog = 73;  // flute: a clean single-voice sound for a pitch-tracked tune
            return Melody.Track(pcm, rate);
        }

#if !GUI && !NOMAIN
        static int Transcribe(Opts o)
        {
            if (o.File == null) throw new Exception("give an MP3 file");
            int prog;
            List<Note> notes = LoadNotes(o.File, out prog);
            string outp = o.Out != "." ? o.Out : Path.ChangeExtension(o.File, ".melody.mid");
            Smf.Write(outp, notes, o.Prog >= 0 ? o.Prog : prog);
            List<Note> sent = Melody.Fit(notes, o.Preroll);
            Console.WriteLine(string.Format("{0} notes -> {1}; {2} of them fit the 300 bit/s link", notes.Count, outp, sent.Count));
            string[] names = { "C", "C#", "D", "D#", "E", "F", "F#", "G", "G#", "A", "A#", "B" };
            for (int i = 0; i < Math.Min(notes.Count, 40); i++)
                Console.WriteLine(string.Format("  {0,6:F2} s  {1,5:F2} s  {2}{3}  vel {4}", notes[i].Start, notes[i].Dur,
                    names[notes[i].Pitch % 12], notes[i].Pitch / 12 - 1, notes[i].Vel));
            return 0;
        }

        static int Preview(Opts o)
        {
            if (o.File == null) throw new Exception("give a song file");
            int prog;
            List<Note> notes = Melody.Fit(LoadNotes(o.File, out prog), o.Preroll);
            using (Player p = new Player(o.Prog >= 0 ? o.Prog : prog)) {
                p.Begin(0.5);
                foreach (Note n in notes) p.Add(n);
                p.EndOfSong();
                Console.WriteLine(string.Format("Playing {0} notes (Ctrl+C stops)", notes.Count));
                while (!p.Done && !Ui.Stop) Thread.Sleep(100);
            }
            return 0;
        }
#endif
    }

    // ---------------------------------------------------------------- link format

    static class Wire
    {
        // 64 printable symbols; no CR, LF, '+' (modem escape) or space
        public const string A = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-_";
        public const double CharsPerSec = 29.0;    // 300 bit/s is 30 characters/s; keep a margin
        public const int NotesPerLine = 8;
        public const int FileBlock = 45;           // bytes per data line (60 symbols)

        public static string Num(int v, int digits)
        {
            char[] c = new char[digits];
            for (int i = digits - 1; i >= 0; i--) { c[i] = A[v & 63]; v >>= 6; }
            return new string(c);
        }

        public static int Val(string s, int at, int digits)
        {
            int v = 0;
            for (int i = 0; i < digits; i++) {
                int d = A.IndexOf(s[at + i]);
                if (d < 0) throw new FormatException();
                v = v << 6 | d;
            }
            return v;
        }

        public static string Check(string body)
        {
            int a = 0, b = 0;
            foreach (char c in body) { a = (a + c) % 4093; b = (b + a) % 4093; }
            return Num((a ^ (b << 5)) & 4095, 2);
        }

        public static string Seal(string body) { return body + Check(body); }

        // body of a sealed line, or null if the checksum is wrong
        public static string Open(string line)
        {
            if (line.Length < 3) return null;
            string body = line.Substring(0, line.Length - 2);
            return Check(body) == line.Substring(line.Length - 2) ? body : null;
        }

        // A note line: 'N', start of its first note (10 ms units, 3 symbols), then per
        // note 4 symbols = 24 bits: delta 8 (10 ms), duration 8 (10 ms), pitch 6, velocity 2.
        public static List<string> NoteLines(List<Note> notes)
        {
            List<string> lines = new List<string>();
            int i = 0;
            while (i < notes.Count) {
                int t0 = (int)Math.Round(notes[i].Start * 100);
                StringBuilder sb = new StringBuilder("N" + Num(t0, 3));
                int prev = t0, k = 0;
                for (; i < notes.Count && k < NotesPerLine; i++, k++) {
                    int t = (int)Math.Round(notes[i].Start * 100);
                    if (t - prev > 255) break;
                    int dur = Math.Max(1, Math.Min(255, (int)Math.Round(notes[i].Dur * 100)));
                    int p = notes[i].Pitch;
                    while (p < 30) p += 12;
                    while (p > 92) p -= 12;
                    if (notes[i].Ch == 9) p = Math.Max(30, Math.Min(92, notes[i].Pitch));
                    int v = notes[i].Vel >= 110 ? 3 : notes[i].Vel >= 85 ? 2 : notes[i].Vel >= 55 ? 1 : 0;
                    int bits = (t - prev) << 16 | dur << 8 | (p - 30) << 2 | v;
                    sb.Append(Num(bits, 4));
                    prev = t;
                }
                lines.Add(Seal(sb.ToString()));
            }
            return lines;
        }

        // Full songs: one channel per line, 'C' + channel symbol + the N line body.
        // Lines of all channels go out in order of their first note. preroll is the
        // shortest buffer for which every line arrives before its first note plays.
        public static List<string> ChannelLines(List<Note> notes, out double preroll)
        {
            List<KeyValuePair<double, string>> all = new List<KeyValuePair<double, string>>();
            foreach (IGrouping<int, Note> g in notes.GroupBy(q => q.Ch)) {
                List<Note> cn = g.OrderBy(q => q.Start).ToList();
                List<string> ls = NoteLines(cn);
                int at = 0;
                foreach (string l in ls) {
                    all.Add(new KeyValuePair<double, string>(cn[at].Start, "C" + A[g.Key] + l.Substring(1, l.Length - 3)));
                    at += (l.Length - 6) / 4;
                }
            }
            all = all.OrderBy(q => q.Key).ToList();
            double chars = 50;                      // the header line
            preroll = 3;
            List<string> r = new List<string>();
            foreach (KeyValuePair<double, string> l in all) {
                string sealedLine = Seal(l.Value);
                chars += sealedLine.Length + 1;
                preroll = Math.Max(preroll, chars / CharsPerSec - l.Key + 0.5);
                r.Add(sealedLine);
            }
            preroll = Math.Ceiling(preroll);
            return r;
        }

        public static List<Note> ParseNotes(string body)
        {
            List<Note> r = new List<Note>();
            int ch = 0;
            if (body[0] == 'C') {                   // channel line: drop the channel symbol
                ch = A.IndexOf(body[1]);
                body = "N" + body.Substring(2);
            }
            int t = Val(body, 1, 3);
            for (int at = 4; at + 4 <= body.Length; at += 4) {
                int bits = Val(body, at, 4);
                t += bits >> 16 & 255;
                Note n;
                n.Start = t / 100.0;
                n.Dur = (bits >> 8 & 255) / 100.0;
                n.Pitch = 30 + (bits >> 2 & 63);
                n.Vel = new int[] { 45, 70, 95, 120 }[bits & 3];
                n.Ch = ch;
                r.Add(n);
            }
            return r;
        }

        public static string Clean(string s)
        {
            StringBuilder sb = new StringBuilder();
            foreach (char c in s) if (c >= 32 && c < 127 && c != '+' && c != ',') sb.Append(c);
            return sb.ToString();
        }
    }

    // ---------------------------------------------------------------- modem port

    // Bytes through the serial port, for the speed display. Includes AT commands and replies.
    static class Traffic
    {
        public static long Sent, Received;
    }

    // A text line to the other side: the modem, or a stand-in for tests.
    interface IPort
    {
        void Send(string s);
        string ReadLine(int timeoutMs);
    }

    class Modem : IDisposable, IPort
    {
        readonly SerialPort port;
        readonly StringBuilder buf = new StringBuilder();
        readonly Queue<string> lines = new Queue<string>();

        public Modem(string name)
        {
            port = new SerialPort(name, 9600, Parity.None, 8, StopBits.One);
            port.Encoding = Encoding.GetEncoding(28591);
            port.DtrEnable = true;      // the commercial modem hangs up when DTR drops (&D2)
            port.RtsEnable = true;
            port.Open();
            port.DiscardInBuffer();
        }

        public void Dispose() { if (port.IsOpen) port.Close(); }

        public void Send(string s)
        {
            port.Write(s);
            Interlocked.Add(ref Traffic.Sent, s.Length);
        }

        void Pump()
        {
            string s = port.ReadExisting();
            if (s.Length > 0) Interlocked.Add(ref Traffic.Received, s.Length);
            foreach (char c in s) {
                if (c == '\r' || c == '\n') {
                    if (buf.Length > 0) lines.Enqueue(buf.ToString());
                    buf.Length = 0;
                } else
                    buf.Append(c);
            }
        }

        // next complete line, or null after timeoutMs
        public string ReadLine(int timeoutMs)
        {
            Stopwatch sw = Stopwatch.StartNew();
            for (;;) {
                Pump();
                if (lines.Count > 0) return lines.Dequeue();
                if (sw.ElapsedMilliseconds >= timeoutMs || Ui.Stop) return null;
                Thread.Sleep(10);
            }
        }

        // send an AT command and wait for a line starting with one of the answers
        public string Command(string cmd, int timeoutMs, params string[] answers)
        {
            lines.Clear();
            Send(cmd + "\r");
            Stopwatch sw = Stopwatch.StartNew();
            while (sw.ElapsedMilliseconds < timeoutMs && !Ui.Stop) {
                string l = ReadLine(100);
                if (l == null) continue;
                foreach (string a in answers) if (l.StartsWith(a)) return l;
                if (l.StartsWith("ERROR")) return l;
            }
            return null;
        }

        public void Hangup()
        {
            Thread.Sleep(1200);
            Send("+++");
            Thread.Sleep(1300);
            Command("ATH", 3000, "OK");
        }

        // Answer or dial until CONNECT; null if the user stopped
        public string Connect(string cmd, int waitMs)
        {
            while (!Ui.Stop) {
                Ui.Log(cmd + " ...");
                string r = Command(cmd, waitMs, "CONNECT", "NO CARRIER", "NO ANSWER", "BUSY");
                if (r != null && r.StartsWith("CONNECT")) return r;
                Ui.Log("  " + (r ?? "no answer") + ", trying again");
                Thread.Sleep(1000);
            }
            return null;
        }
    }

    // ---------------------------------------------------------------- server

    static class Server
    {
        // Open the port and answer (ATA) until a CONNECT; null if stopped first.
        public static Modem Answer(string port, string init)
        {
            Modem m = new Modem(port);
            try {
                if (m.Command("AT", 2000, "OK") == null) throw new Exception("no OK from the modem on " + port);
                m.Command("ATE0", 2000, "OK");
                if (init != null) Ui.Log(init + ": " + m.Command(init, 3000, "OK"));
                Ui.Log("Answering. Start the client (it dials with ATD).");
                string c = m.Connect("ATA", 60000);
                if (c == null) { m.Dispose(); return null; }
                Ui.Log("Connected: " + c);
                return m;
            } catch {
                m.Dispose();
                throw;
            }
        }

        // Tell the client we are leaving (the PIC may not notice our hang-up), hang up.
        public static void Bye(Modem m)
        {
            Ui.Stop = false;
            Line(m, Wire.Seal("Q"));
            Ui.Log("Hanging up");
            m.Hangup();
            m.Dispose();
        }

        public static int Run(Opts o)
        {
            if (o.Port == null) throw new Exception("--port COMn (the commercial modem)");
            Modem m = Answer(o.Port, o.Init);
            if (m == null) return 1;
            string file = o.File;
            for (;;) {
                if (file == null) {
                    Console.Write("Song to send (MP3/WAV/FLAC/MIDI; add --full for every note of a MIDI file, --file for the file itself; Enter hangs up): ");
                    string s = Console.ReadLine();
                    if (s == null || s.Trim().Length == 0) break;
                    s = s.Trim();
                    SendMode sm = o.Mode;
                    if (s.EndsWith(" --file")) { sm = SendMode.File; s = s.Substring(0, s.Length - 7).Trim(); }
                    else if (s.EndsWith(" --full")) { sm = SendMode.Full; s = s.Substring(0, s.Length - 7).Trim(); }
                    if (!Send(m, s.Trim('"'), sm, o.Prog, o.Preroll)) break;
                } else {
                    if (!Send(m, file, o.Mode, o.Prog, o.Preroll)) break;
                    file = null;
                }
                if (Ui.Stop) break;
            }
            Bye(m);
            return 0;
        }

        // Send a song as its melody (Melody), every note of a MIDI file (Full) or the
        // file itself (File). prog < 0: the song's own instrument. False when the line
        // dropped or we were stopped.
        public static bool Send(Modem m, string path, SendMode mode, int prog, double preroll)
        {
            if (!File.Exists(path)) { Ui.Log("no such file: " + path); return true; }
            if (mode == SendMode.File) return SendFile(m, path);
            if (mode == SendMode.Full) return SendFull(m, path, prog);
            return SendSong(m, path, prog, preroll);
        }

        public static bool IsMidi(string path)
        {
            string ext = Path.GetExtension(path).ToLowerInvariant();
            return ext == ".mid" || ext == ".midi";
        }

        // Every note of every instrument, played as it arrives after a buffer long
        // enough that nothing is late. Recordings (MP3, WAV, FLAC) are transcribed
        // to MIDI first, the same notes "transcribe" / To MIDI save; none are dropped.
        static bool SendFull(Modem m, string path, int progArg)
        {
            int[] progs;
            List<Note> notes;
            if (IsMidi(path))
                notes = Smf.Read(path, out progs, true);
            else {
                int prog;
                notes = Program.LoadNotes(path, out prog);
                progs = new int[16];
                progs[0] = progArg >= 0 ? progArg : prog;
                Ui.Log("Transcribed to " + notes.Count + " notes");
            }
            if (notes.Count == 0) { Ui.Log("No notes to send"); return true; }
            double preroll;
            List<string> lines = Wire.ChannelLines(notes, out preroll);
            double len = notes.Count > 0 ? notes.Max(q => q.Start + q.Dur) : 0;
            int[] chans = notes.Select(q => q.Ch).Distinct().OrderBy(q => q).ToArray();
            Ui.Log(string.Format("Streaming all {0} notes ({1:F0} s, {2} instruments) in {3} lines; playback starts after a {4:F0} s buffer",
                notes.Count, len, chans.Length, lines.Count, preroll));
            string title = Wire.Clean(Path.GetFileNameWithoutExtension(path));
            if (title.Length > 24) title = title.Substring(0, 24);
            string pr = string.Join(".", chans.Select(c => Wire.A[c].ToString() + Wire.Num(progs[c], 2)).ToArray());
            if (!Line(m, Wire.Seal("G" + (int)(preroll * 10) + "," + notes.Count + "," + pr + "," + title))) return false;
            Stopwatch sw = Stopwatch.StartNew();
            for (int i = 0; i < lines.Count; i++) {
                if (Ui.Stop) return false;
                if (!Line(m, lines[i])) return false;
                if (i % 5 == 4 || i == lines.Count - 1)
                    Ui.Status(string.Format("sent {0}/{1} lines, {2:F0} s", i + 1, lines.Count, sw.Elapsed.TotalSeconds));
            }
            Line(m, Wire.Seal("E"));
            Ui.Log("Song sent; the client keeps playing for a while.");
            return true;
        }

        // write a line at the link's pace; false if the remote hung up
        static bool Line(Modem m, string line)
        {
            m.Send(line + "\r");
            Thread.Sleep((int)((line.Length + 1) * 1000 / Wire.CharsPerSec));
            string r;
            while ((r = m.ReadLine(0)) != null)
                if (r.StartsWith("NO CARRIER")) { Ui.Log("Line dropped"); return false; }
            return true;
        }

        static bool SendSong(Modem m, string path, int progArg, double preroll)
        {
            int prog;
            List<Note> all = Program.LoadNotes(path, out prog);
            if (progArg >= 0) prog = progArg;
            List<Note> notes = Melody.Fit(all, preroll);
            List<string> lines = Wire.NoteLines(notes);
            double len = notes.Count > 0 ? notes[notes.Count - 1].Start + notes[notes.Count - 1].Dur : 0;
            Ui.Log(string.Format("Streaming {0} of {1} notes ({2:F0} s) in {3} lines", notes.Count, all.Count, len, lines.Count));
            string title = Wire.Clean(Path.GetFileNameWithoutExtension(path));
            if (title.Length > 30) title = title.Substring(0, 30);
            if (!Line(m, Wire.Seal("H" + prog + "," + (int)(preroll * 10) + "," + notes.Count + "," + title))) return false;
            Stopwatch sw = Stopwatch.StartNew();
            for (int i = 0; i < lines.Count; i++) {
                if (Ui.Stop) return false;
                if (!Line(m, lines[i])) return false;
                if (i % 10 == 9 || i == lines.Count - 1)
                    Ui.Status(string.Format("sent {0}/{1} lines, {2:F0} s ", i + 1, lines.Count, sw.Elapsed.TotalSeconds));
            }
            Line(m, Wire.Seal("E"));
            Ui.Log("Song sent; the client finishes playing about " + preroll + " s later.");
            return true;
        }

        static bool SendFile(Modem m, string path)
        {
            byte[] data = File.ReadAllBytes(path);
            int blocks = (data.Length + Wire.FileBlock - 1) / Wire.FileBlock;
            double secs = (blocks * (Wire.FileBlock * 4 / 3 + 7)) / Wire.CharsPerSec;
            Ui.Log(string.Format("Sending {0} ({1} bytes, {2} blocks): about {3:F0} minutes", Path.GetFileName(path), data.Length, blocks, secs / 60));
            string name = Wire.Clean(Path.GetFileName(path));
            if (!Line(m, Wire.Seal("F" + name + "," + data.Length + "," + Crc32.Of(data).ToString("x8")))) return false;
            List<int> todo = Enumerable.Range(0, blocks).ToList();
            for (int round = 0; round < 6 && todo.Count > 0; round++) {
                if (round > 0) Ui.Log("Resending " + todo.Count + " blocks");
                Stopwatch sw = Stopwatch.StartNew();
                for (int k = 0; k < todo.Count; k++) {
                    if (Ui.Stop) return false;
                    int b = todo[k];
                    int n = Math.Min(Wire.FileBlock, data.Length - b * Wire.FileBlock);
                    if (!Line(m, Wire.Seal("D" + Wire.Num(b, 3) + B64.Enc(data, b * Wire.FileBlock, n)))) return false;
                    if (k % 5 == 4 || k == todo.Count - 1) {
                        double left = (todo.Count - k - 1) * sw.Elapsed.TotalSeconds / (k + 1);
                        Ui.Status(string.Format("{0}/{1} blocks, {2:F0} s left   ", k + 1, todo.Count, left));
                    }
                }
                if (!Line(m, Wire.Seal("Z"))) return false;
                todo = Missing(m);
                if (todo == null) return false;
            }
            Ui.Log(todo.Count == 0 ? "File delivered" : "Gave up with " + todo.Count + " blocks missing");
            return true;
        }

        // the client's answer: K = all good, R... = blocks to resend, then R. ends the list
        static List<int> Missing(Modem m)
        {
            List<int> r = new List<int>();
            Stopwatch sw = Stopwatch.StartNew();
            while (sw.ElapsedMilliseconds < 60000 && !Ui.Stop) {
                string l = m.ReadLine(200);
                if (l == null) continue;
                if (l.StartsWith("NO CARRIER")) return null;
                string body = Wire.Open(l);
                if (body == null) continue;
                if (body == "K") return r;
                if (body == "R.") return r;
                if (body[0] == 'R')
                    for (int at = 1; at + 3 <= body.Length; at += 3) r.Add(Wire.Val(body, at, 3));
            }
            Ui.Log("No answer from the client about missing blocks");
            return r;
        }
    }

    // ---------------------------------------------------------------- client

    static class Client
    {
        public static int Run(Opts o)
        {
            if (o.Port == null) throw new Exception("--port COMn (the PIC modem)");
            return Run(o.Port, o.Out);
        }

        // Dial (ATD) until CONNECT, then play or save what arrives until the call ends.
        public static int Run(string port, string outDir)
        {
            using (Modem m = new Modem(port)) {
                if (m.Command("AT", 2000, "OK") == null) throw new Exception("no OK from the modem on " + port);
                m.Command("ATE0", 2000, "OK");      // no echo: our replies must not come back to us
                string c = m.Connect("ATD", 35000);
                if (c == null) return 1;
                Ui.Log("Connected: " + c + ". Waiting for music.");
                if (Receive(m, outDir)) { Ui.Stop = false; m.Hangup(); }
            }
            return 0;
        }

        // true when we have to hang up ourselves (Ctrl+C, or the server said goodbye)
        static bool Receive(Modem m, string outDir)
        {
            Player player = null;
            FileRx file = null;
            int bad = 0;
            try {
                while (!Ui.Stop) {
                    string l = m.ReadLine(200);
                    if (l == null) continue;
                    if (l.StartsWith("NO CARRIER")) { Ui.Log("Line dropped"); return false; }
                    string body = Wire.Open(l);
                    if (body == null) {
                        bad++;
                        if (file != null && l.Length > 4 && l[0] == 'D') file.Damaged(l);
                        continue;
                    }
                    switch (body[0]) {
                        case 'H': {
                            string[] f = body.Substring(1).Split(new char[] { ',' }, 4);
                            if (player != null) player.Dispose();
                            player = new Player(int.Parse(f[0]));
                            player.Begin(int.Parse(f[1]) / 10.0);
                            Ui.Log(string.Format("Song \"{0}\": {1} notes, starts in {2} s", f.Length > 3 ? f[3] : "", f[2], int.Parse(f[1]) / 10.0));
                            break;
                        }
                        case 'G': {
                            string[] f = body.Substring(1).Split(new char[] { ',' }, 4);
                            if (player != null) player.Dispose();
                            player = new Player(0);
                            foreach (string cp in f[2].Split('.'))
                                if (cp.Length == 3) player.Program(Wire.A.IndexOf(cp[0]), Wire.Val(cp, 1, 2));
                            player.Begin(int.Parse(f[0]) / 10.0);
                            Ui.Log(string.Format("Song \"{0}\": all {1} notes, starts in {2} s", f.Length > 3 ? f[3] : "", f[1], int.Parse(f[0]) / 10.0));
                            break;
                        }
                        case 'C':
                        case 'N':
                            if (player != null)
                                foreach (Note n in Wire.ParseNotes(body)) player.Add(n);
                            if (player != null)
                                Ui.Status(player.Position < 0
                                    ? string.Format("received {0} notes, buffering: starts in {1:F0} s, {2} bad lines", player.Count, -player.Position, bad)
                                    : string.Format("received {0} notes, playing at {1:F1} s, {2} bad lines", player.Count, player.Position, bad));
                            break;
                        case 'E':
                            if (player != null) player.EndOfSong();
                            Ui.Log("End of song received");
                            break;
                        case 'F': {
                            string[] f = body.Substring(1).Split(',');
                            file = new FileRx(f[0], int.Parse(f[1]), Convert.ToUInt32(f[2], 16));
                            Ui.Log(string.Format("Receiving file {0} ({1} bytes)", f[0], f[1]));
                            break;
                        }
                        case 'D':
                            if (file != null) {
                                file.Block(Wire.Val(body, 1, 3), body.Substring(4));
                                Ui.Status(string.Format("{0}/{1} blocks   ", file.Have, file.Blocks));
                            }
                            break;
                        case 'Q':
                            Ui.Log("Server hung up");
                            while (player != null && !player.Done && !Ui.Stop) Thread.Sleep(100);
                            Mci.Wait();             // a received file may still be playing
                            return true;
                        case 'Z':
                            if (file != null && file.Finish(m, outDir)) file = null;
                            break;
                    }
                }
                return true;                // Ctrl+C
            } finally {
                if (player != null) player.Dispose();
            }
        }
    }

    class FileRx
    {
        readonly string name;
        readonly int size;
        readonly uint crc;
        readonly byte[][] blocks;
        public int Blocks { get { return blocks.Length; } }
        public int Have { get { return blocks.Count(b => b != null); } }

        public FileRx(string name, int size, uint crc)
        {
            this.name = name;
            this.size = size;
            this.crc = crc;
            blocks = new byte[(size + Wire.FileBlock - 1) / Wire.FileBlock][];
        }

        public void Block(int i, string data)
        {
            if (i < blocks.Length) blocks[i] = B64.Dec(data);
        }

        public void Damaged(string line) { }

        // true when the file is complete and saved
        public bool Finish(Modem m, string dir)
        {
            List<int> miss = new List<int>();
            for (int i = 0; i < blocks.Length; i++) if (blocks[i] == null) miss.Add(i);
            if (miss.Count > 0) {
                Ui.Log("Asking again for " + miss.Count + " blocks");
                for (int at = 0; at < miss.Count; at += 18) {
                    StringBuilder sb = new StringBuilder("R");
                    for (int k = at; k < Math.Min(miss.Count, at + 18); k++) sb.Append(Wire.Num(miss[k], 3));
                    Reply(m, Wire.Seal(sb.ToString()));
                }
                Reply(m, Wire.Seal("R."));
                return false;
            }
            Reply(m, Wire.Seal("K"));
            byte[] data = blocks.SelectMany(b => b).Take(size).ToArray();
            if (Crc32.Of(data) != crc) { Ui.Log("CRC mismatch: file damaged"); return true; }
            string path = Path.Combine(dir, "received_" + name);
            File.WriteAllBytes(path, data);
            Ui.Log("Saved " + path + "; playing it");
            Mci.PlayAsync(Path.GetFullPath(path));
            return true;
        }

        // through the PIC: it sends a line when it sees CR (and at most 62 characters)
        static void Reply(Modem m, string line)
        {
            m.Send(line + "\r");
            Thread.Sleep((int)((line.Length + 3) * 1000 / Wire.CharsPerSec) + 300);
        }
    }

    // ---------------------------------------------------------------- melody

    static class Melody
    {
        // Monophonic pitch tracker (YIN) on a band-limited, ~11 kHz mono signal.
        public static List<Note> Track(float[] x, int rate)
        {
            int dec = Math.Max(1, (int)Math.Round(rate / 11025.0));
            int sr = rate / dec;
            float[] y = Lowpass(x, rate, Math.Min(2000, 0.45 * sr), dec);   /* the melody band */
            y = Highpass(y, sr, 120);
            const int N = 1024, hop = 256;
            int tauMin = sr / 1100, tauMax = sr / 75, W = N - tauMax;
            int frames = Math.Max(0, (y.Length - N) / hop);
            double[] f0 = new double[frames], rms = new double[frames];
            double[] d = new double[tauMax + 1];
            for (int f = 0; f < frames; f++) {
                int o = f * hop;
                double e = 0;
                for (int i = 0; i < N; i++) e += y[o + i] * y[o + i];
                rms[f] = Math.Sqrt(e / N);
                d[0] = 1;
                double run = 0;
                int best = -1;
                for (int tau = 1; tau <= tauMax; tau++) {
                    double s = 0;
                    for (int i = 0; i < W; i++) {
                        double v = y[o + i] - y[o + i + tau];
                        s += v * v;
                    }
                    run += s;
                    d[tau] = run > 0 ? s * tau / run : 1;
                }
                for (int tau = tauMin; tau < tauMax; tau++) {
                    if (d[tau] < 0.15) {
                        while (tau + 1 < tauMax && d[tau + 1] < d[tau]) tau++;
                        best = tau;
                        break;
                    }
                }
                if (best < 0) { f0[f] = 0; continue; }
                double a = d[best - 1], b = d[best], c = d[best + 1];
                double den = a - 2 * b + c;
                double t = best + (den != 0 ? 0.5 * (a - c) / den : 0);
                f0[f] = sr / t;
            }

            // loudness gate: a tenth of the loud parts
            double gate = 0.1 * Percentile(rms, 0.9);
            double[] mid = new double[frames];
            for (int f = 0; f < frames; f++)
                mid[f] = f0[f] > 0 && rms[f] > gate ? 69 + 12 * Math.Log(f0[f] / 440, 2) : 0;
            List<Note> yin = Segment(mid, rms, 2, hop / (double)sr, N / 2.0 / sr);

            // YIN only hears a pitch where one clean voice stands out. A full mix (singing over
            // synths and drums) rarely gives it one: then follow the strongest harmonic sound.
            double len = x.Length / (double)rate, covered = yin.Sum(q => q.Dur);
            if (covered >= 0.3 * len) return yin;
            List<Note> mix = TrackMix(x, rate);
            Ui.Log(string.Format("  only {0:F0}% of the song has a clear single voice; following the loudest melody line instead", 100 * covered / len));
            return mix.Sum(q => q.Dur) > covered ? mix : yin;
        }

        static double Percentile(double[] v, double p)
        {
            if (v.Length == 0) return 0;
            double[] s = (double[])v.Clone();
            Array.Sort(s);
            return s[Math.Min(s.Length - 1, (int)(s.Length * p))];
        }

        // Predominant melody of a full mix: for each frame of a spectrogram, the pitch whose
        // harmonics add up loudest (only spectral peaks count, so drums weigh less), E3 to D6.
        public static List<Note> TrackMix(float[] x, int rate)
        {
            int dec = Math.Max(1, (int)Math.Round(rate / 11025.0));
            int sr = rate / dec;
            float[] y = Lowpass(x, rate, 0.45 * sr, dec);
            const int N = 2048, hop = 256, Lo = 52, Hi = 86, Harm = 8;
            int frames = Math.Max(0, (y.Length - N) / hop);
            double binHz = sr / (double)N;
            double[] win = new double[N];
            for (int i = 0; i < N; i++) win[i] = 0.5 - 0.5 * Math.Cos(2 * Math.PI * i / N);
            // each candidate's harmonics, as bin ranges half a semitone either side
            int[,] kLo = new int[Hi - Lo + 1, Harm], kHi = new int[Hi - Lo + 1, Harm];
            for (int p = Lo; p <= Hi; p++)
                for (int h = 0; h < Harm; h++) {
                    double fq = 440 * Math.Pow(2, (p - 69) / 12.0) * (h + 1);
                    kLo[p - Lo, h] = Math.Max(1, (int)Math.Floor(fq * Math.Pow(2, -1 / 24.0) / binHz));
                    kHi[p - Lo, h] = Math.Max(kLo[p - Lo, h] + 1, (int)Math.Ceiling(fq * Math.Pow(2, 1 / 24.0) / binHz));
                }
            double[] re = new double[N], im = new double[N], mag = new double[N / 2], peak = new double[N / 2];
            double[] mid = new double[frames], level = new double[frames], sal = new double[frames];
            for (int f = 0; f < frames; f++) {
                int o = f * hop;
                double e = 0;
                for (int i = 0; i < N; i++) {
                    re[i] = y[o + i] * win[i];
                    im[i] = 0;
                    e += y[o + i] * y[o + i];
                }
                level[f] = Math.Sqrt(e / N);
                Fft(re, im);
                for (int k = 0; k < N / 2; k++) mag[k] = Math.Sqrt(Math.Sqrt(re[k] * re[k] + im[k] * im[k]));
                for (int k = 1; k < N / 2 - 1; k++)
                    peak[k] = mag[k] > mag[k - 1] && mag[k] >= mag[k + 1] ? mag[k] : 0;
                double best = 0;
                int bp = 0;
                for (int p = Lo; p <= Hi; p++) {
                    double s = 0, w = 1;
                    for (int h = 0; h < Harm; h++, w *= 0.8) {
                        if (kHi[p - Lo, h] >= N / 2 - 1) break;
                        double m = 0;
                        for (int k = kLo[p - Lo, h]; k <= kHi[p - Lo, h]; k++) if (peak[k] > m) m = peak[k];
                        s += w * m;
                    }
                    if (s > best) { best = s; bp = p; }
                }
                sal[f] = best;
                mid[f] = bp;
            }
            // quiet or weakly pitched frames are rests
            double gate = 0.1 * Percentile(level, 0.9), sgate = 0.4 * Percentile(sal, 0.9);
            // and so are frames whose best pitch is the lowest candidate: that is bass from below the range
            for (int f = 0; f < frames; f++) if (level[f] <= gate || sal[f] <= sgate || mid[f] == Lo) mid[f] = 0;
            return Segment(mid, level, 3, hop / (double)sr, N / 2.0 / sr);
        }

        static void Fft(double[] re, double[] im)
        {
            int n = re.Length;
            for (int i = 1, j = 0; i < n; i++) {
                int bit = n >> 1;
                for (; (j & bit) != 0; bit >>= 1) j ^= bit;
                j ^= bit;
                if (i < j) {
                    double t = re[i]; re[i] = re[j]; re[j] = t;
                    t = im[i]; im[i] = im[j]; im[j] = t;
                }
            }
            for (int len = 2; len <= n; len <<= 1) {
                double ang = -2 * Math.PI / len, wr = Math.Cos(ang), wi = Math.Sin(ang);
                for (int i = 0; i < n; i += len) {
                    double cr = 1, ci = 0;
                    for (int k = 0; k < len / 2; k++) {
                        int a = i + k, b = a + len / 2;
                        double xr = re[b] * cr - im[b] * ci, xi = re[b] * ci + im[b] * cr;
                        re[b] = re[a] - xr; im[b] = im[a] - xi;
                        re[a] += xr; im[a] += xi;
                        double t = cr * wr - ci * wi;
                        ci = cr * wi + ci * wr;
                        cr = t;
                    }
                }
            }
        }

        // frame pitches (MIDI, 0 = rest) to notes: a median over the voiced frames nearby
        // removes single-frame octave jumps, then runs of one pitch become notes
        static List<Note> Segment(double[] mid, double[] level, int halfWin, double fs, double t0)
        {
            int frames = mid.Length;
            double loud = Percentile(level, 0.95) + 1e-9;
            double[] med = new double[frames];
            for (int f = 0; f < frames; f++) {
                if (mid[f] == 0) continue;
                List<double> w = new List<double>();
                for (int k = Math.Max(0, f - halfWin); k <= Math.Min(frames - 1, f + halfWin); k++) if (mid[k] > 0) w.Add(mid[k]);
                w.Sort();
                med[f] = w[w.Count / 2];
            }
            double[] rms = level;

            List<Note> notes = new List<Note>();
            int start = -1, pitch = 0;
            double vsum = 0;
            for (int f = 0; f <= frames; f++) {
                bool on = f < frames && med[f] > 0;
                bool same = on && start >= 0 && Math.Abs(med[f] - pitch) < 0.75;
                if (start >= 0 && !same) {
                    int len = f - start;
                    if (len >= 4) {
                        Note n;
                        n.Start = start * fs + t0;
                        n.Dur = len * fs;
                        n.Pitch = pitch;
                        n.Vel = Math.Max(40, Math.Min(127, (int)(127 * Math.Sqrt(vsum / len / loud))));
                        n.Ch = 0;
                        // join a note to the previous one if it continues the same pitch
                        if (notes.Count > 0) {
                            Note p = notes[notes.Count - 1];
                            if (p.Pitch == n.Pitch && n.Start - (p.Start + p.Dur) < 2.5 * fs) {
                                p.Dur = n.Start + n.Dur - p.Start;
                                notes[notes.Count - 1] = p;
                                start = -1;
                                goto next;
                            }
                        }
                        notes.Add(n);
                    }
                    start = -1;
                }
            next:
                if (on && start < 0) { start = f; pitch = (int)Math.Round(med[f]); vsum = 0; }
                if (on) vsum += rms[f];
            }
            return notes;
        }

        static float[] Lowpass(float[] x, int rate, double cut, int dec)
        {
            // windowed-sinc FIR, 63 taps, then keep every dec-th sample
            const int T = 63;
            double[] h = new double[T];
            double fc = cut / rate, sum = 0;
            for (int i = 0; i < T; i++) {
                double m = i - (T - 1) / 2.0;
                double s = m == 0 ? 2 * fc : Math.Sin(2 * Math.PI * fc * m) / (Math.PI * m);
                h[i] = s * (0.54 - 0.46 * Math.Cos(2 * Math.PI * i / (T - 1)));
                sum += h[i];
            }
            float[] y = new float[Math.Max(0, (x.Length - T) / dec + 1)];
            for (int j = 0; j < y.Length; j++) {
                double acc = 0;
                int o = j * dec;
                for (int i = 0; i < T; i++) acc += h[i] * x[o + i];
                y[j] = (float)(acc / sum);
            }
            return y;
        }

        static float[] Highpass(float[] x, int rate, double cut)
        {
            double rc = 1 / (2 * Math.PI * cut), dt = 1.0 / rate, a = rc / (rc + dt);
            float[] y = new float[x.Length];
            double py = 0, px = 0;
            for (int i = 0; i < x.Length; i++) {
                py = a * (py + x[i] - px);
                px = x[i];
                y[i] = (float)py;
            }
            return y;
        }

        // The channel that carries the tune: highest average pitch among the channels
        // with at least a tenth of the notes (accompaniment tends to sit lower). Its notes,
        // top voice only, all on channel 0.
        public static List<Note> MainChannel(List<Note> all)
        {
            return MainChannel(all, null);
        }

        // A track named for the tune (Vocal, Voice, Melody, Singer) wins over the pitch rule.
        // Where that part rests for 3 s or more (intro, solos), the pitch rule's part plays.
        public static List<Note> MainChannel(List<Note> all, string[] names)
        {
            int best = -1;
            if (names != null)
                for (int ch = 0; ch < 16 && best < 0; ch++) {
                    string n = (names[ch] ?? "").ToLowerInvariant();
                    if (ch != 9 && (n.Contains("vocal") || n.Contains("voice") || n.Contains("melod") || n.Contains("sing"))
                        && all.Count(q => q.Ch == ch) >= all.Count / 20)
                        best = ch;
                }
            int high = HighestChannel(all, best);
            if (best < 0) best = high;
            List<Note> mel = Skyline(all.Where(q => q.Ch == best).ToList());
            if (best != high && high >= 0) {
                List<Note> fill = Skyline(all.Where(q => q.Ch == high).ToList());
                List<double[]> gaps = new List<double[]>();
                double end = 0;
                foreach (Note n in mel) {
                    if (n.Start - end >= 3) gaps.Add(new[] { end, n.Start });
                    end = Math.Max(end, n.Start + n.Dur);
                }
                gaps.Add(new[] { end, double.MaxValue });
                foreach (Note f in fill)
                    foreach (double[] g in gaps)
                        if (f.Start >= g[0] + 0.2 && f.Start < g[1] - 0.2) {
                            Note n = f;
                            n.Dur = Math.Min(n.Dur, g[1] - 0.1 - n.Start);
                            mel.Add(n);
                            break;
                        }
                mel = mel.OrderBy(q => q.Start).ToList();
            }
            for (int i = 0; i < mel.Count; i++) { Note n = mel[i]; n.Ch = best < 0 ? 0 : best; mel[i] = n; }
            return mel;
        }

        // highest average pitch among the channels with at least a tenth of the notes
        static int HighestChannel(List<Note> all, int except)
        {
            int best = -1;
            double bestPitch = -1;
            for (int ch = 0; ch < 16; ch++) {
                if (ch == 9 || ch == except) continue;
                List<Note> c = all.Where(q => q.Ch == ch).ToList();
                if (c.Count < all.Count / 10 || c.Count == 0) continue;
                double avg = c.Average(q => q.Pitch);
                if (avg > bestPitch) { bestPitch = avg; best = ch; }
            }
            return best;
        }

        // Keep the top voice: a note goes when a higher one starts within 40 ms of it,
        // and a lower note is cut short when a higher one starts while it sounds.
        public static List<Note> Skyline(List<Note> all)
        {
            List<Note> s = all.OrderBy(q => q.Start).ThenByDescending(q => q.Pitch).ToList();
            List<Note> r = new List<Note>();
            foreach (Note n in s) {
                if (r.Count > 0) {
                    Note p = r[r.Count - 1];
                    if (n.Start - p.Start < 0.04) continue;          // chord: p is the higher one
                    if (p.Start + p.Dur > n.Start) {                    // overlap: cut the earlier
                        p.Dur = Math.Max(0.02, n.Start - p.Start);
                        r[r.Count - 1] = p;
                    }
                }
                r.Add(n);
            }
            return r;
        }

        // Drop notes so every line arrives before its first note has to play. A note
        // only plays once its whole line is in, so a new line is charged in full
        // (N + time + 8 notes + check + CR = 39 characters) when its first note is
        // kept; the next 7 notes ride in it for free. Lines also break on a gap > 2.55 s.
        public static List<Note> Fit(List<Note> notes, double preroll)
        {
            const int Line = 1 + 3 + 4 * Wire.NotesPerLine + 2 + 1;
            List<Note> keep = new List<Note>();
            double need = 40;                       // the header line
            int inLine = Wire.NotesPerLine;
            double last = -1e9;
            foreach (Note n in notes.OrderBy(q => q.Start)) {
                if (n.Dur < 0.03) continue;         // a click, not a note
                bool fresh = inLine == Wire.NotesPerLine || n.Start - last > 2.55;
                double cost = fresh ? Line : 0;
                if (need + cost > Wire.CharsPerSec * (preroll + n.Start - 0.3)) continue;
                need += cost;
                inLine = fresh ? 1 : inLine + 1;
                last = n.Start;
                keep.Add(n);
            }
            return keep;
        }
    }

    // ---------------------------------------------------------------- MIDI out

    // Something that plays MIDI short messages (status | data1 << 8 | data2 << 16).
    interface ISynth : IDisposable
    {
        void Send(int msg);
    }

    class Player : IDisposable
    {
        struct Ev { public double T; public int Msg; }

        readonly ISynth h;                  // the platform synth (MidiOut) or another one
        readonly List<Ev> evs = new List<Ev>();
        readonly object gate = new object();
        readonly Thread thread;
        readonly Stopwatch clock = new Stopwatch();
        double t0;
        volatile bool quit, ended;
        bool dirty;
        int count;

        public int Count { get { return count; } }
        public double Position { get { return clock.Elapsed.TotalSeconds - t0; } }
        public bool Done { get { lock (gate) return ended && evs.Count == 0; } }

        public Player(int prog) : this(new MidiOut(), prog) { }

        public Player(ISynth synth, int prog)
        {
            h = synth;
            h.Send(0xC0 | (prog & 127) << 8);
            thread = new Thread(Run);
            thread.IsBackground = true;
            thread.Start();
        }

        public void Begin(double delay)
        {
            clock.Restart();
            t0 = delay;
        }

        public void Add(Note n)
        {
            lock (gate) {
                Ev on, off;
                on.T = n.Start; on.Msg = 0x90 | n.Ch | n.Pitch << 8 | n.Vel << 16;
                off.T = n.Start + n.Dur; off.Msg = 0x80 | n.Ch | n.Pitch << 8;
                evs.Add(on);
                evs.Add(off);
                dirty = true;
                count++;
            }
        }

        public void EndOfSong() { ended = true; }

        public void Program(int ch, int prog) { h.Send(0xC0 | ch | (prog & 127) << 8); }

        void Run()
        {
            while (!quit) {
                double now = clock.Elapsed.TotalSeconds - t0;
                List<int> due = new List<int>();
                lock (gate) {
                    // note-offs before note-ons at the same time, so repeated notes retrigger
                    if (dirty)
                        evs.Sort((a, b) => a.T != b.T ? a.T.CompareTo(b.T) : (a.Msg & 0xF0).CompareTo(b.Msg & 0xF0));
                    dirty = false;
                    int k = 0;
                    while (k < evs.Count && evs[k].T <= now) {
                        // a note-on that is already over (arrived late) is skipped
                        bool late = (evs[k].Msg & 0xF0) == 0x90 && now - evs[k].T > 0.25;
                        if (!late) due.Add(evs[k].Msg);
                        k++;
                    }
                    evs.RemoveRange(0, k);
                }
                foreach (int m in due) h.Send(m);
                Thread.Sleep(2);
            }
        }

        public void Dispose()
        {
            quit = true;
            thread.Join();
            h.Dispose();
        }
    }

#if !MACOS
    // Windows MIDI synth (winmm). Messages are status | data1 << 8 | data2 << 16.
    class MidiOut : ISynth
    {
        [DllImport("winmm.dll")] static extern int midiOutOpen(out IntPtr h, int dev, IntPtr cb, IntPtr inst, int flags);
        [DllImport("winmm.dll")] static extern int midiOutShortMsg(IntPtr h, int msg);
        [DllImport("winmm.dll")] static extern int midiOutReset(IntPtr h);
        [DllImport("winmm.dll")] static extern int midiOutClose(IntPtr h);
        [DllImport("winmm.dll")] static extern int timeBeginPeriod(int ms);
        [DllImport("winmm.dll")] static extern int timeEndPeriod(int ms);

        readonly IntPtr h;

        public MidiOut()
        {
            if (midiOutOpen(out h, -1, IntPtr.Zero, IntPtr.Zero, 0) != 0)
                throw new Exception("cannot open the Windows MIDI synth");
            timeBeginPeriod(1);             // 1 ms Sleep, for note timing
        }

        public void Send(int msg) { midiOutShortMsg(h, msg); }

        public void Dispose()
        {
            midiOutReset(h);
            midiOutClose(h);
            timeEndPeriod(1);
        }
    }

    static class Mci
    {
        [DllImport("winmm.dll", CharSet = CharSet.Unicode)]
        static extern int mciSendString(string cmd, StringBuilder ret, int len, IntPtr cb);

        static Thread last;

        public static void Wait() { if (last != null) last.Join(); }

        public static void PlayAsync(string path)
        {
            Thread t = new Thread(() => {
                mciSendString("close song", null, 0, IntPtr.Zero);
                string ext = Path.GetExtension(path).ToLowerInvariant();
                string type = ext == ".mid" || ext == ".midi" ? "sequencer" : "mpegvideo";
                int r = mciSendString("open \"" + path + "\" type " + type + " alias song", null, 0, IntPtr.Zero);
                if (r != 0) { Ui.Log("(cannot play this file type; it is saved)"); return; }
                mciSendString("play song wait", null, 0, IntPtr.Zero);
                mciSendString("close song", null, 0, IntPtr.Zero);
            });
            t.IsBackground = true;
            t.Start();
            last = t;
        }
    }

#endif

    // ---------------------------------------------------------------- files

    static class Smf
    {
        public static List<Note> Read(string path, out int prog)
        {
            int[] progs;
            string[] names;
            List<Note> all = Read(path, out progs, false, out names);
            List<Note> mel = Melody.MainChannel(all, names);
            prog = mel.Count > 0 ? progs[mel[0].Ch] : 0;
            if (prog >= 52 && prog <= 54) prog = 73;    // a sung part: GM voices swell in too slowly, use a flute
            return mel;
        }

        public static List<Note> Read(string path, out int[] progs, bool drums)
        {
            string[] names;
            return Read(path, out progs, drums, out names);
        }

        // All notes with their channels; progs[ch] = the channel's first program,
        // names[ch] = the name of the first track that plays on it.
        public static List<Note> Read(string path, out int[] progs, bool drums, out string[] names)
        {
            names = new string[16];
            byte[] b = File.ReadAllBytes(path);
            int p = 0;
            Func<int, int> be = n => { int v = 0; for (int i = 0; i < n; i++) v = v << 8 | b[p++]; return v; };
            if (Encoding.ASCII.GetString(b, 0, 4) != "MThd") throw new Exception("not a MIDI file");
            p = 8;
            be(2);
            int ntrk = be(2), div = be(2);
            if ((div & 0x8000) != 0) throw new Exception("SMPTE time MIDI files are not supported");
            List<long[]> evs = new List<long[]>();      // tick, kind(0 tempo,1 on,2 off,3 prog), a, b
            p = 14;
            for (int t = 0; t < ntrk && p + 8 <= b.Length; t++) {
                string id = Encoding.ASCII.GetString(b, p, 4);
                p += 4;
                int len = be(4), end = p + len;
                if (id != "MTrk") { p = end; continue; }
                long tick = 0;
                int run = 0;
                string tname = null;
                while (p < end) {
                    int dv = 0;
                    byte c;
                    do { c = b[p++]; dv = dv << 7 | (c & 127); } while ((c & 128) != 0);
                    tick += dv;
                    int st = b[p];
                    if (st < 0x80) st = run; else p++;
                    if (st == 0xFF) {
                        int type = b[p++], l = 0;
                        do { c = b[p++]; l = l << 7 | (c & 127); } while ((c & 128) != 0);
                        if (type == 0x51 && l == 3) evs.Add(new long[] { tick, 0, b[p] << 16 | b[p + 1] << 8 | b[p + 2], 0 });
                        if (type == 0x03 && tname == null) tname = Encoding.GetEncoding(28591).GetString(b, p, l);
                        p += l;
                    } else if (st == 0xF0 || st == 0xF7) {
                        int l = 0;
                        do { c = b[p++]; l = l << 7 | (c & 127); } while ((c & 128) != 0);
                        p += l;
                    } else {
                        run = st;
                        int kind = st & 0xF0, ch = st & 15;
                        int d1 = b[p++], d2 = kind == 0xC0 || kind == 0xD0 ? 0 : b[p++];
                        if (ch == 9 && !drums) continue;
                        if (kind == 0x90 && d2 > 0 && tname != null && names[ch] == null) names[ch] = tname;
                        if (kind == 0x90 && d2 > 0) evs.Add(new long[] { tick, 1, ch << 8 | d1, d2 });
                        else if (kind == 0x80 || kind == 0x90) evs.Add(new long[] { tick, 2, ch << 8 | d1, 0 });
                        else if (kind == 0xC0) evs.Add(new long[] { tick, 3, ch << 8 | d1, 0 });
                    }
                }
                p = end;
            }
            evs = evs.OrderBy(e => e[0]).ThenBy(e => e[1] == 2 ? 0 : 1).ToList();
            progs = new int[16];
            bool[] progSet = new bool[16];
            double sec = 0, tempo = 500000;
            long last = 0;
            Dictionary<long, double[]> open = new Dictionary<long, double[]>();
            List<Note> notes = new List<Note>();
            foreach (long[] e in evs) {
                sec += (e[0] - last) * tempo / 1e6 / div;
                last = e[0];
                if (e[1] == 0) tempo = e[2];
                else if (e[1] == 3 && !progSet[e[2] >> 8 & 15]) {
                    progs[e[2] >> 8 & 15] = (int)(e[2] & 127);
                    progSet[e[2] >> 8 & 15] = true;
                }
                else if (e[1] == 1) open[e[2]] = new double[] { sec, e[3] };
                else if (e[1] == 2 && open.ContainsKey(e[2])) {
                    double[] o = open[e[2]];
                    open.Remove(e[2]);
                    Note n;
                    n.Start = o[0];
                    n.Dur = sec - o[0];
                    n.Pitch = (int)(e[2] & 127);
                    n.Vel = (int)o[1];
                    n.Ch = (int)(e[2] >> 8 & 15);
                    if (n.Dur > 0) notes.Add(n);
                }
            }
            return notes;
        }

        public static void Write(string path, List<Note> notes, int prog)
        {
            // format 0, 480 ticks per quarter at 120 bpm: 960 ticks per second
            List<int[]> ev = new List<int[]>();
            foreach (Note n in notes) {
                ev.Add(new int[] { (int)Math.Round(n.Start * 960), 0x90 | n.Pitch << 8 | n.Vel << 16 });
                ev.Add(new int[] { (int)Math.Round((n.Start + n.Dur) * 960), 0x80 | n.Pitch << 8 | 64 << 16 });
            }
            ev = ev.OrderBy(e => e[0]).ThenBy(e => e[1] & 0xF0).ToList();
            MemoryStream trk = new MemoryStream();
            Action<int> vlq = v => {
                Stack<byte> s = new Stack<byte>();
                s.Push((byte)(v & 127));
                while ((v >>= 7) > 0) s.Push((byte)(v & 127 | 128));
                foreach (byte x in s) trk.WriteByte(x);
            };
            vlq(0); trk.Write(new byte[] { 0xC0, (byte)prog }, 0, 2);
            int last = 0;
            foreach (int[] e in ev) {
                vlq(e[0] - last);
                last = e[0];
                trk.Write(new byte[] { (byte)e[1], (byte)(e[1] >> 8), (byte)(e[1] >> 16) }, 0, 3);
            }
            vlq(0); trk.Write(new byte[] { 0xFF, 0x2F, 0 }, 0, 3);
            using (FileStream f = File.Create(path)) {
                Action<byte[]> w = x => f.Write(x, 0, x.Length);
                w(Encoding.ASCII.GetBytes("MThd"));
                w(new byte[] { 0, 0, 0, 6, 0, 0, 0, 1, 1, 0xE0 });
                w(Encoding.ASCII.GetBytes("MTrk"));
                int l = (int)trk.Length;
                w(new byte[] { (byte)(l >> 24), (byte)(l >> 16), (byte)(l >> 8), (byte)l });
                w(trk.ToArray());
            }
        }
    }

    static class B64
    {
        // 3 bytes -> 4 symbols of Wire.A; the length comes from the file header
        public static string Enc(byte[] d, int at, int n)
        {
            StringBuilder sb = new StringBuilder();
            for (int i = 0; i < n; i += 3) {
                int v = d[at + i] << 16 | (i + 1 < n ? d[at + i + 1] << 8 : 0) | (i + 2 < n ? d[at + i + 2] : 0);
                sb.Append(Wire.Num(v, 4));
            }
            return sb.ToString();
        }

        public static byte[] Dec(string s)
        {
            List<byte> r = new List<byte>();
            for (int i = 0; i + 4 <= s.Length; i += 4) {
                int v = Wire.Val(s, i, 4);
                r.Add((byte)(v >> 16));
                r.Add((byte)(v >> 8));
                r.Add((byte)v);
            }
            return r.ToArray();
        }
    }

    static class Crc32
    {
        public static uint Of(byte[] d)
        {
            uint c = 0xFFFFFFFF;
            foreach (byte x in d) {
                c ^= x;
                for (int k = 0; k < 8; k++) c = (c & 1) != 0 ? c >> 1 ^ 0xEDB88320 : c >> 1;
            }
            return ~c;
        }
    }

    // ---------------------------------------------------------------- MP3 decode
#if !MACOS

    // Windows Media Foundation source reader: any format Windows can play, out as PCM.
    static class Mf
    {
        [DllImport("mfplat.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFStartup(int version, int flags);
        [DllImport("mfplat.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFShutdown();
        [DllImport("mfplat.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFCreateMediaType(out IMFMediaType t);
        [DllImport("mfreadwrite.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFCreateSourceReaderFromURL([MarshalAs(UnmanagedType.LPWStr)] string url, IntPtr attr, out IMFSourceReader r);

        static readonly Guid MajorType = new Guid("48eba18e-f8c9-4687-bf11-0a74c9f96a8f");
        static readonly Guid SubType = new Guid("f7e34c9a-42e8-4714-b74b-cb29d72c35e5");
        static readonly Guid Audio = new Guid("73647561-0000-0010-8000-00AA00389B71");
        static readonly Guid Pcm = new Guid("00000001-0000-0010-8000-00AA00389B71");
        static readonly Guid Bits = new Guid("f2deb57f-40fa-4764-aa33-ed4f2d1ff669");
        static readonly Guid Rate = new Guid("5faeeae7-0290-4c31-9e8a-c534f68d9dba");
        static readonly Guid Chans = new Guid("37e48bf5-645e-4c5b-89de-ada9e29b696a");
        const int FirstAudio = unchecked((int)0xFFFFFFFD);

        public static float[] DecodeMono(string path, out int rate)
        {
            MFStartup(0x20070, 0);
            IMFSourceReader r = null;
            try {
                MFCreateSourceReaderFromURL(Path.GetFullPath(path), IntPtr.Zero, out r);
                IMFMediaType t;
                MFCreateMediaType(out t);
                t.SetGUID(MajorType, Audio);
                t.SetGUID(SubType, Pcm);
                t.SetUINT32(Bits, 16);
                r.SetCurrentMediaType(FirstAudio, IntPtr.Zero, t);
                Marshal.ReleaseComObject(t);
                IMFMediaType cur;
                r.GetCurrentMediaType(FirstAudio, out cur);
                int ch;
                cur.GetUINT32(Rate, out rate);
                cur.GetUINT32(Chans, out ch);
                Marshal.ReleaseComObject(cur);
                List<float> mono = new List<float>();
                for (;;) {
                    int idx, flags;
                    long ts;
                    IMFSample s;
                    r.ReadSample(FirstAudio, 0, out idx, out flags, out ts, out s);
                    if (s != null) {
                        IMFMediaBuffer buf;
                        s.ConvertToContiguousBuffer(out buf);
                        IntPtr p;
                        int max, len;
                        buf.Lock(out p, out max, out len);
                        short[] pcm = new short[len / 2];
                        Marshal.Copy(p, pcm, 0, pcm.Length);
                        buf.Unlock();
                        Marshal.ReleaseComObject(buf);
                        Marshal.ReleaseComObject(s);
                        for (int i = 0; i + ch <= pcm.Length; i += ch) {
                            int sum = 0;
                            for (int c = 0; c < ch; c++) sum += pcm[i + c];
                            mono.Add(sum / (32768f * ch));
                        }
                    }
                    if ((flags & 2) != 0) break;    // end of stream
                }
                return mono.ToArray();
            } finally {
                if (r != null) Marshal.ReleaseComObject(r);
                MFShutdown();
            }
        }
    }

    // Only the methods we call are typed; the others hold their vtable slots.
    [ComImport, Guid("44ae0fa8-ea31-4109-8d2e-4cae4997c555"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface IMFMediaType
    {
        void GetItem(); void GetItemType(); void CompareItem(); void Compare();
        void GetUINT32([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, out int v);
        void GetUINT64(); void GetDouble(); void GetGUID(); void GetStringLength(); void GetString();
        void GetAllocatedString(); void GetBlobSize(); void GetBlob(); void GetAllocatedBlob(); void GetUnknown();
        void SetItem(); void DeleteItem(); void DeleteAllItems();
        void SetUINT32([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, int v);
        void SetUINT64(); void SetDouble();
        void SetGUID([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, [In, MarshalAs(UnmanagedType.LPStruct)] Guid v);
    }

    [ComImport, Guid("70ae66f2-c809-4e4f-8915-bdcb406b7993"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface IMFSourceReader
    {
        void GetStreamSelection(); void SetStreamSelection(); void GetNativeMediaType();
        void GetCurrentMediaType(int stream, out IMFMediaType t);
        void SetCurrentMediaType(int stream, IntPtr reserved, IMFMediaType t);
        void SetCurrentPosition();
        void ReadSample(int stream, int control, out int actual, out int flags, out long ts, out IMFSample s);
    }

    [ComImport, Guid("c40a00f2-b93a-4d80-ae8c-5a1c634f58e4"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface IMFSample
    {
        // IMFAttributes (30)
        void A0(); void A1(); void A2(); void A3(); void A4(); void A5(); void A6(); void A7(); void A8(); void A9();
        void A10(); void A11(); void A12(); void A13(); void A14(); void A15(); void A16(); void A17(); void A18(); void A19();
        void A20(); void A21(); void A22(); void A23(); void A24(); void A25(); void A26(); void A27(); void A28(); void A29();
        void GetSampleFlags(); void SetSampleFlags(); void GetSampleTime(); void SetSampleTime();
        void GetSampleDuration(); void SetSampleDuration(); void GetBufferCount(); void GetBufferByIndex();
        void ConvertToContiguousBuffer(out IMFMediaBuffer b);
    }

    [ComImport, Guid("045FA593-8799-42b8-BC8D-8968C6453507"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface IMFMediaBuffer
    {
        void Lock(out IntPtr p, out int max, out int len);
        void Unlock();
    }
#endif
}
