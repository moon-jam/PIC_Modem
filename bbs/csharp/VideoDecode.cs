// Read a video file (MP4, WMV, ...) with Windows Media Foundation: every frame shrunk
// to a GridW x GridH luminance grid (0 = black, 255 = white), with its time.
using System;
using System.Collections.Generic;
using System.IO;
using System.Runtime.InteropServices;

namespace ModemBBS
{
    class Clip
    {
        public const int GridW = 64, GridH = 48;    // 4:3, like Bad Apple's 480 x 360
        public readonly List<byte[]> Frames = new List<byte[]>();
        public readonly List<double> Times = new List<double>();
        public double Length;
        public string Title = "";

        // luminance of the frame showing at time t
        public byte[] At(double t)
        {
            int lo = 0, hi = Times.Count - 1;
            while (lo < hi) {
                int mid = (lo + hi + 1) / 2;
                if (Times[mid] <= t) lo = mid; else hi = mid - 1;
            }
            return Frames[lo];
        }

        // A made-up black-and-white animation for testing: an apple-ish disc bouncing
        // across a white screen, a black sun growing and shrinking, and a wipe.
        public static Clip Demo(double seconds)
        {
            Clip c = new Clip { Title = "demo", Length = seconds };
            for (int f = 0; f < seconds * 30; f++) {
                double t = f / 30.0;
                byte[] g = new byte[GridW * GridH];
                double ax = 8 + (GridW - 16) * (0.5 + 0.5 * Math.Sin(t * 1.3)), ay = GridH - 10 - Math.Abs(Math.Sin(t * 3)) * 28;
                double sr = 6 + 5 * Math.Sin(t * 0.7);
                double wipe = (t % 8) / 8 * GridW;
                for (int y = 0; y < GridH; y++)
                    for (int x = 0; x < GridW; x++) {
                        bool black = (x - ax) * (x - ax) + (y - ay) * (y - ay) < 49
                                     || (x - ax - 1) * (x - ax - 1) + (y - ay + 8) * (y - ay + 8) < 3
                                     || (x - 52) * (x - 52) + (y - 10) * (y - 10) < sr * sr
                                     || y > GridH - 4
                                     || (t % 16 >= 8 && x < wipe && y < 6);
                        g[y * GridW + x] = black ? (byte)0 : (byte)255;
                    }
                c.Frames.Add(g);
                c.Times.Add(t);
            }
            return c;
        }

        public static Clip Read(string path)
        {
            return VideoDecode.Read(path);
        }
    }

