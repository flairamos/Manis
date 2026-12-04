//go:build windows

// Package capture provides screen capture for the agent.  It uses GDI
// (BitBlt + GetDIBits) so the build needs no cgo and no external codec.
package capture

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCXScreen        = 0
	smCYScreen        = 1
	smCXCursor        = 13
	smCYCursor        = 14

	srcCopy       = 0x00CC0020
	captureBlt    = 0x40000000
	dibRGBColors  = 0
	biRGB         = 0
	cursorShowing = 0x0001
	diNormal      = 0x0003
	halftone      = 4
	colorOnColor  = 3
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procGetDC                     = user32.NewProc("GetDC")
	procReleaseDC                 = user32.NewProc("ReleaseDC")
	procGetSystemMetrics          = user32.NewProc("GetSystemMetrics")
	procGetCursorInfo             = user32.NewProc("GetCursorInfo")
	procGetIconInfo               = user32.NewProc("GetIconInfo")
	procDrawIconEx                = user32.NewProc("DrawIconEx")
	procSetProcessDPIAware        = user32.NewProc("SetProcessDPIAware")
	procSetProcessDpiAwarenessCtx = user32.NewProc("SetProcessDpiAwarenessContext")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procStretchBlt             = gdi32.NewProc("StretchBlt")
	procSetStretchBltMode      = gdi32.NewProc("SetStretchBltMode")
	procSetBrushOrgEx          = gdi32.NewProc("SetBrushOrgEx")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")

	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")
)

// Rect is a rectangle in virtual-desktop pixels.
type Rect struct {
	X, Y, W, H int
}

// Monitor describes one display.
type Monitor struct {
	Index   int
	X, Y    int
	W, H    int
	Primary bool
	Name    string
}

// Rect returns the monitor rectangle.
func (m Monitor) Rect() Rect { return Rect{X: m.X, Y: m.Y, W: m.W, H: m.H} }

// VirtualRect returns the whole virtual desktop.
func (c *Capturer) VirtualRect() Rect {
	x, y, w, h := c.ScreenInfo()
	return Rect{X: x, Y: y, W: w, H: h}
}

type monitorInfoEx struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
	Device  [32]uint16
}

const monitorInfoPrimary = 0x00000001

// Monitors enumerates the connected displays in virtual-desktop coordinates.
func (c *Capturer) Monitors() []Monitor {
	var out []Monitor
	cb := syscall.NewCallback(func(hMonitor, hdc, lprc, data uintptr) uintptr {
		var mi monitorInfoEx
		mi.Size = uint32(unsafe.Sizeof(mi))
		if r, _, _ := procGetMonitorInfoW.Call(hMonitor, uintptr(unsafe.Pointer(&mi))); r == 0 {
			return 1
		}
		out = append(out, Monitor{
			Index:   len(out),
			X:       int(mi.Monitor.left),
			Y:       int(mi.Monitor.top),
			W:       int(mi.Monitor.right - mi.Monitor.left),
			H:       int(mi.Monitor.bottom - mi.Monitor.top),
			Primary: mi.Flags&monitorInfoPrimary != 0,
			Name:    windows.UTF16ToString(mi.Device[:]),
		})
		return 1
	})
	procEnumDisplayMonitors.Call(0, 0, cb, 0)
	return out
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type point struct {
	X int32
	Y int32
}

type rect struct {
	left, top, right, bottom int32
}

type cursorInfo struct {
	Size      uint32
	Flags     uint32
	Cursor    windows.Handle
	ScreenPos point
}

type iconInfo struct {
	IsIcon   int32
	XHotspot uint32
	YHotspot uint32
	Mask     windows.Handle
	Color    windows.Handle
}

// EnableDPIAwareness makes GetSystemMetrics return physical pixels.  Call it
// before creating any windows.
func EnableDPIAwareness() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 == -4
	if r, _, _ := procSetProcessDpiAwarenessCtx.Call(^uintptr(3)); r == 0 {
		procSetProcessDPIAware.Call()
	}
}

// Frame is one captured screen image.
type Frame struct {
	JPEG    []byte
	Width   int
	Height  int
	Changed bool
}

// Options control encoding size and quality.
type Options struct {
	Quality  int
	MaxWidth int
	// Rect limits capture to one monitor. A zero rectangle means the whole
	// virtual desktop.
	Rect Rect
}

