// The BBS's music section: the server lists its MIDI files, the client asks for one, the server
// sends it as notes and the client plays them, with a player screen and controls.
//
// Lines from the server (sealed like the video's):
//   ~J  music section opens: number of songs (decimal)
//   ~L  one song of the list: number (2 symbols), length in s (2), name
//   ~S  a song starts: number (2), length in 10 ms (4), notes (3), wait in 0.1 s (3), instrument (2), name
//   ~N  its notes, coded like the video's ~M lines: sequence (1), fresh-start flag and count (1),
//       first start in 10 ms (4), code
//   ~F  the song is over: "0" all of it was sent, "1" cut short
//   ~X  a message for the player screen
//   ~K  the music section closes
// A name is '-' and plain text, or '=' and UTF-8 bytes as 6-bit symbols (Japanese file names).
// From the client, plain lines: play <n>, next, prev, stop, back.
//
// The client keeps every note it got, so pause, seek, volume and replay happen on its side at
// once; only choosing a song goes over the line. A song starts as soon as the rest of it is
// sure to arrive in time.
using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using System.Text;
using System.Threading;
using ModemMusic;

namespace ModemBBS
{
    // ---------------------------------------------------------------- server

    // The MIDI files the server offers: a folder with its subfolders, and the --music file.
    class Library
    {
        public const int Most = 999;
        readonly string folder, extra;
        readonly bool trim;

        public class Song
        {
            public string Path, Name;
            public DateTime Stamp;
            public List<Note> Notes;                // tune and bass; null until loaded
            public int Prog;
            public string Error;
            public double Length;

            // the notes as the 8-bit synth plays them; remembers a file that can't be read
            public void Load(bool trim)
            {
                if (Notes != null || Error != null) return;
                try {
                    List<Note> n = Program.MidiNotes(Path, trim, out Prog).Where(q => q.Start >= 0).OrderBy(q => q.Start).ToList();
                    if (n.Count == 0) Error = "no tune in it";
                    else if (n[n.Count - 1].Start > 36000) Error = "longer than 10 hours";
                    else { Notes = n; Length = n.Max(q => q.Start + q.Dur); }
                } catch (Exception e) {
                    Error = e is IndexOutOfRangeException || e is ArgumentException ? "damaged MIDI file" : e.Message;
                }
            }
        }

        readonly Dictionary<string, Song> known = new Dictionary<string, Song>();

        // --midi folder, or the folder "midi" beside the program or in the current one
        public Library(Args a)
        {
            trim = a.TrimIntro;
            folder = a.Midi;
            if (folder != null && !Directory.Exists(folder)) throw new Exception("--midi: no folder " + folder);
            if (folder == null)
                folder = new[] { "midi", Path.Combine(AppContext.BaseDirectory, "midi") }.FirstOrDefault(Directory.Exists);
            if (folder != null) folder = Path.GetFullPath(folder);
            if (a.Music != null && IsMidi(a.Music) && File.Exists(a.Music)) extra = Path.GetFullPath(a.Music);
            int n = Scan().Count;
            if (n > 0) Ui.Log(string.Format("Music section: {0} MIDI file{1}{2}", n, n == 1 ? "" : "s", folder != null ? " in " + folder : ""));
        }

        static bool IsMidi(string path)
        {
            string e = Path.GetExtension(path).ToLowerInvariant();
            return e == ".mid" || e == ".midi";
        }

