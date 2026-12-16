// ModemMusic window: the same server, client and converter as the command line,
// driven from tabs. Modem work runs on a background task; ModemMusic's Ui layer
// sends its log lines and status line here.
using System;
using System.Collections.Generic;
using System.IO;
using System.IO.Ports;
using System.Linq;
using System.Threading;
using System.Threading.Tasks;
using Avalonia;
using Avalonia.Controls;
using Avalonia.Controls.ApplicationLifetimes;
using Avalonia.Layout;
using Avalonia.Media;
using Avalonia.Platform.Storage;
using Avalonia.Themes.Fluent;
using Avalonia.Threading;

namespace ModemMusic
{
    static class GuiProgram
    {
        [STAThread]
        public static void Main(string[] args)
        {
            AppBuilder.Configure<GuiApp>().UsePlatformDetect().StartWithClassicDesktopLifetime(args);
        }
    }

    class GuiApp : Application
    {
        public override void Initialize()
        {
            Styles.Add(new FluentTheme());
        }

        public override void OnFrameworkInitializationCompleted()
        {
            if (ApplicationLifetime is IClassicDesktopStyleApplicationLifetime d) {
                var w = new MainWindow();
                d.MainWindow = w;
                // --snapshot file.png [tab]: render the window to a PNG and quit (for checking the layout)
                // --server PORT [FILE] / --client PORT [--log FILE] [--quit]: start a call right away
                string[] a = d.Args ?? new string[0];
                if (a.Length >= 2 && a[0] == "--snapshot")
                    w.Snapshot(a[1], a.Length > 2 ? int.Parse(a[2]) : 0);
                else if (a.Length > 0)
                    w.AutoStart(a);
            }
            base.OnFrameworkInitializationCompleted();
        }
    }

    class MainWindow : Window
    {
        static readonly (string Name, int Prog)[] Instruments = {
            ("Song's own (MP3/WAV/FLAC: flute)", -1), ("Piano", 0), ("Music box", 10), ("Marimba", 12),
            ("Nylon guitar", 24), ("Violin", 40), ("Trumpet", 56), ("Flute", 73), ("Square lead", 80),
        };
        const string AudioPatterns = "*.mp3;*.wav;*.flac;*.m4a;*.aac;*.aiff;*.mid;*.midi";

        readonly ComboBox port = new ComboBox { MinWidth = 260 };
        readonly TextBlock status = new TextBlock { TextWrapping = TextWrapping.Wrap, FontWeight = FontWeight.SemiBold };
        readonly TextBox log = new TextBox {
            IsReadOnly = true, AcceptsReturn = true, TextWrapping = TextWrapping.Wrap,
            FontFamily = new FontFamily("Consolas,Menlo,monospace"), FontSize = 12,
        };
        readonly TabControl tabs = new TabControl();

        // server
        readonly Button answer = new Button { Content = "Answer (ATA)" };
        readonly Button sHang = new Button { Content = "Hang up" };
        readonly TextBox sFile = new TextBox { Watermark = "MP3, WAV, FLAC or MIDI file", MinWidth = 380 };
        readonly RadioButton asMelody = new RadioButton { Content = "Melody: one tune, starts playing after 4 s", GroupName = "mode", IsChecked = true };
        readonly RadioButton asFull = new RadioButton { Content = "Whole song: every note (MP3/WAV/FLAC transcribed to MIDI first), plays as it arrives after a buffer", GroupName = "mode" };
        readonly RadioButton asFile = new RadioButton { Content = "File transfer: sends the file itself (about 20 bytes/s), plays when complete", GroupName = "mode" };
        readonly ComboBox instrument = new ComboBox { MinWidth = 260 };
        readonly Button send = new Button { Content = "Send" };
        readonly Button preview = new Button { Content = "Preview here" };
        readonly Button stop = new Button { Content = "Stop" };
        readonly TextBlock sState = new TextBlock { VerticalAlignment = VerticalAlignment.Center };

