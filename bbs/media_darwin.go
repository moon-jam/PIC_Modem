package main

// Video and audio files on a Mac: AVFoundation's AVAssetReader hands out every frame as 32-bit
// BGRA (called through the Objective-C runtime), ExtAudioFile decodes sound.

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// CMTime and CMSampleTimingInfo
type cmTime struct {
	value     int64
	timescale int32
	flags     uint32
	epoch     int64
}

type sampleTiming struct{ duration, presentation, decode cmTime }

var (
	objcGetClass     func(name string) uintptr
	selRegisterName  func(name string) uintptr
	poolPush         func() uintptr
	poolPop          func(pool uintptr)
	msg              func(o, sel uintptr) uintptr
	msg1             func(o, sel, a uintptr) uintptr
	msg2             func(o, sel, a, b uintptr) uintptr
	msgErr           func(o, sel, a uintptr, err *uintptr) uintptr
	msgU32           func(o, sel uintptr, a uint32) uintptr
	msgStr           func(o, sel uintptr, s string) uintptr
	msgBool          func(o, sel uintptr) bool
	msgText          func(o, sel uintptr) string
	sampleImage      func(sample uintptr) uintptr
	sampleTimingInfo func(sample uintptr, index int, out *sampleTiming) int32
	pixelsLock       func(pb uintptr, flags uint64) int32
	pixelsUnlock     func(pb uintptr, flags uint64) int32
	pixelsBase       func(pb uintptr) unsafe.Pointer
	pixelsStride     func(pb uintptr) uintptr
	pixelsWidth      func(pb uintptr) uintptr
	pixelsHeight     func(pb uintptr) uintptr
	cfRelease        func(cf uintptr)

	loadVideo = sync.OnceFunc(func() {
		objc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			panic(err)
		}
		framework("Foundation")
		framework("AVFoundation") // registers the AV classes
		purego.RegisterLibFunc(&objcGetClass, objc, "objc_getClass")
		purego.RegisterLibFunc(&selRegisterName, objc, "sel_registerName")
		purego.RegisterLibFunc(&poolPush, objc, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&poolPop, objc, "objc_autoreleasePoolPop")
		for _, f := range []any{&msg, &msg1, &msg2, &msgErr, &msgU32, &msgStr, &msgBool, &msgText} {
			purego.RegisterLibFunc(f, objc, "objc_msgSend")
		}
		media, video := framework("CoreMedia"), framework("CoreVideo")
		purego.RegisterLibFunc(&sampleImage, media, "CMSampleBufferGetImageBuffer")
		purego.RegisterLibFunc(&sampleTimingInfo, media, "CMSampleBufferGetSampleTimingInfo")
		purego.RegisterLibFunc(&pixelsLock, video, "CVPixelBufferLockBaseAddress")
		purego.RegisterLibFunc(&pixelsUnlock, video, "CVPixelBufferUnlockBaseAddress")
		purego.RegisterLibFunc(&pixelsBase, video, "CVPixelBufferGetBaseAddress")
		purego.RegisterLibFunc(&pixelsStride, video, "CVPixelBufferGetBytesPerRow")
		purego.RegisterLibFunc(&pixelsWidth, video, "CVPixelBufferGetWidth")
		purego.RegisterLibFunc(&pixelsHeight, video, "CVPixelBufferGetHeight")
		purego.RegisterLibFunc(&cfRelease, framework("CoreFoundation"), "CFRelease")
	})
)

func class(n string) uintptr { return objcGetClass(n) }
func sel(n string) uintptr   { return selRegisterName(n) }

func nsString(s string) uintptr { return msgStr(class("NSString"), sel("stringWithUTF8String:"), s) }

func nsError(e uintptr) string {
	if e != 0 {
		if d := msg(e, sel("localizedDescription")); d != 0 {
			return msgText(d, sel("UTF8String"))
		}
	}
	return "unknown error"
}