// Capturer owns reusable GDI objects.  It is not safe for concurrent Capture
// calls; the agent uses one capture goroutine.
type Capturer struct {
	mu sync.Mutex

	screenDC windows.Handle
	memDC    windows.Handle
	bitmap   windows.Handle
	oldObj   windows.Handle
	width    int
	height   int
	buf      []byte
	rgba     *image.RGBA
	jbuf     bytes.Buffer
	lastJPEG []byte
	lastHash uint64
}

// New creates a capturer.
func New() (*Capturer, error) {
	EnableDPIAwareness()
	dc, _, err := procGetDC.Call(0)
	if dc == 0 {
		return nil, fmt.Errorf("GetDC: %w", err)
	}
	c := &Capturer{screenDC: windows.Handle(dc)}
	mem, _, err := procCreateCompatibleDC.Call(dc)
	if mem == 0 {
		c.Close()
		return nil, fmt.Errorf("CreateCompatibleDC: %w", err)
	}
	c.memDC = windows.Handle(mem)
	return c, nil
}

// ScreenInfo returns the virtual desktop rectangle in physical pixels.
func (c *Capturer) ScreenInfo() (x, y, w, h int) {
	x = int(getMetric(smXVirtualScreen))
	y = int(getMetric(smYVirtualScreen))
	w = int(getMetric(smCXVirtualScreen))
	h = int(getMetric(smCYVirtualScreen))
	if w <= 0 || h <= 0 {
		x, y = 0, 0
		w = int(getMetric(smCXScreen))
		h = int(getMetric(smCYScreen))
	}
	return
}

// Capture grabs the virtual desktop and returns a JPEG.  Changed is false when
// the encoded image is identical to the previous one.
func (c *Capturer) Capture(opt Options) (Frame, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if opt.Quality <= 0 {
		opt.Quality = 65
	}
	x, y, w, h := c.ScreenInfo()
	if w <= 0 || h <= 0 {
		return Frame{}, errors.New("invalid screen size")
	}
	if opt.Rect.W > 0 && opt.Rect.H > 0 {
		x, y, w, h = opt.Rect.X, opt.Rect.Y, opt.Rect.W, opt.Rect.H
	}
	outW, outH := w, h
	if opt.MaxWidth > 0 && w > opt.MaxWidth {
		outW = opt.MaxWidth
		outH = h * outW / w
		if outH < 1 {
			outH = 1
		}
	}
	if err := c.ensureSize(outW, outH); err != nil {
		return Frame{}, err
	}

	// Scale directly from the screen into the output bitmap.  Copying the
	// full (possibly multi-monitor) desktop and rescaling it in Go is the
	// dominant cost on large virtual screens.
	if outW == w && outH == h {
		r, _, err := procBitBlt.Call(uintptr(c.memDC), 0, 0, uintptr(outW), uintptr(outH),
			uintptr(c.screenDC), uintptr(x), uintptr(y), srcCopy|captureBlt)
		if r == 0 {
			return Frame{}, fmt.Errorf("BitBlt: %w", err)
		}
	} else {
		mode := uintptr(colorOnColor)
		if w <= outW*2 {
			// Small downscale: HALFTONE gives much better text quality and
			// is affordable; for large multi-monitor desktops prefer speed.
			mode = halftone
		}
		procSetStretchBltMode.Call(uintptr(c.memDC), mode)
		procSetBrushOrgEx.Call(uintptr(c.memDC), 0, 0, 0)
		r, _, err := procStretchBlt.Call(uintptr(c.memDC), 0, 0, uintptr(outW), uintptr(outH),
			uintptr(c.screenDC), uintptr(x), uintptr(y), uintptr(w), uintptr(h),
			srcCopy)
		if r == 0 {
			return Frame{}, fmt.Errorf("StretchBlt: %w", err)
		}
	}
	c.drawCursor(x, y, w, h, outW, outH)

	bmi := bitmapInfo{Header: bitmapInfoHeader{
		Size:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		Width:       int32(outW),
		Height:      int32(-outH), // top-down
		Planes:      1,
		BitCount:    32,
		Compression: biRGB,
	}}
	need := outW * outH * 4
	if cap(c.buf) < need {
		c.buf = make([]byte, need)
	}
	buf := c.buf[:need]
	r, _, err := procGetDIBits.Call(uintptr(c.memDC), uintptr(c.bitmap), 0, uintptr(outH),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bmi)), dibRGBColors)
	if r == 0 {
		return Frame{}, fmt.Errorf("GetDIBits: %w", err)
	}

	// Hash the raw pixels first.  When nothing changed we can skip the colour
	// conversion and the JPEG encode entirely; the video loop still sends a
	// periodic heartbeat using the cached JPEG.
	digest := hashBytes(buf)
	if digest == c.lastHash && len(c.lastJPEG) > 0 {
		return Frame{JPEG: c.lastJPEG, Width: outW, Height: outH, Changed: false}, nil
	}
	c.lastHash = digest

	if c.rgba == nil || c.rgba.Rect.Dx() != outW || c.rgba.Rect.Dy() != outH {
		c.rgba = image.NewRGBA(image.Rect(0, 0, outW, outH))
	}
	pix := c.rgba.Pix
	// GDI returns BGRA.  Convert to RGBA and force alpha to 255.
	for i := 0; i < len(buf); i += 4 {
		pix[i+0] = buf[i+2]
		pix[i+1] = buf[i+1]
		pix[i+2] = buf[i+0]
		pix[i+3] = 0xff
	}

	c.jbuf.Reset()
	if err := jpeg.Encode(&c.jbuf, c.rgba, &jpeg.Options{Quality: opt.Quality}); err != nil {
		return Frame{}, err
	}
	data := c.jbuf.Bytes()
	c.lastJPEG = append(c.lastJPEG[:0], data...)
	return Frame{JPEG: data, Width: outW, Height: outH, Changed: true}, nil
}

