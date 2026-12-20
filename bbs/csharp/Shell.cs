// The BBS's remote shell: a command prompt on this computer (cmd on Windows, /bin/sh on a Mac).
//
// Each command line runs as its own "cmd /c" in the shell's current folder, so a command that
// runs away can be stopped (^C kills it and everything it started). cd, X:, set NAME=value and
// exit are handled here so they last from one line to the next. While a command runs, lines
// the caller types go to its input. Output is cut to printable ASCII (the link carries nothing
// else) and paced to the line speed, so a long listing takes a while: ^C stops it.
using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Text;
using System.Text.RegularExpressions;
using System.Threading;
using ModemMusic;

namespace ModemBBS
{
    // one side of the text link: the modem, or the console to try things here
    interface ILine
    {
        void Send(string s);
        string ReadLine(int timeoutMs);
    }

    // the console standing in for the caller: what they type, what they would see
    class ConsoleLine : ILine
    {
        readonly Queue<string> typed = new Queue<string>();
        bool eof;

        public ConsoleLine()
        {
            Thread t = new Thread(() => {
                string l;
                while ((l = Console.ReadLine()) != null) lock (typed) typed.Enqueue(l);
                lock (typed) eof = true;
            });
            t.IsBackground = true;
            t.Start();
        }

        public void Send(string s)
        {
            s = s.TrimEnd('\r');
            if (s.Length > 1 && s.EndsWith(" ")) Console.Write(s); else Console.WriteLine(s);
        }

        public string ReadLine(int timeoutMs)
        {
            Stopwatch sw = Stopwatch.StartNew();
            for (;;) {
                lock (typed) {
                    if (typed.Count > 0) return typed.Dequeue();
                    if (eof) return "NO CARRIER";
                }
                if (sw.ElapsedMilliseconds >= timeoutMs || Ui.Stop) return null;
                Thread.Sleep(10);
            }
        }
    }

    static class Shell
    {
        public static double Cps = 29;              // pacing of what we send; 0 = none
        static readonly bool Win = OperatingSystem.IsWindows();
        const int IdleMinutes = 15;                 // a caller quiet this long is hung up on

        // false when the session is over (the caller hung up, went quiet, or we were stopped)
        public static bool Run(ILine m)
        {
            string dir = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
            Dictionary<string, string> env = new Dictionary<string, string>(Win ? StringComparer.OrdinalIgnoreCase : StringComparer.Ordinal);
            Ui.Log("Shell started for the caller");
            if (!Say(m, "Command shell on " + Environment.MachineName + " as " + Environment.UserName + ".")) return false;
            if (!Say(m, "exit: back to the menu  ^C or Ctrl+C: stop a command")) return false;
            for (;;) {
                Say(m, dir + (Win ? "> " : "$ "));
                string l = null;
                Stopwatch idle = Stopwatch.StartNew();
                while (l == null) {
                    if (Ui.Stop) return false;
                    if (idle.Elapsed.TotalMinutes > IdleMinutes) {
                        Say(m, "idle for " + IdleMinutes + " minutes, goodbye");
                        Ui.Log("Shell: caller idle, hanging up");
                        return false;
                    }
                    l = m.ReadLine(300);
                }
                if (l.StartsWith("NO CARRIER")) { Ui.Log("Caller hung up"); return false; }
                string cmd = l.Trim();
                if (cmd.Length == 0 || cmd == "^C") continue;
                Ui.Log("$ " + cmd);
                string low = cmd.ToLowerInvariant();
                if (low == "exit" || low == "logout") return Say(m, "back to the BBS");
                bool handled;
                if (!Builtin(m, cmd, ref dir, env, out handled)) return false;
                if (!handled && !Exec(m, cmd, dir, env)) return false;
            }
        }

        static readonly Regex Cd = OperatingSystem.IsWindows()
            ? new Regex(@"^(?:cd|chdir)(?=$|[\s\\./])\s*(?:/d\s*)?(.*)$", RegexOptions.IgnoreCase)
            : new Regex(@"^cd(?=$|\s)\s*(.*)$");
        static readonly Regex Drive = new Regex(@"^([a-zA-Z]):$");
        static readonly Regex Set = new Regex(@"^set\s+([^=\s/][^=\s]*)=(.*)$", RegexOptions.IgnoreCase);
        static readonly Regex Export = new Regex(@"^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(\S*)$");

