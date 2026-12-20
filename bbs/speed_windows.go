package main

// The speed window on Windows: a real one, always on top and never active, so that it can't
// take the keyboard from the terminal. (A console window won't do: conhost takes the focus now
// and then while it starts, even hidden.)

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// this program once more, without a console
func openWindow(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.Command(exe, args...)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")
)

func winCall(dll *windows.LazyDLL, name string, args ...uintptr) uintptr {
	p := dll.NewProc(name)
	if p.Find() != nil { // an older Windows
		return 0
	}
	r, _, _ := p.Call(args...)
	return r
}

// WNDCLASSEXW
type windowClass struct {
	size, style                        uint32
	proc                               uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menu, name                         *uint16
	smallIcon                          uintptr
}

// MSG
type message struct {
	window       uintptr
	message      uint32
	wide, long   uintptr
	time         uint32
	x, y, unused int32
}

// PAINTSTRUCT
type paintStruct struct {
	dc              uintptr
	erase           int32
	area            windows.Rect
	restore, update int32
	reserved        [32]byte
}

const (
	wmDestroy    = 0x02
	wmPaint      = 0x0F
	wmEraseBack  = 0x14
	wmTimer      = 0x113
	wmDpiChanged = 0x2E0

	topmost, noActivate, toolWindow = 0x8, 0x08000000, 0x80        // WS_EX_...
	overlapped                      = 0xC00000 | 0x80000 | 0x40000 // WS_CAPTION, WS_SYSMENU, WS_THICKFRAME
	showNoActivate                  = 4

	speedWidth, speedHeight = 380, 300 // at 96 dpi
)

func rgb(r, g, b uintptr) uintptr { return r | g<<8 | b<<16 }

