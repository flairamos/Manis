//go:build !windows

package banner

import "errors"

// ErrUnsupported is returned when the banner cannot be shown on this platform.
var ErrUnsupported = errors.New("session banner is only implemented on Windows")

// Show is a no-op on non-Windows platforms.
func Show(text string, onDisconnect func()) error { return ErrUnsupported }

// Close is a no-op on non-Windows platforms.
func Close() {}
