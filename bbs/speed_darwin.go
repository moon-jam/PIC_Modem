package main

// The speed window on a Mac: a small Terminal window.

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const speedCols, speedRows = 54, 17

// This program once more, in a Terminal window of its own that stays in the background (-g), so
// that it does not take the keyboard away. Terminal runs a file that ends in .command.
func openWindow(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "modembbs-*.command")
	if err != nil {
		return err
	}
	line := "exec"
	for _, a := range append([]string{exe}, args...) {
		line += " '" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	_, err = f.WriteString("#!/bin/sh\nrm -f \"$0\"\nclear\n" + line + "\n")
	f.Close()
	if err == nil {
		err = os.Chmod(f.Name(), 0o700)
	}
	if err == nil {
		err = exec.Command("/usr/bin/open", "-g", f.Name()).Run()
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// this window that big, near the top left: the first place, or the one below it
func smallWindow(cols, rows, place int) {
	os.Stdout.WriteString("\x1b[8;" + strconv.Itoa(rows) + ";" + strconv.Itoa(cols) + "t" +
		"\x1b[3;40;" + strconv.Itoa(40+place*330) + "t")
}

func (v *speedView) show(samples <-chan speedSample) error {
	side, place := "server", 0
	if !v.server {
		side, place = "client", 1 // below the server's, when both are on one computer
	}
	fmt.Print("\x1b]0;Line speed: " + side + "\x07\x1b[?1049h\x1b[?25l")
	defer fmt.Print("\x1b[?25h\x1b[?1049l")
	smallWindow(speedCols, speedRows, place)
	var keys <-chan key
	if isTerminal(os.Stdin) {
		defer rawKeys()()
		keys = readKeys()
	}
	var over <-chan time.Time
	for !stopped.Load() {
		select {
		case s, ok := <-samples:
			if ok {
				v.samples = append(v.samples, s)
			} else {
				v.ended, samples = true, nil
				over = time.After(speedStays)
			}
			fmt.Print(v.text(terminalSize()))
		case k, ok := <-keys:
			if !ok {
				keys = nil
			} else if k.code == 'q' || k.code == keyCtrlC {
				return nil
			}
		case <-over:
			return nil
		}
	}
	return nil
}