        // client
        readonly Button dial = new Button { Content = "Dial (ATD)" };
        readonly Button cHang = new Button { Content = "Hang up" };
        readonly TextBox outDir = new TextBox { MinWidth = 380 };
        readonly TextBlock cState = new TextBlock { VerticalAlignment = VerticalAlignment.Center };

        // to MIDI
        readonly TextBox cFile = new TextBox { Watermark = "MP3, WAV or FLAC file", MinWidth = 380 };
        readonly Button convert = new Button { Content = "Convert to MIDI..." };
        readonly Button cPreview = new Button { Content = "Preview" };
        readonly Button cStop = new Button { Content = "Stop" };

        // last port per side and the received-files folder, kept between runs
        static readonly string SettingsFile = Path.Combine(
            Environment.GetFolderPath(Environment.SpecialFolder.ApplicationData), "ModemMusic", "settings.txt");
        readonly Dictionary<string, string> settings = new Dictionary<string, string>();

        Modem server;           // connected server modem
        Task job;               // the one modem / audio job running
        bool calling;           // server answering or connected, or client in a call

        public MainWindow()
        {
            Title = "ModemMusic";
            Width = 1090;
            Height = 640;
            MinWidth = 640;
            MinHeight = 480;

            LoadSettings();
            foreach (var i in Instruments) instrument.Items.Add(i.Name);
            instrument.SelectedIndex = 0;
            outDir.Text = settings.TryGetValue("out", out string od) ? od : Environment.GetFolderPath(Environment.SpecialFolder.MyMusic);
            if (string.IsNullOrEmpty(outDir.Text)) outDir.Text = Environment.CurrentDirectory;

            Button refresh = new Button { Content = "Refresh" };
            refresh.Click += (s, e) => FillPorts();
            FillPorts();
            SelectPortFor(0);
            tabs.SelectionChanged += (s, e) => { if (!calling && e.Source == tabs) SelectPortFor(tabs.SelectedIndex); };

            var top = Row(new TextBlock { Text = "Serial port", VerticalAlignment = VerticalAlignment.Center }, port, refresh);

            tabs.Items.Add(new TabItem { Header = "Server", Content = ServerTab() });
            tabs.Items.Add(new TabItem { Header = "Client", Content = ClientTab() });
            tabs.Items.Add(new TabItem { Header = "To MIDI", Content = ConvertTab() });

            var grid = new Grid { Margin = new Thickness(14), RowDefinitions = new RowDefinitions("Auto,Auto,Auto,*") };
            grid.Children.Add(top);
            Grid.SetRow(tabs, 1);
            grid.Children.Add(tabs);
            var statusBox = new Border { Child = status, Padding = new Thickness(0, 10, 0, 6) };
            Grid.SetRow(statusBox, 2);
            grid.Children.Add(statusBox);
            Grid.SetRow(log, 3);
            grid.Children.Add(log);

            // the link speed panel on the right
            var outer = new Grid { ColumnDefinitions = new ColumnDefinitions("*,270") };
            outer.Children.Add(grid);
            Control side = SpeedPanel();
            Grid.SetColumn(side, 1);
            outer.Children.Add(side);
            Content = outer;

            Ui.LogSink = s => Dispatcher.UIThread.Post(() => {
                log.Text += s + Environment.NewLine;
                log.CaretIndex = log.Text.Length;
            });
            Ui.StatusSink = s => Dispatcher.UIThread.Post(() => status.Text = s.Trim());

            Closing += (s, e) => { Ui.Stop = true; };
            Update();
        }