        // the files as they are now, sorted by name with numbers in order ("2" before "10")
        public List<Song> Scan()
        {
            List<string> paths = new List<string>();
            if (folder != null) {
                try {
                    EnumerationOptions o = new EnumerationOptions { RecurseSubdirectories = true, IgnoreInaccessible = true, MaxRecursionDepth = 8 };
                    paths = Directory.EnumerateFiles(folder, "*", o).Where(IsMidi).Take(Most).ToList();
                } catch (IOException e) { Ui.Log("Music folder: " + e.Message); }
            }
            StringComparer cmp = OperatingSystem.IsWindows() ? StringComparer.OrdinalIgnoreCase : StringComparer.Ordinal;
            if (extra != null && File.Exists(extra) && !paths.Contains(extra, cmp)) paths.Add(extra);
            List<Song> r = new List<Song>();
            foreach (string p in paths) {
                DateTime stamp = File.GetLastWriteTimeUtc(p);
                Song s;
                if (!known.TryGetValue(p, out s) || s.Stamp != stamp) {
                    string rel = folder != null && p != extra ? Path.GetRelativePath(folder, p) : Path.GetFileName(p);
                    known[p] = s = new Song { Path = p, Stamp = stamp, Name = Path.ChangeExtension(rel, null).Replace('\\', '/') };
                }
                r.Add(s);
            }
            return r.OrderBy(s => SortKey(s.Name), StringComparer.Ordinal).Take(Most).ToList();
        }

        static string SortKey(string name)
        {
            return System.Text.RegularExpressions.Regex.Replace(name.ToLowerInvariant(), "[0-9]+", m => m.Value.PadLeft(12, '0'));
        }

        public void Load(Song s) { s.Load(trim); }
    }

    static class JukeWire
    {
        public const int NameBytes = 60;

        public static string Name(string s)
        {
            StringBuilder cut = new StringBuilder();
            int bytes = 0;
            bool plain = true;
            foreach (Rune r in s.EnumerateRunes()) {        // whole characters only
                if (Rune.IsControl(r)) continue;
                if ((bytes += r.Utf8SequenceLength) > NameBytes) break;
                if (r.Value > 126 || r.Value == '+') plain = false;
                cut.Append(r.ToString());
            }
            if (plain) return "-" + cut;
            byte[] b = Encoding.UTF8.GetBytes(cut.ToString());
            return "=" + B64.Enc(b, 0, b.Length);
        }

        public static string Name(string body, int at)
        {
            if (body[at] == '-') return body.Substring(at + 1);
            return Encoding.UTF8.GetString(B64.Dec(body.Substring(at + 1))).TrimEnd('\0');
        }

        // The whole song as lines, header first. The wait in the header is the shortest after which
        // playback never catches up with the line: each line is in before the last note of the line
        // before it starts, because the client can't know what follows until then.
        public static List<string> SongLines(Library.Song s, int number, double cps)
        {
            List<NoteLine> notes = NoteLine.Make(s.Notes, 'N');
            string end = "~" + Wire.Seal("F0");
            double chars = 0, wait = 1, due = 0;
            foreach (NoteLine l in notes) {
                chars += l.Text.Length + 1;
                wait = Math.Max(wait, chars / cps - due + 0.5);
                due = l.Last;
            }
            wait = Math.Max(wait, (chars + end.Length + 1) / cps - due + 0.5);
            List<string> r = new List<string>();
            r.Add("~" + Wire.Seal("S" + Wire.Num(number, 2) + Wire.Num((int)Math.Round(s.Length * 100), 4) + Wire.Num(s.Notes.Count, 3) +
                                  Wire.Num((int)Math.Ceiling(wait * 10), 3) + Wire.Num(s.Prog, 2) + Name(s.Name)));
            r.AddRange(notes.Select(l => l.Text));
            r.Add(end);
            return r;
        }
    }

