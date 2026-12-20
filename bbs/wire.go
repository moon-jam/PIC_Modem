package main

import (
	"errors"
	"strings"
)

// 64 printable symbols; no CR, LF, '+' (modem escape) or space.
const symbols = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-_"

var errSymbol = errors.New("bad symbol in a line")

var symbolValue = func() (t [256]int) {
	for i := range t {
		t[i] = -1
	}
	for i := 0; i < len(symbols); i++ {
		t[symbols[i]] = i
	}
	return
}()

// v as 6-bit symbols, high ones first
func num(v, digits int) string {
	c := make([]byte, digits)
	for i := digits - 1; i >= 0; i-- {
		c[i] = symbols[v&63]
		v >>= 6
	}
	return string(c)
}

// The number at s[at:]. Panics on a bad symbol or a short line: with a good checksum that only
// happens when the other side speaks another version, and safely() catches it.
func val(s string, at, digits int) int {
	v := 0
	for i := 0; i < digits; i++ {
		d := symbolValue[s[at+i]]
		if d < 0 {
			panic(errSymbol)
		}
		v = v<<6 | d
	}
	return v
}

// runs f; false if the line it reads makes no sense
func safely(f func()) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	f()
	return true
}

func checksum(body string) string {
	a, b := 0, 0
	for i := 0; i < len(body); i++ {
		a = (a + int(body[i])) % 4093
		b = (b + a) % 4093
	}
	return num((a^(b<<5))&4095, 2)
}

// a line of the BBS's own: '~', body, checksum
func seal(body string) string { return "~" + body + checksum(body) }

// the body of a sealed line (with its '~'); false if the checksum is wrong
func open(line string) (string, bool) {
	if len(line) < 4 || line[0] != '~' {
		return "", false
	}
	body := line[1 : len(line)-2]
	return body, checksum(body) == line[len(line)-2:]
}

// What came in as one line, taken apart if errors joined or changed it: a line ending that got
// lost leaves two lines in one, and a stream's line can lose its '~'. Without this they would
// show up on the caller's screen.
func repair(line string) []string {
	if _, ok := open(line); ok {
		return []string{line}
	}
	for i := 1; i < len(line); i++ {
		if line[i] == '~' {
			if _, ok := open(line[i:]); ok {
				return append(repair(line[:i]), line[i:])
			}
		}
	}
	if fixed := "~" + line[1:]; len(line) > 9 && strings.IndexByte("WMPOU", line[1]) >= 0 && badSymbols(line[1:]) == 0 {
		if _, ok := open(fixed); ok {
			return []string{fixed}
		}
	}
	return []string{line}
}

func badSymbols(s string) (n int) {
	for i := 0; i < len(s); i++ {
		if symbolValue[s[i]] < 0 {
			n++
		}
	}
	return
}

// a stream's line with its '~' and more damaged: long, without spaces, next to nothing in it
// that is not a symbol. Not something to show the caller.
func looksLikeStream(line string) bool {
	return len(line) > 24 && strings.IndexByte("WMPOU", line[1]) >= 0 && badSymbols(line[1:]) <= 2 && !strings.Contains(line, " ")
}

// text that is safe in a header: printable ASCII without '+' and ','
func cleanTitle(s string) string {
	var sb strings.Builder
	for _, c := range s {
		if c >= 32 && c < 127 && c != '+' && c != ',' {
			sb.WriteRune(c)
		}
	}
	return sb.String()
}

// 3 bytes as 4 symbols; the last group is filled with zero bytes
func encodeBytes(d []byte) string {
	var sb strings.Builder
	for i := 0; i < len(d); i += 3 {
		v := int(d[i]) << 16
		if i+1 < len(d) {
			v |= int(d[i+1]) << 8
		}
		if i+2 < len(d) {
			v |= int(d[i+2])
		}
		sb.WriteString(num(v, 4))
	}
	return sb.String()
}

func decodeBytes(s string) []byte {
	var r []byte
	for i := 0; i+4 <= len(s); i += 4 {
		v := val(s, i, 4)
		r = append(r, byte(v>>16), byte(v>>8), byte(v))
	}
	return r
}