        public void AutoStart(string[] a)
        {
            string role = null, rport = null, file = null, logFile = null;
            bool quit = false;
            for (int i = 0; i < a.Length; i++) {
                if ((a[i] == "--server" || a[i] == "--client") && i + 1 < a.Length) { role = a[i]; rport = a[++i]; }
                else if (a[i] == "--log" && i + 1 < a.Length) logFile = a[++i];
                else if (a[i] == "--quit") quit = true;
                else if (a[i] == "--full") asFull.IsChecked = true;
                else if (a[i] == "--file") asFile.IsChecked = true;
                else if (!a[i].StartsWith("--")) file = a[i];
            }
            if (logFile != null) {
                var sink = Ui.LogSink;
                Ui.LogSink = s => { lock (a) File.AppendAllText(logFile, DateTime.Now.ToString("HH:mm:ss ") + s + Environment.NewLine); sink(s); };
            }
            if (role == null) return;
            Opened += async (s, e) => {
                await Task.Delay(300);
                if (!port.Items.Contains(rport)) port.Items.Add(rport);
                port.SelectedItem = rport;
                if (role == "--client") {
                    tabs.SelectedIndex = 1;
                    Dial();
                    await WaitIdle();
                } else {
                    tabs.SelectedIndex = 0;
                    if (file != null) sFile.Text = file;
                    Answer();
                    await WaitIdle();
                    if (server != null && file != null) {
                        Send();
                        await WaitIdle();
                    }
                    if (server != null) {
                        HangUpServer();
                        await WaitIdle();
                    }
                }
                if (quit) Close();
            };
        }

        async Task WaitIdle()
        {
            await Task.Delay(200);
            while (Busy) await Task.Delay(200);
        }

        public void Snapshot(string path, int tab)
        {
            tabs.SelectedIndex = tab;
            Ui.Log("Snapshot of tab " + tab);
            // made-up traffic so the graph shows something: answering, then a song going out
            for (int i = 0; i < RateGraph.Points; i++) {
                double t = i * Tick;
                graph.Add(t < 12 ? 0 : 28.5 + Math.Sin(t) * 0.6, t < 12 ? (i % 20 == 0 ? 3 : 0) : (i % 9 == 0 ? 1.2 : 0));
            }
            Opened += async (s, e) => {
                await Task.Delay(800);
                var size = new PixelSize((int)Bounds.Width, (int)Bounds.Height);
                using (var bmp = new Avalonia.Media.Imaging.RenderTargetBitmap(size)) {
                    bmp.Render(this);
                    bmp.Save(path);
                }
                Close();
            };
        }

        // ---- link speed: serial-port bytes per second, averaged over 3 s, graphed for 60 s

        const double LineCps = 30;                  // 300 bit/s, 10 bits per character
        static readonly Color SentColor = Color.FromRgb(0x4F, 0xA3, 0xF7), RecvColor = Color.FromRgb(0x5C, 0xD6, 0x8A);
        readonly RateGraph graph = new RateGraph { Height = 170, Max = 40, Capacity = LineCps };
        readonly TextBlock sentNow = Big(SentColor), recvNow = Big(RecvColor);
        readonly TextBlock sentTotal = Small(), recvTotal = Small(), use = Small();
        readonly Queue<long> sentSteps = new Queue<long>(), recvSteps = new Queue<long>();
        long lastSent, lastRecv;
        const double Tick = 0.5;
        const int Window = 6;                       // ticks in the 3 s average

        static TextBlock Big(Color c)
        {
            return new TextBlock { FontSize = 22, FontWeight = FontWeight.SemiBold, Foreground = new SolidColorBrush(c) };
        }

        static TextBlock Small()
        {
            return new TextBlock { FontSize = 12, Opacity = 0.75 };
        }