    // One call's visit to the music section, on the server.
    static class MusicServer
    {
        // false if the caller is gone
        public static bool Run(Link m, Library lib)
        {
            List<Library.Song> songs = lib.Scan();
            Ui.Log(string.Format("Music section: {0} songs", songs.Count));
            // twice: without this line the client can't show anything (it ignores the second)
            for (int i = 0; i < 2; i++) if (!m.Say("~" + Wire.Seal("J" + songs.Count))) return false;
            int listed = 0, cur = -1;
            string next = null;
            while (!Ui.Stop) {
                // the list goes out a song at a time, so a command never waits for all of it; after
                // that, waiting here sends the video in the background
                string l = next ?? m.ReadLine(listed < songs.Count ? 0 : 300);
                next = null;
                if (l == null) {
                    if (listed < songs.Count && !Entry(m, lib, songs[listed], ++listed)) return false;
                    continue;
                }
                if (l.StartsWith("NO CARRIER")) { Ui.Log("Caller hung up"); return false; }
                string cmd = l.Trim().ToLowerInvariant();
                Ui.Log("< " + cmd);
                int n;
                if (cmd.Length == 0 || cmd == "stop") continue;     // "stop" that came after the last line
                if (cmd == "back" || cmd == "q") break;
                if (songs.Count > 0 && (cmd == "next" || cmd == "prev")) {
                    // around the list, past files that can't be played
                    int step = cmd == "next" ? 1 : -1, tries = 0;
                    if (cur < 0 && step < 0) cur = 0;
                    do {
                        cur = (cur + step + songs.Count) % songs.Count;
                        lib.Load(songs[cur]);
                    } while (songs[cur].Error != null && ++tries < songs.Count);
                } else if (int.TryParse(cmd.StartsWith("play") ? cmd.Substring(4) : cmd, out n) && n >= 1 && n <= songs.Count) cur = n - 1;
                else {
                    if (!m.Say("~" + Wire.Seal("Xmusic section: play <number>, next, prev, stop, back"))) return false;
                    continue;
                }
                if (!Send(m, lib, songs[cur], cur + 1, out next)) return false;
            }
            return m.Say("~" + Wire.Seal("K"));
        }

        static bool Entry(Link m, Library lib, Library.Song s, int number)
        {
            lib.Load(s);
            return m.Say("~" + Wire.Seal("L" + Wire.Num(number, 2) + Wire.Num((int)Math.Min(4095, Math.Round(s.Length)), 2) + JukeWire.Name(s.Name)));
        }

        // sends one song; a line typed meanwhile ends it and comes back in next
        static bool Send(Link m, Library lib, Library.Song s, int number, out string next)
        {
            next = null;
            lib.Load(s);
            if (s.Error != null) {
                Ui.Log("Can't play " + s.Name + ": " + s.Error);
                return m.Say("~" + Wire.Seal("X" + Wire.Clean("can't play " + number + ": " + s.Error)));
            }
            List<string> lines = JukeWire.SongLines(s, number, BbsServer.Cps * 0.98);     // sleeps overshoot a little
            Ui.Log(string.Format("Sending {0} {1}: {2} notes, {3:F0} s of music, {4:F0} s on the line", number, s.Name,
                s.Notes.Count, s.Length, lines.Sum(q => q.Length + 1) / BbsServer.Cps));
            for (int i = 0; i < lines.Count; i++) {
                if (!m.Say(lines[i])) return false;
                if (i % 10 == 0) Ui.Status(string.Format("sent {0}/{1} lines", i + 1, lines.Count));
                if (i + 1 < lines.Count && (next = m.Peek()) != null) {
                    Ui.Log("Stopped sending: the caller wants something else");
                    return m.Say("~" + Wire.Seal("F1"));
                }
            }
            return true;
        }
    }

    // ---------------------------------------------------------------- client

    // Plays notes as they come in and keeps them, so it can pause, seek and start over.
    class SongPlayer : IDisposable
    {
        struct Held { public double End; public int Ch, Pitch; }

        readonly ISynth synth;
        readonly List<Note> notes = new List<Note>();       // in time order
        readonly List<Held> held = new List<Held>();
        readonly object gate = new object();
        readonly Thread thread;
        double pos, wait, have;             // seconds: the playhead, what is left to wait, the last note that came
        int at;                             // the next note to start
        bool allIn, paused, stalled, begun;
        volatile bool quit;

        public SongPlayer(ISynth synth, int prog, double wait, int volume)
        {
            this.synth = synth;
            this.wait = wait;
            synth.Send(0xC0 | (prog & 127) << 8);
            synth.Send(0xC0 | 1 | 38 << 8);                 // the bass, for --gm
            Volume(volume);
            thread = new Thread(Run) { IsBackground = true };
            thread.Start();
        }

