package main

// A program in a terminal of its own on a Mac: a pseudo terminal.

import (
	"bytes"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

type pty struct {
	in, out *os.File // both the terminal's other end
	process *os.Process
	done    chan struct{}
}

func startPty(line, dir string, env []string, w, h int) (*pty, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	var name [128]byte
	for _, call := range []struct{ request, arg uintptr }{
		{unix.TIOCPTYGRANT, 0}, {unix.TIOCPTYUNLK, 0}, {unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name))},
	} {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), call.request, call.arg); e != 0 {
			master.Close()
			return nil, e
		}
	}
	slave, err := os.OpenFile(string(name[:bytes.IndexByte(name[:], 0)]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, err
	}
	defer slave.Close()
	unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(h), Col: uint16(w)})
	c := exec.Command("/bin/sh", "-c", line)
	c.Dir, c.Env = dir, env
	c.Stdin, c.Stdout, c.Stderr = slave, slave, slave
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := c.Start(); err != nil {
		master.Close()
		return nil, err
	}
	p := &pty{in: master, out: master, process: c.Process, done: make(chan struct{})}
	go func() {
		c.Wait()
		close(p.done)
	}()
	return p, nil
}

// ends the program and everything it started
func (p *pty) close() {
	select {
	case <-p.done:
	default:
		killTree(p.process)
	}
	p.in.Close()
}