        Control SpeedPanel()
        {
            var legend = Row(
                new TextBlock { Text = "● sent", Foreground = new SolidColorBrush(SentColor), FontSize = 12 },
                new TextBlock { Text = "● received", Foreground = new SolidColorBrush(RecvColor), FontSize = 12 },
                new TextBlock { Text = "- - line", Foreground = Brushes.Orange, FontSize = 12 });
            var panel = new StackPanel {
                Spacing = 2,
                Children = {
                    new TextBlock { Text = "Link speed", FontSize = 16, FontWeight = FontWeight.SemiBold, Margin = new Thickness(0, 0, 0, 8) },
                    new TextBlock { Text = "Sending", FontSize = 12, Opacity = 0.75 },
                    sentNow,
                    sentTotal,
                    new TextBlock { Text = "Receiving", FontSize = 12, Opacity = 0.75, Margin = new Thickness(0, 8, 0, 0) },
                    recvNow,
                    recvTotal,
                    new Border { Height = 10 },
                    use,
                    new Border { Height = 8 },
                    new TextBlock { Text = "characters per second, last 60 s", FontSize = 11, Opacity = 0.6 },
                    graph,
                    legend,
                    new TextBlock {
                        Text = "Counted at the serial port, averaged over 3 s. The V.21 line carries at most " +
                               "30 characters per second each way (300 bit/s).",
                        FontSize = 11, Opacity = 0.6, TextWrapping = TextWrapping.Wrap, Margin = new Thickness(0, 8, 0, 0),
                    },
                }
            };
            var timer = new DispatcherTimer { Interval = TimeSpan.FromSeconds(Tick) };
            timer.Tick += (s, e) => UpdateSpeed();
            timer.Start();
            UpdateSpeed();
            return new Border {
                Child = panel,
                Padding = new Thickness(14),
                Background = new SolidColorBrush(Color.FromArgb(18, 255, 255, 255)),
            };
        }

        void UpdateSpeed()
        {
            long s = Interlocked.Read(ref Traffic.Sent), r = Interlocked.Read(ref Traffic.Received);
            sentSteps.Enqueue(s - lastSent);
            recvSteps.Enqueue(r - lastRecv);
            lastSent = s;
            lastRecv = r;
            while (sentSteps.Count > Window) sentSteps.Dequeue();
            while (recvSteps.Count > Window) recvSteps.Dequeue();
            double sc = sentSteps.Sum() / (sentSteps.Count * Tick), rc = recvSteps.Sum() / (recvSteps.Count * Tick);
            sentNow.Text = Rate(sc);
            recvNow.Text = Rate(rc);
            sentTotal.Text = "total " + Size(s);
            recvTotal.Text = "total " + Size(r);
            use.Text = string.Format("Line in use: {0:F0}%", Math.Min(100, Math.Max(sc, rc) / LineCps * 100));
            graph.Add(sc, rc);
        }

        static string Rate(double cps)
        {
            return string.Format("{0:F1} char/s  ({1:F0} bit/s)", cps, cps * 10);
        }

        static string Size(long bytes)
        {
            return bytes < 10000 ? bytes + " bytes" : string.Format("{0:F1} KB", bytes / 1024.0);
        }

        static StackPanel Row(params Control[] c)
        {
            var p = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 8, Margin = new Thickness(0, 4) };
            foreach (var x in c) p.Children.Add(x);
            return p;
        }

        static TextBlock Note(string text)
        {
            return new TextBlock { Text = text, TextWrapping = TextWrapping.Wrap, Opacity = 0.7, Margin = new Thickness(0, 4) };
        }

        void LoadSettings()
        {
            try {
                foreach (string l in File.ReadAllLines(SettingsFile)) {
                    int i = l.IndexOf('=');
                    if (i > 0) settings[l.Substring(0, i)] = l.Substring(i + 1);
                }
            } catch (IOException) {
            } catch (UnauthorizedAccessException) {
            }
        }

        void SaveSetting(string key, string value)
        {
            settings[key] = value;
            try {
                Directory.CreateDirectory(Path.GetDirectoryName(SettingsFile));
                File.WriteAllLines(SettingsFile, settings.Select(p => p.Key + "=" + p.Value));
            } catch (IOException) {
            } catch (UnauthorizedAccessException) {
            }
        }

        void SelectPortFor(int tab)
        {
            if (settings.TryGetValue(tab == 1 ? "client" : "server", out string p) && port.Items.Contains(p))
                port.SelectedItem = p;
        }

        void FillPorts()
        {
            string keep = port.SelectedItem as string;
            port.Items.Clear();
            IEnumerable<string> names = SerialPort.GetPortNames().Distinct();
            if (OperatingSystem.IsMacOS()) names = names.Where(n => n.StartsWith("/dev/cu."));
            foreach (string n in names.OrderBy(n => n)) port.Items.Add(n);
            if (keep != null && port.Items.Contains(keep)) port.SelectedItem = keep;
            else if (port.Items.Count > 0) port.SelectedIndex = 0;
        }