        public double Position { get { lock (gate) return pos; } }
        public double Have { get { lock (gate) return have; } }
        public int Count { get { lock (gate) return notes.Count; } }
        public bool Paused { get { lock (gate) return paused; } }
        public bool AllIn { get { lock (gate) return allIn; } }
        // seconds until it starts; 0 once it has
        public double Wait { get { lock (gate) return begun ? 0 : Math.Max(0, wait); } }
        // the line fell behind: waiting for more notes
        public bool Stalled { get { lock (gate) return stalled; } }
        public bool Done { get { lock (gate) return Over; } }

        bool Over { get { return begun && allIn && at == notes.Count && held.Count == 0; } }

        public void Add(List<Note> more)
        {
            lock (gate) {
                notes.AddRange(more);
                have = notes[notes.Count - 1].Start;
            }
        }

        public void End() { lock (gate) allIn = true; }

        public void Volume(int percent)
        {
            for (int ch = 0; ch < 2; ch++) synth.Send(0xB0 | ch | 7 << 8 | (int)Math.Round(percent * 1.27) << 16);
        }

        public void Pause(bool on)
        {
            lock (gate) {
                if (paused == on) return;
                paused = on;
                if (on) Silence(); else Resound();
            }
        }

        // as far as the notes have come
        public void Seek(double to)
        {
            lock (gate) {
                if (!begun) return;
                Silence();
                pos = Math.Max(0, Math.Min(to, have));
                for (at = 0; at < notes.Count && notes[at].Start < pos; at++) { }
                stalled = false;
                if (!paused) Resound();
            }
        }

        void Silence()
        {
            foreach (Held h in held) synth.Send(0x80 | h.Ch | h.Pitch << 8);
            held.Clear();
        }

        // after a pause or a jump: notes the playhead is in the middle of sound again
        void Resound()
        {
            for (int i = 0; i < at; i++)
                if (notes[i].Start + notes[i].Dur > pos + 0.05) On(notes[i]);
        }

        void On(Note n)
        {
            for (int i = held.Count - 1; i >= 0; i--)
                if (held[i].Ch == n.Ch && held[i].Pitch == n.Pitch) {
                    synth.Send(0x80 | n.Ch | n.Pitch << 8);
                    held.RemoveAt(i);
                }
            synth.Send(0x90 | n.Ch | n.Pitch << 8 | n.Vel << 16);
            held.Add(new Held { End = n.Start + n.Dur, Ch = n.Ch, Pitch = n.Pitch });
        }

        // dt seconds go by
        void Step(double dt)
        {
            if (!begun) {
                // the wait runs on during a pause: notes keep coming
                wait -= dt;
                if (notes.Count == 0 || wait > 0 && !allIn) return;
                begun = true;
            }
            if (paused || Over) return;
            if (!allIn) {
                if (stalled && have < pos + 2) return;      // resume with a little in hand
                stalled = false;
                if (pos + dt > have) { stalled = true; Silence(); return; }
            } else if (stalled) stalled = false;
            pos += dt;
            for (int i = held.Count - 1; i >= 0; i--)
                if (held[i].End <= pos) {
                    synth.Send(0x80 | held[i].Ch | held[i].Pitch << 8);
                    held.RemoveAt(i);
                }
            while (at < notes.Count && notes[at].Start <= pos) On(notes[at++]);
        }

        void Run()
        {
            Stopwatch clock = Stopwatch.StartNew();
            double last = 0;
            while (!quit) {
                double now = clock.Elapsed.TotalSeconds;
                lock (gate) Step(now - last);
                last = now;
                Thread.Sleep(2);
            }
        }

        public void Dispose()
        {
            quit = true;
            thread.Join();
            lock (gate) Silence();
            synth.Dispose();
        }
    }

    // The client's side of the music section: the song list, the player and its keys.
    class Jukebox : IDisposable
    {
        class Item { public string Name; public int Length; }

        // the full screen is up: log lines must not print over it
        public static volatile bool OnScreen;
        public static int Volume = 100;             // --vol; kept from song to song