func (c *Capturer) ensureSize(w, h int) error {
	if c.width == w && c.height == h && c.bitmap != 0 {
		return nil
	}
	if c.bitmap != 0 {
		procSelectObject.Call(uintptr(c.memDC), uintptr(c.oldObj))
		procDeleteObject.Call(uintptr(c.bitmap))
		c.bitmap = 0
	}
	bmp, _, err := procCreateCompatibleBitmap.Call(uintptr(c.screenDC), uintptr(w), uintptr(h))
	if bmp == 0 {
		return fmt.Errorf("CreateCompatibleBitmap: %w", err)
	}
	old, _, _ := procSelectObject.Call(uintptr(c.memDC), bmp)
	c.bitmap = windows.Handle(bmp)
	c.oldObj = windows.Handle(old)
	c.width, c.height = w, h
	c.lastJPEG = nil
	c.lastHash = 0
	return nil
}

// Invalidate forces the next Capture to produce a fresh JPEG, even if the
// pixels are identical to the previous monitor.
func (c *Capturer) Invalidate() {
	c.mu.Lock()
	c.lastHash = 0
	c.lastJPEG = nil
	c.mu.Unlock()
}

func hashBytes(b []byte) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for _, v := range b {
		h ^= uint64(v)
		h *= prime64
	}
	return h
}

func (c *Capturer) drawCursor(originX, originY, srcW, srcH, outW, outH int) {
	var ci cursorInfo
	ci.Size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return
	}
	if ci.Flags&cursorShowing == 0 || ci.Cursor == 0 {
		return
	}
	var ii iconInfo
	if r, _, _ := procGetIconInfo.Call(uintptr(ci.Cursor), uintptr(unsafe.Pointer(&ii))); r == 0 {
		return
	}
	if ii.Mask != 0 {
		defer procDeleteObject.Call(uintptr(ii.Mask))
	}
	if ii.Color != 0 {
		defer procDeleteObject.Call(uintptr(ii.Color))
	}
	sx := float64(outW) / float64(srcW)
	sy := float64(outH) / float64(srcH)
	cw := int(float64(getMetric(smCXCursor)) * sx)
	ch := int(float64(getMetric(smCYCursor)) * sy)
	if cw < 1 {
		cw = 1
	}
	if ch < 1 {
		ch = 1
	}
	dx := int(float64(int(ci.ScreenPos.X)-originX)*sx) - int(float64(ii.XHotspot)*sx)
	dy := int(float64(int(ci.ScreenPos.Y)-originY)*sy) - int(float64(ii.YHotspot)*sy)
	procDrawIconEx.Call(uintptr(c.memDC), uintptr(dx), uintptr(dy), uintptr(ci.Cursor),
		uintptr(cw), uintptr(ch), 0, 0, diNormal)
}

// Close releases GDI resources.
func (c *Capturer) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bitmap != 0 {
		procSelectObject.Call(uintptr(c.memDC), uintptr(c.oldObj))
		procDeleteObject.Call(uintptr(c.bitmap))
		c.bitmap = 0
	}
	if c.memDC != 0 {
		procDeleteDC.Call(uintptr(c.memDC))
		c.memDC = 0
	}
	if c.screenDC != 0 {
		procReleaseDC.Call(0, uintptr(c.screenDC))
		c.screenDC = 0
	}
	return nil
}

func getMetric(index int) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int32(r)
}