        Control ServerTab()
        {
            Button browse = new Button { Content = "Browse..." };
            browse.Click += async (s, e) => { string f = await PickFile("Song to send"); if (f != null) sFile.Text = f; };
            answer.Click += (s, e) => Answer();
            sHang.Click += (s, e) => HangUpServer();
            send.Click += (s, e) => Send();
            preview.Click += (s, e) => Preview(sFile.Text, asFull.IsChecked == true);
            stop.Click += (s, e) => Ui.Stop = true;
            return new StackPanel {
                Margin = new Thickness(4, 10),
                Children = {
                    Note("This side answers: use the commercial modem's port. Start the client first, or within a minute."),
                    Row(answer, sHang, sState),
                    Row(sFile, browse),
                    asMelody,
                    asFull,
                    asFile,
                    Row(new TextBlock { Text = "Instrument", VerticalAlignment = VerticalAlignment.Center }, instrument),
                    Row(send, preview, stop),
                    Note("300 bit/s carries about 6 notes a second. Melody: MP3, WAV and FLAC become their main tune, " +
                         "MIDI files their tune instrument's top line; notes that would arrive late are left out. " +
                         "Whole song sends every note (a MIDI file with all its instruments; a recording as the notes " +
                         "To MIDI finds) and waits until enough has arrived to play to the end without a gap: a busy " +
                         "90 s song needs about 2 minutes of buffer."),
                }
            };
        }

        Control ClientTab()
        {
            Button browse = new Button { Content = "Browse..." };
            browse.Click += async (s, e) => {
                var r = await StorageProvider.OpenFolderPickerAsync(new FolderPickerOpenOptions { Title = "Save received files in" });
                string p = r.Count > 0 ? r[0].TryGetLocalPath() : null;
                if (p != null) outDir.Text = p;
            };
            dial.Click += (s, e) => Dial();
            cHang.Click += (s, e) => Ui.Stop = true;
            return new StackPanel {
                Margin = new Thickness(4, 10),
                Children = {
                    Note("This side dials: use the PIC modem's port. It keeps dialling until the server answers."),
                    Row(dial, cHang, cState),
                    Row(new TextBlock { Text = "Received files go to", VerticalAlignment = VerticalAlignment.Center }, outDir, browse),
                    Note("Melodies play through the computer's built-in MIDI synth after a few seconds of buffer. " +
                         "Whole files are saved as received_<name> and played when complete."),
                }
            };
        }

        Control ConvertTab()
        {
            Button browse = new Button { Content = "Browse..." };
            browse.Click += async (s, e) => { string f = await PickFile("Audio to convert"); if (f != null) cFile.Text = f; };
            convert.Click += (s, e) => Convert();
            cPreview.Click += (s, e) => Preview(cFile.Text, false);
            cStop.Click += (s, e) => Ui.Stop = true;
            return new StackPanel {
                Margin = new Thickness(4, 10),
                Children = {
                    Note("Turn a recording into a MIDI file of its main melody, without the modems."),
                    Row(cFile, browse),
                    Row(convert, cPreview, cStop),
                    Note("Works best on a clear melody: a solo instrument or a voice. A full band mix gives a rough tune."),
                }
            };
        }

        async Task<string> PickFile(string title)
        {
            var r = await StorageProvider.OpenFilePickerAsync(new FilePickerOpenOptions {
                Title = title,
                AllowMultiple = false,
                FileTypeFilter = new[] {
                    new FilePickerFileType("Audio and MIDI") { Patterns = AudioPatterns.Split(';') },
                    FilePickerFileTypes.All,
                },
            });
            return r.Count > 0 ? r[0].TryGetLocalPath() : null;
        }

        string Port()
        {
            string p = port.SelectedItem as string;
            if (p == null) Ui.Log("Pick a serial port first.");
            return p;
        }

        bool Busy => job != null && !job.IsCompleted;