        readonly Item[] items;
        readonly Action<string> send, log;
        readonly bool draw = !Console.IsOutputRedirected;
        SongPlayer player;
        NoteModel model;
        int playing, total, seq, bad, lost;         // the song that is on: its number, notes it should have
        double length;
        string title = "", message = "";
        string asked;                               // what we wait for after play/next/prev
        bool cancelled;                             // stopped before its answer came: drop the answer
        Stopwatch askedAt = Stopwatch.StartNew();
        int cursor, top, repeat;                    // repeat: 0 off, 1 this song, 2 the whole list
        bool told;                                  // this song's end has been dealt with
        string shown;
        readonly Func<ISynth> makeSynth;

        public bool Closed;                         // the user left

        public Jukebox(string body, Action<string> send, Action<string> log, Func<ISynth> makeSynth)
        {
            items = new Item[Math.Min(Library.Most, int.Parse(body.Substring(1)))];
            this.send = send;
            this.log = log;
            this.makeSynth = makeSynth;
            if (draw) { OnScreen = true; Console.Write("\x1b[?1049h\x1b[2J\x1b[?25l"); }
            Say(string.Format("Music: {0} songs on the server", items.Length));
            message = items.Length == 0 ? "No MIDI files on the server" : "";
        }

        // for scripts (--auto): nothing to wait for
        public bool Idle { get { return asked == null && (player == null || player.Done || player.Paused); } }

        void Say(string s)
        {
            if (draw) log("music: " + s); else Ui.Log(s);
        }

        public void Bad() { bad++; }                // the gap in its stream shows which line it was

        // false when the server closed the section
        public bool Line(string body)
        {
            switch (body[0]) {
                case 'L': {
                    int n = Wire.Val(body, 1, 2);
                    if (n >= 1 && n <= items.Length) items[n - 1] = new Item { Name = JukeWire.Name(body, 5), Length = Wire.Val(body, 3, 2) };
                    break;
                }
                case 'S': {
                    if (cancelled) { cancelled = false; break; }
                    Drop();
                    playing = Wire.Val(body, 1, 2);
                    length = Wire.Val(body, 3, 4) / 100.0;
                    total = Wire.Val(body, 7, 3);
                    double wait = Wire.Val(body, 10, 3) / 10.0;
                    title = JukeWire.Name(body, 15);
                    asked = null;
                    message = "";
                    if (playing >= 1 && playing <= items.Length && items[playing - 1] == null)
                        items[playing - 1] = new Item { Name = title, Length = (int)Math.Round(length) };
                    model = new NoteModel();
                    seq = -1; bad = lost = 0; told = false;
                    player = new SongPlayer(makeSynth(), Wire.Val(body, 13, 2), wait, Volume);
                    Say(string.Format("Song {0} {1}: {2} notes, {3:F0} s, starts in {4:F1} s", playing, title, total, length, wait));
                    break;
                }
                case 'N': {
                    if (player == null) break;                  // stopped meanwhile
                    int s = Wire.A.IndexOf(body[1]), kind = Wire.A.IndexOf(body[2]), t0 = Wire.Val(body, 3, 4);
                    if (s != ((seq + 1) & 63)) { lost++; model.Lost(); }    // wait for a fresh start
                    seq = s;
                    List<Note> got = model.Decode(body.Substring(7), (kind & 31) + 1, t0, (kind & 32) != 0);
                    if (got != null && got.Count > 0) player.Add(got);
                    break;
                }
                case 'F':
                    if (player != null) player.End();
                    break;
                case 'X':
                    message = body.Substring(1);
                    Say("server: " + message);
                    asked = null;
                    cancelled = false;
                    break;
                case 'K':
                    return false;
            }
            return true;
        }

        void Drop()
        {
            if (player == null) return;
            Say(string.Format("-- {0} of {1} notes, {2} damaged lines, {3} lost --", player.Count, total, bad, lost));
            player.Dispose();
            player = null;
        }

        void Ask(string cmd, string what)
        {
            asked = what;
            cancelled = false;
            askedAt.Restart();
            message = "";
            send(cmd);
        }

        // a whole typed command, from a script
        public void Command(string c)
        {
            if (c == "back" || c == "q") { Leave(); return; }
            if (c == "stop") { Stop(); return; }
            Ask(c, c);
        }

