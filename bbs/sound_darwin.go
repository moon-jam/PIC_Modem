package main

// Sound on a Mac, with audio units: the default output pulls samples from the 8-bit chip, or
// plays the built-in General MIDI synth.

import (
	"fmt"
	"io"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

type componentDesc struct{ typ, sub, maker, flags, mask uint32 }

type unitConnection struct {
	source       uintptr
	sourceOutput uint32
	destInput    uint32
}

type renderCallback struct{ proc, ref uintptr }

var (
	audioComponentFindNext func(after uintptr, desc *componentDesc) uintptr
	audioComponentNew      func(component uintptr, unit *uintptr) int32
	audioComponentDispose  func(unit uintptr) int32
	audioUnitInitialize    func(unit uintptr) int32
	audioUnitUninitialize  func(unit uintptr) int32
	audioUnitSetProperty   func(unit uintptr, id, scope, element uint32, data unsafe.Pointer, size uint32) int32
	audioOutputUnitStart   func(unit uintptr) int32
	audioOutputUnitStop    func(unit uintptr) int32
	musicDeviceMIDIEvent   func(unit uintptr, status, data1, data2, offset uint32) int32
	renderProc             uintptr
	loadAudioUnits         = sync.OnceFunc(func() {
		lib := framework("AudioToolbox")
		purego.RegisterLibFunc(&audioComponentFindNext, lib, "AudioComponentFindNext")
		purego.RegisterLibFunc(&audioComponentNew, lib, "AudioComponentInstanceNew")
		purego.RegisterLibFunc(&audioComponentDispose, lib, "AudioComponentInstanceDispose")
		purego.RegisterLibFunc(&audioUnitInitialize, lib, "AudioUnitInitialize")
		purego.RegisterLibFunc(&audioUnitUninitialize, lib, "AudioUnitUninitialize")
		purego.RegisterLibFunc(&audioUnitSetProperty, lib, "AudioUnitSetProperty")
		purego.RegisterLibFunc(&audioOutputUnitStart, lib, "AudioOutputUnitStart")
		purego.RegisterLibFunc(&audioOutputUnitStop, lib, "AudioOutputUnitStop")
		purego.RegisterLibFunc(&musicDeviceMIDIEvent, lib, "MusicDeviceMIDIEvent")
		renderProc = purego.NewCallback(renderSound)
	})
)

const (
	propConnection, propStreamFormat, propRenderCallback = 1, 8, 23
	scopeInput                                           = 1
)

func newUnit(typ, sub string) (uintptr, error) {
	d := componentDesc{typ: fourCC(typ), sub: fourCC(sub), maker: fourCC("appl")}
	c := audioComponentFindNext(0, &d)
	if c == 0 {
		return 0, fmt.Errorf("audio unit %s/%s not found", typ, sub)
	}
	var unit uintptr
	return unit, osStatus(audioComponentNew(c, &unit), "creating audio unit "+sub)
}

func closeUnit(unit uintptr) {
	audioUnitUninitialize(unit)
	audioComponentDispose(unit)
}

// ---- samples from the program

// the system calls back with a number, not a Go pointer: these are the outputs it can mean
var (
	outputsLock sync.Mutex
	outputs     = map[uintptr]func([]float32){}
	lastOutput  uintptr
)

type macOut struct{ unit, id uintptr }

// the sound thread wants frames samples (one channel of floats)
func renderSound(ref, flags, time uintptr, bus, frames uint32, list *audioBuffers) uintptr {
	outputsLock.Lock()
	render := outputs[ref]
	outputsLock.Unlock()
	buf := unsafe.Slice((*float32)(list.data), min(frames, list.bytes/4))
	if render != nil {
		render(buf)
	} else {
		clear(buf)
	}
	return 0
}

func openSound(render func([]float32)) (io.Closer, error) {
	loadAudioUnits()
	unit, err := newUnit("auou", "def ")
	if err != nil {
		return nil, err
	}
	outputsLock.Lock()
	lastOutput++
	o := &macOut{unit, lastOutput}
	outputs[o.id] = render
	outputsLock.Unlock()

	f := floatFormat(synthRate, 1)
	cb := renderCallback{renderProc, o.id}
	err = osStatus(audioUnitSetProperty(unit, propStreamFormat, scopeInput, 0, unsafe.Pointer(&f), uint32(unsafe.Sizeof(f))), "setting the sample format")
	if err == nil {
		err = osStatus(audioUnitSetProperty(unit, propRenderCallback, scopeInput, 0, unsafe.Pointer(&cb), uint32(unsafe.Sizeof(cb))), "setting the sound callback")
	}
	if err == nil {
		err = osStatus(audioUnitInitialize(unit), "starting the audio output")
	}
	if err == nil {
		err = osStatus(audioOutputUnitStart(unit), "starting the audio output")
	}
	if err != nil {
		o.Close()
		return nil, err
	}
	return o, nil
}

func (o *macOut) Close() error {
	audioOutputUnitStop(o.unit)
	closeUnit(o.unit)
	outputsLock.Lock()
	delete(outputs, o.id)
	outputsLock.Unlock()
	return nil
}

// ---- General MIDI

type midiUnit struct{ synth, output uintptr }

func newMidiSynth() (synth, error) {
	loadAudioUnits()
	s, err := newUnit("aumu", "dls ")
	if err != nil {
		return nil, err
	}
	out, err := newUnit("auou", "def ")
	if err != nil {
		closeUnit(s)
		return nil, err
	}
	m := &midiUnit{s, out}
	c := unitConnection{source: s}
	err = osStatus(audioUnitInitialize(s), "starting the synth")
	if err == nil {
		err = osStatus(audioUnitSetProperty(out, propConnection, scopeInput, 0, unsafe.Pointer(&c), uint32(unsafe.Sizeof(c))), "connecting the synth to the speakers")
	}
	if err == nil {
		err = osStatus(audioUnitInitialize(out), "opening the audio output")
	}
	if err == nil {
		err = osStatus(audioOutputUnitStart(out), "starting the audio output")
	}
	if err != nil {
		m.close()
		return nil, err
	}
	return m, nil
}

func (m *midiUnit) send(msg int) {
	musicDeviceMIDIEvent(m.synth, uint32(msg&0xFF), uint32(msg>>8&0x7F), uint32(msg>>16&0x7F), 0)
}

func (m *midiUnit) close() {
	for ch := 0; ch < 16; ch++ {
		m.send(control(ch, 123, 0)) // all notes off
	}
	audioOutputUnitStop(m.output)
	closeUnit(m.output)
	closeUnit(m.synth)
}