        void Update()
        {
            bool idle = !Busy;
            port.IsEnabled = !calling && idle;
            answer.IsEnabled = !calling && idle;
            sHang.IsEnabled = calling && server != null || calling && !idle && tabs.SelectedIndex == 0;
            send.IsEnabled = server != null && idle;
            preview.IsEnabled = idle && !calling;
            stop.IsEnabled = !idle && server != null;
            dial.IsEnabled = !calling && idle;
            cHang.IsEnabled = calling && server == null;
            convert.IsEnabled = cPreview.IsEnabled = idle && !calling;
            cStop.IsEnabled = !idle && !calling;
            sState.Text = server != null ? "Connected" : calling ? "Answering..." : "Not connected";
            cState.Text = calling && server == null ? "In a call" : "Not connected";
        }

        // Run work in the background, report errors, refresh the buttons when it ends.
        void Run(Action work, Action done = null)
        {
            Ui.Stop = false;
            job = Task.Run(() => {
                try { work(); }
                catch (Exception e) { Ui.Log("Error: " + e.Message); }
            });
            job.ContinueWith(t => Dispatcher.UIThread.Post(() => { done?.Invoke(); Update(); }));
            Update();
        }

        void Answer()
        {
            string p = Port();
            if (p == null) return;
            SaveSetting("server", p);
            calling = true;
            Modem m = null;
            Run(() => m = Server.Answer(p, null), () => {
                server = m;
                calling = m != null;
            });
        }

        void Send()
        {
            string f = sFile.Text?.Trim().Trim('"');
            if (string.IsNullOrEmpty(f)) { Ui.Log("Choose a file to send."); return; }
            SendMode mode = asFile.IsChecked == true ? SendMode.File : asFull.IsChecked == true ? SendMode.Full : SendMode.Melody;
            int prog = Instruments[Math.Max(0, instrument.SelectedIndex)].Prog;
            bool ok = true;
            Run(() => ok = Server.Send(server, f, mode, prog, 4.0), () => {
                if (!ok && !Ui.Stop) {          // the line dropped
                    server.Dispose();
                    server = null;
                    calling = false;
                }
            });
        }

        void HangUpServer()
        {
            if (server == null) {               // still answering: stop trying
                Ui.Stop = true;
                return;
            }
            Ui.Stop = true;                     // stop a song in progress first
            Task before = job ?? Task.CompletedTask;
            Modem m = server;
            server = null;
            job = before.ContinueWith(t => {
                try { Server.Bye(m); } catch (Exception e) { Ui.Log("Error: " + e.Message); }
            });
            job.ContinueWith(t => Dispatcher.UIThread.Post(() => { calling = false; Update(); }));
            Update();
        }

        void Dial()
        {
            string p = Port();
            if (p == null) return;
            string dir = outDir.Text;
            SaveSetting("client", p);
            SaveSetting("out", dir);
            calling = true;
            Run(() => Client.Run(p, dir), () => calling = false);
        }

        void Preview(string file, bool fullPreview)
        {
            file = file?.Trim().Trim('"');
            if (string.IsNullOrEmpty(file)) { Ui.Log("Choose a file first."); return; }
            int progSel = Instruments[Math.Max(0, instrument.SelectedIndex)].Prog;
            Run(() => {
                int prog = 0;
                bool full = fullPreview && Server.IsMidi(file);
                bool allNotes = fullPreview;
                int[] progs = null;
                List<Note> notes = full ? Smf.Read(file, out progs, true)
                    : allNotes ? Program.LoadNotes(file, out prog) : Melody.Fit(Program.LoadNotes(file, out prog), 4.0);
                if (full) prog = 0;
                if (progSel >= 0) prog = progSel;
                Ui.Log($"Previewing {notes.Count} notes as they would be sent (Stop ends it)");
                using (Player pl = new Player(prog)) {
                    if (full) for (int ch = 0; ch < 16; ch++) pl.Program(ch, progs[ch]);
                    pl.Begin(0.3);
                    foreach (Note n in notes) pl.Add(n);
                    pl.EndOfSong();
                    while (!pl.Done && !Ui.Stop) {
                        Ui.Status($"Preview: {pl.Position:F1} s");
                        Thread.Sleep(200);
                    }
                }
                Ui.Status("");
            });
        }

