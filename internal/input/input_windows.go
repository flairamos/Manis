//go:build windows

// Package input injects mouse and keyboard events on Windows with SendInput.
package input

import (
	"errors"
	"fmt"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseMove        = 0x0001
	mouseLeftDown    = 0x0002
	mouseLeftUp      = 0x0004
	mouseRightDown   = 0x0008
	mouseRightUp     = 0x0010
	mouseMiddleDown  = 0x0020
	mouseMiddleUp    = 0x0040
	mouseWheel       = 0x0800
	mouseHWheel      = 0x1000
	mouseAbsolute    = 0x8000
	mouseVirtualDesk = 0x4000

	keyUp       = 0x0002
	keyExtended = 0x0001
	keyUnicode  = 0x0004
)

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	procSendInput        = user32.NewProc("SendInput")
	procVkKeyScanW       = user32.NewProc("VkKeyScanW")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
)

type rect struct{ x, y, w, h int }

type mouseInput struct {
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extraInfo uintptr
}

type keybdInput struct {
	vk        uint16
	scan      uint16
	flags     uint32
	time      uint32
	extraInfo uintptr
}

type hardwareInput struct {
	msg    uint32
	paramL uint16
	paramH uint16
}

// input mirrors the Windows INPUT union (40 bytes on amd64).
type input struct {
	typ  uint32
	_    uint32
	data [32]byte
}

// Injector sends input events to the current desktop.
type Injector struct {
	mu     sync.Mutex
	bounds rect
}

func New() *Injector { return &Injector{} }

// SetBounds limits mouse coordinates to one monitor (in virtual-desktop
// pixels).  A zero rectangle means the whole virtual desktop.
func (i *Injector) SetBounds(x, y, w, h int) {
	i.mu.Lock()
	i.bounds = rect{x: x, y: y, w: w, h: h}
	i.mu.Unlock()
}

// MouseMove moves the cursor to normalized coordinates inside the selected
// monitor (or the whole virtual desktop when no bounds were set).
func (i *Injector) MouseMove(x, y float64) error {
	if x < 0 {
		x = 0
	}
	if x > 1 {
		x = 1
	}
	if y < 0 {
		y = 0
	}
	if y > 1 {
		y = 1
	}
	i.mu.Lock()
	b := i.bounds
	i.mu.Unlock()
	if b.w > 1 && b.h > 1 {
		px := b.x + int(x*float64(b.w-1))
		py := b.y + int(y*float64(b.h-1))
		vx, vy, vw, vh := virtualScreen()
		if vw > 1 && vh > 1 {
			x = float64(px-vx) / float64(vw-1)
			y = float64(py-vy) / float64(vh-1)
		}
	}
	return sendMouse(mouseInput{
		dx:    normCoord(x),
		dy:    normCoord(y),
		flags: mouseMove | mouseAbsolute | mouseVirtualDesk,
	})
}

func virtualScreen() (x, y, w, h int) {
	x = getMetric(smXVirtualScreen)
	y = getMetric(smYVirtualScreen)
	w = getMetric(smCXVirtualScreen)
	h = getMetric(smCYVirtualScreen)
	if w <= 0 || h <= 0 {
		w = getMetric(0)
		h = getMetric(1)
	}
	return
}

func getMetric(index int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int(int32(r))
}

// MouseButton presses or releases a button (0=left, 1=middle, 2=right).
func (i *Injector) MouseButton(button int, down bool) error {
	var flag uint32
	switch button {
	case 0:
		flag = mouseLeftDown
		if !down {
			flag = mouseLeftUp
		}
	case 1:
		flag = mouseMiddleDown
		if !down {
			flag = mouseMiddleUp
		}
	case 2:
		flag = mouseRightDown
		if !down {
			flag = mouseRightUp
		}
	default:
		return fmt.Errorf("unknown mouse button %d", button)
	}
	return sendMouse(mouseInput{flags: flag})
}

// MouseWheel sends vertical wheel movement.  delta is in notches (positive is
// up).
func (i *Injector) MouseWheel(delta int) error {
	if delta == 0 {
		return nil
	}
	return sendMouse(mouseInput{mouseData: uint32(int32(delta * 120)), flags: mouseWheel})
}

// KeyDown injects a key press using the browser's KeyboardEvent.code value.
func (i *Injector) KeyDown(code, key string) error {
	vk, ext := lookupKey(code, key)
	if vk == 0 {
		return nil
	}
	return sendKey(vk, false, ext)
}

// KeyUp injects a key release.
func (i *Injector) KeyUp(code, key string) error {
	vk, ext := lookupKey(code, key)
	if vk == 0 {
		return nil
	}
	return sendKey(vk, true, ext)
}

// Text injects committed text (for IME and Unicode input).
func (i *Injector) Text(s string) error {
	units := utf16.Encode([]rune(s))
	for _, u := range units {
		if err := sendKeyUnicode(u, false); err != nil {
			return err
		}
		if err := sendKeyUnicode(u, true); err != nil {
			return err
		}
	}
	return nil
}

