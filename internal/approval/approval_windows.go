//go:build windows

// Package approval shows the local consent prompt on the controlled machine.
package approval

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	mbYesNo         = 0x00000004
	mbIconQuestion  = 0x00000020
	mbTopMost       = 0x00040000
	mbSetForeground = 0x00010000
	idYes           = 6
	idNo            = 7
	idCancel        = 2
	idTimeout       = 32000
	wmCommand       = 0x0111
	wmClose         = 0x0010
	smtoAbortIfHung = 0x0002
	dialogClass     = "#32770"
	dialogTitle     = "Manis 远程控制请求"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procMessageBoxW         = user32.NewProc("MessageBoxW")
	procMessageBoxTmo       = user32.NewProc("MessageBoxTimeoutW")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
)

// ErrTimeout means the local user did not answer the prompt in time.
var ErrTimeout = errors.New("local user did not respond to the consent prompt")

// Ask displays a modal consent dialog and returns true when the user allows
// the session.  It waits until the user answers.
func Ask(viewerName, agentName string) bool {
	allowed, _ := AskTimeout(viewerName, agentName, 0)
	return allowed
}

// AskTimeout is Ask with a deadline.  A zero timeout waits forever.  It
// returns ErrTimeout when the deadline expires, and an error when the dialog
// could not be shown at all.
func AskTimeout(viewerName, agentName string, timeout time.Duration) (bool, error) {
	if viewerName == "" {
		viewerName = "远程用户"
	}
	text := fmt.Sprintf("%s 请求连接此电脑（%s）。\n\n是否允许本次远程控制？\n\n只有点击“是”后对方才能看到屏幕并操作键鼠。", viewerName, agentName)
	title := dialogTitle
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(title)
	flags := uintptr(mbYesNo | mbIconQuestion | mbTopMost | mbSetForeground)

	if timeout > 0 && procMessageBoxTmo.Find() == nil {
		r, _, _ := procMessageBoxTmo.Call(0,
			uintptr(unsafe.Pointer(t)),
			uintptr(unsafe.Pointer(c)),
			flags, 0, uintptr(timeout.Milliseconds()))
		switch r {
		case idYes:
			return true, nil
		case idTimeout:
			return false, ErrTimeout
		case 0:
			// Fall through to the standard dialog.
		default:
			return false, nil
		}
	}

	r, _, err := procMessageBoxW.Call(0,
		uintptr(unsafe.Pointer(t)),
		uintptr(unsafe.Pointer(c)),
		flags)
	if r == 0 {
		return false, fmt.Errorf("MessageBoxW failed: %w", err)
	}
	return r == idYes, nil
}

// Dismiss closes an open consent prompt, if any.  It is used when the session
// ends while the local user is still deciding.  Closing never grants access.
func Dismiss() {
	cls, _ := windows.UTF16PtrFromString(dialogClass)
	title, _ := windows.UTF16PtrFromString(dialogTitle)
	find := func() uintptr {
		hwnd, _, _ := procFindWindowW.Call(
			uintptr(unsafe.Pointer(cls)),
			uintptr(unsafe.Pointer(title)))
		return hwnd
	}
	hwnd := find()
	if hwnd == 0 {
		return
	}
	// A MessageBox runs its own modal loop; posted messages are not reliably
	// dispatched, so click "No" synchronously with a short timeout.
	var result uintptr
	procSendMessageTimeoutW.Call(hwnd, wmCommand, idNo, 0, smtoAbortIfHung, 1000,
		uintptr(unsafe.Pointer(&result)))
	if hwnd = find(); hwnd != 0 {
		procSendMessageTimeoutW.Call(hwnd, wmClose, 0, 0, smtoAbortIfHung, 1000,
			uintptr(unsafe.Pointer(&result)))
	}
}
