package main

// Video and audio files on Windows, through Media Foundation's source reader: any format
// Windows can play. Its COM objects are called through their tables of methods.

import (
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	mfplat            = windows.NewLazySystemDLL("mfplat.dll")
	mfStartup         = mfplat.NewProc("MFStartup")
	mfShutdown        = mfplat.NewProc("MFShutdown")
	mfCreateAttrs     = mfplat.NewProc("MFCreateAttributes")
	mfCreateMediaType = mfplat.NewProc("MFCreateMediaType")
	mfCreateReader    = windows.NewLazySystemDLL("mfreadwrite.dll").NewProc("MFCreateSourceReaderFromURL")
)

func guid(s string) *windows.GUID {
	g, err := windows.GUIDFromString("{" + s + "}")
	if err != nil {
		panic(err)
	}
	return &g
}

var (
	mfEnableVideoProcessing = guid("fb394f3d-ccf1-42ee-bbb3-f9b845d5681d")
	mfMajorType             = guid("48eba18e-f8c9-4687-bf11-0a74c9f96a8f")
	mfSubType               = guid("f7e34c9a-42e8-4714-b74b-cb29d72c35e5")
	mfVideo                 = guid("73646976-0000-0010-8000-00AA00389B71")
	mfRgb32                 = guid("00000016-0000-0010-8000-00AA00389B71")
	mfFrameSize             = guid("1652c33d-d6b2-4012-b834-72030849a37d")
	mfDefaultStride         = guid("644b4e48-1e02-4516-b0eb-c01ca9d49ac6")
	mfAudio                 = guid("73647561-0000-0010-8000-00AA00389B71")
	mfPcm                   = guid("00000001-0000-0010-8000-00AA00389B71")
	mfBitsPerSample         = guid("f2deb57f-40fa-4764-aa33-ed4f2d1ff669")
	mfSampleRate            = guid("5faeeae7-0290-4c31-9e8a-c534f68d9dba")
	mfChannels              = guid("37e48bf5-645e-4c5b-89de-ada9e29b696a")
)

const (
	mfVersion   = 0x20070
	allStreams  = 0xFFFFFFFE
	firstVideo  = 0xFFFFFFFC
	firstAudio  = 0xFFFFFFFD
	readError   = 1
	endOfStream = 2
)

// a COM object: a pointer to a pointer to its methods
type com struct{ vtable *[64]uintptr }

// slots of the methods used (IUnknown has the first three)
const (
	release = 2

	attrGetUint32 = 7 // IMFAttributes, IMFMediaType
	attrGetUint64 = 8
	attrSetUint32 = 21
	attrSetGuid   = 24

	readerSelect     = 4 // IMFSourceReader
	readerGetType    = 6
	readerSetType    = 7
	readerReadSample = 9

	sampleToBuffer = 41 // IMFSample

	bufferLock   = 3 // IMFMediaBuffer
	bufferUnlock = 4
)

type hresult uint32

func (h hresult) Error() string { return fmt.Sprintf("Media Foundation error %08X", uint32(h)) }

// Pointers passed here as uintptr stay valid for the call.
//
//go:uintptrescapes
func invoke(o *com, slot int, args ...uintptr) error {
	all := append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	r, _, _ := syscall.SyscallN(o.vtable[slot], all...)
	if int32(r) < 0 {
		return hresult(r)
	}
	return nil
}

func (o *com) release() {
	if o != nil {
		invoke(o, release)
	}
}

func mfErr(r uintptr) error {
	if int32(r) < 0 {
		return hresult(r)
	}
	return nil
}

// a reader for one stream of a file, set to hand out the given type
func openReader(path string, stream uint32, attrs *com, major, sub *windows.GUID, bits uint32) (reader, typ *com, err error) {
	full, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	url, err := windows.UTF16PtrFromString(full)
	if err != nil {
		return nil, nil, err
	}
	r, _, _ := mfCreateReader.Call(uintptr(unsafe.Pointer(url)), uintptr(unsafe.Pointer(attrs)), uintptr(unsafe.Pointer(&reader)))
	if err = mfErr(r); err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			reader.release()
		}
	}()
	if err = invoke(reader, readerSelect, allStreams, 0); err != nil {
		return
	}
	if err = invoke(reader, readerSelect, uintptr(stream), 1); err != nil {
		return
	}
	var want *com
	r, _, _ = mfCreateMediaType.Call(uintptr(unsafe.Pointer(&want)))
	if err = mfErr(r); err != nil {
		return
	}
	defer want.release()
	invoke(want, attrSetGuid, uintptr(unsafe.Pointer(mfMajorType)), uintptr(unsafe.Pointer(major)))
	invoke(want, attrSetGuid, uintptr(unsafe.Pointer(mfSubType)), uintptr(unsafe.Pointer(sub)))
	if bits != 0 {
		invoke(want, attrSetUint32, uintptr(unsafe.Pointer(mfBitsPerSample)), uintptr(bits))
	}
	if err = invoke(reader, readerSetType, uintptr(stream), 0, uintptr(unsafe.Pointer(want))); err != nil {
		return
	}
	err = invoke(reader, readerGetType, uintptr(stream), uintptr(unsafe.Pointer(&typ)))
	return
}

