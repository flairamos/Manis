//go:build windows

// Package banner shows a small always-on-top notice while a remote session is
// active.  It is deliberately separate from the approval dialog: approval is
// asked once, the banner stays visible for the whole session.
package banner

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmDestroy        = 0x0002
	wmClose          = 0x0010
	wmSetFont        = 0x0030
	wmCommand        = 0x0111
	wmCtlColorBtn    = 0x0135
	wmCtlColorStatic = 0x0138

	wsPopup          = 0x80000000
	wsChild          = 0x40000000
	wsVisible        = 0x10000000
	wsTabStop        = 0x00010000
	wsExTopmost      = 0x00000008
	wsExToolWindow   = 0x00000080
	wsExNoActivate   = 0x08000000
	ssCenterImage    = 0x00000200
	ssNoPrefix       = 0x00000080
	swShowNoActivate = 4
	swpNoActivate    = 0x0010
	swpShowWindow    = 0x0040
	spiGetWorkArea   = 0x0030
	idDisconnect     = 1001
	defaultGuiFont   = 17
	transparent      = 1
)

const (
	colorBg   = 0x00301B14 // RGB(20,27,48), BGR order
	colorText = 0x00FFFFFF
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW      = user32.NewProc("RegisterClassExW")
	procCreateWindowExW       = user32.NewProc("CreateWindowExW")
	procDefWindowProcW        = user32.NewProc("DefWindowProcW")
	procGetMessageW           = user32.NewProc("GetMessageW")
	procTranslateMessage      = user32.NewProc("TranslateMessage")
	procDispatchMessageW      = user32.NewProc("DispatchMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procPostMessageW          = user32.NewProc("PostMessageW")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procShowWindow            = user32.NewProc("ShowWindow")
	procSetWindowPos          = user32.NewProc("SetWindowPos")
	procSystemParametersInfoW = user32.NewProc("SystemParametersInfoW")
	procSendMessageW          = user32.NewProc("SendMessageW")
	procGetModuleHandleW      = kernel32.NewProc("GetModuleHandleW")

	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procSetTextColor     = gdi32.NewProc("SetTextColor")
	procSetBkColor       = gdi32.NewProc("SetBkColor")
	procSetBkMode        = gdi32.NewProc("SetBkMode")
	procGetStockObject   = gdi32.NewProc("GetStockObject")
)

type point struct{ x, y int32 }

type msg struct {
	hwnd     windows.Handle
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       point
	lPrivate uint32
}

type rect struct{ left, top, right, bottom int32 }

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type banner struct {
	hwnd         windows.Handle
	staticHwnd   windows.Handle
	buttonHwnd   windows.Handle
	onDisconnect func()
	ready        chan error
	done         chan struct{}
}

var (
	mu        sync.Mutex
	current   *banner
	classOnce sync.Once
	classErr  error
	className *uint16
	wndProc   uintptr
	bgBrush   windows.Handle
)

// Show displays a topmost notice.  It replaces any existing banner.
func Show(text string, onDisconnect func()) error {
	b := &banner{
		onDisconnect: onDisconnect,
		ready:        make(chan error, 1),
		done:         make(chan struct{}),
	}
	mu.Lock()
	old := current
	current = b
	mu.Unlock()
	if old != nil {
		old.closeAndWait(300 * time.Millisecond)
	}

	go b.run(text)
	select {
	case err := <-b.ready:
		if err != nil {
			mu.Lock()
			if current == b {
				current = nil
			}
			mu.Unlock()
		}
		return err
	case <-time.After(3 * time.Second):
		mu.Lock()
		if current == b {
			current = nil
		}
		mu.Unlock()
		return errors.New("banner creation timed out")
	}
}

// Close removes the banner, if one is visible.
func Close() {
	mu.Lock()
	b := current
	current = nil
	mu.Unlock()
	if b != nil {
		b.closeAndWait(500 * time.Millisecond)
	}
}

func (b *banner) closeAndWait(timeout time.Duration) {
	if b.hwnd != 0 {
		procPostMessageW.Call(uintptr(b.hwnd), wmClose, 0, 0)
	}
	select {
	case <-b.done:
	case <-time.After(timeout):
	}
}

func (b *banner) run(text string) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(b.done)

	if err := ensureClass(); err != nil {
		b.ready <- err
		return
	}
	hInstance, _, _ := procGetModuleHandleW.Call(0)
	work := rect{}
	procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0)
	if work.right <= work.left || work.bottom <= work.top {
		work = rect{0, 0, 1920, 1080}
	}
	const width, height = 640, 64
	x := work.left + (work.right-work.left-width)/2
	y := work.top + 10

	title, _ := windows.UTF16PtrFromString("Manis")
	hwnd, _, err := procCreateWindowExW.Call(
		wsExTopmost|wsExToolWindow|wsExNoActivate,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		wsPopup|wsVisible,
		uintptr(x), uintptr(y), width, height,
		0, 0, hInstance, 0,
	)
	if hwnd == 0 {
		b.ready <- fmt.Errorf("CreateWindowExW: %w", err)
		return
	}
	b.hwnd = windows.Handle(hwnd)

	font, _, _ := procGetStockObject.Call(defaultGuiFont)
	staticText, _ := windows.UTF16PtrFromString(text)
	staticClass, _ := windows.UTF16PtrFromString("STATIC")
	buttonClass, _ := windows.UTF16PtrFromString("BUTTON")
	buttonText, _ := windows.UTF16PtrFromString("断开会话")

	sh, _, _ := procCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(staticClass)), uintptr(unsafe.Pointer(staticText)),
		wsChild|wsVisible|ssCenterImage|ssNoPrefix,
		16, 0, width-176, height,
		hwnd, 0, hInstance, 0)
	b.staticHwnd = windows.Handle(sh)
	bh, _, _ := procCreateWindowExW.Call(0,
		uintptr(unsafe.Pointer(buttonClass)), uintptr(unsafe.Pointer(buttonText)),
		wsChild|wsVisible|wsTabStop,
		width-148, 14, 132, 36,
		hwnd, idDisconnect, hInstance, 0)
	b.buttonHwnd = windows.Handle(bh)
	procSendMessageW.Call(sh, wmSetFont, font, 1)
	procSendMessageW.Call(bh, wmSetFont, font, 1)
	procSetWindowPos.Call(hwnd, ^uintptr(0), uintptr(x), uintptr(y), width, height, swpNoActivate|swpShowWindow)
	procShowWindow.Call(hwnd, swShowNoActivate)
	b.ready <- nil

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func ensureClass() error {
	classOnce.Do(func() {
		className, _ = windows.UTF16PtrFromString("ManisSessionBanner")
		brush, _, _ := procCreateSolidBrush.Call(colorBg)
		bgBrush = windows.Handle(brush)
		wndProc = syscall.NewCallback(wndProcFunc)
		hInstance, _, _ := procGetModuleHandleW.Call(0)
		cursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512)
		wc := wndClassEx{
			cbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
			lpfnWndProc:   wndProc,
			hInstance:     windows.Handle(hInstance),
			hCursor:       windows.Handle(cursor),
			hbrBackground: windows.Handle(bgBrush),
			lpszClassName: className,
		}
		atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			classErr = fmt.Errorf("RegisterClassExW: %w", err)
		}
	})
	return classErr
}

func wndProcFunc(hwnd, message, wParam, lParam uintptr) uintptr {
	switch message {
	case wmCommand:
		if uint16(wParam&0xffff) == idDisconnect {
			mu.Lock()
			b := current
			mu.Unlock()
			if b != nil {
				cb := b.onDisconnect
				go func() {
					if cb != nil {
						cb()
					}
				}()
			}
			procPostMessageW.Call(hwnd, wmClose, 0, 0)
			return 0
		}
	case wmCtlColorStatic, wmCtlColorBtn:
		hdc := windows.Handle(wParam)
		procSetTextColor.Call(uintptr(hdc), colorText)
		procSetBkColor.Call(uintptr(hdc), colorBg)
		procSetBkMode.Call(uintptr(hdc), transparent)
		return uintptr(bgBrush)
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
	return ret
}
