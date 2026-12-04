//go:build windows

package clipboard

import (
	"errors"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

var (
	user32                = windows.NewLazySystemDLL("user32.dll")
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard     = user32.NewProc("OpenClipboard")
	procCloseClipboard    = user32.NewProc("CloseClipboard")
	procEmptyClipboard    = user32.NewProc("EmptyClipboard")
	procGetClipboardData  = user32.NewProc("GetClipboardData")
	procSetClipboardData  = user32.NewProc("SetClipboardData")
	procIsFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procClipboardSeq      = user32.NewProc("GetClipboardSequenceNumber")
	procGlobalAlloc       = kernel32.NewProc("GlobalAlloc")
	procGlobalLock        = kernel32.NewProc("GlobalLock")
	procGlobalUnlock      = kernel32.NewProc("GlobalUnlock")
	procGlobalFree        = kernel32.NewProc("GlobalFree")
)

// ReadText returns the current clipboard text.
func ReadText() (string, error) {
	if err := open(); err != nil {
		return "", err
	}
	defer procCloseClipboard.Call()
	if ok, _, _ := procIsFormatAvailable.Call(cfUnicodeText); ok == 0 {
		return "", nil
	}
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", errors.New("GetClipboardData failed")
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return "", errors.New("GlobalLock failed")
	}
	defer procGlobalUnlock.Call(h)
	// Find the terminating NUL with a bounded scan.
	const max = 1 << 20
	u := unsafe.Slice((*uint16)(uintptrToPointer(ptr)), max)
	n := 0
	for n < len(u) && u[n] != 0 {
		n++
	}
	if n == 0 {
		return "", nil
	}
	return windows.UTF16ToString(u[:n]), nil
}

// WriteText replaces the clipboard text.
func WriteText(text string) error {
	if err := open(); err != nil {
		return err
	}
	defer procCloseClipboard.Call()
	if r, _, err := procEmptyClipboard.Call(); r == 0 {
		return err
	}
	u, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	size := uintptr(len(u) * 2)
	h, _, err := procGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return err
	}
	ptr, _, err := procGlobalLock.Call(h)
	if ptr == 0 {
		procGlobalFree.Call(h)
		return err
	}
	dst := unsafe.Slice((*uint16)(uintptrToPointer(ptr)), len(u))
	copy(dst, u)
	procGlobalUnlock.Call(h)
	if r, _, err := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h)
		return err
	}
	return nil
}

// SequenceNumber changes whenever the clipboard content changes.
func SequenceNumber() uint32 {
	r, _, _ := procClipboardSeq.Call()
	return uint32(r)
}

// uintptrToPointer reinterprets a pointer-sized value returned by a Win32
// syscall.  The memory is owned by Windows (GlobalLock), not by the Go heap.
func uintptrToPointer(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

func open() error {
	var last error
	for i := 0; i < 20; i++ {
		r, _, err := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		last = err
		time.Sleep(10 * time.Millisecond)
	}
	if last == nil {
		last = syscall.EINVAL
	}
	return last
}