        // the commands that change the shell itself; handled = false: run it with cmd
        static bool Builtin(ILine m, string cmd, ref string dir, Dictionary<string, string> env, out bool handled)
        {
            handled = true;
            Match g;
            if ((g = Cd.Match(cmd)).Success) {
                string arg = g.Groups[1].Value.Trim().Trim('"', '\'');
                string home = Environment.GetFolderPath(Environment.SpecialFolder.UserProfile);
                if (arg.Length == 0) {
                    if (Win) return Say(m, dir);    // cmd's cd shows the folder, sh's goes home
                    arg = home;
                }
                if (!Win && (arg == "~" || arg.StartsWith("~/"))) arg = home + arg.Substring(1);
                string to;
                try {
                    if (Win && arg.StartsWith("\\") && !arg.StartsWith("\\\\"))
                        to = Path.GetPathRoot(dir) + arg.TrimStart('\\');
                    else
                        to = Path.Combine(dir, arg);
                    to = Path.GetFullPath(to);
                } catch (Exception) { to = null; }
                if (to == null || !Directory.Exists(to))
                    return Say(m, Win ? "The system cannot find the path specified." : "cd: " + arg + ": No such file or directory");
                dir = to;
                return true;
            }
            if (Win && (g = Drive.Match(cmd)).Success) {
                string root = g.Groups[1].Value.ToUpperInvariant() + ":\\";
                if (!Directory.Exists(root)) return Say(m, "The system cannot find the drive specified.");
                dir = root;
                return true;
            }
            if ((g = (Win ? Set : Export).Match(cmd)).Success) {
                env[g.Groups[1].Value] = Win ? g.Groups[2].Value : g.Groups[2].Value.Trim('"', '\'');
                return true;
            }
            if (cmd.Equals(Win ? "cls" : "clear", StringComparison.OrdinalIgnoreCase)) return true;
            handled = false;
            return true;
        }

