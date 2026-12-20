package main

// What differs on Windows: running and stopping commands, hidden files, the console.

import (
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

// A cmd started on code page 437 prints its messages in English even when Windows
// speaks another language, and English is what the link can carry. So an outer cmd
// sets the code page and starts the one that runs the line; the line goes through a
// variable, expanded late (!..!) so the outer cmd doesn't parse its & | > " itself.
func shellCommand(line string) *exec.Cmd {
	c := exec.Command("cmd.exe")
	c.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       `cmd.exe /v:on /d /c chcp 437 >nul & cmd /d /s /c "!MODEMBBS_LINE!"`,
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	c.Env = []string{"MODEMBBS_LINE=" + line}
	return c
}

func killTree(p *os.Process) {
	k := exec.Command("taskkill", "/t", "/f", "/pid", strconv.Itoa(p.Pid))
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if k.Run() != nil {
		p.Kill()
	}
}

func hidden(f fs.FileInfo) bool {
	a, ok := f.Sys().(*syscall.Win32FileAttributeData)
	return ok && a.FileAttributes&(windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_SYSTEM) != 0
}

func isTerminal(f *os.File) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// let the classic Windows console understand ANSI escapes (Windows Terminal already does)
func enableAnsi() {
	var mode uint32
	h := windows.Handle(os.Stdout.Fd())
	if windows.GetConsoleMode(h, &mode) == nil {
		windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	}
}

// Keys one at a time, not echoed, Ctrl+C included, arrows as escape sequences.
// The function returned puts the console back.
func rawKeys() func() {
	var mode uint32
	h := windows.Handle(os.Stdin.Fd())
	if windows.GetConsoleMode(h, &mode) != nil {
		return func() {}
	}
	raw := mode&^(windows.ENABLE_LINE_INPUT|windows.ENABLE_ECHO_INPUT|windows.ENABLE_PROCESSED_INPUT) | windows.ENABLE_VIRTUAL_TERMINAL_INPUT
	windows.SetConsoleMode(h, raw)
	return func() { windows.SetConsoleMode(h, mode) }
}

func terminalSize() (w, h int) {
	var i windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(windows.Handle(os.Stdout.Fd()), &i) != nil {
		return 80, 25
	}
	return int(i.Window.Right-i.Window.Left) + 1, int(i.Window.Bottom-i.Window.Top) + 1
}
