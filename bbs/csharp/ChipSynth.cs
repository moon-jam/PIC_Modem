// An 8-bit sound chip in software, for the BBS's music, after the NES: the tune (channel 0)
// on pulse-wave voices (25% duty) with a quick decay to a held level and vibrato on long notes;
// the bass (channel 1) on a triangle wave of 16 steps, which gives it the chip's buzz. Mixed
// and cut down to 8-bit samples at 22050 Hz. It takes the same MIDI messages as the system synth, so the player
// drives either. Played with waveOut on Windows and an output audio unit on macOS.
using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using System.Threading;
using ModemMusic;

namespace ModemBBS
{
    class ChipSynth : ISynth
    {
        public const int Rate = 22050;

        class Voice
        {
            public bool Triangle;
            public int Note = -1;
            public double Phase, Freq, Vol, Age, Release = -1;
        }

        readonly Voice[] voices = { new Voice(), new Voice(), new Voice(), new Voice { Triangle = true } };
        readonly object gate = new object();
        readonly IDisposable output;
        double gain = 1;                            // MIDI channel volume (controller 7), one for both channels

        public ChipSynth() : this(true) { }

        ChipSynth(bool speakers)
        {
            if (!speakers) return;
#if MACOS
            output = new MacOut(this);
#else
            output = new WaveOut(this);
#endif
        }

        // the whole song as 8-bit unsigned samples, as the client would play it
        public static byte[] RenderSong(List<Note> notes)
        {
            ChipSynth chip = new ChipSynth(false);
            List<KeyValuePair<double, int>> ev = new List<KeyValuePair<double, int>>();
            foreach (Note n in notes) {
                ev.Add(new KeyValuePair<double, int>(n.Start, 0x90 | n.Pitch << 8 | n.Vel << 16));
                ev.Add(new KeyValuePair<double, int>(n.Start + n.Dur, 0x80 | n.Pitch << 8));
            }
            ev.Sort((x, y) => x.Key != y.Key ? x.Key.CompareTo(y.Key) : (x.Value & 0xF0).CompareTo(y.Value & 0xF0));
            int total = (int)((ev.Count > 0 ? ev[ev.Count - 1].Key : 0) * Rate) + Rate;
            byte[] pcm = new byte[total];
            float[] block = new float[64];
            int e = 0;
            for (int at = 0; at < total; at += block.Length) {
                while (e < ev.Count && ev[e].Key * Rate <= at) chip.Send(ev[e++].Value);
                int n = Math.Min(block.Length, total - at);
                chip.Render(block, n);
                for (int i = 0; i < n; i++) pcm[at + i] = (byte)(128 + (int)Math.Round(block[i] * 127));
            }
            return pcm;
        }

        public void Send(int msg)
        {
            int status = msg & 0xF0, note = msg >> 8 & 127, vel = msg >> 16 & 127;
            bool bass = (msg & 15) == 1;
            lock (gate) {
                if (status == 0x90 && vel > 0) {
                    // bass: the triangle; tune: a free pulse voice, else the one that has sounded longest
                    Voice v = null;
                    if (bass) v = voices[3];
                    else {
                        foreach (Voice x in voices) if (!x.Triangle && (x.Note < 0 || x.Note == note)) { v = x; break; }
                        if (v == null) foreach (Voice x in voices) if (!x.Triangle && (v == null || x.Age > v.Age)) v = x;
                    }
                    v.Note = note;
                    v.Freq = 440 * Math.Pow(2, (note - 69) / 12.0);
                    v.Vol = 0.3 + 0.7 * vel / 127.0;
                    v.Age = 0;
                    v.Release = -1;
                } else if (status == 0x80 || status == 0x90) {
                    foreach (Voice x in voices) if (x.Note == note && x.Triangle == bass && x.Release < 0) x.Release = 0;
                } else if (status == 0xB0 && note == 7) {
                    gain = vel * vel / (127.0 * 127.0);     // the curve General MIDI synths use
                } else if (status == 0xB0 && (note == 123 || note == 120)) {
                    foreach (Voice x in voices) x.Note = -1;
                }
            }
        }

        // n samples, -1..1, already at 8-bit resolution
        public void Render(float[] buf, int n)
        {
            const double dt = 1.0 / Rate;
            lock (gate) {
                for (int i = 0; i < n; i++) {
                    double s = 0;
                    foreach (Voice v in voices) {
                        if (v.Note < 0) continue;
                        // envelope: full, decaying to 60% over 0.3 s (the triangle has no volume: full); 40 ms release
                        double env = v.Triangle ? 1 : v.Age < 0.3 ? 1 - 0.4 * v.Age / 0.3 : 0.6;
                        if (v.Release >= 0) {
                            env *= 1 - v.Release / 0.04;
                            v.Release += dt;
                            if (v.Release >= 0.04) { v.Note = -1; continue; }
                        }
                        double f = v.Freq;
                        if (v.Age > 0.25 && !v.Triangle) f *= 1 + 0.006 * Math.Sin(2 * Math.PI * 6 * (v.Age - 0.25));   // vibrato
                        if (v.Triangle) {
                            int step = (int)(v.Phase * 32);                     // 0..31: down 15..0, up 0..15
                            s += ((step < 16 ? 15 - step : step - 16) / 7.5 - 1) * env * 1.1;
                        } else
                            s += (v.Phase < 0.25 ? 1 : -1) * env * v.Vol;
                        v.Phase += f * dt;
                        if (v.Phase >= 1) v.Phase -= Math.Floor(v.Phase);
                        v.Age += dt;
                    }
                    s *= 0.33 * gain;
                    if (s > 1) s = 1; else if (s < -1) s = -1;
                    buf[i] = (float)(Math.Round(s * 127) / 127);    // 8-bit
                }
            }
        }

