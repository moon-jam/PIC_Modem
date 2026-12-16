// macOS back ends for ModemMusic (built with -define:MACOS, see mac/ModemMusic.Mac.csproj):
//   MidiOut  Apple's built-in General MIDI synth (DLSMusicDevice) into the default output
//   Mf       decode any file Core Audio reads (MP3, AAC, WAV, ...) with ExtAudioFile
//   Mci      play a received file with afplay
#if MACOS
using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;

namespace ModemMusic
{
    static class Mac
    {
        public const string AudioToolbox = "/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox";
        public const string CoreFoundation = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation";

        public static uint FourCC(string s) { return (uint)(s[0] << 24 | s[1] << 16 | s[2] << 8 | s[3]); }

        public static void Check(int status, string what)
        {
            if (status != 0) throw new Exception(what + " failed (OSStatus " + status + ")");
        }
    }

    // Messages are status | data1 << 8 | data2 << 16, as on Windows.
    class MidiOut : ISynth
    {
        [StructLayout(LayoutKind.Sequential)]
        struct ComponentDesc { public uint Type, SubType, Manufacturer, Flags, FlagsMask; }

        [StructLayout(LayoutKind.Sequential)]
        struct Connection { public IntPtr Source; public uint SourceOutput; public uint DestInput; }

        [DllImport(Mac.AudioToolbox)] static extern IntPtr AudioComponentFindNext(IntPtr after, ref ComponentDesc desc);
        [DllImport(Mac.AudioToolbox)] static extern int AudioComponentInstanceNew(IntPtr component, out IntPtr unit);
        [DllImport(Mac.AudioToolbox)] static extern int AudioComponentInstanceDispose(IntPtr unit);
        [DllImport(Mac.AudioToolbox)] static extern int AudioUnitInitialize(IntPtr unit);
        [DllImport(Mac.AudioToolbox)] static extern int AudioUnitUninitialize(IntPtr unit);
        [DllImport(Mac.AudioToolbox)] static extern int AudioUnitSetProperty(IntPtr unit, uint id, uint scope, uint element, ref Connection data, uint size);
        [DllImport(Mac.AudioToolbox)] static extern int AudioOutputUnitStart(IntPtr unit);
        [DllImport(Mac.AudioToolbox)] static extern int AudioOutputUnitStop(IntPtr unit);
        [DllImport(Mac.AudioToolbox)] static extern int MusicDeviceMIDIEvent(IntPtr unit, uint status, uint data1, uint data2, uint offset);

        const uint MakeConnection = 1, ScopeInput = 1;

        readonly IntPtr synth, output;

        public MidiOut()
        {
            synth = New("aumu", "dls ");        // kAudioUnitType_MusicDevice, kAudioUnitSubType_DLSSynth
            output = New("auou", "def ");       // kAudioUnitType_Output, kAudioUnitSubType_DefaultOutput
            Mac.Check(AudioUnitInitialize(synth), "starting the synth");
            Connection c = new Connection { Source = synth, SourceOutput = 0, DestInput = 0 };
            Mac.Check(AudioUnitSetProperty(output, MakeConnection, ScopeInput, 0, ref c, (uint)Marshal.SizeOf(typeof(Connection))),
                "connecting the synth to the speakers");
            Mac.Check(AudioUnitInitialize(output), "opening the audio output");
            Mac.Check(AudioOutputUnitStart(output), "starting the audio output");
        }

        static IntPtr New(string type, string sub)
        {
            ComponentDesc d = new ComponentDesc { Type = Mac.FourCC(type), SubType = Mac.FourCC(sub), Manufacturer = Mac.FourCC("appl") };
            IntPtr comp = AudioComponentFindNext(IntPtr.Zero, ref d);
            if (comp == IntPtr.Zero) throw new Exception("audio unit " + type + "/" + sub + " not found");
            IntPtr unit;
            Mac.Check(AudioComponentInstanceNew(comp, out unit), "creating audio unit " + sub);
            return unit;
        }

        public void Send(int msg)
        {
            MusicDeviceMIDIEvent(synth, (uint)(msg & 0xFF), (uint)(msg >> 8 & 0x7F), (uint)(msg >> 16 & 0x7F), 0);
        }

        public void Dispose()
        {
            for (int ch = 0; ch < 16; ch++) Send(0xB0 | ch | 123 << 8);     // all notes off
            AudioOutputUnitStop(output);
            AudioUnitUninitialize(output);
            AudioUnitUninitialize(synth);
            AudioComponentInstanceDispose(output);
            AudioComponentInstanceDispose(synth);
        }
    }