func decodeVideo(path, name string) (*clip, error) {
	loadVideo()
	full, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	runtime.LockOSThread() // autorelease pools belong to a thread
	defer runtime.UnlockOSThread()
	defer poolPop(poolPush())

	url := msg1(class("NSURL"), sel("fileURLWithPath:"), nsString(full))
	asset := msg2(class("AVURLAsset"), sel("URLAssetWithURL:options:"), url, 0)
	tracks := msg1(asset, sel("tracksWithMediaType:"), nsString("vide")) // AVMediaTypeVideo
	if tracks == 0 || msg(tracks, sel("count")) == 0 {
		return nil, fmt.Errorf("no video in %s", name)
	}
	track := msg1(tracks, sel("objectAtIndex:"), 0)

	// frames as BGRA ('BGRA' under kCVPixelBufferPixelFormatTypeKey)
	format := msgU32(class("NSNumber"), sel("numberWithUnsignedInt:"), fourCC("BGRA"))
	settings := msg2(class("NSDictionary"), sel("dictionaryWithObject:forKey:"), format, nsString("PixelFormatType"))
	output := msg2(class("AVAssetReaderTrackOutput"), sel("assetReaderTrackOutputWithTrack:outputSettings:"), track, settings)
	var nsErr uintptr
	reader := msgErr(class("AVAssetReader"), sel("assetReaderWithAsset:error:"), asset, &nsErr)
	if reader == 0 {
		return nil, fmt.Errorf("cannot read %s: %s", name, nsError(nsErr))
	}
	msg1(reader, sel("addOutput:"), output)
	if !msgBool(reader, sel("startReading")) {
		return nil, fmt.Errorf("cannot read %s: %s", name, nsError(msg(reader, sel("error"))))
	}

	c := &clip{}
	next := sel("copyNextSampleBuffer")
	for {
		pool := poolPush()
		s := msg(output, next)
		if s == 0 {
			poolPop(pool)
			break
		}
		if img := sampleImage(s); img != 0 && pixelsLock(img, 1) == 0 {
			w, h, stride := int(pixelsWidth(img)), int(pixelsHeight(img)), int(pixelsStride(img))
			pixels := unsafe.Slice((*byte)(pixelsBase(img)), h*stride)
			c.frames = append(c.frames, shrink(w, h, func(y int) []byte { return pixels[y*stride:] }))
			t := float64(len(c.times)) / 30
			var info sampleTiming
			if sampleTimingInfo(s, 0, &info) == 0 && info.presentation.timescale > 0 {
				t = float64(info.presentation.value) / float64(info.presentation.timescale)
			}
			c.times = append(c.times, t)
			pixelsUnlock(img, 1)
		}
		cfRelease(s)
		poolPop(pool)
	}
	if msg(reader, sel("status")) == 3 { // AVAssetReaderStatusFailed
		return nil, fmt.Errorf("cannot read %s: %s", name, nsError(msg(reader, sel("error"))))
	}
	return c, c.finish(name)
}

// an audio file, or a video's sound, as mono samples
func decodeAudio(path string) ([]float32, int, error) {
	var (
		urlFromPath func(alloc uintptr, path *byte, length int, isDir bool) uintptr
		releaseCF   func(cf uintptr)
		openURL     func(url uintptr, file *uintptr) int32
		getProp     func(file uintptr, id uint32, size *uint32, data unsafe.Pointer) int32
		setProp     func(file uintptr, id, size uint32, data unsafe.Pointer) int32
		read        func(file uintptr, frames *uint32, data *audioBuffers) int32
		dispose     func(file uintptr) int32
	)
	cf, at := framework("CoreFoundation"), framework("AudioToolbox")
	purego.RegisterLibFunc(&urlFromPath, cf, "CFURLCreateFromFileSystemRepresentation")
	purego.RegisterLibFunc(&releaseCF, cf, "CFRelease")
	purego.RegisterLibFunc(&openURL, at, "ExtAudioFileOpenURL")
	purego.RegisterLibFunc(&getProp, at, "ExtAudioFileGetProperty")
	purego.RegisterLibFunc(&setProp, at, "ExtAudioFileSetProperty")
	purego.RegisterLibFunc(&read, at, "ExtAudioFileRead")
	purego.RegisterLibFunc(&dispose, at, "ExtAudioFileDispose")

	full, err := filepath.Abs(path)
	if err != nil {
		return nil, 0, err
	}
	b := []byte(full)
	url := urlFromPath(0, &b[0], len(b), false)
	if url == 0 {
		return nil, 0, fmt.Errorf("bad path %s", path)
	}
	var file uintptr
	err = osStatus(openURL(url, &file), "opening "+path)
	releaseCF(url)
	if err != nil {
		return nil, 0, err
	}
	defer dispose(file)
	var src audioFormat
	size := uint32(unsafe.Sizeof(src))
	if err := osStatus(getProp(file, fourCC("ffmt"), &size, unsafe.Pointer(&src)), "reading the file format"); err != nil {
		return nil, 0, err
	}
	// ask for floats at the file's own rate and channel count
	ch := max(1, int(src.channels))
	f := floatFormat(src.sampleRate, ch)
	if err := osStatus(setProp(file, fourCC("cfmt"), uint32(unsafe.Sizeof(f)), unsafe.Pointer(&f)), "setting PCM output"); err != nil {
		return nil, 0, err
	}
	const block = 8192
	buf := make([]float32, block*ch)
	var pins runtime.Pinner // the list holds a pointer to buf
	pins.Pin(&buf[0])
	defer pins.Unpin()
	var mono []float32
	for {
		list := audioBuffers{count: 1, channels: uint32(ch), bytes: uint32(len(buf) * 4), data: unsafe.Pointer(&buf[0])}
		n := uint32(block)
		if err := osStatus(read(file, &n, &list), "decoding"); err != nil {
			return nil, 0, err
		}
		if n == 0 {
			return mono, int(src.sampleRate), nil
		}
		for i := 0; i < int(n); i++ {
			var s float32
			for c := 0; c < ch; c++ {
				s += buf[i*ch+c]
			}
			mono = append(mono, s/float32(ch))
		}
	}
}
