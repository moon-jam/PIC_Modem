package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Set by Ctrl+C; every loop that waits looks at it.
var stopped atomic.Bool

// The music section's full screen is up: log lines must not print over it.
var onScreen atomic.Bool

var (
	uiLock      sync.Mutex
	statusShown bool

	// where messages go; the client and the loopback test put their own here
	logSink = func(s string) {
		if statusShown {
			fmt.Println()
			statusShown = false
		}
		fmt.Println(s)
	}
	statusSink = func(s string) {
		fmt.Print("\r" + s + "   ")
		statusShown = true
	}
)

func logf(format string, a ...any) {
	uiLock.Lock()
	defer uiLock.Unlock()
	logSink(fmt.Sprintf(format, a...))
}

func statusf(format string, a ...any) {
	uiLock.Lock()
	defer uiLock.Unlock()
	statusSink(fmt.Sprintf(format, a...))
}

func sleepMs(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) }

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