// every sample of the stream: its time in seconds and its bytes (valid during the call)
func readSamples(reader *com, stream uint32, name string, each func(t float64, data []byte)) error {
	for {
		var index, flags uint32
		var ts int64
		var s *com
		err := invoke(reader, readerReadSample, uintptr(stream), 0, uintptr(unsafe.Pointer(&index)), uintptr(unsafe.Pointer(&flags)),
			uintptr(unsafe.Pointer(&ts)), uintptr(unsafe.Pointer(&s)))
		if err != nil {
			return err
		}
		if s != nil {
			var b *com
			err := invoke(s, sampleToBuffer, uintptr(unsafe.Pointer(&b)))
			if err == nil {
				var p *byte
				var most, n uint32
				if err = invoke(b, bufferLock, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&most)), uintptr(unsafe.Pointer(&n))); err == nil {
					each(float64(ts)/1e7, unsafe.Slice(p, n))
					invoke(b, bufferUnlock)
				}
				b.release()
			}
			s.release()
			if err != nil {
				return err
			}
		}
		if flags&readError != 0 {
			return fmt.Errorf("Media Foundation could not decode %s", name)
		}
		if flags&endOfStream != 0 {
			return nil
		}
	}
}

// Media Foundation for the length of f, on one thread
func withMediaFoundation(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED) == nil {
		defer windows.CoUninitialize()
	}
	if err := mfStartup.Find(); err != nil {
		return fmt.Errorf("this Windows has no Media Foundation: %v", err)
	}
	r, _, _ := mfStartup.Call(mfVersion, 0)
	if err := mfErr(r); err != nil {
		return err
	}
	defer mfShutdown.Call()
	return f()
}

func decodeVideo(path, name string) (*clip, error) {
	c := &clip{}
	err := withMediaFoundation(func() error {
		var attrs *com
		r, _, _ := mfCreateAttrs.Call(uintptr(unsafe.Pointer(&attrs)), 1)
		if err := mfErr(r); err != nil {
			return err
		}
		defer attrs.release()
		invoke(attrs, attrSetUint32, uintptr(unsafe.Pointer(mfEnableVideoProcessing)), 1) // convert any codec to RGB32
		reader, typ, err := openReader(path, firstVideo, attrs, mfVideo, mfRgb32, 0)
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", name, err)
		}
		defer reader.release()
		var wh uint64
		var strideBits uint32
		invoke(typ, attrGetUint64, uintptr(unsafe.Pointer(mfFrameSize)), uintptr(unsafe.Pointer(&wh)))
		w, h := int(wh>>32), int(uint32(wh))
		stride := w * 4
		if invoke(typ, attrGetUint32, uintptr(unsafe.Pointer(mfDefaultStride)), uintptr(unsafe.Pointer(&strideBits))) == nil {
			stride = int(int32(strideBits))
		}
		typ.release()
		return readSamples(reader, firstVideo, name, func(t float64, data []byte) {
			c.frames = append(c.frames, shrink(w, h, func(y int) []byte {
				if stride < 0 { // bottom line first
					return data[(h-1-y)*-stride:]
				}
				return data[y*stride:]
			}))
			c.times = append(c.times, t)
		})
	})
	if err != nil {
		return nil, err
	}
	return c, c.finish(name)
}

// an audio file, or a video's sound, as mono samples
func decodeAudio(path string) (mono []float32, rate int, err error) {
	err = withMediaFoundation(func() error {
		reader, typ, err := openReader(path, firstAudio, nil, mfAudio, mfPcm, 16)
		if err != nil {
			return err
		}
		defer reader.release()
		var hz, ch uint32
		invoke(typ, attrGetUint32, uintptr(unsafe.Pointer(mfSampleRate)), uintptr(unsafe.Pointer(&hz)))
		invoke(typ, attrGetUint32, uintptr(unsafe.Pointer(mfChannels)), uintptr(unsafe.Pointer(&ch)))
		typ.release()
		if hz == 0 || ch == 0 {
			return fmt.Errorf("no sound in %s", path)
		}
		rate = int(hz)
		frame := int(ch) * 2
		return readSamples(reader, firstAudio, path, func(_ float64, data []byte) {
			for i := 0; i+frame <= len(data); i += frame {
				sum := 0
				for c := 0; c < frame; c += 2 {
					sum += int(int16(uint16(data[i+c]) | uint16(data[i+c+1])<<8))
				}
				mono = append(mono, float32(sum)/(32768*float32(ch)))
			}
		})
	})
	return
}