    static class VideoDecode
    {
        [DllImport("mfplat.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFStartup(int version, int flags);
        [DllImport("mfplat.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFShutdown();
        [DllImport("mfplat.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFCreateAttributes(out VAttributes a, int size);
        [DllImport("mfplat.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFCreateMediaType(out VMediaType t);
        [DllImport("mfreadwrite.dll", ExactSpelling = true, PreserveSig = false)]
        static extern void MFCreateSourceReaderFromURL([MarshalAs(UnmanagedType.LPWStr)] string url, VAttributes attr, out VReader r);

        static readonly Guid EnableVideoProcessing = new Guid("fb394f3d-ccf1-42ee-bbb3-f9b845d5681d");
        static readonly Guid MajorType = new Guid("48eba18e-f8c9-4687-bf11-0a74c9f96a8f");
        static readonly Guid SubType = new Guid("f7e34c9a-42e8-4714-b74b-cb29d72c35e5");
        static readonly Guid Video = new Guid("73646976-0000-0010-8000-00AA00389B71");
        static readonly Guid Rgb32 = new Guid("00000016-0000-0010-8000-00AA00389B71");
        static readonly Guid FrameSize = new Guid("1652c33d-d6b2-4012-b834-72030849a37d");
        static readonly Guid DefaultStride = new Guid("644b4e48-1e02-4516-b0eb-c01ca9d49ac6");
        const int AllStreams = unchecked((int)0xFFFFFFFE), FirstVideo = unchecked((int)0xFFFFFFFC);

        public static Clip Read(string path)
        {
            // Media Foundation stops at the end of a fragmented MP4's (empty) index: make it a plain MP4 (on any system: it costs little)
            string flat = Fmp4.Defragment(path);
            if (flat == null) return Decode(path, path);
            try {
                return Decode(flat, path);
            } finally {
                try { File.Delete(flat); } catch (IOException) { }
            }
        }

        static Clip Decode(string path, string name)
        {
#if MACOS
            return VideoMac.Read(path, name);
#else
            return DecodeMf(path, name);
#endif
        }

        static Clip DecodeMf(string path, string name)
        {
            if (!OperatingSystem.IsWindows()) throw new Exception("video decoding needs Windows (Media Foundation)");
            MFStartup(0x20070, 0);
            VReader r = null;
            try {
                VAttributes a;
                MFCreateAttributes(out a, 1);
                a.SetUINT32(EnableVideoProcessing, 1);  // let MF convert any codec to RGB32
                MFCreateSourceReaderFromURL(Path.GetFullPath(path), a, out r);
                Marshal.ReleaseComObject(a);
                r.SetStreamSelection(AllStreams, false);
                r.SetStreamSelection(FirstVideo, true);
                VMediaType t;
                MFCreateMediaType(out t);
                t.SetGUID(MajorType, Video);
                t.SetGUID(SubType, Rgb32);
                r.SetCurrentMediaType(FirstVideo, IntPtr.Zero, t);
                Marshal.ReleaseComObject(t);
                VMediaType cur;
                r.GetCurrentMediaType(FirstVideo, out cur);
                long size;
                cur.GetUINT64(FrameSize, out size);
                int w = (int)(size >> 32), h = (int)(size & 0xFFFFFFFF), stride;
                if (cur.GetUINT32(DefaultStride, out stride) != 0) stride = w * 4;
                Marshal.ReleaseComObject(cur);

                Clip clip = new Clip { Title = Path.GetFileNameWithoutExtension(name) };
                byte[] row = new byte[Math.Abs(stride)];
                for (;;) {
                    int idx, flags;
                    long ts;
                    VSample s;
                    r.ReadSample(FirstVideo, 0, out idx, out flags, out ts, out s);
                    if (s != null) {
                        VBuffer b;
                        s.ConvertToContiguousBuffer(out b);
                        IntPtr p;
                        int max, len;
                        b.Lock(out p, out max, out len);
                        clip.Frames.Add(Shrink(p, w, h, stride, row));
                        clip.Times.Add(ts / 1e7);
                        b.Unlock();
                        Marshal.ReleaseComObject(b);
                        Marshal.ReleaseComObject(s);
                    }
                    if ((flags & 1) != 0) throw new Exception("Media Foundation could not decode " + name);
                    if ((flags & 2) != 0) break;        // end of stream
                }
                if (clip.Frames.Count == 0) throw new Exception("no video frames in " + name + " (" + w + "x" + h + ")");
                double step = clip.Times.Count > 1 ? (clip.Times[clip.Times.Count - 1] - clip.Times[0]) / (clip.Times.Count - 1) : 1 / 30.0;
                clip.Length = clip.Times[clip.Times.Count - 1] + step;
                return clip;
            } finally {
                if (r != null) Marshal.ReleaseComObject(r);
                MFShutdown();
            }
        }

        // average luminance over each grid cell (sampling every other pixel)
        internal static byte[] Shrink(IntPtr p, int w, int h, int stride, byte[] row)
        {
            int G = Clip.GridW, H = Clip.GridH;
            long[] sum = new long[G * H];
            int[] cnt = new int[G * H];
            for (int y = 0; y < h; y += 2) {
                int off = stride >= 0 ? y * stride : (h - 1 - y) * -stride;
                Marshal.Copy(p + off, row, 0, Math.Min(row.Length, w * 4));
                int gy = y * H / h;
                for (int x = 0; x < w; x += 2) {
                    int i = x * 4;          // B G R x
                    int lum = (row[i] * 29 + row[i + 1] * 150 + row[i + 2] * 77) >> 8;
                    int c = gy * G + x * G / w;
                    sum[c] += lum;
                    cnt[c]++;
                }
            }
            byte[] g = new byte[G * H];
            for (int i = 0; i < g.Length; i++) g[i] = (byte)(cnt[i] > 0 ? sum[i] / cnt[i] : 0);
            return g;
        }
    }

    // Only the methods we call are typed; the others hold their vtable slots.
    [ComImport, Guid("2cd2d921-c447-44a7-a13c-4adabfc247e3"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface VAttributes
    {
        void A0(); void A1(); void A2(); void A3(); void A4(); void A5(); void A6(); void A7(); void A8(); void A9();
        void A10(); void A11(); void A12(); void A13(); void A14(); void A15(); void A16(); void A17();
        void SetUINT32([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, int v);
    }

    [ComImport, Guid("44ae0fa8-ea31-4109-8d2e-4cae4997c555"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface VMediaType
    {
        void A0(); void A1(); void A2(); void A3();
        [PreserveSig] int GetUINT32([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, out int v);
        void GetUINT64([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, out long v);
        void A6(); void A7(); void A8(); void A9(); void A10(); void A11(); void A12(); void A13(); void A14();
        void A15(); void A16(); void A17();
        void SetUINT32([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, int v);
        void A19(); void A20();
        void SetGUID([In, MarshalAs(UnmanagedType.LPStruct)] Guid key, [In, MarshalAs(UnmanagedType.LPStruct)] Guid v);
    }

    [ComImport, Guid("70ae66f2-c809-4e4f-8915-bdcb406b7993"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface VReader
    {
        void GetStreamSelection();
        void SetStreamSelection(int stream, [MarshalAs(UnmanagedType.Bool)] bool selected);
        void GetNativeMediaType();
        void GetCurrentMediaType(int stream, out VMediaType t);
        void SetCurrentMediaType(int stream, IntPtr reserved, VMediaType t);
        void SetCurrentPosition();
        void ReadSample(int stream, int control, out int actual, out int flags, out long ts, out VSample s);
    }

    [ComImport, Guid("c40a00f2-b93a-4d80-ae8c-5a1c634f58e4"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface VSample
    {
        void A0(); void A1(); void A2(); void A3(); void A4(); void A5(); void A6(); void A7(); void A8(); void A9();
        void A10(); void A11(); void A12(); void A13(); void A14(); void A15(); void A16(); void A17(); void A18(); void A19();
        void A20(); void A21(); void A22(); void A23(); void A24(); void A25(); void A26(); void A27(); void A28(); void A29();
        void B0(); void B1(); void B2(); void B3(); void B4(); void B5(); void B6(); void B7();
        void ConvertToContiguousBuffer(out VBuffer b);
    }

    [ComImport, Guid("045FA593-8799-42b8-BC8D-8968C6453507"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    interface VBuffer
    {
        void Lock(out IntPtr p, out int max, out int len);
        void Unlock();
    }
}