        public void Play(int n) { if (n >= 1 && n <= items.Length) Ask("play " + n, "song " + n); }
        public void Next() { Ask("next", "the next song"); }

        // as on a CD player: early in the song, the one before; later, back to its start
        public void Previous()
        {
            if (player != null && player.Position > 3) player.Seek(0); else Ask("prev", "the song before");
        }

        public void PauseOrResume()
        {
            if (player == null) return;
            if (player.Done) { player.Seek(0); player.Pause(false); told = false; }
            else player.Pause(!player.Paused);
        }

        public void Jump(double by) { if (player != null) { player.Seek(player.Position + by); told = false; } }

        public void Louder(int by)
        {
            Volume = Math.Max(0, Math.Min(100, Volume + by));
            if (player != null) player.Volume(Volume);
        }

        public void Repeat() { repeat = (repeat + 1) % 3; }

        public void Stop()
        {
            bool sending = asked != null || player != null && !player.AllIn;
            Drop();
            cancelled = asked != null;
            asked = null;
            playing = 0;
            if (sending) send("stop");
        }

        public void Leave()
        {
            Drop();
            send("back");
            Closed = true;
        }

        void Move(int by)
        {
            if (items.Length > 0) cursor = Math.Max(0, Math.Min(items.Length - 1, cursor + by));
        }

        public void Key(ConsoleKeyInfo k)
        {
            switch (k.Key) {
                case ConsoleKey.UpArrow: Move(-1); return;
                case ConsoleKey.DownArrow: Move(1); return;
                case ConsoleKey.PageUp: Move(-Rows); return;
                case ConsoleKey.PageDown: Move(Rows); return;
                case ConsoleKey.Home: Move(-items.Length); return;
                case ConsoleKey.End: Move(items.Length); return;
                case ConsoleKey.LeftArrow: Jump(-10); return;
                case ConsoleKey.RightArrow: Jump(10); return;
                case ConsoleKey.Enter: Play(cursor + 1); return;
                case ConsoleKey.Escape: Leave(); return;
            }
            if (k.Key == ConsoleKey.C && (k.Modifiers & ConsoleModifiers.Control) != 0) { Leave(); return; }
            switch (char.ToLowerInvariant(k.KeyChar)) {
                case ' ': PauseOrResume(); break;
                case 'n': if (items.Length > 0) Next(); break;
                case 'p': if (items.Length > 0) Previous(); break;
                case 's': Stop(); break;
                case 'r': Repeat(); break;
                case '+': case '=': Louder(10); break;
                case '-': case '_': Louder(-10); break;
                case 'q': Leave(); break;
            }
        }

        // call often: what happens at a song's end, and the screen
        public void Tick()
        {
            if (player != null && player.Done && !told) {
                told = true;
                if (repeat == 1) { player.Seek(0); told = false; }
                else if (repeat == 2) Next();
                else Say(string.Format("-- end of song: {0} of {1} notes, {2} damaged lines, {3} lost --", player.Count, total, bad, lost));
            }
            // the request or its answer got lost on the line
            if (askedAt.Elapsed.TotalSeconds > 20) {
                cancelled = false;
                if (asked != null) { asked = null; message = "No answer from the server; try again"; }
            }
            if (draw) Draw();
        }

        // ---- screen

        static int Rows { get { return Math.Max(3, Terminal.Height - 10); } }

