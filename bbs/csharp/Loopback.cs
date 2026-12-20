// A test without modems: the real server and client sessions talking through a simulated
// 300 bit/s line (30 characters a second each way, as V.21 carries them).
//   ModemBBS loopback [--video file] [--music file] [--midi folder] [--size 16x12] [--auto "h;1"] [--log file]
// With --midi and no --auto it runs no script: type at it yourself.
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
    class FakePort : IPort
    {
        static readonly Stopwatch Clock = Stopwatch.StartNew();
        const double MsPerChar = 1000 / 30.0;

        public FakePort Peer;
        readonly Queue<KeyValuePair<double, char>> incoming = new Queue<KeyValuePair<double, char>>();
        readonly StringBuilder buf = new StringBuilder();
        readonly Queue<string> lines = new Queue<string>();
        double lineFree;                            // when our sending side is free again
        public bool Closed;

        public void Send(string s)
        {
            lock (Peer.incoming) {
                double t = Math.Max(Clock.Elapsed.TotalMilliseconds, lineFree);
                foreach (char c in s) { t += MsPerChar; Peer.incoming.Enqueue(new KeyValuePair<double, char>(t, c)); }
                lineFree = t;
            }
        }

        public string ReadLine(int timeoutMs)
        {
            Stopwatch sw = Stopwatch.StartNew();
            for (;;) {
                lock (incoming) {
                    double now = Clock.Elapsed.TotalMilliseconds;
                    while (incoming.Count > 0 && incoming.Peek().Key <= now) {
                        char c = incoming.Dequeue().Value;
                        if (c == '\r' || c == '\n') { if (buf.Length > 0) lines.Enqueue(buf.ToString()); buf.Length = 0; }
                        else buf.Append(c);
                    }
                }
                if (lines.Count > 0) return lines.Dequeue();
                if (Peer.Closed) return "NO CARRIER";
                if (sw.ElapsedMilliseconds >= timeoutMs || Ui.Stop) return null;
                Thread.Sleep(5);
            }
        }
    }

    static class Loopback
    {
        public static int Run(Args a)
        {
            Library lib = new Library(a);
            Plan plan = Program.Prepare(a, BbsServer.Cps);
            Terminal.EnableAnsi();
            FakePort server = new FakePort(), client = new FakePort();
            server.Peer = client; client.Peer = server;
            TextWriter log = a.Log != null ? new StreamWriter(a.Log, false) { AutoFlush = true } : null;
            Action<string> logl = s => { if (log != null) lock (log) log.WriteLine(DateTime.Now.ToString("HH:mm:ss ") + s); };
            Ui.LogSink = s => { if (!Jukebox.OnScreen) Console.WriteLine(s); logl(s); };
            Ui.StatusSink = s => logl(s);
            Thread t = new Thread(() => {
                Link link = new Link(server);
                try { BbsServer.Session(link, plan, a, lib); }
                finally { link.Background = null; link.Say("~" + Wire.Seal("Q")); server.Closed = true; }
            });
            t.IsBackground = true;
            t.Start();
            Queue<string> auto = new Queue<string>((a.Auto ?? (a.Midi != null ? "" : "h;1;q")).Split(';').Where(s => s.Length > 0));
            BbsClient.Session(client, auto, logl);
            t.Join(5000);
            if (log != null) log.Dispose();
            return 0;
        }
    }
}
