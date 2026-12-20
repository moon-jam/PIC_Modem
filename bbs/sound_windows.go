package main

// Sound on Windows, with winmm: waveOut for the 8-bit chip, midiOut for General MIDI.

import (
	"errors"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	winmm                  = windows.NewLazySystemDLL("winmm.dll")
	waveOutOpen            = winmm.NewProc("waveOutOpen")
	waveOutPrepareHeader   = winmm.NewProc("waveOutPrepareHeader")
	waveOutUnprepareHeader = winmm.NewProc("waveOutUnprepareHeader")
	waveOutWrite           = winmm.NewProc("waveOutWrite")
	waveOutReset           = winmm.NewProc("waveOutReset")
	waveOutClose           = winmm.NewProc("waveOutClose")
	midiOutOpen            = winmm.NewProc("midiOutOpen")
	midiOutShortMsg        = winmm.NewProc("midiOutShortMsg")
	midiOutReset           = winmm.NewProc("midiOutReset")
	midiOutClose           = winmm.NewProc("midiOutClose")
)

const waveMapper = 0xFFFFFFFF // the default device

type waveFormat struct {
	tag, channels     uint16
	rate, bytesPerSec uint32
	align, bits, size uint16
}

type waveHdr struct {
	data           *byte
	length, used   uint32
	user           uintptr
	flags, loops   uint32
	next, reserved uintptr
}

const (
	waveBuffers = 6 // of 23 ms, kept queued
	waveSamples = 512
	hdrDone     = 1
)

type waveOut struct {
	h    uintptr
	hdrs [waveBuffers]waveHdr
	data [waveBuffers][waveSamples]byte
	pins runtime.Pinner // the driver keeps pointers to hdrs and data
	quit chan struct{}
	wg   sync.WaitGroup
}

// plays what render fills in: 8-bit unsigned mono
func openSound(render func([]float32)) (io.Closer, error) {
	w := &waveOut{quit: make(chan struct{})}
	f := waveFormat{tag: 1, channels: 1, rate: synthRate, bytesPerSec: synthRate, align: 1, bits: 8}
	if r, _, _ := waveOutOpen.Call(uintptr(unsafe.Pointer(&w.h)), waveMapper, uintptr(unsafe.Pointer(&f)), 0, 0, 0); r != 0 {
		return nil, errors.New("cannot open the sound output")
	}
	w.pins.Pin(w)
	for i := range w.hdrs {
		h := &w.hdrs[i]
		h.data, h.length = &w.data[i][0], waveSamples
		waveOutPrepareHeader.Call(w.h, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
		h.flags |= hdrDone // free to fill
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		buf := make([]float32, waveSamples)
		for {
			for i := range w.hdrs {
				h := &w.hdrs[i]
				if atomic.LoadUint32(&h.flags)&hdrDone == 0 {
					continue
				}
				render(buf)
				for k, s := range buf {
					w.data[i][k] = toByte(s)
				}
				atomic.StoreUint32(&h.flags, atomic.LoadUint32(&h.flags)&^hdrDone)
				waveOutWrite.Call(w.h, uintptr(unsafe.Pointer(h)), unsafe.Sizeof(*h))
			}
			select {
			case <-w.quit:
				return
			case <-time.After(3 * time.Millisecond):
			}
		}
	}()
	return w, nil
}

func (w *waveOut) Close() error {
	close(w.quit)
	w.wg.Wait()
	waveOutReset.Call(w.h)
	for i := range w.hdrs {
		waveOutUnprepareHeader.Call(w.h, uintptr(unsafe.Pointer(&w.hdrs[i])), unsafe.Sizeof(w.hdrs[i]))
	}
	waveOutClose.Call(w.h)
	w.pins.Unpin()
	return nil
}

type midiOut struct{ h uintptr }

func newMidiSynth() (synth, error) {
	m := &midiOut{}
	if r, _, _ := midiOutOpen.Call(uintptr(unsafe.Pointer(&m.h)), waveMapper, 0, 0, 0); r != 0 {
		return nil, errors.New("cannot open the Windows MIDI synth")
	}
	return m, nil
}

func (m *midiOut) send(msg int) { midiOutShortMsg.Call(m.h, uintptr(msg)) }

func (m *midiOut) close() {
	midiOutReset.Call(m.h)
	midiOutClose.Call(m.h)
}