func (v *speedView) show(samples <-chan speedSample) error {
	runtime.LockOSThread()                                        // a window belongs to its thread
	winCall(user32, "SetProcessDpiAwarenessContext", ^uintptr(3)) // per monitor, version 2
	dpi := winCall(user32, "GetDpiForSystem")
	if dpi == 0 {
		dpi = 96
	}
	var over time.Time
	proc := windows.NewCallback(func(w, msg, wide, long uintptr) uintptr {
		switch msg {
		case wmTimer:
			changed := false
			for more := samples != nil; more; {
				select {
				case s, ok := <-samples:
					changed = true
					if ok {
						v.samples = append(v.samples, s)
					} else {
						v.ended, samples, more = true, nil, false
						over = time.Now().Add(speedStays)
					}
				default:
					more = false
				}
			}
			if changed {
				winCall(user32, "InvalidateRect", w, 0, 0)
			}
			if v.ended && time.Now().After(over) {
				winCall(user32, "DestroyWindow", w)
			}
			return 0
		case wmEraseBack:
			return 1
		case wmPaint:
			v.paint(w, float64(dpi)/96)
			return 0
		case wmDpiChanged:
			dpi = wide & 0xFFFF
			r := *(**windows.Rect)(unsafe.Pointer(&long))
			winCall(user32, "SetWindowPos", w, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 0x14)
			return 0
		case wmDestroy:
			winCall(user32, "PostQuitMessage", 0)
			return 0
		}
		return winCall(user32, "DefWindowProcW", w, msg, wide, long)
	})
	name := windows.StringToUTF16Ptr("ModemBBSSpeed")
	class := windowClass{proc: proc, name: name, cursor: winCall(user32, "LoadCursorW", 0, 32512)}
	class.size = uint32(unsafe.Sizeof(class))
	if winCall(user32, "RegisterClassExW", uintptr(unsafe.Pointer(&class))) == 0 {
		return fmt.Errorf("no window class")
	}

	// at the right edge of the screen; the client's below the server's, when both are on one computer
	r := windows.Rect{Right: int32(speedWidth * dpi / 96), Bottom: int32(speedHeight * dpi / 96)}
	winCall(user32, "AdjustWindowRectExForDpi", uintptr(unsafe.Pointer(&r)), overlapped, 0, topmost|noActivate|toolWindow, dpi)
	width, height := r.Right-r.Left, r.Bottom-r.Top
	var screen windows.Rect
	winCall(user32, "SystemParametersInfoW", 0x30, 0, uintptr(unsafe.Pointer(&screen)), 0) // the part without the taskbar
	x, y := max(screen.Left, screen.Right-width), screen.Top
	title := "Line speed: server"
	if !v.server {
		y = max(screen.Top, min(screen.Top+height, screen.Bottom-height))
		title = "Line speed: client"
	}
	w := winCall(user32, "CreateWindowExW", topmost|noActivate|toolWindow, uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(title))), overlapped,
		uintptr(x), uintptr(y), uintptr(width), uintptr(height), 0, 0, 0, 0)
	if w == 0 {
		return fmt.Errorf("no window")
	}
	dark := int32(1)
	winCall(dwmapi, "DwmSetWindowAttribute", w, 20, uintptr(unsafe.Pointer(&dark)), 4) // a dark title bar
	winCall(user32, "ShowWindow", w, showNoActivate)
	winCall(user32, "SetTimer", w, 1, 100, 0)
	var m message
	for int32(winCall(user32, "GetMessageW", uintptr(unsafe.Pointer(&m)), 0, 0, 0)) > 0 {
		winCall(user32, "TranslateMessage", uintptr(unsafe.Pointer(&m)))
		winCall(user32, "DispatchMessageW", uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func (v *speedView) paint(w uintptr, scale float64) {
	var ps paintStruct
	dc := winCall(user32, "BeginPaint", w, uintptr(unsafe.Pointer(&ps)))
	defer winCall(user32, "EndPaint", w, uintptr(unsafe.Pointer(&ps)))
	var r windows.Rect
	winCall(user32, "GetClientRect", w, uintptr(unsafe.Pointer(&r)))
	if r.Right <= 0 || r.Bottom <= 0 {
		return
	}
	// drawn in memory first, or it flickers
	mem := winCall(gdi32, "CreateCompatibleDC", dc)
	defer winCall(gdi32, "DeleteDC", mem)
	bmp := winCall(gdi32, "CreateCompatibleBitmap", dc, uintptr(r.Right), uintptr(r.Bottom))
	defer winCall(gdi32, "DeleteObject", bmp)
	defer winCall(gdi32, "SelectObject", mem, winCall(gdi32, "SelectObject", mem, bmp))

	// from here on in units of 1/96 inch
	px := func(a float64) uintptr { return uintptr(int32(math.Round(a * scale))) }
	brush := winCall(gdi32, "GetStockObject", 18) // DC_BRUSH
	fill := func(x0, y0, x1, y1 float64, colour uintptr) {
		winCall(gdi32, "SetDCBrushColor", mem, colour)
		q := windows.Rect{Left: int32(px(x0)), Top: int32(px(y0)), Right: int32(px(x1)), Bottom: int32(px(y1))}
		winCall(user32, "FillRect", mem, uintptr(unsafe.Pointer(&q)), brush)
	}
	font := func(size float64, weight uintptr) uintptr {
		return winCall(gdi32, "CreateFontW", -px(size), 0, 0, 0, weight, 0, 0, 0, 1, 0, 0, 5, 0,
			uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Segoe UI"))))
	}
	plain, bold, small := font(13, 400), font(13, 600), font(11, 400)
	old := winCall(gdi32, "SelectObject", mem, plain)
	defer func() {
		winCall(gdi32, "SelectObject", mem, old)
		for _, f := range []uintptr{plain, bold, small} {
			winCall(gdi32, "DeleteObject", f)
		}
	}()
	winCall(gdi32, "SetBkMode", mem, 1)
	write := func(x, y float64, right bool, f, colour uintptr, s string) {
		align := uintptr(0)
		if right {
			align = 2
		}
		winCall(gdi32, "SetTextAlign", mem, align)
		winCall(gdi32, "SelectObject", mem, f)
		winCall(gdi32, "SetTextColor", mem, colour)
		t := windows.StringToUTF16(s)
		winCall(gdi32, "TextOutW", mem, px(x), px(y), uintptr(unsafe.Pointer(&t[0])), uintptr(len(t)-1))
	}

	width, height := float64(r.Right)/scale, float64(r.Bottom)/scale
	back, field, dim, light := rgb(24, 24, 27), rgb(39, 39, 42), rgb(161, 161, 170), rgb(244, 244, 245)
	const edge, column = 12.0, 5.0
	fill(0, 0, width+1, height+1, back)
	now, graphs := v.graphs(max(1, int((width-2*edge)/column)))
	head := v.title
	if v.ended {
		head = "The call is over"
	}
	write(edge, 8, false, plain, light, head)
	write(width-edge, 8, true, plain, light, minutes(now))

	each := (height - 34) / 2
	for i, g := range graphs {
		colour := rgb(74, 222, 128)
		if i == 1 {
			colour = rgb(56, 189, 248)
		}
		y := 34 + float64(i)*each
		write(edge, y, false, bold, colour, g.what)
		write(width-edge, y, true, bold, colour, g.speed())
		top, bottom := y+21, y+each-24
		if bottom-top < 8 {
			continue
		}
		fill(edge, top, width-edge, bottom, field)
		for k, rate := range g.seconds {
			if rate > 0 {
				x := width - edge - float64(len(g.seconds)-k)*column
				fill(x, bottom-max(1, min(1, rate/g.most)*(bottom-top)), x+column-1, bottom, colour)
			}
		}
		write(edge, bottom+3, false, small, dim, g.totals())
		write(width-edge, bottom+3, true, small, dim, fmt.Sprintf("full height: %g/s", g.most))
	}
	winCall(gdi32, "BitBlt", dc, 0, 0, uintptr(r.Right), uintptr(r.Bottom), mem, 0, 0, 0xCC0020)
}