        void Draw()
        {
            int w = Math.Max(40, Math.Min(100, Terminal.Width - 1)), rows = Rows;
            if (cursor < top) top = cursor;
            if (cursor >= top + rows) top = cursor - rows + 1;
            top = Math.Max(0, Math.Min(top, items.Length - rows));
            StringBuilder sb = new StringBuilder("\x1b[H");
            Row(sb, "\x1b[7m", Both(" PIC MODEM BBS   MUSIC", items.Length + " songs ", w));
            Row(sb, "", "");
            for (int i = top; i < top + rows; i++) {
                if (i >= items.Length) { Row(sb, "", ""); continue; }
                Item it = items[i];
                string name = string.Format("{0}{1,4}  {2}", i + 1 == playing ? " *" : "  ", i + 1, it == null ? "..." : it.Name);
                Row(sb, i == cursor ? "\x1b[7m" : i + 1 == playing ? "\x1b[1m" : "", Both(name, it == null ? "" : it.Length > 0 ? Time(it.Length) + " " : "--:-- ", w));
            }
            Row(sb, "", items.Length > rows ? string.Format("  {0}-{1} of {2}", top + 1, Math.Min(items.Length, top + rows), items.Length) : "");
            string state = "", bar = "";
            if (player != null) {
                double pos = player.Done ? length : player.Position;
                state = player.Done ? "Finished" : player.Paused ? "Paused" : player.Wait > 0 ? string.Format("Starts in {0:F0} s", Math.Ceiling(player.Wait))
                      : player.Stalled ? "Waiting for the line" : "Playing";
                state += ": " + title;
                string times = " " + Time(pos) + " / " + Time(Math.Round(length));
                int cells = w - times.Length - 4;
                int done = Cells(pos, cells), in_ = player.AllIn ? cells : Math.Max(done, Cells(player.Have, cells));
                bar = " [" + new string('#', done) + new string('-', in_ - done) + new string(' ', cells - in_) + "]" + times;
            }
            if (asked != null) state = "Asking for " + asked + " ...";
            Row(sb, "\x1b[1m", Both(" " + state, "", w));
            Row(sb, "", bar);
            Row(sb, "", Both(string.Format(" Volume {0}%   Repeat {1}", Volume, new[] { "off", "this song", "all songs" }[repeat]) +
                             (bad + lost > 0 ? string.Format("   {0} lines lost", Math.Max(bad, lost)) : ""), "", w));
            Row(sb, "", Both(" " + message, "", w));
            Row(sb, "\x1b[2m", Both(" Enter play  Space pause  Left/Right 10 s  +/- volume  S stop", "", w));
            Row(sb, "\x1b[2m", Both(" N next  P previous  R repeat  Up/Down PgUp/PgDn choose  Q back", "", w));
            sb.Append("\x1b[J");
            string s = sb.ToString();
            if (s == shown) return;
            shown = s;
            Console.Write(s);
        }

        int Cells(double t, int cells) { return length <= 0 ? 0 : Math.Max(0, Math.Min(cells, (int)(t / length * cells))); }

        static string Time(double t)
        {
            int s = (int)(t + 1e-6);
            return string.Format("{0}:{1:D2}", s / 60, s % 60);
        }

        static void Row(StringBuilder sb, string style, string text)
        {
            sb.Append(style).Append(text).Append("\x1b[0m\x1b[K\r\n");
        }

        // left text cut to fit, right text at the edge, w columns in all
        static string Both(string left, string right, int w)
        {
            StringBuilder sb = new StringBuilder();
            int used = 0, room = w - right.Length;
            foreach (Rune r in left.EnumerateRunes()) {
                if (used + Columns(r) > room - (right.Length > 0 ? 1 : 0)) break;
                sb.Append(r.ToString());
                used += Columns(r);
            }
            return sb.Append(' ', room - used).Append(right).ToString();
        }

        // terminal columns of a character: 2 for Chinese, Japanese, Korean and full-width ones
        static int Columns(Rune r)
        {
            int c = r.Value;
            if (Rune.GetUnicodeCategory(r) == System.Globalization.UnicodeCategory.NonSpacingMark) return 0;
            return c >= 0x1100 && c <= 0x115F || c >= 0x2E80 && c <= 0xA4CF || c >= 0xAC00 && c <= 0xD7A3 || c >= 0xF900 && c <= 0xFAFF ||
                   c >= 0xFE30 && c <= 0xFE6F || c >= 0xFF00 && c <= 0xFF60 || c >= 0xFFE0 && c <= 0xFFE6 || c >= 0x1F300 && c <= 0x1FAFF ||
                   c >= 0x20000 && c <= 0x3FFFD ? 2 : 1;
        }

        public void Dispose()
        {
            Drop();
            if (draw) { Console.Write("\x1b[0m\x1b[?25h\x1b[?1049l"); OnScreen = false; }
        }
    }
}