        // run one command line, relaying its output until it ends or the caller stops it
        static bool Exec(ILine m, string cmd, string dir, Dictionary<string, string> env)
        {
            // A cmd started on code page 437 prints its messages in English even when Windows
            // speaks another language, and English is what the link can carry. So an outer cmd
            // sets the code page and starts the one that runs the line; the line goes through a
            // variable, expanded late (!..!) so the outer cmd doesn't parse its & | > " itself.
            ProcessStartInfo psi;
            if (Win) {
                psi = new ProcessStartInfo("cmd.exe", "/v:on /d /c chcp 437 >nul & cmd /d /s /c \"!MODEMBBS_LINE!\"");
                psi.Environment["MODEMBBS_LINE"] = cmd;
            } else {
                psi = new ProcessStartInfo("/bin/sh");     // macOS: messages in English, plain ASCII
                psi.ArgumentList.Add("-c");
                psi.ArgumentList.Add(cmd);
                psi.Environment["LC_ALL"] = "C";
            }
            psi.WorkingDirectory = dir;
            psi.UseShellExecute = false;
            psi.CreateNoWindow = true;
            psi.RedirectStandardInput = psi.RedirectStandardOutput = psi.RedirectStandardError = true;
            psi.StandardOutputEncoding = psi.StandardErrorEncoding = Win ? Encoding.Latin1 : Encoding.UTF8;   // only ASCII survives anyway
            psi.StandardInputEncoding = new UTF8Encoding(false);
            foreach (var e in env) psi.Environment[e.Key] = e.Value;
            psi.Environment["NO_COLOR"] = "1";      // no color escapes, please
            psi.Environment["TERM"] = "dumb";

            Process p;
            try { p = Process.Start(psi); } catch (Exception e) { return Say(m, "cannot run: " + e.Message); }

            StringBuilder pend = new StringBuilder();
            Stopwatch quiet = Stopwatch.StartNew();
            int open = 2;
            foreach (StreamReader r in new[] { p.StandardOutput, p.StandardError }) {
                StreamReader rd = r;
                Thread t = new Thread(() => {
                    char[] b = new char[512];
                    int n;
                    try {
                        while ((n = rd.Read(b, 0, b.Length)) > 0)
                            lock (pend) { pend.Append(b, 0, n); quiet.Restart(); }
                    } catch (Exception) { }
                    lock (pend) open--;
                });
                t.IsBackground = true;
                t.Start();
            }

            bool blank = false;
            Stopwatch exited = null;
            try {
                for (;;) {
                    // the caller: ^C stops it, other lines are its input
                    string r = m.ReadLine(0);
                    if (Ui.Stop || r != null && r.StartsWith("NO CARRIER")) {
                        Kill(p);
                        if (!Ui.Stop) Ui.Log("Caller hung up");
                        return false;
                    }
                    if (r != null && r.Trim() == "^C") {
                        Kill(p);
                        Ui.Log("  stopped by the caller");
                        return Say(m, "^C");
                    }
                    if (r != null) {
                        try { p.StandardInput.WriteLine(r); p.StandardInput.Flush(); } catch (Exception) { }
                    }

                    // its output: whole lines, or what there is once it pauses
                    string chunk = null;
                    bool over = false;
                    if (exited == null && p.HasExited) exited = Stopwatch.StartNew();
                    lock (pend) {
                        string s = pend.ToString();
                        int nl = s.IndexOf('\n');
                        if (nl >= 0) {
                            chunk = s.Substring(0, nl);
                            pend.Remove(0, nl + 1);
                        } else if (s.Length > 0 && (open == 0 || quiet.ElapsedMilliseconds > 700 || s.Length > 400)) {
                            chunk = s;
                            pend.Length = 0;
                        } else if (s.Length == 0 && exited != null && (open == 0 || exited.ElapsedMilliseconds > 1000))
                            over = true;    // something it started may hold the pipe open: don't wait for it
                    }
                    if (chunk != null) {
                        string c = Clean(chunk);
                        if (c.Length == 0) {
                            if (!blank) Say(m, " ");    // an empty line would not show at all
                            blank = true;
                        } else {
                            Say(m, c);
                            blank = false;
                        }
                    } else if (over)
                        break;
                    else
                        Thread.Sleep(20);
                }
                if (p.ExitCode != 0) Ui.Log("  exit code " + p.ExitCode);
                return true;
            } finally {
                p.Dispose();
            }
        }

        static void Kill(Process p)
        {
            try { if (!p.HasExited) p.Kill(true); } catch (Exception) { }
        }

        static readonly Regex Escapes = new Regex("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)?|\x1b.");

        // printable ASCII only: tabs to spaces, a bare CR (progress bars) starts the line over
        public static string Clean(string s)
        {
            s = Escapes.Replace(s.TrimEnd('\r'), "");
            StringBuilder sb = new StringBuilder();
            foreach (char c in s) {
                if (c == '\r') sb.Length = 0;
                else if (c == '\t') do sb.Append(' '); while (sb.Length % 8 != 0);
                else if (c >= ' ' && c <= '~') sb.Append(c);
                else if (c < ' ' || char.IsLowSurrogate(c) || c == '﻿') { }
                else sb.Append(Ascii(c));
            }
            string o = sb.ToString().TrimEnd();
            return o.StartsWith("~") ? " " + o : o;   // '~' starts the BBS's own lines
        }

        static char Ascii(char c)
        {
            switch (c) {
                case '‘': case '’': return '\'';
                case '“': case '”': return '"';
                case '–': case '—': case '─': case '═': return '-';
                case '│': case '║': return '|';
                case ' ': case '　': return ' ';
            }
            if (c >= '─' && c <= '╿') return '+';
            if (c >= '！' && c <= '～') return (char)(c - 0xFEE0);  // full-width ASCII
            return '?';
        }

        // one line to the caller, paced to the link; false only if we were stopped
        public static bool Say(ILine m, string s)
        {
            m.Send(s + "\r");
            if (Cps > 0) Thread.Sleep((int)((s.Length + 1) * 1000 / Cps));
            return !Ui.Stop;
        }
    }
}
