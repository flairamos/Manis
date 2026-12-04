//go:build windows

// Package power keeps the controlled machine awake while a remote session is
// active, so the display does not turn off and capture does not go black.
package power

import (
	"context"
	"runtime"

	"golang.org/x/sys/windows"
)

var procSetThreadExecutionState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

const (
	esContinuous      = 0x80000000
	esSystemRequired  = 0x00000001
	esDisplayRequired = 0x00000002
)

// KeepAwake prevents the display and the system from sleeping until ctx is
// cancelled.  The call is thread-affine, so this function owns an OS thread
// for its whole lifetime and resets the state on the same thread.
func KeepAwake(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	procSetThreadExecutionState.Call(uintptr(esContinuous | esSystemRequired | esDisplayRequired))
	defer procSetThreadExecutionState.Call(uintptr(esContinuous))
	<-ctx.Done()
}
