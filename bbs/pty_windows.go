package main

// A program in a terminal of its own on Windows: a pseudo console.

import (
	"errors"
	"os"
	"sort"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type pty struct {
	console windows.Handle
	in, out *os.File
	process windows.ProcessInformation
	done    chan struct{}
}

func startPty(line, dir string, env []string, w, h int) (*pty, error) {
	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		return nil, err
	}
	p := &pty{in: os.NewFile(uintptr(inWrite), "pty in"), out: os.NewFile(uintptr(outRead), "pty out"), done: make(chan struct{})}
	err := windows.CreatePseudoConsole(windows.Coord{X: int16(w), Y: int16(h)}, inRead, outWrite, 0, &p.console)
	windows.CloseHandle(inRead)
	windows.CloseHandle(outWrite)
	if err != nil {
		return nil, errors.New("this Windows has no pseudo console (it needs Windows 10 1809)")
	}
	list, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	defer list.Delete()
	// the attribute's value is the handle itself, not a pointer to it
	if err := list.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&p.console)), unsafe.Sizeof(p.console)); err != nil {
		return nil, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: list.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES // none: or it would write to ours where they are redirected
	// "ignore Ctrl+C" is inherited; whoever started us may have left it on
	windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler").Call(0, 0)
	command, err := windows.UTF16PtrFromString(`cmd.exe /d /s /c "` + line + `"`)
	if err != nil {
		return nil, err
	}
	folder, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, err
	}
	err = windows.CreateProcess(nil, command, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT,
		environmentBlock(env), folder, &si.StartupInfo, &p.process)
	if err != nil {
		windows.ClosePseudoConsole(p.console)
		return nil, err
	}
	go func() {
		windows.WaitForSingleObject(p.process.Process, windows.INFINITE)
		close(p.done)
	}()
	return p, nil
}

// name=value strings as Windows wants them: sorted, the last of each name, zero-terminated
func environmentBlock(env []string) *uint16 {
	last := map[string]string{}
	for _, e := range env {
		if i := strings.IndexByte(e, '='); i > 0 && !strings.ContainsRune(e, 0) {
			last[strings.ToUpper(e[:i])] = e
		}
	}
	names := make([]string, 0, len(last))
	for n := range last {
		names = append(names, n)
	}
	sort.Strings(names)
	var b []uint16
	for _, n := range names {
		b = append(append(b, utf16.Encode([]rune(last[n]))...), 0)
	}
	b = append(b, 0)
	return &b[0]
}

// ends the program and everything it started
func (p *pty) close() {
	select {
	case <-p.done:
	default:
		if q, err := os.FindProcess(int(p.process.ProcessId)); err == nil {
			killTree(q)
		}
	}
	windows.ClosePseudoConsole(p.console)
	p.in.Close()
	p.out.Close()
	windows.CloseHandle(p.process.Thread)
	windows.CloseHandle(p.process.Process)
}
