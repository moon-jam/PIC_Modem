package main

// What the Mac files share: system frameworks loaded at run time with purego, so the Mac
// program builds on any computer, without Apple's tools or cgo.

import (
	"fmt"
	"unsafe"

	"github.com/ebitengine/purego"
)

func framework(name string) uintptr {
	h, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		panic(err)
	}
	return h
}

func fourCC(s string) uint32 {
	return uint32(s[0])<<24 | uint32(s[1])<<16 | uint32(s[2])<<8 | uint32(s[3])
}

func osStatus(status int32, what string) error {
	if status != 0 {
		return fmt.Errorf("%s failed (OSStatus %d)", what, status)
	}
	return nil
}

// AudioStreamBasicDescription
type audioFormat struct {
	sampleRate                                                                         float64
	formatID, flags, bytesPerPacket, framesPerPacket, bytesPerFrame, channels, bits, _ uint32
}

// interleaved 32-bit float samples
func floatFormat(rate float64, channels int) audioFormat {
	return audioFormat{sampleRate: rate, formatID: fourCC("lpcm"), flags: 1 | 8, bytesPerPacket: uint32(4 * channels),
		framesPerPacket: 1, bytesPerFrame: uint32(4 * channels), channels: uint32(channels), bits: 32}
}

// AudioBufferList with one buffer
type audioBuffers struct {
	count, _        uint32
	channels, bytes uint32
	data            unsafe.Pointer
}