        public void Dispose()
        {
            if (output != null) output.Dispose();
        }

#if !MACOS
        // waveOut, 8-bit unsigned mono: six 23 ms buffers kept queued by a thread
        class WaveOut : IDisposable
        {
            [StructLayout(LayoutKind.Sequential)]
            struct WaveFormat { public short Tag, Channels; public int Rate, BytesPerSec; public short Align, Bits, Extra; }

            [DllImport("winmm.dll")] static extern int waveOutOpen(out IntPtr h, int dev, ref WaveFormat f, IntPtr cb, IntPtr inst, int flags);
            [DllImport("winmm.dll")] static extern int waveOutPrepareHeader(IntPtr h, IntPtr hdr, int size);
            [DllImport("winmm.dll")] static extern int waveOutUnprepareHeader(IntPtr h, IntPtr hdr, int size);
            [DllImport("winmm.dll")] static extern int waveOutWrite(IntPtr h, IntPtr hdr, int size);
            [DllImport("winmm.dll")] static extern int waveOutReset(IntPtr h);
            [DllImport("winmm.dll")] static extern int waveOutClose(IntPtr h);
            [DllImport("winmm.dll")] static extern int timeBeginPeriod(int ms);
            [DllImport("winmm.dll")] static extern int timeEndPeriod(int ms);

            const int Buffers = 6, Samples = 512, HdrSize = 48, FlagsAt = 24, Done = 1;
            readonly IntPtr h;
            readonly IntPtr[] hdrs = new IntPtr[Buffers], data = new IntPtr[Buffers];
            readonly Thread thread;
            volatile bool quit;
            readonly ChipSynth chip;

            public WaveOut(ChipSynth chip)
            {
                this.chip = chip;
                WaveFormat f = new WaveFormat { Tag = 1, Channels = 1, Rate = Rate, BytesPerSec = Rate, Align = 1, Bits = 8 };
                if (waveOutOpen(out h, -1, ref f, IntPtr.Zero, IntPtr.Zero, 0) != 0) throw new Exception("cannot open the sound output");
                timeBeginPeriod(1);
                for (int i = 0; i < Buffers; i++) {
                    data[i] = Marshal.AllocHGlobal(Samples);
                    hdrs[i] = Marshal.AllocHGlobal(HdrSize);
                    for (int b = 0; b < HdrSize; b += 4) Marshal.WriteInt32(hdrs[i], b, 0);
                    Marshal.WriteIntPtr(hdrs[i], 0, data[i]);
                    Marshal.WriteInt32(hdrs[i], 8, Samples);
                    waveOutPrepareHeader(h, hdrs[i], HdrSize);
                    Marshal.WriteInt32(hdrs[i], FlagsAt, Marshal.ReadInt32(hdrs[i], FlagsAt) | Done);   // free to fill
                }
                thread = new Thread(Run) { IsBackground = true, Priority = ThreadPriority.AboveNormal };
                thread.Start();
            }

            void Run()
            {
                float[] f = new float[Samples];
                byte[] b = new byte[Samples];
                while (!quit) {
                    for (int i = 0; i < Buffers; i++) {
                        if ((Marshal.ReadInt32(hdrs[i], FlagsAt) & Done) == 0) continue;
                        chip.Render(f, Samples);
                        for (int k = 0; k < Samples; k++) b[k] = (byte)(128 + (int)Math.Round(f[k] * 127));
                        Marshal.Copy(b, 0, data[i], Samples);
                        Marshal.WriteInt32(hdrs[i], FlagsAt, Marshal.ReadInt32(hdrs[i], FlagsAt) & ~Done);
                        waveOutWrite(h, hdrs[i], HdrSize);
                    }
                    Thread.Sleep(3);
                }
            }

            public void Dispose()
            {
                quit = true;
                thread.Join();
                waveOutReset(h);
                for (int i = 0; i < Buffers; i++) {
                    waveOutUnprepareHeader(h, hdrs[i], HdrSize);
                    Marshal.FreeHGlobal(hdrs[i]);
                    Marshal.FreeHGlobal(data[i]);
                }
                waveOutClose(h);
                timeEndPeriod(1);
            }
        }
#else
        // macOS: the default output audio unit pulls 32-bit float mono samples from a callback
        class MacOut : IDisposable
        {
            const string AudioToolbox = "/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox";

