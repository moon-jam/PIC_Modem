package main

// A modem on a serial port, driven with AT commands.

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"go.bug.st/serial"
)

const noCarrier = "NO CARRIER"

// A text line to the other side: the modem, or a stand-in for tests. readLine gives the next
// complete line; false if none came within the time (0: don't wait) or we were stopped.
type port interface {
	send(s string)
	readLine(wait time.Duration) (string, bool)
}

// waits for pop to have a line
func waitLine(wait time.Duration, pop func() (string, bool)) (string, bool) {
	start := time.Now()
	for {
		if l, ok := pop(); ok {
			return l, true
		}
		if time.Since(start) >= wait || stopped.Load() {
			return "", false
		}
		sleepMs(5)
	}
}

type modem struct {
	name  string
	port  serial.Port
	lock  sync.Mutex
	lines []string
	err   error // the port broke (a USB adapter was pulled out)
	count int   // characters that came in
}

func openModem(name string) (*modem, error) {
	p, err := serial.Open(name, &serial.Mode{
		BaudRate: 9600, DataBits: 8, Parity: serial.NoParity, StopBits: serial.OneStopBit,
		// the commercial modem hangs up when DTR drops (&D2)
		InitialStatusBits: &serial.ModemOutputBits{DTR: true, RTS: true},
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	p.ResetInputBuffer()
	m := &modem{name: name, port: p}
	go m.receive()
	return m, nil
}

func (m *modem) receive() {
	buf := make([]byte, 256)
	var line []byte
	for {
		n, err := m.port.Read(buf)
		if err != nil { // closed, or the adapter is gone
			m.lock.Lock()
			m.err = err
			m.lock.Unlock()
			return
		}
		if n == 0 {
			sleepMs(5)
		}
		m.lock.Lock()
		m.count += n
		m.lock.Unlock()
		for _, c := range buf[:n] {
			if c != '\r' && c != '\n' {
				line = append(line, c)
			} else if len(line) > 0 {
				m.lock.Lock()
				m.lines = append(m.lines, string(line))
				m.lock.Unlock()
				line = line[:0]
			}
		}
	}
}

func (m *modem) close() { m.port.Close() }

func (m *modem) send(s string) { m.port.Write([]byte(s)) }

func (m *modem) received() int {
	m.lock.Lock()
	defer m.lock.Unlock()
	return m.count
}

func (m *modem) broken() error {
	m.lock.Lock()
	defer m.lock.Unlock()
	if m.err != nil {
		return fmt.Errorf("%s: %w", m.name, m.err)
	}
	return nil
}

func (m *modem) readLine(wait time.Duration) (string, bool) {
	return waitLine(wait, func() (string, bool) {
		m.lock.Lock()
		defer m.lock.Unlock()
		if len(m.lines) > 0 {
			l := m.lines[0]
			m.lines = m.lines[1:]
			return l, true
		}
		return noCarrier, m.err != nil // without the port the call is over
	})
}

// Send an AT command and wait for a line starting with one of the answers (or ERROR).
func (m *modem) command(cmd string, wait time.Duration, answers ...string) (string, bool) {
	m.lock.Lock()
	m.lines = nil
	m.lock.Unlock()
	m.send(cmd + "\r")
	for start := time.Now(); time.Since(start) < wait && !stopped.Load() && m.broken() == nil; {
		l, ok := m.readLine(100 * time.Millisecond)
		if !ok {
			continue
		}
		for _, a := range append(answers, "ERROR") {
			if strings.HasPrefix(l, a) {
				return l, true
			}
		}
	}
	return "", false
}

func (m *modem) ok() bool {
	l, ok := m.command("AT", 2*time.Second, "OK")
	return ok && strings.HasPrefix(l, "OK")
}

// out of data mode: +++ with a pause on both sides
func (m *modem) escape() {
	sleepMs(1200)
	m.send("+++")
	sleepMs(1300)
}

func (m *modem) hangup() {
	m.escape()
	m.command("ATH", 3*time.Second, "OK")
}

// Answer or dial until CONNECT; false if the user stopped.
func (m *modem) connect(cmd string, wait time.Duration) (string, bool, error) {
	for !stopped.Load() {
		logf("%s ...", cmd)
		r, ok := m.command(cmd, wait, "CONNECT", noCarrier, "NO ANSWER", "BUSY")
		if strings.HasPrefix(r, "CONNECT") {
			return r, true, nil
		}
		if err := m.broken(); err != nil {
			return "", false, err
		}
		if !ok {
			r = "no answer"
		}
		logf("  %s, trying again", r)
		sleepMs(1000)
	}
	return "", false, nil
}

// Open the port, choose the mode and answer (ATA) until a CONNECT; nil if stopped first.
func answer(name string, mode *lineMode, init string) (*modem, error) {
	m, err := openModem(name)
	if err != nil {
		return nil, err
	}
	if !m.ok() {
		m.close()
		return nil, fmt.Errorf("no OK from the modem on %s", name)
	}
	m.command("ATE0", 2*time.Second, "OK")
	if r, _ := m.command(mode.setup, 3*time.Second, "OK"); r != "OK" {
		m.close()
		return nil, fmt.Errorf("the modem on %s does not take the %s settings (%s): %q", name, mode.title, mode.setup, r)
	}
	if init != "" {
		r, _ := m.command(init, 3*time.Second, "OK")
		logf("%s: %s", init, r)
	}
	logf("Answering with %s. Start the client (it dials with ATD).", mode.title)
	c, ok, err := m.connect("ATA", time.Minute)
	if !ok {
		m.close()
		return nil, err
	}
	logf("Connected: %s", c)
	return m, nil
}
