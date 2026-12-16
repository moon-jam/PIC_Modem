// Video decoding on macOS: AVFoundation's AVAssetReader hands out every frame as 32-bit BGRA,
// which is shrunk to the same luminance grid as on Windows. Called through the Objective-C
// runtime (objc_msgSend), so no bindings are needed.
#if MACOS
using System;
using System.IO;
using System.Runtime.InteropServices;

namespace ModemBBS
{
    static class VideoMac
    {
        const string ObjC = "/usr/lib/libobjc.A.dylib";
        const string AVFoundation = "/System/Library/Frameworks/AVFoundation.framework/AVFoundation";
        const string CoreMedia = "/System/Library/Frameworks/CoreMedia.framework/CoreMedia";
        const string CoreVideo = "/System/Library/Frameworks/CoreVideo.framework/CoreVideo";
        const string CoreFoundation = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation";

        [DllImport(ObjC)] static extern IntPtr objc_getClass(string name);
        [DllImport(ObjC)] static extern IntPtr sel_registerName(string name);
        [DllImport(ObjC)] static extern IntPtr objc_autoreleasePoolPush();
        [DllImport(ObjC)] static extern void objc_autoreleasePoolPop(IntPtr pool);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] static extern IntPtr Msg(IntPtr o, IntPtr sel);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] static extern IntPtr Msg(IntPtr o, IntPtr sel, IntPtr a);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] static extern IntPtr Msg(IntPtr o, IntPtr sel, IntPtr a, IntPtr b);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] static extern IntPtr MsgErr(IntPtr o, IntPtr sel, IntPtr a, out IntPtr error);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] static extern IntPtr MsgU32(IntPtr o, IntPtr sel, uint a);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] static extern IntPtr MsgStr(IntPtr o, IntPtr sel, [MarshalAs(UnmanagedType.LPUTF8Str)] string s);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] static extern long MsgLong(IntPtr o, IntPtr sel);
        [DllImport(ObjC, EntryPoint = "objc_msgSend")] [return: MarshalAs(UnmanagedType.U1)] static extern bool MsgBool(IntPtr o, IntPtr sel);

        [StructLayout(LayoutKind.Sequential)]
        struct CMTime { public long Value; public int Timescale; public uint Flags; public long Epoch; }

        [DllImport(CoreMedia)] static extern IntPtr CMSampleBufferGetImageBuffer(IntPtr sample);
        [DllImport(CoreMedia)] static extern CMTime CMSampleBufferGetPresentationTimeStamp(IntPtr sample);
        [DllImport(CoreVideo)] static extern int CVPixelBufferLockBaseAddress(IntPtr pb, ulong flags);
        [DllImport(CoreVideo)] static extern int CVPixelBufferUnlockBaseAddress(IntPtr pb, ulong flags);
        [DllImport(CoreVideo)] static extern IntPtr CVPixelBufferGetBaseAddress(IntPtr pb);
        [DllImport(CoreVideo)] static extern UIntPtr CVPixelBufferGetBytesPerRow(IntPtr pb);
        [DllImport(CoreVideo)] static extern UIntPtr CVPixelBufferGetWidth(IntPtr pb);
        [DllImport(CoreVideo)] static extern UIntPtr CVPixelBufferGetHeight(IntPtr pb);
        [DllImport(CoreFoundation)] static extern void CFRelease(IntPtr cf);

        static IntPtr Cls(string n)
        {
            IntPtr c = objc_getClass(n);
            if (c == IntPtr.Zero) throw new Exception("macOS has no " + n);
            return c;
        }

        static IntPtr Sel(string n) { return sel_registerName(n); }
        static IntPtr Str(string s) { return MsgStr(Cls("NSString"), Sel("stringWithUTF8String:"), s); }

        static string Describe(IntPtr nsError)
        {
            if (nsError == IntPtr.Zero) return "unknown error";
            IntPtr d = Msg(nsError, Sel("localizedDescription"));
            return d == IntPtr.Zero ? "unknown error" : Marshal.PtrToStringUTF8(Msg(d, Sel("UTF8String")));
        }

        public static Clip Read(string path, string name)
        {
            NativeLibrary.Load(AVFoundation);           // registers the AV classes
            IntPtr pool = objc_autoreleasePoolPush();
            try {
                IntPtr url = Msg(Cls("NSURL"), Sel("fileURLWithPath:"), Str(Path.GetFullPath(path)));
                IntPtr asset = Msg(Cls("AVURLAsset"), Sel("URLAssetWithURL:options:"), url, IntPtr.Zero);
                IntPtr tracks = Msg(asset, Sel("tracksWithMediaType:"), Str("vide"));    // AVMediaTypeVideo
                if (tracks == IntPtr.Zero || MsgLong(tracks, Sel("count")) == 0) throw new Exception("no video in " + name);
                IntPtr track = Msg(tracks, Sel("objectAtIndex:"), IntPtr.Zero);

                // frames as BGRA ('BGRA' under kCVPixelBufferPixelFormatTypeKey)
                IntPtr fmt = MsgU32(Cls("NSNumber"), Sel("numberWithUnsignedInt:"), 0x42475241);
                IntPtr settings = Msg(Cls("NSDictionary"), Sel("dictionaryWithObject:forKey:"), fmt, Str("PixelFormatType"));
                IntPtr output = Msg(Cls("AVAssetReaderTrackOutput"), Sel("assetReaderTrackOutputWithTrack:outputSettings:"), track, settings);
                IntPtr error;
                IntPtr reader = MsgErr(Cls("AVAssetReader"), Sel("assetReaderWithAsset:error:"), asset, out error);
                if (reader == IntPtr.Zero) throw new Exception("cannot read " + name + ": " + Describe(error));
                Msg(reader, Sel("addOutput:"), output);
                if (!MsgBool(reader, Sel("startReading")))
                    throw new Exception("cannot read " + name + ": " + Describe(Msg(reader, Sel("error"))));

                Clip clip = new Clip { Title = Path.GetFileNameWithoutExtension(name) };
                byte[] row = null;
                for (;;) {
                    IntPtr inner = objc_autoreleasePoolPush();
                    IntPtr sample = Msg(output, Sel("copyNextSampleBuffer"));
                    if (sample == IntPtr.Zero) { objc_autoreleasePoolPop(inner); break; }
                    IntPtr img = CMSampleBufferGetImageBuffer(sample);
                    if (img != IntPtr.Zero && CVPixelBufferLockBaseAddress(img, 1) == 0) {
                        int w = (int)CVPixelBufferGetWidth(img), h = (int)CVPixelBufferGetHeight(img);
                        int stride = (int)CVPixelBufferGetBytesPerRow(img);
                        if (row == null || row.Length < stride) row = new byte[stride];
                        CMTime t = CMSampleBufferGetPresentationTimeStamp(sample);
                        clip.Frames.Add(VideoDecode.Shrink(CVPixelBufferGetBaseAddress(img), w, h, stride, row));
                        clip.Times.Add(t.Timescale > 0 ? t.Value / (double)t.Timescale : clip.Times.Count / 30.0);
                        CVPixelBufferUnlockBaseAddress(img, 1);
                    }
                    CFRelease(sample);
                    objc_autoreleasePoolPop(inner);
                }
                if (MsgLong(reader, Sel("status")) == 3)    // AVAssetReaderStatusFailed
                    throw new Exception("cannot read " + name + ": " + Describe(Msg(reader, Sel("error"))));
                if (clip.Frames.Count == 0) throw new Exception("no video frames in " + name);
                double step = clip.Times.Count > 1 ? (clip.Times[clip.Times.Count - 1] - clip.Times[0]) / (clip.Times.Count - 1) : 1 / 30.0;
                clip.Length = clip.Times[clip.Times.Count - 1] + step;
                return clip;
            } finally {
                objc_autoreleasePoolPop(pool);
            }
        }
    }
}
#endif