            [StructLayout(LayoutKind.Sequential)]
            struct ComponentDesc { public uint Type, SubType, Manufacturer, Flags, FlagsMask; }

            [StructLayout(LayoutKind.Sequential)]
            struct Format { public double SampleRate; public uint FormatID, FormatFlags, BytesPerPacket, FramesPerPacket, BytesPerFrame, ChannelsPerFrame, BitsPerChannel, Reserved; }

            [StructLayout(LayoutKind.Sequential)]
            struct Callback { public IntPtr Proc, RefCon; }

            [UnmanagedFunctionPointer(CallingConvention.Cdecl)]
            delegate int RenderProc(IntPtr refCon, IntPtr flags, IntPtr time, uint bus, uint frames, IntPtr data);

            [DllImport(AudioToolbox)] static extern IntPtr AudioComponentFindNext(IntPtr after, ref ComponentDesc desc);
            [DllImport(AudioToolbox)] static extern int AudioComponentInstanceNew(IntPtr component, out IntPtr unit);
            [DllImport(AudioToolbox)] static extern int AudioComponentInstanceDispose(IntPtr unit);
            [DllImport(AudioToolbox)] static extern int AudioUnitInitialize(IntPtr unit);
            [DllImport(AudioToolbox)] static extern int AudioUnitUninitialize(IntPtr unit);
            [DllImport(AudioToolbox)] static extern int AudioUnitSetProperty(IntPtr unit, uint id, uint scope, uint element, ref Format data, uint size);
            [DllImport(AudioToolbox)] static extern int AudioUnitSetProperty(IntPtr unit, uint id, uint scope, uint element, ref Callback data, uint size);
            [DllImport(AudioToolbox)] static extern int AudioOutputUnitStart(IntPtr unit);
            [DllImport(AudioToolbox)] static extern int AudioOutputUnitStop(IntPtr unit);

            static uint FourCC(string s) { return (uint)(s[0] << 24 | s[1] << 16 | s[2] << 8 | s[3]); }
            static void Check(int status, string what) { if (status != 0) throw new Exception(what + " failed (OSStatus " + status + ")"); }

            readonly IntPtr unit;
            readonly RenderProc proc;               // kept alive: the audio thread calls it
            readonly ChipSynth chip;
            float[] buf = new float[4096];

            public MacOut(ChipSynth chip)
            {
                this.chip = chip;
                ComponentDesc d = new ComponentDesc { Type = FourCC("auou"), SubType = FourCC("def "), Manufacturer = FourCC("appl") };
                IntPtr comp = AudioComponentFindNext(IntPtr.Zero, ref d);
                if (comp == IntPtr.Zero) throw new Exception("no default audio output");
                Check(AudioComponentInstanceNew(comp, out unit), "opening the audio output");
                Format f = new Format {
                    SampleRate = Rate, FormatID = FourCC("lpcm"), FormatFlags = 1 | 8, BytesPerPacket = 4,
                    FramesPerPacket = 1, BytesPerFrame = 4, ChannelsPerFrame = 1, BitsPerChannel = 32
                };
                Check(AudioUnitSetProperty(unit, 8, 1, 0, ref f, (uint)Marshal.SizeOf(typeof(Format))), "setting the sample format");
                proc = Render;
                Callback cb = new Callback { Proc = Marshal.GetFunctionPointerForDelegate(proc), RefCon = IntPtr.Zero };
                Check(AudioUnitSetProperty(unit, 23, 1, 0, ref cb, (uint)Marshal.SizeOf(typeof(Callback))), "setting the sound callback");
                Check(AudioUnitInitialize(unit), "starting the audio output");
                Check(AudioOutputUnitStart(unit), "starting the audio output");
            }

            // AudioBufferList: count at 0, first buffer's byte size at 12 and data at 16
            int Render(IntPtr refCon, IntPtr flags, IntPtr time, uint bus, uint frames, IntPtr data)
            {
                int n = (int)frames;
                if (buf.Length < n) buf = new float[n];
                chip.Render(buf, n);
                int count = Marshal.ReadInt32(data, 0);
                for (int b = 0; b < count; b++) {
                    IntPtr p = Marshal.ReadIntPtr(data, 16 + 16 * b);
                    int bytes = Marshal.ReadInt32(data, 12 + 16 * b);
                    Marshal.Copy(buf, 0, p, Math.Min(n, bytes / 4));
                }
                return 0;
            }

            public void Dispose()
            {
                AudioOutputUnitStop(unit);
                AudioUnitUninitialize(unit);
                AudioComponentInstanceDispose(unit);
            }
        }
#endif
    }
}

namespace ModemBBS
{
    // What the client plays notes on: the 8-bit chip, or the system's General MIDI synth (--gm).
    static class Sound
    {
        public static bool Gm;

        public static ISynth Make()
        {
            if (Gm) return new MidiOut();
            try {
                return new ChipSynth();
            } catch (Exception e) {
                Ui.Log("No 8-bit sound (" + e.Message + "); using the MIDI synth");
                return new MidiOut();
            }
        }
    }
}
