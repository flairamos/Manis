//go:build !windows

package approval

import (
	"errors"
	"time"
)

// ErrTimeout means the local user did not answer the prompt in time.
var ErrTimeout = errors.New("local user did not respond to the consent prompt")

// Ask always denies on platforms without a consent dialog implementation.
func Ask(viewerName, agentName string) bool { return false }

// AskTimeout always denies on platforms without a consent dialog.
func AskTimeout(viewerName, agentName string, timeout time.Duration) (bool, error) {
	return false, errors.New("consent dialog is not supported on this platform")
}

// Dismiss is a no-op on platforms without a consent dialog.
func Dismiss() {}