    static class Mf
    {
        [StructLayout(LayoutKind.Sequential)]
        struct Format     // AudioStreamBasicDescription, 40 bytes
        {
            public double SampleRate;
            public uint FormatID, FormatFlags, BytesPerPacket, FramesPerPacket, BytesPerFrame, ChannelsPerFrame, BitsPerChannel, Reserved;
        }

        [StructLayout(LayoutKind.Explicit)]
        struct BufferList // AudioBufferList with one AudioBuffer, 24 bytes on arm64
        {
            [FieldOffset(0)] public uint NumberBuffers;
            [FieldOffset(8)] public uint NumberChannels;
            [FieldOffset(12)] public uint DataByteSize;
            [FieldOffset(16)] public IntPtr Data;
        }

        [DllImport(Mac.CoreFoundation)] static extern IntPtr CFURLCreateFromFileSystemRepresentation(IntPtr alloc, byte[] path, long length, [MarshalAs(UnmanagedType.U1)] bool isDirectory);
        [DllImport(Mac.CoreFoundation)] static extern void CFRelease(IntPtr cf);
        [DllImport(Mac.AudioToolbox)] static extern int ExtAudioFileOpenURL(IntPtr url, out IntPtr file);
        [DllImport(Mac.AudioToolbox)] static extern int ExtAudioFileGetProperty(IntPtr file, uint id, ref uint size, out Format data);
        [DllImport(Mac.AudioToolbox)] static extern int ExtAudioFileSetProperty(IntPtr file, uint id, uint size, ref Format data);
        [DllImport(Mac.AudioToolbox)] static extern int ExtAudioFileRead(IntPtr file, ref uint frames, ref BufferList data);
        [DllImport(Mac.AudioToolbox)] static extern int ExtAudioFileDispose(IntPtr file);

        public static float[] DecodeMono(string path, out int rate)
        {
            byte[] p = Encoding.UTF8.GetBytes(Path.GetFullPath(path));
            IntPtr url = CFURLCreateFromFileSystemRepresentation(IntPtr.Zero, p, p.Length, false);
            if (url == IntPtr.Zero) throw new Exception("bad path " + path);
            IntPtr file;
            try {
                Mac.Check(ExtAudioFileOpenURL(url, out file), "opening " + path);
            } finally {
                CFRelease(url);
            }
            IntPtr buf = IntPtr.Zero;
            try {
                Format src;
                uint size = (uint)Marshal.SizeOf(typeof(Format));
                Mac.Check(ExtAudioFileGetProperty(file, Mac.FourCC("ffmt"), ref size, out src), "reading the file format");
                int ch = (int)Math.Max(1, src.ChannelsPerFrame);
                rate = (int)src.SampleRate;
                // ask for interleaved 32-bit float at the file's own rate and channel count
                Format f = new Format {
                    SampleRate = src.SampleRate, FormatID = Mac.FourCC("lpcm"), FormatFlags = 1 | 8,
                    BytesPerPacket = (uint)(4 * ch), FramesPerPacket = 1, BytesPerFrame = (uint)(4 * ch),
                    ChannelsPerFrame = (uint)ch, BitsPerChannel = 32
                };
                Mac.Check(ExtAudioFileSetProperty(file, Mac.FourCC("cfmt"), (uint)Marshal.SizeOf(typeof(Format)), ref f), "setting PCM output");
                const int Frames = 8192;
                buf = Marshal.AllocHGlobal(Frames * 4 * ch);
                float[] tmp = new float[Frames * ch];
                List<float> mono = new List<float>();
                for (;;) {
                    BufferList bl = new BufferList { NumberBuffers = 1, NumberChannels = (uint)ch, DataByteSize = (uint)(Frames * 4 * ch), Data = buf };
                    uint n = Frames;
                    Mac.Check(ExtAudioFileRead(file, ref n, ref bl), "decoding");
                    if (n == 0) break;
                    Marshal.Copy(buf, tmp, 0, (int)n * ch);
                    for (int i = 0; i < n; i++) {
                        float s = 0;
                        for (int c = 0; c < ch; c++) s += tmp[i * ch + c];
                        mono.Add(s / ch);
                    }
                }
                return mono.ToArray();
            } finally {
                if (buf != IntPtr.Zero) Marshal.FreeHGlobal(buf);
                ExtAudioFileDispose(file);
            }
        }
    }

    static class Mci
    {
        static Process last;

        public static void Wait() { if (last != null) last.WaitForExit(); }

        public static void PlayAsync(string path)
        {
            try {
                ProcessStartInfo si = new ProcessStartInfo("/usr/bin/afplay");
                si.ArgumentList.Add(path);
                si.UseShellExecute = false;
                last = Process.Start(si);
            } catch (Exception e) {
                Ui.Log("(cannot play it: " + e.Message + "; it is saved)");
            }
        }
    }
}
#endif
