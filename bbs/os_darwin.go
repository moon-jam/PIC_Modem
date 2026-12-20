package main

// What differs on a Mac: running and stopping commands, hidden files, the terminal.

import (
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func shellCommand(line string) *exec.Cmd {
	c := exec.Command("/bin/sh", "-c", line)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // a group of its own, so all of it can be stopped
	c.Env = []string{"LC_ALL=C"}                        // messages in English, plain ASCII
	return c
}

func killTree(p *os.Process) { syscall.Kill(-p.Pid, syscall.SIGKILL) }

func hidden(f fs.FileInfo) bool { return strings.HasPrefix(f.Name(), ".") }

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}

func enableAnsi() {}

// Keys one at a time, not echoed, Ctrl+C included; output still turns \n into a new line.
// The function returned puts the terminal back.
func rawKeys() func() {
	fd := int(os.Stdin.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return func() {}
	}
	raw := *old
	raw.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG | unix.IEXTEN
	raw.Iflag &^= unix.ICRNL | unix.IXON
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	unix.IoctlSetTermios(fd, unix.TIOCSETA, &raw)
	return func() { unix.IoctlSetTermios(fd, unix.TIOCSETA, old) }
}

func terminalSize() (w, h int) {
	s, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil || s.Col == 0 {
		return 80, 25
	}
	return int(s.Col), int(s.Row)
}