func sendKeyUnicode(unit uint16, up bool) error {
	flags := uint32(keyUnicode)
	if up {
		flags |= keyUp
	}
	ki := keybdInput{scan: unit, flags: flags}
	var in input
	in.typ = inputKeyboard
	*(*keybdInput)(unsafe.Pointer(&in.data[0])) = ki
	return sendInput(in)
}

func sendKey(vk uint16, up bool, extended bool) error {
	flags := uint32(0)
	if extended {
		flags |= keyExtended
	}
	if up {
		flags |= keyUp
	}
	ki := keybdInput{vk: vk, flags: flags}
	var in input
	in.typ = inputKeyboard
	*(*keybdInput)(unsafe.Pointer(&in.data[0])) = ki
	return sendInput(in)
}

func sendMouse(mi mouseInput) error {
	var in input
	in.typ = inputMouse
	*(*mouseInput)(unsafe.Pointer(&in.data[0])) = mi
	return sendInput(in)
}

func sendInput(in input) error {
	r, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if r == 0 {
		if err == windows.ERROR_SUCCESS {
			return errors.New("SendInput failed")
		}
		return fmt.Errorf("SendInput: %w", err)
	}
	return nil
}

func normCoord(v float64) int32 {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	return int32(v * 65535)
}

func lookupKey(code, key string) (uint16, bool) {
	if vk, ok := vkByCode[code]; ok {
		return vk, extendedKeys[code]
	}
	if len([]rune(key)) == 1 {
		r := []rune(key)[0]
		if r < 128 {
			ret, _, _ := procVkKeyScanW.Call(uintptr(r))
			if int16(ret) != -1 {
				return uint16(ret & 0xff), false
			}
		}
	}
	return 0, false
}

var extendedKeys = map[string]bool{
	"ArrowUp": true, "ArrowDown": true, "ArrowLeft": true, "ArrowRight": true,
	"Insert": true, "Delete": true, "Home": true, "End": true,
	"PageUp": true, "PageDown": true, "PrintScreen": true,
	"ControlRight": true, "AltRight": true,
	"NumpadDivide": true, "NumpadEnter": true,
	"MetaLeft": true, "MetaRight": true, "ContextMenu": true,
}

var vkByCode = func() map[string]uint16 {
	m := map[string]uint16{
		"Escape": 0x1B, "Tab": 0x09, "CapsLock": 0x14, "Space": 0x20,
		"Enter": 0x0D, "Backspace": 0x08, "Delete": 0x2E, "Insert": 0x2D,
		"Home": 0x24, "End": 0x23, "PageUp": 0x21, "PageDown": 0x22,
		"ArrowUp": 0x26, "ArrowDown": 0x28, "ArrowLeft": 0x25, "ArrowRight": 0x27,
		"PrintScreen": 0x2C, "ScrollLock": 0x91, "Pause": 0x13,
		"ContextMenu": 0x5D, "NumLock": 0x90,
		"ShiftLeft": 0xA0, "ShiftRight": 0xA1,
		"ControlLeft": 0xA2, "ControlRight": 0xA3,
		"AltLeft": 0xA4, "AltRight": 0xA5,
		"MetaLeft": 0x5B, "MetaRight": 0x5C,
		"Semicolon": 0xBA, "Equal": 0xBB, "Comma": 0xBC, "Minus": 0xBD,
		"Period": 0xBE, "Slash": 0xBF, "Backquote": 0xC0,
		"BracketLeft": 0xDB, "Backslash": 0xDC, "BracketRight": 0xDD, "Quote": 0xDE,
		"IntlBackslash": 0xE2, "IntlRo": 0xE1,
	}
	for c := 'A'; c <= 'Z'; c++ {
		m["Key"+string(c)] = uint16(c)
	}
	for c := '0'; c <= '9'; c++ {
		m["Digit"+string(c)] = uint16(c)
		m["Numpad"+string(c)] = 0x60 + uint16(c-'0')
	}
	for i := 1; i <= 24; i++ {
		m[fmt.Sprintf("F%d", i)] = uint16(0x6F + i)
	}
	m["NumpadMultiply"] = 0x6A
	m["NumpadAdd"] = 0x6B
	m["NumpadSubtract"] = 0x6D
	m["NumpadDecimal"] = 0x6E
	m["NumpadDivide"] = 0x6F
	m["NumpadEnter"] = 0x0D
	// Some browsers report key names rather than codes for punctuation.
	for k, v := range map[string]uint16{
		";": 0xBA, "=": 0xBB, ",": 0xBC, "-": 0xBD, ".": 0xBE, "/": 0xBF,
		"`": 0xC0, "[": 0xDB, "\\": 0xDC, "]": 0xDD, "'": 0xDE,
	} {
		m[k] = v
	}
	return m
}()