        async void Convert()
        {
            string f = cFile.Text?.Trim().Trim('"');
            if (string.IsNullOrEmpty(f) || !File.Exists(f)) { Ui.Log("Choose an audio file first."); return; }
            var save = await StorageProvider.SaveFilePickerAsync(new FilePickerSaveOptions {
                Title = "Save the melody as",
                SuggestedFileName = Path.GetFileNameWithoutExtension(f) + ".melody.mid",
                DefaultExtension = "mid",
                FileTypeChoices = new[] { new FilePickerFileType("MIDI file") { Patterns = new[] { "*.mid" } } },
            });
            string outp = save?.TryGetLocalPath();
            if (outp == null) return;
            Run(() => {
                int prog;
                List<Note> notes = Program.LoadNotes(f, out prog);
                Smf.Write(outp, notes, prog);
                double len = notes.Count > 0 ? notes[notes.Count - 1].Start + notes[notes.Count - 1].Dur : 0;
                Ui.Log($"Saved {notes.Count} notes ({len:F0} s) to {outp}");
            });
        }
    }

    // Two rate traces (sent, received) over the last 60 s, with the line's capacity dashed.
    class RateGraph : Control
    {
        public const int Points = 120;              // 60 s at one point per 0.5 s
        public double Max = 40, Capacity = 30;
        readonly List<double> sent = new List<double>(), recv = new List<double>();
        static readonly Typeface Face = new Typeface(FontFamily.Default);

        public void Add(double s, double r)
        {
            sent.Add(s);
            recv.Add(r);
            if (sent.Count > Points) { sent.RemoveAt(0); recv.RemoveAt(0); }
            InvalidateVisual();
        }

        public override void Render(DrawingContext ctx)
        {
            double w = Bounds.Width, h = Bounds.Height, left = 22;
            ctx.FillRectangle(new SolidColorBrush(Color.FromArgb(40, 0, 0, 0)), new Rect(0, 0, w, h));
            var grid = new Pen(new SolidColorBrush(Color.FromArgb(45, 255, 255, 255)), 1);
            var label = new SolidColorBrush(Color.FromArgb(150, 255, 255, 255));
            for (int v = 0; v <= Max; v += 10) {
                double y = Y(v, h);
                ctx.DrawLine(grid, new Point(left, y), new Point(w, y));
                var t = new FormattedText(v.ToString(), System.Globalization.CultureInfo.InvariantCulture,
                    FlowDirection.LeftToRight, Face, 10, label);
                ctx.DrawText(t, new Point(left - 4 - t.Width, Math.Min(h - t.Height, Math.Max(0, y - t.Height / 2))));
            }
            ctx.DrawLine(new Pen(Brushes.Orange, 1, new DashStyle(new double[] { 3, 3 }, 0)),
                new Point(left, Y(Capacity, h)), new Point(w, Y(Capacity, h)));
            Trace(ctx, recv, Color.FromRgb(0x5C, 0xD6, 0x8A), left, w, h);
            Trace(ctx, sent, Color.FromRgb(0x4F, 0xA3, 0xF7), left, w, h);
        }

        double Y(double v, double h) { return h - 2 - Math.Min(v, Max) / Max * (h - 4); }

        void Trace(DrawingContext ctx, List<double> data, Color c, double left, double w, double h)
        {
            if (data.Count < 2) return;
            var geo = new StreamGeometry();
            using (var g = geo.Open()) {
                double step = (w - left) / (Points - 1);
                for (int i = 0; i < data.Count; i++) {
                    var p = new Point(w - (data.Count - 1 - i) * step, Y(data[i], h));
                    if (i == 0) g.BeginFigure(p, false); else g.LineTo(p);
                }
                g.EndFigure(false);
            }
            ctx.DrawGeometry(null, new Pen(new SolidColorBrush(c), 2), geo);
        }
    }
}
