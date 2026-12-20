package main

import (
	"os"
	"time"
)

// Keys beyond plain characters.
const (
	keyUp rune = -1 - iota
	keyDown
	keyLeft
	keyRight
	keyPageUp
	keyPageDown
	keyHome
	keyEnd
	keyOther // a function key and the like: nothing to us

	keyCtrlC       rune = 3
	keyBackspace   rune = 8
	keyTab         rune = 9
	keyEnter       rune = 13
	keyEscape      rune = 27
	keyCtrlBracket rune = 29
	keyDelete      rune = 127 // what Backspace sends on a Mac
)

// a key, and the bytes the terminal sent for it
type key struct {
	code rune
	raw  string
}

// what the user types, a key at a time (after rawKeys)
func readKeys() <-chan key {
	bytes := make(chan byte, 256)
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := os.Stdin.Read(buf)
			for _, b := range buf[:n] {
				bytes <- b
			}
			if err != nil {
				close(bytes)
				return
			}
		}
	}()
	keys := make(chan key, 256)
	go parseKeys(bytes, keys)
	return keys
}

// turns the terminal's bytes into keys; an ESC with nothing right behind it is the Escape key
func parseKeys(bytes <-chan byte, keys chan<- key) {
	soon := func() (byte, bool) {
		select {
		case b, ok := <-bytes:
			return b, ok
		case <-time.After(50 * time.Millisecond):
			return 0, false
		}
	}
	for b := range bytes {
		switch {
		case b == '\n':
			keys <- key{keyEnter, "\r"}
		case b >= 128: // part of a character that is not ASCII
			keys <- key{keyOther, string([]byte{b})}
		case b != 27:
			keys <- key{rune(b), string(rune(b))}
		default:
			c, ok := soon()
			if !ok {
				keys <- key{keyEscape, "\x1b"}
				continue
			}
			raw := "\x1b" + string([]byte{c})
			if c != '[' && c != 'O' { // Alt and a key
				keys <- key{keyOther, raw}
				continue
			}
			arg := byte(0) // first digit of the parameters
			for c, ok = soon(); ok; c, ok = soon() {
				raw += string([]byte{c})
				if c >= '@' {
					break
				}
				if arg == 0 {
					arg = c
				}
			}
			if ok {
				keys <- key{escapeKey(c, arg), raw}
			}
		}
	}
}

func escapeKey(final, arg byte) rune {
	switch final {
	case 'A':
		return keyUp
	case 'B':
		return keyDown
	case 'C':
		return keyRight
	case 'D':
		return keyLeft
	case 'H':
		return keyHome
	case 'F':
		return keyEnd
	case '~':
		switch arg {
		case '1', '7':
			return keyHome
		case '4', '8':
			return keyEnd
		case '5':
			return keyPageUp
		case '6':
			return keyPageDown
		}
	}
	return keyOther
}
